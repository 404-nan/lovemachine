// Package gitsafety implements local locks and write claims for multi-agent git work.
package gitsafety

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

var ErrLockTimeout = errors.New("lock timeout")

// ErrLockUnsupported marks platforms where flock-backed named locks are unavailable.
var ErrLockUnsupported = errors.New("named locks are unsupported on this platform")

var (
	lockNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	taskRE     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	aiKindRE   = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	unitRE     = regexp.MustCompile(`^[A-Za-z0-9@:._-]+$`)
)

type Owner struct {
	Task   string `json:"task"`
	AIKind string `json:"ai_kind"`
	Unit   string `json:"unit,omitempty"`
	Host   string `json:"host"`
}

func validateOwner(owner Owner) error {
	if !taskRE.MatchString(owner.Task) {
		return fmt.Errorf("owner.task does not match the task pattern")
	}
	if !aiKindRE.MatchString(owner.AIKind) {
		return fmt.Errorf("owner.ai_kind does not match the ai kind pattern")
	}
	if owner.Unit != "" && !unitRE.MatchString(owner.Unit) {
		return fmt.Errorf("owner.unit does not match the unit pattern")
	}
	if owner.Host == "" {
		return fmt.Errorf("owner.host is required")
	}
	return nil
}

type LockOptions struct {
	StateDir          string
	Name              string
	Mode              string
	Timeout           time.Duration
	Owner             Owner
	HeartbeatInterval time.Duration
}

type Lock struct {
	file        *os.File
	ownerPath   string
	token       string
	interval    time.Duration
	stop        chan struct{}
	done        chan struct{}
	releaseOnce sync.Once
}

func randomToken() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(raw[:])
}

func atomicJSON(path string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".lovemachine-lock-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	_ = os.Chmod(name, 0o600)
	return os.Rename(name, path)
}

func utcNow() time.Time { return time.Now().UTC() }

func lockOwnerDoc(lock *Lock, name, mode string, owner Owner, status string) map[string]any {
	now := utcNow().Format(time.RFC3339Nano)
	return map[string]any{
		"version": "1.0", "lock_name": name, "token": lock.token, "mode": mode,
		"owner": owner, "pid": os.Getpid(), "acquired_at": now, "heartbeat_at": now,
		"status": status,
	}
}

func writeLockOwner(lock *Lock, name, mode string, owner Owner, status string) error {
	doc := lockOwnerDoc(lock, name, mode, owner, status)
	if lock.token != "" {
		doc["token"] = lock.token
	}
	return atomicJSON(lock.ownerPath, doc)
}

func heartbeatLock(lock *Lock, name, mode string, owner Owner) {
	defer close(lock.done)
	ticker := time.NewTicker(lock.interval)
	defer ticker.Stop()
	for {
		select {
		case <-lock.stop:
			return
		case <-ticker.C:
			_ = writeLockOwner(lock, name, mode, owner, "active")
		}
	}
}

// AcquireLock acquires a named local file lock and writes owner metadata beside it.
func AcquireLock(opts LockOptions) (*Lock, error) {
	if !lockNameRE.MatchString(opts.Name) {
		return nil, fmt.Errorf("bad lock name %q", opts.Name)
	}
	if opts.Mode == "" {
		opts.Mode = "exclusive"
	}
	if opts.Mode != "exclusive" && opts.Mode != "shared" {
		return nil, fmt.Errorf("lock mode must be exclusive or shared")
	}
	if opts.Timeout < 0 {
		return nil, fmt.Errorf("lock timeout must be non-negative")
	}
	if err := validateOwner(opts.Owner); err != nil {
		return nil, err
	}
	if opts.HeartbeatInterval <= 0 {
		opts.HeartbeatInterval = 5 * time.Second
	}
	root := opts.StateDir
	if root == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		root = filepath.Join(home, ".local", "state", "lovemachine")
	}
	locksDir := filepath.Join(root, "locks")
	if err := os.MkdirAll(locksDir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(locksDir, 0o700)
	path := filepath.Join(locksDir, opts.Name+".lock")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	shared := opts.Mode == "shared"
	deadline := time.Now().Add(opts.Timeout)
	for {
		err = flock(file, shared)
		if err == nil {
			break
		}
		if !errors.Is(err, errWouldBlock) || time.Now().After(deadline) {
			file.Close()
			if errors.Is(err, errWouldBlock) {
				return nil, ErrLockTimeout
			}
			return nil, err
		}
		time.Sleep(20 * time.Millisecond)
	}
	lock := &Lock{file: file, ownerPath: filepath.Join(locksDir, opts.Name+".owner.json"), token: randomToken(), interval: opts.HeartbeatInterval, stop: make(chan struct{}), done: make(chan struct{})}
	if err := writeLockOwner(lock, opts.Name, opts.Mode, opts.Owner, "active"); err != nil {
		_ = funlock(file)
		file.Close()
		return nil, err
	}
	go heartbeatLock(lock, opts.Name, opts.Mode, opts.Owner)
	return lock, nil
}

func (l *Lock) Release() error {
	var out error
	l.releaseOnce.Do(func() {
		close(l.stop)
		<-l.done
		if raw, err := os.ReadFile(l.ownerPath); err == nil {
			var doc map[string]any
			if json.Unmarshal(raw, &doc) == nil && doc["token"] == l.token {
				doc["status"] = "released"
				doc["released_at"] = utcNow().Format(time.RFC3339Nano)
				doc["heartbeat_at"] = doc["released_at"]
				if err := atomicJSON(l.ownerPath, doc); err != nil {
					out = err
				}
			}
		}
		if err := funlock(l.file); err != nil && out == nil {
			out = err
		}
		if err := l.file.Close(); err != nil && out == nil {
			out = err
		}
	})
	return out
}
