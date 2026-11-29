package gitsafety

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func testOwner(task string) Owner {
	return Owner{Task: task, AIKind: "test", Unit: "unit", Host: "localhost"}
}

func TestExclusiveLockRejectsSecondWriterUntilRelease(t *testing.T) {
	state := t.TempDir()
	first, err := AcquireLock(LockOptions{
		StateDir: state, Name: "repo.test.write", Mode: "exclusive", Timeout: 0,
		Owner: testOwner("task-a"), HeartbeatInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = AcquireLock(LockOptions{
		StateDir: state, Name: "repo.test.write", Mode: "exclusive", Timeout: 20 * time.Millisecond,
		Owner: testOwner("task-b"), HeartbeatInterval: 20 * time.Millisecond,
	})
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("second lock err=%v, want ErrLockTimeout", err)
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireLock(LockOptions{
		StateDir: state, Name: "repo.test.write", Mode: "exclusive", Timeout: 20 * time.Millisecond,
		Owner: testOwner("task-b"), HeartbeatInterval: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestLockOwnerMetadataIsWrittenAndReleased(t *testing.T) {
	state := t.TempDir()
	lock, err := AcquireLock(LockOptions{
		StateDir: state, Name: "claims.write", Mode: "exclusive", Timeout: 0,
		Owner: testOwner("task-a"), HeartbeatInterval: 10 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ownerPath := filepath.Join(state, "locks", "claims.write.owner.json")
	raw, err := os.ReadFile(ownerPath)
	if err != nil {
		t.Fatal(err)
	}
	var active struct {
		Version string `json:"version"`
		Status  string `json:"status"`
		Owner   Owner  `json:"owner"`
		Token   string `json:"token"`
	}
	if err := json.Unmarshal(raw, &active); err != nil {
		t.Fatal(err)
	}
	if active.Version != "1.0" || active.Status != "active" || active.Token == "" || active.Owner.Task != "task-a" {
		t.Fatalf("bad active owner metadata: %+v", active)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(ownerPath)
	if err != nil {
		t.Fatal(err)
	}
	var released struct {
		Status string `json:"status"`
		Token  string `json:"token"`
	}
	if err := json.Unmarshal(raw, &released); err != nil {
		t.Fatal(err)
	}
	if released.Status != "released" || released.Token != active.Token {
		t.Fatalf("bad released owner metadata: %+v", released)
	}
}

func TestBadLockNameRejected(t *testing.T) {
	_, err := AcquireLock(LockOptions{StateDir: t.TempDir(), Name: "../bad", Mode: "exclusive", Owner: testOwner("task-a")})
	if err == nil {
		t.Fatal("bad lock name was accepted")
	}
}
