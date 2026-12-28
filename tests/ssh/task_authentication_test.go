package sshfixture

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func TestTransferAuthenticationRetry(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPassword)
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, map[string]string{profile.ID: fixturePassword}).Close()
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	queue := transfers.NewQueue(store)
	scheduler, err := transfers.NewScheduler(ctx, queue, pool, queue.Run)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	task := enqueueFile(t, queue, profile, storage.Download, "/home/portpilot/files/server.txt", t.TempDir())
	waitTask(t, store, task.ID, storage.WaitingAuth)
	result, err := scheduler.Authentication(ctx, task.ID)
	if err != nil || result.Authentication == nil || result.Authentication.ProfileID != profile.ID {
		t.Fatalf("auth challenge: %+v %v", result, err)
	}
	if err := scheduler.RetryAuthentication(ctx, task.ID, "another-profile", fixturePassword); err == nil {
		t.Fatal("accepted a credential for an unrelated profile")
	}
	if err := scheduler.RetryAuthentication(ctx, task.ID, profile.ID, fixturePassword); err != nil {
		t.Fatal(err)
	}
	waitTask(t, store, task.ID, storage.Completed)
	data, err := os.ReadFile(filepath.Clean(task.Target))
	if err != nil || string(data) != "direct\n" {
		t.Fatalf("download: %q %v", data, err)
	}
}
