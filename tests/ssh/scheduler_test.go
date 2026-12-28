package sshfixture

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func TestTransferSchedulerCapacity(t *testing.T) {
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
	jump := profileFor(t, "jump", f.endpoints.JumpA, storage.AuthPrivateKey)
	jump.ConnectionLimit = 1
	a := profileFor(t, "single", f.endpoints.SingleTarget, storage.AuthPrivateKey)
	b := profileFor(t, "middle", f.endpoints.JumpB, storage.AuthPrivateKey)
	for _, p := range []*storage.ServerProfile{&direct, &jump, &a, &b} {
		p.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
		if err := store.SaveProfile(ctx, *p); err != nil {
			t.Fatal(err)
		}
	}
	for _, route := range [][]storage.ServerProfile{{direct}, {jump, a}, {jump, b}} {
		connectApproved(t, ctx, connector, trust, route, nil).Close()
	}
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	blocked, err := pool.Acquire(ctx, []storage.ServerProfile{jump, a}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocked.Release()
	queue := transfers.NewQueue(store)
	request := func(profiles []storage.ServerProfile, sources []string) {
		t.Helper()
		if _, err := queue.Enqueue(ctx, profiles, transfers.Request{Direction: storage.Upload, Sources: sources, TargetDirectory: "/home/portpilot/files"}); err != nil {
			t.Fatal(err)
		}
	}
	started := make(chan string, transfers.DefaultConcurrency+1)
	release := make(chan struct{}, transfers.DefaultConcurrency+1)
	scheduler, err := transfers.NewScheduler(ctx, queue, pool, func(ctx context.Context, task *storage.TransferTask, s *connections.Session) error {
		if _, err := s.List(ctx, "", "files"); err != nil {
			return err
		}
		started <- task.Name
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	sources := make([]string, 0, transfers.DefaultConcurrency+1)
	request([]storage.ServerProfile{jump, b}, []string{"/test/blocked"})
	for i := 0; i <= transfers.DefaultConcurrency; i++ {
		sources = append(sources, fmt.Sprintf("/test/file-%d", i))
	}
	request([]storage.ServerProfile{direct}, sources)
	if scheduler.Limit() != 8 {
		t.Fatalf("default concurrency = %d, want 8", scheduler.Limit())
	}
	next := func() string {
		t.Helper()
		select {
		case name := <-started:
			return name
		case <-time.After(8 * time.Second):
			t.Fatal("eligible task did not start")
		}
		return ""
	}
	for range transfers.DefaultConcurrency {
		if name := next(); name == "blocked" {
			t.Fatal("saturated route started")
		}
	}
	select {
	case name := <-started:
		t.Fatalf("task exceeded default concurrency: %s", name)
	case <-time.After(300 * time.Millisecond):
	}
	if err := scheduler.SetLimit(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for range transfers.DefaultConcurrency {
		release <- struct{}{}
	}
	if name := next(); name == "blocked" {
		t.Fatal("saturated route started")
	}
	select {
	case name := <-started:
		t.Fatalf("limit not applied: %s", name)
	case <-time.After(250 * time.Millisecond):
	}
	release <- struct{}{}
	blocked.Release()
	if name := next(); name != "blocked" {
		t.Fatalf("capacity did not resume: %s", name)
	}
	release <- struct{}{}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tasks, err := queue.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		done := 0
		for _, task := range tasks {
			if task.Status == storage.Completed {
				done++
			}
		}
		if done == len(sources)+1 {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	tasks, _ := queue.Snapshot(ctx)
	t.Fatal(fmt.Sprintf("tasks did not finish: %+v", tasks))
}

func TestTransferSchedulerSameTarget(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	profile := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPrivateKey)
	profile.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, nil).Close()
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	queue := transfers.NewQueue(store)
	if _, err := queue.Enqueue(ctx, []storage.ServerProfile{profile}, transfers.Request{Direction: storage.Upload, Sources: []string{"/first/same", "/second/same", "/third/other"}, TargetDirectory: "/tmp"}); err != nil {
		t.Fatal(err)
	}
	started := make(chan string, 3)
	gate := make(chan struct{}, 3)
	scheduler, err := transfers.NewScheduler(ctx, queue, pool, func(ctx context.Context, task *storage.TransferTask, _ *connections.Session) error {
		started <- task.Name
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	seen := map[string]int{}
	for range 2 {
		select {
		case name := <-started:
			seen[name]++
		case <-time.After(5 * time.Second):
			t.Fatal("eligible task did not start")
		}
	}
	if seen["same"] != 1 || seen["other"] != 1 {
		t.Fatalf("same target ran concurrently: %v", seen)
	}
	select {
	case name := <-started:
		t.Fatalf("same target entered while active: %s", name)
	case <-time.After(300 * time.Millisecond):
	}
	gate <- struct{}{}
	gate <- struct{}{}
	select {
	case name := <-started:
		if name != "same" {
			t.Fatalf("unexpected task: %s", name)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("target slot not released")
	}
	gate <- struct{}{}
}
