package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func TestTransferDispatchPages(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t, ":memory:")
	defer store.Close()
	profile := sampleProfile("server")
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	var tasks []TransferTask
	for i := range 100 {
		tasks = append(tasks, TransferTask{ID: fmt.Sprintf("history-%03d", i), Status: Completed, CreatedAt: now.Add(-time.Hour), UpdatedAt: now, Revision: 1, Route: []TransferHop{{Profile: profile}}})
	}
	for i := range 70 {
		tasks = append(tasks, TransferTask{ID: fmt.Sprintf("pending-%03d", i), Status: Queued, CreatedAt: now, UpdatedAt: now, Revision: 1, Route: []TransferHop{{Profile: profile}}})
	}
	tasks[len(tasks)-1].Status = WaitingNetwork
	if err := store.CreateTransfers(ctx, tasks); err != nil {
		t.Fatal(err)
	}
	first, err := store.DispatchableTransfers(ctx, nil, 32, true)
	if err != nil || len(first) != 32 || first[0].ID != "pending-000" || first[31].ID != "pending-031" {
		t.Fatalf("unexpected first page: %d, %v", len(first), err)
	}
	// Completing tasks on the first page must not shift the next page.
	for _, task := range first {
		task.Status = Completed
		if err := store.UpdateTransfer(ctx, &task); err != nil {
			t.Fatal(err)
		}
	}
	second, err := store.DispatchableTransfers(ctx, &first[31], 32, true)
	if err != nil || len(second) != 32 || second[0].ID != "pending-032" || second[31].ID != "pending-063" {
		t.Fatalf("unexpected second page: %d, %v", len(second), err)
	}
	last, err := store.DispatchableTransfers(ctx, &second[31], 32, false)
	if err != nil || len(last) != 5 || last[4].ID != "pending-068" {
		t.Fatalf("waiting-network task was included in an offline page: %d, %v", len(last), err)
	}
}

func TestTransferIndexMigration(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:3] {
		for _, statement := range migration {
			if _, err := db.Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := db.Exec("PRAGMA user_version=3"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := now.Add(-time.Minute)
	tasks := []TransferTask{
		{ID: "parent", Kind: "directory", Status: Scanning, ScanComplete: true, CreatedAt: old, UpdatedAt: now},
		{ID: "done", ParentID: "parent", Kind: "file", Status: Completed, Bytes: 20, Total: 20, CreatedAt: old, UpdatedAt: old},
		{ID: "pending", ParentID: "parent", Kind: "file", Status: Queued, Total: 30, CreatedAt: old, UpdatedAt: now},
		{ID: "old-root", Kind: "file", Status: Completed, Total: 5, Bytes: 5, CreatedAt: old, UpdatedAt: old},
	}
	for _, task := range tasks {
		task.Revision = 1
		payload, err := json.Marshal(task)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO transfer_tasks (id,parent_id,state,revision,created_at,payload) VALUES (?,NULLIF(?,''),?,1,?,?)`, task.ID, task.ParentID, task.Status, task.CreatedAt.UnixNano(), payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := openTestStore(t, path)
	defer store.Close()
	summary, err := store.TransferChildSummary(ctx, "parent")
	if err != nil || summary != (TransferChildSummary{Bytes: 20, Total: 50, Pending: 1}) {
		t.Fatalf("migrated summary: %+v, %v", summary, err)
	}
	directories, err := store.AggregatableDirectories(ctx)
	if err != nil || len(directories) != 1 || directories[0].ID != "parent" {
		t.Fatalf("migrated directories: %+v, %v", directories, err)
	}
	pending, err := store.DispatchableTransfers(ctx, nil, 32, true)
	if err != nil || len(pending) != 1 || pending[0].ID != "pending" {
		t.Fatalf("migrated pending tasks: %+v, %v", pending, err)
	}
	visible, completed, err := store.VisibleTransferTrees(ctx, now.Add(-3*time.Second))
	if err != nil || len(visible) != 2 || completed["parent"] != (TransferTotals{Bytes: 20, Total: 20}) {
		t.Fatalf("migrated visible tree: %+v, completed=%+v, %v", visible, completed, err)
	}
}
