package sshfixture

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func TestCancelAndRetryTransfers(t *testing.T) {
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
	connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, nil).Close()
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	q := transfers.NewQueue(store)
	if err := store.SetSetting(ctx, "transfer_concurrency", "1"); err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 4)
	var mu sync.Mutex
	attempts := map[string]int{}
	var original storage.TransferTask
	scheduler, err := transfers.NewScheduler(ctx, q, pool, func(ctx context.Context, task *storage.TransferTask, session *connections.Session) error {
		mu.Lock()
		attempts[task.Name]++
		attempt := attempts[task.Name]
		mu.Unlock()
		started <- task.Name
		switch task.Name {
		case "active":
			<-ctx.Done()
			return ctx.Err()
		case "retry":
			if attempt == 1 {
				original = *task
				return errors.New("synthetic retry failure")
			}
			if task.Source != original.Source || task.Target != original.Target || task.Route[0].Fingerprint != original.Route[0].Fingerprint {
				return errors.New("retry endpoint changed")
			}
			_, err := session.List(ctx, "", "files")
			return err
		default:
			return errors.New("canceled queued task ran")
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	tasks, err := q.Enqueue(ctx, []storage.ServerProfile{profile}, transfers.Request{
		Direction: storage.Upload, Sources: []string{"/test/active", "/test/queued", "/test/retry"}, TargetDirectory: "/tmp",
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case name := <-started:
		if name != "active" {
			t.Fatalf("first task %s", name)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("active task did not start")
	}
	if err := scheduler.Cancel(ctx, tasks[1].ID); err != nil {
		t.Fatal(err)
	}
	waitTask(t, store, tasks[1].ID, storage.Canceled)
	if err := scheduler.Cancel(ctx, tasks[0].ID); err != nil {
		t.Fatal(err)
	}
	waitTask(t, store, tasks[0].ID, storage.Canceled)
	waitTask(t, store, tasks[2].ID, storage.Skipped)
	if err := scheduler.Retry(ctx, tasks[2].ID); err != nil {
		t.Fatal(err)
	}
	waitTask(t, store, tasks[2].ID, storage.Completed)
	mu.Lock()
	defer mu.Unlock()
	if attempts["queued"] != 0 || attempts["active"] != 1 || attempts["retry"] != 2 {
		t.Fatalf("unexpected attempts: %v", attempts)
	}
}
