package sshfixture

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
	"golang.org/x/crypto/ssh"
)

func TestKeepAliveClosesUnresponsiveSSH(t *testing.T) {
	_, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		config := &ssh.ServerConfig{NoClientAuth: true}
		config.AddHostKey(signer)
		server, _, requests, err := ssh.NewServerConn(conn, config)
		if err != nil {
			return
		}
		defer server.Close()
		// Receive keepalive requests without replying, like a stalled server.
		for range requests {
		}
	}()
	route, err := sshroute.Dial(context.Background(), []sshroute.Hop{{Address: listener.Addr().String(), Config: &ssh.ClientConfig{User: "test", HostKeyCallback: ssh.FixedHostKey(signer.PublicKey()), Timeout: time.Second}}})
	if err != nil {
		t.Fatal(err)
	}
	defer route.Close()
	route.KeepAlive(50*time.Millisecond, 100*time.Millisecond)
	select {
	case <-route.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("keepalive failed to close unresponsive route")
	}
	select {
	case <-serverDone:
	case <-time.After(time.Second):
		t.Fatal("server retained client connection")
	}
}

func TestNetworkPauseAndResumeScheduler(t *testing.T) {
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
	started := make(chan int, 4)
	attempt := 0
	scheduler, err := transfers.NewScheduler(ctx, q, pool, func(ctx context.Context, _ *storage.TransferTask, _ *connections.Session) error {
		attempt++
		started <- attempt
		if attempt == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	task := enqueueFile(t, q, profile, storage.Upload, "/test/source", "/tmp")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("initial task did not start")
	}
	scheduler.SetNetworkAvailable(false)
	waiting := waitTask(t, store, task.ID, storage.WaitingNetwork)
	if waiting.RetryCount != 0 {
		t.Fatal("network interruption spent retry budget")
	}
	select {
	case <-started:
		t.Fatal("task ran without network")
	case <-time.After(350 * time.Millisecond):
	}
	scheduler.SetNetworkAvailable(true)
	waitTask(t, store, task.ID, storage.Completed)
	select {
	case n := <-started:
		if n != 2 {
			t.Fatalf("attempt %d", n)
		}
	case <-time.After(time.Second):
		t.Fatal("task did not resume")
	}
}

func TestTimeoutRetryThenSuccess(t *testing.T) {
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
	scheduler, err := transfers.NewScheduler(ctx, q, pool, func(ctx context.Context, t *storage.TransferTask, _ *connections.Session) error {
		if t.RetryCount == 0 {
			return context.DeadlineExceeded
		}
		if t.RetryCount != 1 {
			return errors.New("incorrect retry count")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	task := enqueueFile(t, q, profile, storage.Upload, "/test/source", "/tmp")
	waitTask(t, store, task.ID, storage.Reconnecting)
	waitTask(t, store, task.ID, storage.Completed)
}

func TestSleepWakeRebuildsConnections(t *testing.T) {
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
	old, err := pool.Acquire(ctx, []storage.ServerProfile{profile}, nil)
	if err != nil {
		t.Fatal(err)
	}
	old.Release()
	queue := transfers.NewQueue(store)
	started := make(chan struct{}, 2)
	attempt := 0
	scheduler, err := transfers.NewScheduler(ctx, queue, pool, func(ctx context.Context, _ *storage.TransferTask, session *connections.Session) error {
		attempt++
		started <- struct{}{}
		if attempt == 1 {
			<-ctx.Done()
			return ctx.Err()
		}
		_, err := session.List(ctx, "", "files")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	task := enqueueFile(t, queue, profile, storage.Upload, "/test/source", "/tmp")
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("transfer did not start")
	}
	scheduler.SetSleeping(true)
	waitTask(t, store, task.ID, storage.WaitingNetwork)
	select {
	case <-old.RouteDone():
	case <-time.After(5 * time.Second):
		t.Fatal("pre-sleep route remained connected")
	}
	if _, err := pool.Acquire(ctx, []storage.ServerProfile{profile}, nil); !errors.Is(err, connections.ErrSuspended) {
		t.Fatalf("lease was available during sleep: %v", err)
	}
	scheduler.SetSleeping(false)
	waitTask(t, store, task.ID, storage.Completed)
	fresh, err := pool.Acquire(ctx, []storage.ServerProfile{profile}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Release()
	if fresh.RouteDone() == old.RouteDone() {
		t.Fatal("stale SSH route reused after wake")
	}
}
