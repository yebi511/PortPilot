package transfers

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/yebi511/PortPilot/internal/storage"
)

func TestStartupDiscardsUnfinishedTransfers(t *testing.T) {
	ctx := context.Background()
	store, profiles := testStore(t)
	q := NewQueue(store)
	route, err := q.routeSnapshot(ctx, profiles)
	if err != nil {
		t.Fatal(err)
	}
	statuses := []storage.TransferStatus{
		storage.Running, storage.Finalizing, storage.Queued, storage.WaitingConflict,
		storage.WaitingAuth, storage.WaitingNetwork, storage.Reconnecting, storage.WaitingRecovery,
		storage.Failed, storage.Canceled, storage.Completed, storage.Skipped,
	}
	part := filepath.Join(t.TempDir(), ".portpilot-test.part")
	if err := os.WriteFile(part, []byte("partial"), 0600); err != nil {
		t.Fatal(err)
	}
	tasks := make([]storage.TransferTask, 0, len(statuses))
	for _, status := range statuses {
		task := newTask(storage.Upload, "/source", "/target", route, "")
		task.Status = status
		task.Bytes = 10
		task.PartPath = part
		tasks = append(tasks, task)
	}
	parent := newTask(storage.Upload, "/source", "/target", route, "")
	parent.Kind, parent.Status, parent.ScanComplete = "directory", storage.Scanning, true
	child := newTask(storage.Upload, "/source/sub", "/target/sub", route, parent.ID)
	child.Kind, child.Status = "directory", storage.Scanning
	done := newTask(storage.Upload, "/source/sub/file", "/target/sub/file", route, child.ID)
	done.Kind, done.Status = "file", storage.Completed
	tasks = append(tasks, parent, child, done)
	if err := store.CreateTransfers(ctx, tasks); err != nil {
		t.Fatal(err)
	}
	scheduler, err := NewScheduler(ctx, q, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	for _, old := range tasks {
		got, err := store.Transfer(ctx, old.ID)
		if old.ParentID != "" || !old.Terminal() {
			if !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("prior %s task still present: %+v %v", old.Status, got, err)
			}
			continue
		}
		if err != nil || got.Status != old.Status || got.Bytes != 10 {
			t.Fatalf("terminal task changed: %+v %v", got, err)
		}
	}
	if err := store.DeleteProfile(ctx, profiles[1].ID); err != nil {
		t.Fatalf("stale profile reference: %v", err)
	}
	if data, err := os.ReadFile(part); err != nil || string(data) != "partial" {
		t.Fatalf("partial file changed: %q %v", data, err)
	}
}
