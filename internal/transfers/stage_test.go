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

func TestFreshPartialCreationPreservesUnexpectedFile(t *testing.T) {
	ctx := context.Background()
	q, task := partialFixture(t, 0, "unrelated contents")
	task.PartIdentity = nil
	if err := q.store.UpdateTransfer(ctx, &task); err != nil {
		t.Fatal(err)
	}
	if err := q.stageFile(ctx, &task, FileSystem{}, FileSystem{}); !errors.Is(err, ErrRecoveryRequired) {
		t.Fatalf("unexpected partial was accepted: %v", err)
	}
	if data, err := os.ReadFile(task.PartPath); err != nil || string(data) != "unrelated contents" {
		t.Fatalf("unexpected partial was changed: %q, %v", data, err)
	}
}

func TestStagePreservesTargetAndOwnsPartial(t *testing.T) {
	ctx := context.Background()
	store, profiles := testStore(t)
	q := NewQueue(store)
	route, err := q.routeSnapshot(ctx, profiles)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "existing")
	if err := os.WriteFile(source, []byte("new contents"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("original contents"), 0600); err != nil {
		t.Fatal(err)
	}
	tasks := []storage.TransferTask{newTask(storage.Download, source, target, route, ""), newTask(storage.Download, source, target, route, "")}
	for i := range tasks {
		tasks[i].Status = storage.Running
		tasks[i].SourceIdentity, _ = (FileSystem{}).Identity(ctx, source)
		tasks[i].Total = tasks[i].SourceIdentity.Size
	}
	if err := store.CreateTransfers(ctx, tasks); err != nil {
		t.Fatal(err)
	}
	for i := range tasks {
		if err := q.stageFile(ctx, &tasks[i], FileSystem{}, FileSystem{}); err != nil {
			t.Fatal(err)
		}
		if tasks[i].Status != storage.Finalizing {
			t.Fatal("stage did not finalize")
		}
		data, err := os.ReadFile(tasks[i].PartPath)
		if err != nil || string(data) != "new contents" {
			t.Fatalf("partial: %q %v", data, err)
		}
	}
	if tasks[0].PartPath == tasks[1].PartPath {
		t.Fatal("tasks share partial path")
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "original contents" {
		t.Fatalf("original changed: %q %v", data, err)
	}
	if targetKey(tasks[0]) != targetKey(tasks[1]) {
		t.Fatal("same target not coordinated")
	}
}

func TestCanceledStagePreservesOriginal(t *testing.T) {
	ctx := context.Background()
	store, profiles := testStore(t)
	q := NewQueue(store)
	route, err := q.routeSnapshot(ctx, profiles)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	file, err := os.Create(source)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(512 << 20); err != nil {
		t.Fatal(err)
	}
	file.Close()
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	task := newTask(storage.Download, source, target, route, "")
	task.Status = storage.Running
	task.SourceIdentity, _ = (FileSystem{}).Identity(ctx, source)
	task.Total = task.SourceIdentity.Size
	if err := store.CreateTransfers(ctx, []storage.TransferTask{task}); err != nil {
		t.Fatal(err)
	}
	operation, cancel := context.WithCancel(ctx)
	defer cancel()
	id := task.ID
	result := make(chan error, 1)
	go func() { result <- q.stageFile(operation, &task, FileSystem{}, FileSystem{}) }()
	deadline := time.Now().Add(5 * time.Second)
	reached := false
	for time.Now().Before(deadline) {
		latest, err := store.Transfer(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if latest.Bytes >= checkpointBytes {
			reached = true
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-result; err == nil || !reached {
		t.Fatalf("expected canceled partial copy: %v progress=%v", err, reached)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != "original" {
		t.Fatalf("original target lost: %q %v", data, err)
	}
	latest, err := store.Transfer(ctx, id)
	if err != nil || latest.Bytes <= 0 || latest.Bytes >= task.Total {
		t.Fatalf("missing recoverable progress: %+v %v", latest, err)
	}
}
