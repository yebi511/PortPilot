package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func TestTransferSnapshotExpiresCompletedTasks(t *testing.T) {
	ctx := context.Background()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := storage.ServerProfile{ID: "server", Name: "Server", Host: "server.test", Port: 22, Username: "user", AuthMethod: storage.AuthAgent}
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := now.Add(-time.Minute)
	tasks := []storage.TransferTask{
		{ID: "directory", Kind: "directory", Status: storage.Failed, ScanComplete: true, UpdatedAt: old},
		{ID: "completed-child", ParentID: "directory", Kind: "file", Status: storage.Completed, Bytes: 10, Total: 10, UpdatedAt: old},
		{ID: "completed-folder", ParentID: "directory", Kind: "directory", Status: storage.Completed, ScanComplete: true, Bytes: 20, Total: 20, UpdatedAt: old},
		{ID: "completed-grandchild", ParentID: "completed-folder", Kind: "file", Status: storage.Completed, Bytes: 20, Total: 20, UpdatedAt: old},
		{ID: "failed-child", ParentID: "directory", Kind: "file", Status: storage.Failed, Total: 10, UpdatedAt: old},
		{ID: "canceled", Kind: "file", Status: storage.Canceled, UpdatedAt: now},
		{ID: "link", Kind: "symlink", Status: storage.Skipped, UpdatedAt: now},
		{ID: "special", ParentID: "directory", Kind: "other", Status: storage.Skipped, UpdatedAt: now},
		{ID: "user-skip", Kind: "file", Status: storage.Skipped, Decision: storage.Skip, UpdatedAt: now},
		{ID: "canceled-folder", ParentID: "directory", Kind: "directory", Status: storage.Canceled, Bytes: 5, Total: 10, UpdatedAt: now},
		{ID: "hidden-child", ParentID: "canceled-folder", Kind: "file", Status: storage.Completed, Bytes: 5, Total: 5, UpdatedAt: now},
		{ID: "old-completed", Kind: "file", Status: storage.Completed, UpdatedAt: old},
		{ID: "recent-completed", Kind: "file", Status: storage.Completed, UpdatedAt: now},
	}
	for i := range tasks {
		tasks[i].Route = []storage.TransferHop{{Profile: profile}}
		tasks[i].CreatedAt = old
		tasks[i].Revision = 1
	}
	if err := store.CreateTransfers(ctx, tasks); err != nil {
		t.Fatal(err)
	}
	queue := transfers.NewQueue(store)
	service := TransferService{queue: queue, scheduler: &transfers.Scheduler{}}
	assertSnapshot := func(wantIDs []string) {
		t.Helper()
		snapshot, changed, err := service.snapshot(ctx, true)
		if err != nil || !changed {
			t.Fatalf("expected updated snapshot, changed=%v, err=%v", changed, err)
		}
		var ids []string
		for _, view := range snapshot.Transfers {
			ids = append(ids, view.Task.ID)
			if view.Task.ID == "directory" && (view.Task.Bytes != 35 || view.Task.Total != 50) {
				t.Fatalf("hidden child missing from directory progress: %+v", view)
			}
		}
		if !slices.Equal(ids, wantIDs) {
			t.Fatalf("visible tasks = %v, want %v", ids, wantIDs)
		}
	}
	assertSnapshot([]string{"directory", "failed-child", "recent-completed", "user-skip"})

	time.Sleep(time.Until(now.Add(completedTransferDisplayDuration)))
	assertSnapshot([]string{"directory", "failed-child", "user-skip"})
	if _, changed, err := service.snapshot(ctx, true); err != nil || changed {
		t.Fatalf("expected unchanged snapshot, changed=%v, err=%v", changed, err)
	}
	for id, status := range map[string]storage.TransferStatus{"recent-completed": storage.Completed, "canceled": storage.Canceled} {
		if task, err := queue.Task(ctx, id); err != nil || task.Status != status {
			t.Fatalf("hidden task record was lost: %+v, %v", task, err)
		}
	}
}
