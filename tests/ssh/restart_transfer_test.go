package sshfixture

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func openTransferScheduler(t *testing.T, store *storage.Store) (*transfers.Queue, *connections.Pool, *transfers.Scheduler) {
	t.Helper()
	trust := connections.NewTrustService(store)
	pool := connections.NewPool(connections.NewConnector(trust, nil), time.Minute)
	q := transfers.NewQueue(store)
	scheduler, err := transfers.NewScheduler(context.Background(), q, pool, q.Run)
	if err != nil {
		pool.Close()
		t.Fatal(err)
	}
	return q, pool, scheduler
}

func waitCheckpoint(t *testing.T, store *storage.Store, id string) storage.TransferTask {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		task, err := store.Transfer(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if task.Bytes >= 8<<20 && task.Bytes < task.Total {
			return task
		}
		if task.Status == storage.Failed || task.Status == storage.Completed {
			t.Fatalf("unexpected task state: %+v", task)
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("transfer checkpoint not reached")
	return storage.TransferTask{}
}

func TestTransferCrashChild(t *testing.T) {
	db := os.Getenv("PORTPILOT_RESTART_CHILD_DB")
	if db == "" {
		t.Skip("child-process crash fixture")
	}
	store, err := storage.Open(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := store.Profile(context.Background(), "local")
	if err != nil {
		t.Fatal(err)
	}
	queue, _, scheduler := openTransferScheduler(t, store)
	task := enqueueFile(t, queue, profile, storage.Download, os.Getenv("PORTPILOT_RESTART_SOURCE"), os.Getenv("PORTPILOT_RESTART_TARGET"))
	scheduler.Notify()
	waitCheckpoint(t, store, task.ID)
	os.Exit(77) // Deliberate abrupt process exit without closing the database or SFTP.
}

func TestTransferRestartDiscardsUnfinishedTasks(t *testing.T) {
	address, _ := localSFTPServer(t)
	ctx := context.Background()
	size := int64(128 << 20)
	remote := filepath.Join(t.TempDir(), "restart.bin")
	if err := os.WriteFile(remote, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(remote, size); err != nil {
		t.Fatal(err)
	}
	for _, abrupt := range []bool{false, true} {
		t.Run(fmt.Sprintf("abrupt=%v", abrupt), func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "transfer.sqlite")
			store, err := storage.Open(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			profile := profileFor(t, "local", address, storage.AuthPassword)
			if err := store.SaveProfile(ctx, profile); err != nil {
				t.Fatal(err)
			}
			trust := connections.NewTrustService(store)
			connectApproved(t, ctx, connections.NewConnector(trust, nil), trust, []storage.ServerProfile{profile}, nil).Close()
			targetDir := t.TempDir()
			if abrupt {
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				childCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
				defer cancel()
				cmd := exec.CommandContext(childCtx, os.Args[0], "-test.run=^TestTransferCrashChild$")
				cmd.Env = append(os.Environ(), "PORTPILOT_RESTART_CHILD_DB="+db, "PORTPILOT_RESTART_SOURCE="+remote, "PORTPILOT_RESTART_TARGET="+targetDir)
				output, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 77 {
					t.Fatalf("crash child: %v %s", err, output)
				}
			} else {
				queue, pool, scheduler := openTransferScheduler(t, store)
				task := enqueueFile(t, queue, profile, storage.Download, remote, targetDir)
				scheduler.Notify()
				waitCheckpoint(t, store, task.ID)
				scheduler.Close()
				pool.Close()
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
			}
			store, err = storage.Open(ctx, db)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			tasks, err := store.Transfers(ctx)
			if err != nil || len(tasks) != 1 {
				t.Fatalf("missing checkpoint: %+v %v", tasks, err)
			}
			before := tasks[0]
			if before.Bytes <= 0 || before.Bytes >= size || before.PartPath == "" {
				t.Fatalf("invalid checkpoint before restart: %+v", before)
			}
			info, err := os.Stat(before.PartPath)
			if err != nil || info.Size() < before.Bytes {
				t.Fatalf("partial file: %v %v", info, err)
			}
			_, pool, scheduler := openTransferScheduler(t, store)
			defer pool.Close()
			defer scheduler.Close()
			if tasks, err := store.Transfers(ctx); err != nil || len(tasks) != 0 {
				t.Fatalf("previous transfer remains: %+v %v", tasks, err)
			}
			if _, err := os.Stat(before.Target); !os.IsNotExist(err) {
				t.Fatalf("unexpected final file: %v", err)
			}
			if after, err := os.Stat(before.PartPath); err != nil || after.Size() != info.Size() {
				t.Fatalf("partial file changed: %v %v", after, err)
			}
		})
	}
}
