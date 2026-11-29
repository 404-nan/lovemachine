package gitsafety

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

var (
	ErrOverlappingClaim = errors.New("overlapping-claim")
	ErrClaimNotFound    = errors.New("claim-not-found")
	ErrCorruptState     = errors.New("corrupt-state")
)

type PathScope struct {
	Mode string `json:"mode"`
	Path string `json:"path"`
}

type Claim struct {
	ID            string     `json:"id"`
	Status        string     `json:"status"`
	Owner         Owner      `json:"owner"`
	PID           int        `json:"pid"`
	ProcessKey    string     `json:"process_key"`
	PathScope     PathScope  `json:"path_scope"`
	StartedAt     time.Time  `json:"started_at"`
	HeartbeatAt   time.Time  `json:"heartbeat_at"`
	StaleAfterSec int        `json:"stale_after_sec"`
	ReleasedAt    *time.Time `json:"released_at,omitempty"`
	ReleaseReason string     `json:"release_reason,omitempty"`
}

type claimsFile struct {
	Version string  `json:"version"`
	Claims  []Claim `json:"claims"`
}

type ClaimInput struct {
	Task       string
	AIKind     string
	Unit       string
	Mode       string
	Path       string
	OwnerPID   int
	StaleAfter time.Duration
}

type ClaimStore struct {
	StateDir string
	now      func() time.Time
}

func NewClaimStore(stateDir string) *ClaimStore {
	return &ClaimStore{StateDir: stateDir, now: func() time.Time { return time.Now().UTC() }}
}

func canonicalPath(path string) (string, error) {
	if path == "" {
		return "", errors.New("claim path is empty")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(abs), nil
}

func pathWithin(parent, child string) bool {
	parent = filepath.Clean(parent)
	child = filepath.Clean(child)
	if parent == child {
		return true
	}
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func scopesConflict(a, b PathScope) bool {
	if a.Mode == "read" && b.Mode == "read" {
		return false
	}
	return pathWithin(a.Path, b.Path) || pathWithin(b.Path, a.Path)
}

func processKeyForPID(pid int) string {
	if pid <= 0 {
		return "0:unknown"
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return strconv.Itoa(pid) + ":unknown"
	}
	text := string(raw)
	idx := strings.LastIndex(text, ") ")
	if idx < 0 {
		return strconv.Itoa(pid) + ":unknown"
	}
	fields := strings.Fields(text[idx+2:])
	if len(fields) < 20 {
		return strconv.Itoa(pid) + ":unknown"
	}
	return strconv.Itoa(pid) + ":" + fields[19]
}

func processStatus(key string) string {
	parts := strings.SplitN(key, ":", 2)
	if len(parts) != 2 || parts[1] == "unknown" {
		return "unknown"
	}
	pid, err := strconv.Atoi(parts[0])
	if err != nil || pid <= 0 {
		return "unknown"
	}
	current := processKeyForPID(pid)
	if strings.HasSuffix(current, ":unknown") {
		return "dead"
	}
	if current == key {
		return "alive"
	}
	return "dead"
}

func (s *ClaimStore) claimsPath() string { return filepath.Join(s.StateDir, "claims.json") }

func (s *ClaimStore) load() (*claimsFile, error) {
	path := s.claimsPath()
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &claimsFile{Version: "1.0", Claims: []Claim{}}, nil
	}
	if err != nil {
		return nil, err
	}
	var data claimsFile
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, fmt.Errorf("%w: claims.json is invalid: %v", ErrCorruptState, err)
	}
	if data.Version != "1.0" {
		return nil, fmt.Errorf("%w: unsupported claims version %q", ErrCorruptState, data.Version)
	}
	return &data, nil
}

func (s *ClaimStore) save(data *claimsFile) error {
	if err := os.MkdirAll(s.StateDir, 0o700); err != nil {
		return err
	}
	return atomicJSON(s.claimsPath(), data)
}

func (s *ClaimStore) lock() (*Lock, error) {
	return AcquireLock(LockOptions{
		StateDir: s.StateDir, Name: "claims.write", Mode: "exclusive", Timeout: 30 * time.Second,
		Owner: Owner{Task: "claims-write", AIKind: "lovemachine", Host: "localhost"}, HeartbeatInterval: time.Second,
	})
}

func (s *ClaimStore) mutate(fn func(*claimsFile) error) error {
	lock, err := s.lock()
	if err != nil {
		return err
	}
	defer lock.Release()
	data, err := s.load()
	if err != nil {
		return err
	}
	s.refresh(data)
	if err := fn(data); err != nil {
		// Stale collection is observational state and may be saved even when a claim is rejected.
		_ = s.save(data)
		return err
	}
	return s.save(data)
}

func (s *ClaimStore) refresh(data *claimsFile) {
	now := s.now()
	for i := range data.Claims {
		claim := &data.Claims[i]
		if claim.Status != "active" {
			continue
		}
		staleAfter := time.Duration(claim.StaleAfterSec) * time.Second
		if staleAfter <= 0 {
			staleAfter = 2 * time.Minute
		}
		if processStatus(claim.ProcessKey) == "dead" || now.Sub(claim.HeartbeatAt) > staleAfter {
			claim.Status = "stale"
		}
	}
}

func blocking(claim Claim) bool {
	switch claim.Status {
	case "released":
		return false
	case "active":
		return true
	case "stale":
		status := processStatus(claim.ProcessKey)
		return status == "alive" || status == "unknown"
	default:
		return true
	}
}

func validateClaimInput(in ClaimInput) error {
	if err := validateOwner(Owner{Task: in.Task, AIKind: in.AIKind, Unit: in.Unit, Host: "localhost"}); err != nil {
		return err
	}
	if in.Mode != "read" && in.Mode != "write" {
		return errors.New("claim mode must be read or write")
	}
	if in.OwnerPID <= 0 {
		return errors.New("owner pid must be positive")
	}
	return nil
}

func chooseClaimID(data *claimsFile, inTask string) string {
	used := map[string]bool{}
	for _, claim := range data.Claims {
		used[claim.ID] = true
	}
	if !used[inTask] {
		return inTask
	}
	for n := 2; n < 1000; n++ {
		id := fmt.Sprintf("%s-r%d", inTask, n)
		if !used[id] {
			return id
		}
	}
	return inTask + "-retry"
}

func (s *ClaimStore) Claim(in ClaimInput) (*Claim, error) {
	if err := validateClaimInput(in); err != nil {
		return nil, err
	}
	path, err := canonicalPath(in.Path)
	if err != nil {
		return nil, err
	}
	if in.StaleAfter <= 0 {
		in.StaleAfter = 2 * time.Minute
	}
	var out *Claim
	err = s.mutate(func(data *claimsFile) error {
		candidateScope := PathScope{Mode: in.Mode, Path: path}
		for _, existing := range data.Claims {
			if !blocking(existing) {
				continue
			}
			if existing.Owner.Task == in.Task {
				return fmt.Errorf("%w: task already has a blocking claim", ErrOverlappingClaim)
			}
			if scopesConflict(existing.PathScope, candidateScope) {
				return fmt.Errorf("%w: write scope overlaps active claim %s", ErrOverlappingClaim, existing.ID)
			}
		}
		now := s.now()
		claim := Claim{
			ID: chooseClaimID(data, in.Task), Status: "active",
			Owner: Owner{Task: in.Task, AIKind: in.AIKind, Unit: in.Unit, Host: "localhost"},
			PID:   in.OwnerPID, ProcessKey: processKeyForPID(in.OwnerPID),
			PathScope: candidateScope, StartedAt: now, HeartbeatAt: now,
			StaleAfterSec: int(in.StaleAfter.Seconds()),
		}
		data.Claims = append(data.Claims, claim)
		out = &data.Claims[len(data.Claims)-1]
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *ClaimStore) Release(taskOrID, reason string) (int, error) {
	changed := 0
	err := s.mutate(func(data *claimsFile) error {
		matched := false
		now := s.now()
		for i := range data.Claims {
			claim := &data.Claims[i]
			if claim.ID != taskOrID && claim.Owner.Task != taskOrID {
				continue
			}
			matched = true
			if claim.Status == "released" {
				continue
			}
			claim.Status = "released"
			claim.ReleasedAt = &now
			claim.ReleaseReason = reason
			changed++
		}
		if !matched {
			return ErrClaimNotFound
		}
		return nil
	})
	return changed, err
}

func (s *ClaimStore) Heartbeat(taskOrID string) error {
	return s.mutate(func(data *claimsFile) error {
		for i := range data.Claims {
			claim := &data.Claims[i]
			if claim.ID == taskOrID || claim.Owner.Task == taskOrID {
				claim.HeartbeatAt = s.now()
				if claim.Status == "stale" && processStatus(claim.ProcessKey) == "alive" {
					claim.Status = "active"
				}
				return nil
			}
		}
		return ErrClaimNotFound
	})
}

func (s *ClaimStore) List() ([]Claim, error) {
	lock, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer lock.Release()
	data, err := s.load()
	if err != nil {
		return nil, err
	}
	s.refresh(data)
	_ = s.save(data)
	return append([]Claim(nil), data.Claims...), nil
}
