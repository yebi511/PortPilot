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

func TestBatchConflicts(t *testing.T) {
	ctx := context.Background()
	store, profiles := testStore(t)
	q := NewQueue(store)
	root := t.TempDir()
	source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
	for _, dir := range []string{source, target} {
		if err := os.MkdirAll(filepath.Join(dir, "folder"), 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"a", "b", "c", "folder/child"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(dir), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	enqueue := func(names ...string) []storage.TransferTask {
		var paths []string
		for _, name := range names {
			paths = append(paths, filepath.Join(source, name))
		}
		tasks, err := q.Enqueue(ctx, profiles, Request{Direction: storage.Upload, Sources: paths, TargetDirectory: target})
		if err != nil {
			t.Fatal(err)
		}
		return tasks
	}
	check := func(task storage.TransferTask, status storage.TransferStatus, decision storage.ConflictDecision) storage.TransferTask {
		t.Helper()
		saved, err := q.Task(ctx, task.ID)
		if err != nil || saved.Status != status || saved.Decision != decision {
			t.Fatalf("%s: got %s/%s, want %s/%s, error %v", task.Name, saved.Status, saved.Decision, status, decision, err)
		}
		return saved
	}
	detect := func(task *storage.TransferTask) {
		t.Helper()
		if err := q.Run(ctx, task, nil); err != nil {
			t.Fatal(err)
		}
	}
	tasks := enqueue("a", "b", "folder", "c")
	other := enqueue("a")[0]
	for i := range tasks[:3] {
		detect(&tasks[i])
	}
	detect(&other)
	if err := q.ResolveConflicts(ctx, tasks[0].ID, tasks[0].Revision-1, storage.Overwrite, true); !errors.Is(err, storage.ErrStaleTransfer) {
		t.Fatalf("stale decision: %v", err)
	}
	if err := q.ResolveConflicts(ctx, tasks[0].ID, tasks[0].Revision, storage.Overwrite, true); err != nil {
		t.Fatal(err)
	}
	approved := check(tasks[0], storage.Queued, storage.Overwrite)
	if err := os.WriteFile(approved.Target, []byte("changed after approval"), 0600); err != nil {
		t.Fatal(err)
	}
	detect(&approved)
	check(approved, storage.Completed, storage.Overwrite)
	if data, err := os.ReadFile(approved.Target); err != nil || string(data) != source {
		t.Fatalf("approved overwrite: %q %v", data, err)
	}
	check(tasks[1], storage.Queued, storage.Overwrite)
	check(other, storage.WaitingConflict, "")
	check(tasks[2], storage.WaitingConflict, "")
	// Even identical contents must be transferred and replace the file.
	if err := os.WriteFile(tasks[3].Target, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(tasks[3].Target)
	if err != nil {
		t.Fatal(err)
	}
	detect(&tasks[3])
	check(tasks[3], storage.Completed, storage.Overwrite)
	if after, err := os.Stat(tasks[3].Target); err != nil || os.SameFile(before, after) {
		t.Fatalf("identical file was not replaced: %v", err)
	}
	if err := q.ResolveConflicts(ctx, tasks[2].ID, tasks[2].Revision, storage.Merge, true); err != nil {
		t.Fatal(err)
	}
	folder := check(tasks[2], storage.Queued, storage.Merge)
	detect(&folder)
	children, err := store.TransferChildren(ctx, folder.ID)
	if err != nil || len(children) != 1 {
		t.Fatalf("scan: %v %v", children, err)
	}
	child := children[0]
	if err := os.WriteFile(child.Target, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	detect(&child)
	check(child, storage.Completed, storage.Overwrite)
	if data, err := os.ReadFile(child.Target); err != nil || string(data) != source {
		t.Fatalf("batch overwrite: %q %v", data, err)
	}
}

func TestBatchMergeFilePolicy(t *testing.T) {
	for _, decision := range []storage.ConflictDecision{storage.KeepBoth, storage.Overwrite, storage.Skip} {
		t.Run(string(decision), func(t *testing.T) {
			ctx := context.Background()
			store, profiles := testStore(t)
			q := NewQueue(store)
			root := t.TempDir()
			source, target := filepath.Join(root, "source"), filepath.Join(root, "target")
			for _, dir := range []string{source, target} {
				if err := os.MkdirAll(filepath.Join(dir, "folder", "nested"), 0700); err != nil {
					t.Fatal(err)
				}
				for _, name := range []string{"pending", "folder/nested/file.txt"} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(dir), 0600); err != nil {
						t.Fatal(err)
					}
				}
			}
			tasks, err := q.Enqueue(ctx, profiles, Request{Direction: storage.Upload, Sources: []string{
				filepath.Join(source, "folder"), filepath.Join(source, "pending"),
			}, TargetDirectory: target})
			if err != nil {
				t.Fatal(err)
			}
			run := func(task storage.TransferTask) storage.TransferTask {
				t.Helper()
				current, err := q.Task(ctx, task.ID)
				if err != nil {
					t.Fatal(err)
				}
				if err := q.Run(ctx, &current, nil); err != nil {
					t.Fatal(err)
				}
				return current
			}
			child := func(parent storage.TransferTask) storage.TransferTask {
				t.Helper()
				children, err := store.TransferChildren(ctx, parent.ID)
				if err != nil || len(children) != 1 {
					t.Fatalf("children: %v, %v", children, err)
				}
				return children[0]
			}
			folder := run(tasks[0])
			run(tasks[1])
			if err := q.ResolveBatchMerge(ctx, folder.ID, folder.Revision, decision); err != nil {
				t.Fatal(err)
			}
			pending, err := q.Task(ctx, tasks[1].ID)
			if err != nil || pending.Decision != decision || pending.Status == storage.WaitingConflict {
				t.Fatalf("pending file: %+v, %v", pending, err)
			}
			nested := run(child(run(folder)))
			if nested.Status != storage.Queued || nested.Decision != storage.Merge {
				t.Fatalf("nested folder: %+v", nested)
			}
			file := run(child(run(nested)))
			if file.Status == storage.WaitingConflict || file.Decision != decision {
				t.Fatalf("new conflict: %+v", file)
			}
			if decision == storage.Skip {
				if file.Status != storage.Skipped {
					t.Fatalf("expected skipped file: %+v", file)
				}
			} else if decision == storage.KeepBoth {
				file = run(file)
			}
			if decision != storage.Skip && file.Status != storage.Completed {
				t.Fatalf("file transfer: %+v", file)
			}
			want := target
			if decision == storage.Overwrite {
				want = source
			}
			if data, err := os.ReadFile(file.OriginalTarget); err != nil || string(data) != want {
				t.Fatalf("original file: %q, %v", data, err)
			}
			if decision == storage.KeepBoth {
				if data, err := os.ReadFile(file.Target); err != nil || string(data) != source {
					t.Fatalf("renamed file: %q, %v", data, err)
				}
			}
		})
	}
}

func conflictFixture(t *testing.T, existing string) (*Queue, storage.TransferTask) {
	t.Helper()
	ctx := context.Background()
	store, profiles := testStore(t)
	q := NewQueue(store)
	route, err := q.routeSnapshot(ctx, profiles)
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	source, target := filepath.Join(root, "source.txt"), filepath.Join(root, "target.txt")
	if err := os.WriteFile(source, []byte("complete payload"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(existing), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(target, time.Unix(1600000000, 0), time.Unix(1600000000, 0)); err != nil {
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
	ok, err := q.prepareConflict(ctx, &task, FileSystem{}, FileSystem{})
	if err != nil || ok || task.Status != storage.WaitingConflict {
		t.Fatalf("target conflict: %+v %v", task, err)
	}
	return q, task
}

func TestConflictDecisions(t *testing.T) {
	ctx := context.Background()
	for _, decision := range []storage.ConflictDecision{storage.Overwrite, storage.KeepBoth, storage.Skip, storage.Cancel, storage.Resume} {
		t.Run(string(decision), func(t *testing.T) {
			q, task := conflictFixture(t, "complete")
			if !task.CanResume {
				t.Fatal("valid prefix was not recognized")
			}
			if err := q.ResolveConflict(ctx, task.ID, decision); err != nil {
				t.Fatal(err)
			}
			task, err := q.store.Transfer(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if decision == storage.Skip || decision == storage.Cancel {
				expected := storage.Skipped
				if decision == storage.Cancel {
					expected = storage.Canceled
				}
				if task.Status != expected {
					t.Fatalf("expected %s, got %s", expected, task.Status)
				}
			} else {
				ok, err := q.prepareConflict(ctx, &task, FileSystem{}, FileSystem{})
				if err != nil || !ok {
					t.Fatalf("decision not honored: %v", err)
				}
				if decision == storage.KeepBoth && task.Target == task.OriginalTarget {
					t.Fatal("keep-both did not choose different target")
				}
				if err := q.stageFile(ctx, &task, FileSystem{}, FileSystem{}); err != nil {
					t.Fatal(err)
				}
				if data, err := os.ReadFile(task.PartPath); err != nil || string(data) != "complete payload" {
					t.Fatalf("part %q %v", data, err)
				}
			}
			if data, err := os.ReadFile(task.OriginalTarget); err != nil || string(data) != "complete" {
				t.Fatalf("original changed before commit: %q %v", data, err)
			}
		})
	}
}

func TestInvalidResumeAndNewConflict(t *testing.T) {
	ctx := context.Background()
	q, task := conflictFixture(t, "different")
	if task.CanResume {
		t.Fatal("invalid prefix accepted")
	}
	if err := q.ResolveConflict(ctx, task.ID, storage.Resume); err == nil {
		t.Fatal("unsafe resume was accepted")
	}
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
	if err := os.WriteFile(task.Target, []byte("external changes"), 0600); err != nil {
		t.Fatal(err)
	}
	ok, err := q.checkCommitConflict(ctx, &task, FileSystem{}, FileSystem{})
	if err != nil || ok || task.Status != storage.WaitingConflict || task.Decision != "" {
		t.Fatalf("new conflict not detected: %+v %v", task, err)
	}
	if data, err := os.ReadFile(task.Target); err != nil || string(data) != "external changes" {
		t.Fatalf("new target was modified: %q %v", data, err)
	}
	if _, err := os.Stat(task.PartPath); err != nil {
		t.Fatal("recoverable part was lost")
	}
}
