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

func partialFixture(t *testing.T, confirmed int64, partContents string) (*Queue, storage.TransferTask) {
	t.Helper()
	ctx := context.Background()
	store, profiles := testStore(t)
	q := NewQueue(store)
	route, err := q.routeSnapshot(ctx, profiles)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source, target, part := filepath.Join(root, "source"), filepath.Join(root, "target"), filepath.Join(root, ".partial")
	for name, contents := range map[string]string{source: "0123456789abcdef", target: "original", part: partContents} {
		if err := os.WriteFile(name, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	task := newTask(storage.Download, source, target, route, "")
	task.Status = storage.Running
	task.Kind = "file"
	task.PartPath = part
	task.PartIdentity, _ = (FileSystem{}).Identity(ctx, part)
	task.SourceIdentity, _ = (FileSystem{}).Identity(ctx, source)
	task.Total = task.SourceIdentity.Size
	task.Bytes = confirmed
	if err := store.CreateTransfers(ctx, []storage.TransferTask{task}); err != nil {
		t.Fatal(err)
	}
	return q, task
}

func TestResumeUsesVerifiedActualLength(t *testing.T) {
	ctx := context.Background()
	for _, confirmed := range []int64{2, 9} {
		q, task := partialFixture(t, confirmed, "01234")
		if err := q.stageFile(ctx, &task, FileSystem{}, FileSystem{}); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(task.PartPath); err != nil || string(data) != "0123456789abcdef" {
			t.Fatalf("resumed partial: %q %v", data, err)
		}
		if task.Bytes != 16 || task.Status != storage.Finalizing {
			t.Fatalf("resume progress: %+v", task)
		}
	}
}

func TestResumeRejectsChangedSourceOrPartial(t *testing.T) {
	ctx := context.Background()
	q, task := partialFixture(t, 5, "01234")
	if err := os.WriteFile(task.PartPath, []byte("xxxxx"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := q.stageFile(ctx, &task, FileSystem{}, FileSystem{}); !errors.Is(err, ErrPrefixMismatch) {
		t.Fatalf("modified partial accepted: %v", err)
	}
	if data, err := os.ReadFile(task.Target); err != nil || string(data) != "original" {
		t.Fatalf("original target changed: %q %v", data, err)
	}
	q, task = partialFixture(t, 5, "01234")
	if err := os.WriteFile(task.Source, []byte("modified source contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := q.initializeSource(ctx, &task, FileSystem{}); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("changed source accepted: %v", err)
	}
}

func TestConflictDetectsContentChangeWithSameMetadata(t *testing.T) {
	ctx := context.Background()
	q, task := conflictFixture(t, "original")
	if err := q.ResolveConflict(ctx, task.ID, storage.Overwrite); err != nil {
		t.Fatal(err)
	}
	task, err := q.store.Transfer(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := q.prepareConflict(ctx, &task, FileSystem{}, FileSystem{}); err != nil || !ok {
		t.Fatalf("prepare: %v", err)
	}
	if err := q.stageFile(ctx, &task, FileSystem{}, FileSystem{}); err != nil {
		t.Fatal(err)
	}
	old, err := os.Stat(task.Target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(task.Target, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(task.Target, time.Now(), old.ModTime()); err != nil {
		t.Fatal(err)
	}
	if current, err := (FileSystem{}).Identity(ctx, task.Target); err != nil || !sameIdentity(current, task.TargetIdentity) {
		t.Fatalf("test needs identical target metadata: %+v %v", current, err)
	}
	ok, err := q.checkCommitConflict(ctx, &task, FileSystem{}, FileSystem{})
	if err != nil || ok || task.Status != storage.WaitingConflict {
		t.Fatalf("same-metadata change not detected: %+v %v", task, err)
	}
}
