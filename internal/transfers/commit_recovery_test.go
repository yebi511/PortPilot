package transfers

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/storage"
)

func stageForRecovery(t *testing.T) (*Queue, storage.TransferTask) {
	t.Helper()
	ctx := context.Background()
	store, profiles := testStore(t)
	q := NewQueue(store)
	route, err := q.routeSnapshot(ctx, profiles)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	if err := os.WriteFile(source, []byte("complete payload"), 0600); err != nil {
		t.Fatal(err)
	}
	task := newTask(storage.Download, source, target, route, "")
	task.Status = storage.Running
	if err := store.CreateTransfers(ctx, []storage.TransferTask{task}); err != nil {
		t.Fatal(err)
	}
	if err := q.initializeSource(ctx, &task, FileSystem{}); err != nil {
		t.Fatal(err)
	}
	if err := q.stageFile(ctx, &task, FileSystem{}, FileSystem{}); err != nil {
		t.Fatal(err)
	}
	if !task.CommitPending || task.Status != storage.Finalizing || task.Digest == "" {
		t.Fatalf("missing persisted commit record: %+v", task)
	}
	return q, task
}

func TestRecoverAlreadyCommittedFile(t *testing.T) {
	ctx := context.Background()
	q, task := stageForRecovery(t)
	// Simulate a lost response after rename, before completion is persisted.
	if err := (FileSystem{}).Commit(ctx, task.PartPath, task.Target, false); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(task.Target)
	if err != nil {
		t.Fatal(err)
	}
	// The source may disappear after a correctly completed transfer.
	if err := os.Remove(task.Source); err != nil {
		t.Fatal(err)
	}
	task, err = q.store.Transfer(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Run(ctx, &task, nil); err != nil || task.Status != storage.Completed || task.CommitPending {
		t.Fatalf("recovery: %+v %v", task, err)
	}
	after, err := os.Stat(task.Target)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("recovery repeated file replacement")
	}
	if data, err := os.ReadFile(task.Target); err != nil || string(data) != "complete payload" {
		t.Fatalf("target changed: %q %v", data, err)
	}
}

func TestRecoveryChecksReplacedFile(t *testing.T) {
	ctx := context.Background()
	_, task := stageForRecovery(t)
	target := FileSystem{}
	if err := target.Commit(ctx, task.PartPath, task.Target, false); err != nil {
		t.Fatal(err)
	}
	if err := verifyCommitted(ctx, &task, target); err != nil {
		t.Fatal(err)
	}
	// Replace the file with a different inode and identical size and mtime.
	replacement := task.Target + ".replacement"
	if err := os.WriteFile(replacement, []byte("different bytes!"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(replacement, time.Now(), task.PartIdentity.ModifiedAt); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, task.Target); err != nil {
		t.Fatal(err)
	}
	if err := verifyCommitted(ctx, &task, target); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("replacement accepted: %v", err)
	}
}

func TestUncertainCommitRequiresUserDecision(t *testing.T) {
	ctx := context.Background()
	q, task := stageForRecovery(t)
	if err := (FileSystem{}).Commit(ctx, task.PartPath, task.Target, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(task.Target, []byte("different bytes!"), 0600); err != nil {
		t.Fatal(err)
	}
	task, err := q.store.Transfer(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Run(ctx, &task, nil); err != nil || task.Status != storage.WaitingRecovery || !task.CommitPending {
		t.Fatalf("uncertain recovery: %+v %v", task, err)
	}
	if data, err := os.ReadFile(task.Target); err != nil || string(data) != "different bytes!" {
		t.Fatalf("uncertain destination overwritten: %q %v", data, err)
	}
}

func TestRecoverCompletePartialBeforeCommit(t *testing.T) {
	ctx := context.Background()
	q, task := stageForRecovery(t)
	task, err := q.store.Transfer(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Run(ctx, &task, nil); err != nil || task.Status != storage.Completed {
		t.Fatalf("complete partial not committed: %+v %v", task, err)
	}
	if data, err := os.ReadFile(task.Target); err != nil || string(data) != "complete payload" {
		t.Fatalf("committed bytes: %q %v", data, err)
	}
}
