package transfers

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/storage"
)

func TestDirectoryPreview(t *testing.T) {
	for _, decision := range []storage.ConflictDecision{storage.Merge, storage.KeepBoth, storage.Skip, storage.Cancel} {
		t.Run(string(decision), func(t *testing.T) {
			ctx := context.Background()
			store, profiles := testStore(t)
			q := NewQueue(store)
			root := t.TempDir()
			source, target := filepath.Join(root, "source", "folder"), filepath.Join(root, "target", "folder")
			for _, dir := range []string{filepath.Join(source, "nested"), target} {
				if err := os.MkdirAll(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(source, "nested", "file"), []byte("12345"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(source, filepath.Join(source, "loop")); err != nil {
				t.Fatal(err)
			}
			tasks, err := q.Enqueue(ctx, profiles, Request{Direction: storage.Upload, Sources: []string{source}, TargetDirectory: filepath.Dir(target)})
			if err != nil {
				t.Fatal(err)
			}
			task := tasks[0]
			if err := q.Run(ctx, &task, nil); err != nil {
				t.Fatal(err)
			}
			views, err := q.VisibleProgressSnapshot(ctx, time.Now())
			if err != nil || len(views) != 1 || views[0].Task.Status != storage.WaitingConflict || views[0].Task.Total != 5 || views[0].Scanning {
				t.Fatalf("preview: %+v, %v", views, err)
			}
			if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
				t.Fatalf("target changed before decision: %v, %v", entries, err)
			}
			if err := q.ResolveConflicts(ctx, task.ID, task.Revision, decision, false); err != nil {
				t.Fatal(err)
			}
			task, err = q.Task(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if decision == storage.Skip || decision == storage.Cancel {
				if !task.Terminal() || len(q.previews) != 0 {
					t.Fatalf("discarded preview retained: %+v", task)
				}
				return
			}
			if err := q.Run(ctx, &task, nil); err != nil {
				t.Fatal(err)
			}
			if (decision == storage.KeepBoth) != (task.Target != target) {
				t.Fatalf("wrong destination: %s", task.Target)
			}
			children, err := store.TransferChildren(ctx, task.ID)
			if err != nil || len(children) != 2 {
				t.Fatalf("children: %+v, %v", children, err)
			}
			for _, child := range children {
				if child.Kind != "directory" {
					continue
				}
				if child.Target != filepath.Join(task.Target, "nested") || q.previews[child.ID] == nil {
					t.Fatalf("missing reusable listing: %+v", child)
				}
				if err := q.Run(ctx, &child, nil); err != nil {
					t.Fatal(err)
				}
				files, err := store.TransferChildren(ctx, child.ID)
				if err != nil || len(files) != 1 || files[0].Target != filepath.Join(child.Target, "file") {
					t.Fatalf("nested paths: %+v, %v", files, err)
				}
			}
			if len(q.previews) != 0 {
				t.Fatal("consumed listings retained")
			}
		})
	}
}
