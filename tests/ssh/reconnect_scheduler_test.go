package sshfixture

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func TestSchedulerRebuildsBrokenJumpRoute(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	direct := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPrivateKey)
	jumpA := profileFor(t, "jump-a", f.endpoints.JumpA, storage.AuthPrivateKey)
	jumpB := profileFor(t, "jump-b", f.endpoints.JumpB, storage.AuthPrivateKey)
	target := profileFor(t, "target", f.endpoints.Target, storage.AuthPrivateKey)
	for _, p := range []*storage.ServerProfile{&direct, &jumpA, &jumpB, &target} {
		p.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
		if err := store.SaveProfile(ctx, *p); err != nil {
			t.Fatal(err)
		}
	}
	chain := []storage.ServerProfile{jumpA, jumpB, target}
	for _, route := range [][]storage.ServerProfile{{direct}, chain} {
		connectApproved(t, ctx, connector, trust, route, nil).Close()
	}
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	queue := transfers.NewQueue(store)
	connected := make(chan struct{}, 1)
	check := make(chan struct{})
	scheduler, err := transfers.NewScheduler(ctx, queue, pool, func(ctx context.Context, task *storage.TransferTask, session *connections.Session) error {
		if task.Name == "target" && task.RetryCount == 0 {
			connected <- struct{}{}
			select {
			case <-check:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		_, err := session.List(ctx, "", "files")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	tasks, err := queue.Enqueue(ctx, chain, transfers.Request{Direction: storage.Upload, Sources: []string{"/test/target"}, TargetDirectory: "/tmp"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("initial jump route not connected")
	}
	stopped := false
	t.Cleanup(func() {
		if stopped {
			_ = f.compose("up", "-d", "--no-build", "--wait", "jump-b")
		}
	})
	if err := f.compose("stop", "jump-b"); err != nil {
		t.Fatal(err)
	}
	stopped = true
	close(check)
	waitTask(t, store, tasks[0].ID, storage.Reconnecting)
	other := enqueueFile(t, queue, direct, storage.Upload, "/test/direct", "/tmp")
	scheduler.Notify()
	waitTask(t, store, other.ID, storage.Completed)
	if err := f.compose("up", "-d", "--no-build", "--wait", "jump-b"); err != nil {
		t.Fatal(err)
	}
	stopped = false
	waitTask(t, store, tasks[0].ID, storage.Completed)
}
