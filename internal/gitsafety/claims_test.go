package gitsafety

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func claimStore(t *testing.T) *ClaimStore {
	t.Helper()
	return NewClaimStore(filepath.Join(t.TempDir(), "state"))
}

func selfClaimInput(task, path, mode string) ClaimInput {
	return ClaimInput{
		Task: task, AIKind: "test", Unit: "unit", Mode: mode, Path: path,
		OwnerPID: os.Getpid(), StaleAfter: time.Minute,
	}
}

func TestWriteClaimsRejectOverlappingPaths(t *testing.T) {
	store := claimStore(t)
	first, err := store.Claim(selfClaimInput("task-a", "/repo", "write"))
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == "" || first.Status != "active" {
		t.Fatalf("bad first claim: %+v", first)
	}
	_, err = store.Claim(selfClaimInput("task-b", "/repo/sub", "write"))
	if !errors.Is(err, ErrOverlappingClaim) {
		t.Fatalf("overlapping write err=%v, want ErrOverlappingClaim", err)
	}
}

func TestReadClaimsDoNotConflictWithEachOther(t *testing.T) {
	store := claimStore(t)
	if _, err := store.Claim(selfClaimInput("task-a", "/repo", "read")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(selfClaimInput("task-b", "/repo/sub", "read")); err != nil {
		t.Fatal(err)
	}
}

func TestReleaseAllowsOverlappingWrite(t *testing.T) {
	store := claimStore(t)
	if _, err := store.Claim(selfClaimInput("task-a", "/repo", "write")); err != nil {
		t.Fatal(err)
	}
	changed, err := store.Release("task-a", "done")
	if err != nil {
		t.Fatal(err)
	}
	if changed != 1 {
		t.Fatalf("changed=%d, want 1", changed)
	}
	if _, err := store.Claim(selfClaimInput("task-b", "/repo/sub", "write")); err != nil {
		t.Fatal(err)
	}
}

func TestDeadOwnerDoesNotBlockAfterStale(t *testing.T) {
	store := claimStore(t)
	cmd := exec.Command("sleep", "0.05")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	input := selfClaimInput("task-a", "/repo", "write")
	input.OwnerPID = cmd.Process.Pid
	if _, err := store.Claim(input); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	store.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	if _, err := store.Claim(selfClaimInput("task-b", "/repo", "write")); err != nil {
		t.Fatal(err)
	}
}

func TestCorruptClaimsStateFailsClosed(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "claims.json"), []byte("not-json"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := NewClaimStore(state)
	if _, err := store.Claim(selfClaimInput("task-a", "/repo", "write")); err == nil {
		t.Fatal("corrupt claims.json was accepted")
	}
}
