package sshfixture

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"golang.org/x/crypto/ssh"
)

func TestCancelOpeningSharedSession(t *testing.T) {
	var opens atomic.Int32
	opening, release := make(chan struct{}), make(chan struct{})
	address, _ := localSFTPServerWithHook(t, func() {
		if opens.Add(1) == 2 {
			close(opening)
			<-release
		}
	})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := profileFor(t, "local", address, storage.AuthPassword)
	profile.ConnectionLimit = 1
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	route := []storage.ServerProfile{profile}
	connectApproved(t, ctx, connector, trust, route, nil).Close()
	opens.Store(0)
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	browser, err := pool.Acquire(ctx, route, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Release()
	taskCtx, cancelTask := context.WithCancel(ctx)
	defer cancelTask()
	result := make(chan error, 1)
	go func() {
		lease, err := pool.TryAcquire(taskCtx, route, nil)
		if lease != nil {
			lease.Release()
		}
		result <- err
	}()
	select {
	case <-opening:
		cancelTask()
	case <-ctx.Done():
		t.Fatal("second channel did not start")
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancel: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("cancellation waited for the server")
	}
	if _, err := browser.Session.List(ctx, "", "."); err != nil {
		t.Fatalf("shared browser lost its session: %v", err)
	}
}

func TestConnectionPool(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	trust := connections.NewTrustService(db)
	connector := connections.NewConnector(trust, nil)
	direct := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPassword)
	direct.ConnectionLimit = 1
	jump := profileFor(t, "jump", f.endpoints.JumpA, storage.AuthPassword)
	jump.ConnectionLimit = 1
	target := profileFor(t, "single-target", f.endpoints.SingleTarget, storage.AuthPrivateKey)
	target.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
	targetB := profileFor(t, "jump-b", f.endpoints.JumpB, storage.AuthPrivateKey)
	targetB.PrivateKeyPath = target.PrivateKeyPath
	secrets := map[string]string{direct.ID: fixturePassword, jump.ID: fixturePassword}
	// Enrol fixture identities through the production verification flow.
	for _, route := range [][]storage.ServerProfile{{direct}, {jump, target}, {jump, targetB}} {
		connectApproved(t, ctx, connector, trust, route, secrets).Close()
	}
	pool := connections.NewPool(connector, 500*time.Millisecond)
	defer pool.Close()
	lease1, err := pool.Acquire(ctx, []storage.ServerProfile{jump, target}, secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer lease1.Release()
	lease2, err := pool.Acquire(ctx, []storage.ServerProfile{jump, target}, secrets)
	if err != nil {
		t.Fatal(err)
	}
	if lease1.RouteDone() != lease2.RouteDone() || lease1.Session == lease2.Session {
		t.Fatal("expected independent SFTP sessions on one capacity-limited SSH route")
	}
	// An independently canceled SFTP session should not tear down the route.
	cancelled, cancel := context.WithCancel(ctx)
	err = lease2.Session.Do(cancelled, func(client *sftp.Client) error {
		cancel()
		_, err := client.ReadDir("files")
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled session: %v", err)
	}
	lease2.Release()
	if err := lease1.Session.Do(ctx, func(client *sftp.Client) error {
		assertServer(t, client, "single-target")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// A different route needs the same jump-host slot, so it must wait.
	wait, cancelWait := context.WithTimeout(ctx, 150*time.Millisecond)
	defer cancelWait()
	if _, err := pool.Acquire(wait, []storage.ServerProfile{jump, targetB}, secrets); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected jump capacity wait, got %v", err)
	}
	// A separate server is independent of the saturated jump host.
	other, err := pool.Acquire(ctx, []storage.ServerProfile{direct}, secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if other.RouteDone() == lease1.RouteDone() {
		t.Fatal("different servers shared a route")
	}
	// A new per-server limit applies to a route from an existing tab.
	raised := jump
	raised.ConnectionLimit = 2
	pool.UpdateProfileLimit(raised)
	extra, err := pool.TryAcquire(ctx, []storage.ServerProfile{jump, targetB}, secrets)
	if err != nil {
		t.Fatalf("raised host limit was not applied: %v", err)
	}
	pool.UpdateProfileLimit(jump)
	if err := extra.Session.Do(ctx, func(client *sftp.Client) error {
		assertServer(t, client, "jump-b")
		return nil
	}); err != nil {
		t.Fatalf("decreasing limit interrupted an active lease: %v", err)
	}
	extra.Release()
	lease1.Release()
	// Idle route releases its jump capacity to allow a different route.
	third, err := pool.Acquire(ctx, []storage.ServerProfile{jump, targetB}, secrets)
	if err != nil {
		t.Fatal(err)
	}
	third.Release()
	select {
	case <-third.RouteDone():
	case <-time.After(3 * time.Second):
		t.Fatal("unused connection was not reclaimed")
	}
	if err := other.Session.Do(ctx, func(client *sftp.Client) error {
		assertServer(t, client, "direct")
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	manager := connections.NewManager(pool)
	defer manager.Close()
	tabA, _ := manager.Create([]storage.ServerProfile{direct})
	tabB, _ := manager.Create([]storage.ServerProfile{direct})
	if _, err := manager.Connect(ctx, tabA.ID, secrets); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Connect(ctx, tabB.ID, secrets); err != nil {
		t.Fatal(err)
	}
	manager.CloseLogical(tabA.ID)
	if _, err := manager.State(tabA.ID); err == nil {
		t.Fatal("closed tab still registered")
	}
	if err := manager.WithSession(ctx, tabB.ID, func(ctx context.Context, s *connections.Session) error {
		_, err := s.List(ctx, "", "files")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPoolSharedRouteFailure(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	trust := connections.NewTrustService(db)
	connector := connections.NewConnector(trust, nil)
	jump := profileFor(t, "jump", f.endpoints.JumpA, storage.AuthPassword)
	jump.ConnectionLimit = 1
	jumpB := profileFor(t, "jump-b", f.endpoints.JumpB, storage.AuthPrivateKey)
	jumpB.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
	target := profileFor(t, "target", f.endpoints.Target, storage.AuthPrivateKey)
	target.PrivateKeyPath = jumpB.PrivateKeyPath
	secrets := map[string]string{jump.ID: fixturePassword}
	route := []storage.ServerProfile{jump, jumpB, target}
	connectApproved(t, ctx, connector, trust, route, secrets).Close()
	pool := connections.NewPool(connector, 10*time.Second)
	defer pool.Close()
	a, err := pool.Acquire(ctx, route, secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Release()
	b, err := pool.Acquire(ctx, route, secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Release()
	if a.RouteDone() != b.RouteDone() {
		t.Fatal("test requires shared route")
	}
	stopped := false
	t.Cleanup(func() {
		if stopped {
			if err := f.compose("up", "-d", "--no-build", "--wait", "jump-b"); err != nil {
				t.Error(err)
			}
		}
	})
	if err := f.compose("stop", "jump-b"); err != nil {
		t.Fatal(err)
	}
	stopped = true
	for _, lease := range []*connections.Lease{a, b} {
		select {
		case <-lease.Session.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("shared SFTP session did not close on jump-host failure")
		}
	}
	if err := f.compose("up", "-d", "--no-build", "--wait", "jump-b"); err != nil {
		t.Fatal(err)
	}
	stopped = false
	reconnected, err := pool.Acquire(ctx, route, secrets)
	if err != nil {
		t.Fatal(err)
	}
	defer reconnected.Release()
	if err := reconnected.Session.Do(ctx, func(client *sftp.Client) error {
		assertServer(t, client, "target")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOpenTabsRetainIdleRoutes(t *testing.T) {
	directAddress, _ := localSFTPServer(t)
	jumpAddress, _ := localSFTPServer(t)
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	trust := connections.NewTrustService(db)
	connector := connections.NewConnector(trust, nil)
	direct := profileFor(t, "direct", directAddress, storage.AuthPassword)
	jump := profileFor(t, "jump", jumpAddress, storage.AuthPassword)
	secrets := map[string]string{direct.ID: fixturePassword, jump.ID: fixturePassword}
	for _, profile := range []storage.ServerProfile{direct, jump} {
		connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, secrets).Close()
	}

	idle := 100 * time.Millisecond
	pool := connections.NewPool(connector, idle)
	manager := connections.NewManager(pool)
	defer manager.Close()
	type connectedTab struct {
		state connections.ConnectionState
		done  <-chan struct{}
	}
	var tabs []connectedTab
	for _, profile := range []storage.ServerProfile{direct, jump} {
		route := []storage.ServerProfile{profile}
		tab, _ := manager.Create(route)
		if _, err := manager.Connect(ctx, tab.ID, secrets); err != nil {
			t.Fatal(err)
		}
		lease, err := pool.Acquire(ctx, route, secrets)
		if err != nil {
			t.Fatal(err)
		}
		tabs = append(tabs, connectedTab{tab, lease.RouteDone()})
		lease.Release()
	}

	failed, _ := manager.Create([]storage.ServerProfile{jump, direct})
	var forwardingError *ssh.OpenChannelError
	if _, err := manager.Connect(ctx, failed.ID, secrets); !errors.As(err, &forwardingError) {
		t.Fatalf("expected jump forwarding rejection, got %v", err)
	}
	time.Sleep(4 * idle)
	for _, tab := range tabs {
		select {
		case <-tab.done:
			t.Fatal("open tab lost its SSH route while idle")
		default:
		}
		state, err := manager.State(tab.state.ID)
		if err != nil || state.Status != connections.StatusReady {
			t.Fatalf("unrelated tab stopped being ready: %+v, %v", state, err)
		}
		if err := manager.WithSession(ctx, tab.state.ID, func(ctx context.Context, s *connections.Session) error {
			_, err := s.List(ctx, "", "")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		manager.CloseLogical(tab.state.ID)
	}
	for _, tab := range tabs {
		select {
		case <-tab.done:
		case <-time.After(2 * time.Second):
			t.Fatal("route stayed retained after its tab was closed")
		}
	}
}

func TestCapacityReclaimsRouteWithoutDisconnectingTab(t *testing.T) {
	jumpAddress, _ := localSFTPServer(t)
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	trust := connections.NewTrustService(db)
	connector := connections.NewConnector(trust, nil)
	jump := profileFor(t, "jump", jumpAddress, storage.AuthPassword)
	jump.ConnectionLimit = 1
	target := profileFor(t, "target", "127.0.0.1:1", storage.AuthPassword)
	secrets := map[string]string{jump.ID: fixturePassword}
	connectApproved(t, ctx, connector, trust, []storage.ServerProfile{jump}, secrets).Close()
	pool := connections.NewPool(connector, time.Minute)
	manager := connections.NewManager(pool)
	defer manager.Close()
	tab, _ := manager.Create([]storage.ServerProfile{jump})
	if _, err := manager.Connect(ctx, tab.ID, secrets); err != nil {
		t.Fatal(err)
	}
	failed, _ := manager.Create([]storage.ServerProfile{jump, target})
	connectCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = manager.Connect(connectCtx, failed.ID, secrets)
	var forwardingError *ssh.OpenChannelError
	if !errors.As(err, &forwardingError) {
		t.Fatalf("expected forwarding rejection after reclaiming shared host capacity, got %v", err)
	}
	state, err := manager.State(tab.ID)
	if err != nil || state.Status != connections.StatusReady {
		t.Fatalf("tab reported a disconnection after capacity reclaim: %+v, %v", state, err)
	}
	if err := manager.WithSession(ctx, tab.ID, func(ctx context.Context, s *connections.Session) error {
		_, err := s.List(ctx, "", "")
		return err
	}); err != nil {
		t.Fatalf("tab could not reacquire the reclaimed route: %v", err)
	}
	pool.Suspend()
	deadline := time.Now().Add(2 * time.Second)
	for {
		state, err := manager.State(tab.ID)
		if err != nil {
			t.Fatal(err)
		}
		if state.Status == connections.StatusDisconnected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("actual transport closure did not disconnect the tab")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
