package transfers

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/storage"
)

func TestSkippedUploadSurvivesDirectoryCompletion(t *testing.T) {
	ctx := context.Background()
	store, profiles := testStore(t)
	queue := NewQueue(store)
	route, err := queue.routeSnapshot(ctx, profiles)
	if err != nil {
		t.Fatal(err)
	}
	root := newTask(storage.Upload, "/root", "/target/root", route, "")
	root.Kind, root.Status, root.ScanComplete = "directory", storage.Scanning, true
	nested := newTask(storage.Upload, "/root/nested", "/target/root/nested", route, root.ID)
	nested.Kind, nested.Status, nested.ScanComplete = "directory", storage.Scanning, true
	blocked := newTask(storage.Upload, "/root/nested/blocked", "/target/root/nested/blocked", route, nested.ID)
	blocked.Kind, blocked.Status, blocked.Total = "file", storage.Running, 9
	other := newTask(storage.Upload, "/root/other", "/target/root/other", route, root.ID)
	other.Kind, other.Status, other.Total = "file", storage.Running, 5
	if err := store.CreateTransfers(ctx, []storage.TransferTask{root, nested, blocked, other}); err != nil {
		t.Fatal(err)
	}
	scheduler := &Scheduler{queue: queue, wake: make(chan struct{}, 1)}
	scheduler.finish(ctx, &blocked, os.ErrPermission)
	if blocked.Status != storage.Skipped || blocked.Error != os.ErrPermission.Error() {
		t.Fatalf("permission error: %+v", blocked)
	}
	if err := queue.aggregateDirectories(ctx); err != nil {
		t.Fatal(err)
	}
	if task, err := queue.Task(ctx, root.ID); err != nil || task.Status != storage.Scanning {
		t.Fatalf("other file still running: %+v %v", task, err)
	}
	other.Bytes = other.Total
	scheduler.finish(ctx, &other, nil)
	if err := queue.aggregateDirectories(ctx); err != nil {
		t.Fatal(err)
	}
	views, err := queue.VisibleProgressSnapshot(ctx, time.Now().Add(time.Minute))
	if err != nil || len(views) != 3 || views[0].Task.Status != storage.Completed ||
		views[0].Task.Error == "" || views[0].Task.Bytes != 5 || views[0].Task.Total != 14 {
		t.Fatalf("completed upload with skipped entry: %+v %v", views, err)
	}
	if err := scheduler.Retry(ctx, blocked.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{root.ID, nested.ID} {
		if task, err := queue.Task(ctx, id); err != nil || task.Status != storage.Scanning || task.Error != "" {
			t.Fatalf("retry parent: %+v %v", task, err)
		}
	}
}

func TestSchedulerDefaultAndSavedConcurrency(t *testing.T) {
	ctx := context.Background()
	store, _ := testStore(t)
	queue := NewQueue(store)
	scheduler, err := NewScheduler(ctx, queue, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if scheduler.Limit() != 8 {
		scheduler.Close()
		t.Fatalf("default concurrency = %d, want 8", scheduler.Limit())
	}
	if err := scheduler.SetLimit(ctx, 3); err != nil {
		scheduler.Close()
		t.Fatal(err)
	}
	scheduler.Close()
	scheduler, err = NewScheduler(ctx, queue, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	if scheduler.Limit() != 3 {
		t.Fatalf("saved concurrency = %d, want 3", scheduler.Limit())
	}
}

func TestDirectoryAggregationUsesPersistedChildTotals(t *testing.T) {
	ctx := context.Background()
	store, profiles := testStore(t)
	queue := NewQueue(store)
	route, err := queue.routeSnapshot(ctx, profiles)
	if err != nil {
		t.Fatal(err)
	}
	root := newTask(storage.Upload, "/root", "/target/root", route, "")
	root.Kind, root.Status, root.ScanComplete = "directory", storage.Scanning, true
	nested := newTask(storage.Upload, "/root/nested", "/target/root/nested", route, root.ID)
	nested.Kind, nested.Status, nested.ScanComplete = "directory", storage.Scanning, true
	nested.CreatedAt = root.CreatedAt.Add(time.Nanosecond)
	completed := newTask(storage.Upload, "/root/nested/file", "/target/root/nested/file", route, nested.ID)
	completed.Kind, completed.Status, completed.Bytes, completed.Total = "file", storage.Completed, 10, 10
	pending := newTask(storage.Upload, "/root/other", "/target/root/other", route, root.ID)
	pending.Kind, pending.Status, pending.Total = "file", storage.Running, 20
	if err := store.CreateTransfers(ctx, []storage.TransferTask{root, nested, completed, pending}); err != nil {
		t.Fatal(err)
	}
	if err := queue.aggregateDirectories(ctx); err != nil {
		t.Fatal(err)
	}
	root, err = store.Transfer(ctx, root.ID)
	if err != nil || root.Status != storage.Scanning || root.Bytes != 10 || root.Total != 30 {
		t.Fatalf("root after nested completion: %+v, %v", root, err)
	}
	pending.Status = storage.Failed
	pending.Bytes = 5
	if err := store.UpdateTransfer(ctx, &pending); err != nil {
		t.Fatal(err)
	}
	if err := queue.aggregateDirectories(ctx); err != nil {
		t.Fatal(err)
	}
	root, err = store.Transfer(ctx, root.ID)
	if err != nil || root.Status != storage.Failed || root.Bytes != 15 || root.Total != 30 {
		t.Fatalf("root after child failure: %+v, %v", root, err)
	}
	pending.Status = storage.Completed
	pending.Bytes = 20
	if err := store.UpdateTransfer(ctx, &pending); err != nil {
		t.Fatal(err)
	}
	if err := queue.aggregateDirectories(ctx); err != nil {
		t.Fatal(err)
	}
	root, err = store.Transfer(ctx, root.ID)
	if err != nil || root.Status != storage.Completed || root.Bytes != 30 || root.Total != 30 {
		t.Fatalf("root after child retry: %+v, %v", root, err)
	}
}
