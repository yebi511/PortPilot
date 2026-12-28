package sshfixture

import (
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func waitTask(t *testing.T, store *storage.Store, id string, want storage.TransferStatus) storage.TransferTask {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		task, err := store.Transfer(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Status == want {
			return task
		}
		if task.Status == storage.Failed && want != storage.Failed {
			t.Fatalf("task failed: %s", task.Error)
		}
		time.Sleep(50 * time.Millisecond)
	}
	task, _ := store.Transfer(context.Background(), id)
	t.Fatalf("task did not reach %s: %+v", want, task)
	return task
}

func TestPendingDirectoryConflictDiscardedAfterRestart(t *testing.T) {
	ctx := context.Background()
	address, _ := localSFTPServer(t)
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := profileFor(t, "local", address, storage.AuthPassword)
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, nil).Close()
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	source := filepath.Join(t.TempDir(), "folder")
	target := filepath.Join(t.TempDir(), "folder")
	for _, dir := range []string{filepath.Join(source, "sub"), target} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "sub", "file"), []byte("12345"), 0600); err != nil {
		t.Fatal(err)
	}
	queue := transfers.NewQueue(store)
	first, err := transfers.NewScheduler(ctx, queue, pool, queue.Run)
	if err != nil {
		t.Fatal(err)
	}
	task := enqueueFile(t, queue, profile, storage.Download, source, filepath.Dir(target))
	first.Notify()
	waitTask(t, store, task.ID, storage.WaitingConflict)
	first.Close()
	queue = transfers.NewQueue(store)
	scheduler, err := transfers.NewScheduler(ctx, queue, pool, queue.Run)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	views, err := queue.VisibleProgressSnapshot(ctx, time.Now())
	if err != nil || len(views) != 0 {
		t.Fatalf("old conflict remained: %+v, %v", views, err)
	}
	if _, err := os.Stat(filepath.Join(target, "sub")); !os.IsNotExist(err) {
		t.Fatalf("target changed while waiting: %v", err)
	}
}

func TestDirectoryScanPriority(t *testing.T) {
	for _, limit := range []int{1, 2} {
		t.Run(fmt.Sprintf("limit-%d", limit), func(t *testing.T) {
			ctx := context.Background()
			address, _ := localSFTPServer(t)
			store, err := storage.Open(ctx, ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			profile := profileFor(t, "local", address, storage.AuthPassword)
			profile.ConnectionLimit = 1
			if err := store.SaveProfile(ctx, profile); err != nil {
				t.Fatal(err)
			}
			if err := store.SetSetting(ctx, "transfer_concurrency", fmt.Sprint(limit)); err != nil {
				t.Fatal(err)
			}
			trust := connections.NewTrustService(store)
			connector := connections.NewConnector(trust, nil)
			connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, nil).Close()
			pool := connections.NewPool(connector, time.Minute)
			defer pool.Close()
			queue := transfers.NewQueue(store)
			root := t.TempDir()
			const count = 80
			for i := range count {
				if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%03d", i)), []byte("a"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Mkdir(filepath.Join(root, "nested"), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "nested", "child"), []byte("abc"), 0600); err != nil {
				t.Fatal(err)
			}
			// Hold file transfers open so a scan behind the first page of files
			// can only complete if it gets a slot ahead of those files.
			started := make(chan string, count+2)
			scheduler, err := transfers.NewScheduler(ctx, queue, pool, func(ctx context.Context, task *storage.TransferTask, session *connections.Session) error {
				if task.Kind == "file" {
					started <- "file"
					<-ctx.Done()
					return ctx.Err()
				}
				err := queue.Run(ctx, task, session)
				if task.ParentID != "" && err == nil {
					started <- "scan"
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			defer scheduler.Close()
			up := enqueueFile(t, queue, profile, storage.Upload, root, t.TempDir())
			files := 0
			timeout := time.After(5 * time.Second)
			for {
				select {
				case kind := <-started:
					if kind == "file" {
						files++
						if files >= limit {
							t.Fatal("file tasks occupied all slots before the scan")
						}
						continue
					}
				case <-timeout:
					t.Fatal("subdirectory scan did not finish")
				}
				break
			}
			views, err := queue.ProgressSnapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, view := range views {
				if view.Task.ID == up.ID && (view.Scanning || view.Task.Total != count+3 || view.Task.Bytes != 0) {
					t.Fatalf("directory size before file transfers: %+v", view)
				}
			}
		})
	}
}

func TestManySmallFilesDirectoryTransfer(t *testing.T) {
	address, _ := localSFTPServer(t)
	ctx := context.Background()
	store, err := storage.Open(ctx, filepath.Join(t.TempDir(), "queue.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := profileFor(t, "local", address, storage.AuthPassword)
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, nil).Close()
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	queue := transfers.NewQueue(store)
	scheduler, err := transfers.NewScheduler(ctx, queue, pool, queue.Run)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	root := filepath.Join(t.TempDir(), "small-files")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	const count = 200
	var total int64
	for i := range count {
		contents := fmt.Sprintf("file-%d", i)
		if i == 0 {
			contents = ""
		}
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%03d.txt", i)), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		total += int64(len(contents))
	}
	if err := os.Symlink(root, filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}
	up := enqueueFile(t, queue, profile, storage.Upload, root, t.TempDir())
	start := time.Now()
	scheduler.Notify()
	up = waitTask(t, store, up.ID, storage.Completed)
	t.Logf("uploaded %d small files in %v", count, time.Since(start))
	if up.Bytes != total || up.Total != total {
		t.Fatalf("uploaded directory progress: %d/%d, want %d", up.Bytes, up.Total, total)
	}
	if _, err := os.Lstat(filepath.Join(up.Target, "loop")); !os.IsNotExist(err) {
		t.Fatalf("symbolic link was uploaded: %v", err)
	}
	if err := os.Symlink(up.Target, filepath.Join(up.Target, "loop")); err != nil {
		t.Fatal(err)
	}
	down := enqueueFile(t, queue, profile, storage.Download, up.Target, t.TempDir())
	start = time.Now()
	scheduler.Notify()
	down = waitTask(t, store, down.ID, storage.Completed)
	if _, err := os.Lstat(filepath.Join(down.Target, "loop")); !os.IsNotExist(err) {
		t.Fatalf("symbolic link was downloaded: %v", err)
	}
	t.Logf("downloaded %d small files in %v", count, time.Since(start))
	if down.Bytes != total || down.Total != total {
		t.Fatalf("downloaded directory progress: %d/%d, want %d", down.Bytes, down.Total, total)
	}
	for i := range count {
		name := fmt.Sprintf("%03d.txt", i)
		want, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(down.Target, name))
		if err != nil || string(got) != string(want) {
			t.Fatalf("downloaded %s: %q, want %q, err=%v", name, got, want, err)
		}
	}
}

func TestRecursiveDirectoryTransfer(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPrivateKey)
	profile.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	route := connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, nil)
	session, err := connections.OpenSFTP(ctx, route)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	q := transfers.NewQueue(store)
	scheduler, err := transfers.NewScheduler(ctx, q, pool, q.Run)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	local := t.TempDir()
	name := fmt.Sprintf("directory-%d", time.Now().UnixNano())
	root := filepath.Join(local, name)
	if err := os.MkdirAll(filepath.Join(root, "nested", "empty"), 0755); err != nil {
		t.Fatal(err)
	}
	for file, contents := range map[string]string{"first.txt": "first", "nested/second.txt": "second"} {
		if err := os.WriteFile(filepath.Join(root, file), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(root, filepath.Join(root, "loop")); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(root, "unreadable.txt")
	if err := os.WriteFile(unreadable, []byte("unreadable"), 0000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(unreadable, 0600)
	remoteDir := "/home/portpilot/files"
	remoteRoot := path.Join(remoteDir, name)
	if err := session.Do(ctx, func(c *sftp.Client) error { return c.Mkdir(remoteRoot) }); err != nil {
		t.Fatal(err)
	}
	defer session.Do(ctx, func(c *sftp.Client) error { return c.RemoveAll(remoteRoot) })
	up := enqueueFile(t, q, profile, storage.Upload, root, remoteDir)
	scheduler.Notify()
	waitTask(t, store, up.ID, storage.WaitingConflict)
	if err := q.ResolveConflict(ctx, up.ID, storage.Merge); err != nil {
		t.Fatal(err)
	}
	scheduler.Notify()
	if result := waitTask(t, store, up.ID, storage.Completed); result.Error == "" {
		t.Fatal("missing skipped upload warning")
	}
	tasks, err := q.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]storage.TransferStatus{}
	for _, task := range tasks {
		states[task.Name] = task.Status
	}
	if states["loop"] != storage.Skipped || states["unreadable.txt"] != storage.Skipped || states["empty"] != storage.Completed || states["second.txt"] != storage.Completed {
		t.Fatalf("directory child states: %v", states)
	}
	if err := session.Do(ctx, func(c *sftp.Client) error {
		for file, want := range map[string]string{"first.txt": "first", "nested/second.txt": "second"} {
			fd, err := c.Open(path.Join(remoteRoot, file))
			if err != nil {
				return err
			}
			data, err := io.ReadAll(fd)
			fd.Close()
			if err != nil || string(data) != want {
				return fmt.Errorf("remote content %s: %q %v", file, data, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	down := enqueueFile(t, q, profile, storage.Download, remoteRoot, t.TempDir())
	scheduler.Notify()
	waitTask(t, store, down.ID, storage.Completed)
	for file, want := range map[string]string{"first.txt": "first", "nested/second.txt": "second"} {
		if data, err := os.ReadFile(filepath.Join(down.Target, file)); err != nil || string(data) != want {
			t.Fatalf("downloaded directory content %q %v", data, err)
		}
	}
	if info, err := os.Stat(filepath.Join(down.Target, "nested", "empty")); err != nil || !info.IsDir() {
		t.Fatalf("missing empty directory: %v", err)
	}
}

func TestDirectoryRestartDiscardsUnfinishedTree(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	db := filepath.Join(t.TempDir(), "directory.sqlite")
	store, err := storage.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	profile := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPrivateKey)
	profile.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	route := connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, nil)
	session, err := connections.OpenSFTP(ctx, route)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	root := filepath.Join(t.TempDir(), fmt.Sprintf("rescan-%d", time.Now().UnixNano()))
	if err := os.Mkdir(root, 0755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"complete.txt", "modified.txt", "deleted.txt", "unchanged.txt"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("original "+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	q := transfers.NewQueue(store)
	parent := enqueueFile(t, q, profile, storage.Upload, root, "/home/portpilot/files")
	defer session.Do(ctx, func(c *sftp.Client) error { return c.RemoveAll(parent.Target) })
	if err := q.Run(ctx, &parent, session); err != nil {
		t.Fatal(err)
	}
	children, err := store.TransferChildren(ctx, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	var completedID string
	for _, child := range children {
		if child.Name == "complete.txt" {
			if err := q.Run(ctx, &child, session); err != nil {
				t.Fatal(err)
			}
			completedID = child.ID
		}
	}
	if completedID == "" {
		t.Fatal("missing completed child")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = storage.Open(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	_, pool, scheduler := openTransferScheduler(t, store)
	defer pool.Close()
	defer scheduler.Close()
	if tasks, err := store.Transfers(ctx); err != nil || len(tasks) != 0 {
		t.Fatalf("unfinished tree remains: %+v, %v", tasks, err)
	}
	if err := session.Do(ctx, func(c *sftp.Client) error {
		file, err := c.Open(path.Join(parent.Target, "complete.txt"))
		if err != nil {
			return err
		}
		defer file.Close()
		data, err := io.ReadAll(file)
		if string(data) != "original complete.txt" {
			return fmt.Errorf("completed file was retransferred: %q", data)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
