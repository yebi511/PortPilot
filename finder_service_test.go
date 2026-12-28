package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func TestFinderTransferService(t *testing.T) {
	fixture := os.Getenv("PORTPILOT_SSH_FIXTURE")
	if fixture == "" {
		t.Skip("requires isolated OpenSSH fixture")
	}
	raw, err := os.ReadFile(filepath.Join(fixture, "endpoints.json"))
	if err != nil {
		t.Fatal(err)
	}
	var endpoints struct {
		Direct string `json:"direct"`
	}
	if err := json.Unmarshal(raw, &endpoints); err != nil {
		t.Fatal(err)
	}
	host, portText, err := net.SplitHostPort(endpoints.Direct)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := storage.ServerProfile{ID: "finder", Name: "Finder fixture", Host: host, Port: port, Username: "portpilot", AuthMethod: storage.AuthPrivateKey, PrivateKeyPath: filepath.Join(fixture, "id_ed25519")}
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	pool := connections.NewPool(connector, time.Minute)
	manager := connections.NewManager(pool)
	defer manager.Close()
	tab, err := manager.Create([]storage.ServerProfile{profile})
	if err != nil {
		t.Fatal(err)
	}
	_, err = manager.Connect(ctx, tab.ID, nil)
	var key *connections.HostKeyChallenge
	if !errors.As(err, &key) {
		t.Fatalf("host key challenge: %v", err)
	}
	if err := trust.Confirm(ctx, key.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.Connect(ctx, tab.ID, nil); err != nil {
		t.Fatal(err)
	}
	route, secrets, fingerprints, err := manager.Snapshot(tab.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(secrets)
	remote := path.Join("/home/portpilot/files", "finder-service-"+uuid.NewString())
	if err := manager.WithSession(ctx, tab.ID, func(ctx context.Context, s *connections.Session) error {
		return s.Do(ctx, func(c *sftp.Client) error { return c.Mkdir(remote) })
	}); err != nil {
		t.Fatal(err)
	}
	defer manager.WithSession(context.Background(), tab.ID, func(ctx context.Context, s *connections.Session) error {
		return s.Do(ctx, func(c *sftp.Client) error { return c.RemoveAll(remote) })
	})
	q := transfers.NewQueue(store)
	scheduler, err := transfers.NewScheduler(ctx, q, pool, q.Run)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	service := &TransferService{queue: q, scheduler: scheduler, manager: manager}
	local := t.TempDir()
	folder := filepath.Join(local, "input-folder")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(local, "input-file.txt")
	if err := os.WriteFile(file, []byte("file content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "nested.txt"), []byte("nested content"), 0600); err != nil {
		t.Fatal(err)
	}
	result := service.finderDrop(ctx, map[string]string{"data-pp-connection": tab.ID, "data-pp-target": remote}, []string{file, folder})
	if result.Count != 2 || result.Error != "" {
		t.Fatalf("drop: %+v", result)
	}
	wait := func(id string, status storage.TransferStatus) {
		t.Helper()
		for {
			task, err := q.Task(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if task.Status == status {
				return
			}
			if task.Status == storage.Failed {
				t.Fatal(task.Error)
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	tasks, err := q.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		if path.Dir(task.Target) != remote {
			t.Fatalf("wrong target: %s", task.Target)
		}
		wait(task.ID, storage.Completed)
	}
	destination := t.TempDir()
	// Finder can choose a disambiguated final name. Preserve this exact URL.
	output := filepath.Join(destination, "renamed.txt")
	if err := service.deliverPromise(ctx, route, fingerprints, path.Join(remote, "input-file.txt"), output, "file"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(output); err != nil || string(data) != "file content" {
		t.Fatalf("promised file: %q %v", data, err)
	}
	outputFolder := filepath.Join(destination, "renamed-folder")
	if err := service.deliverPromise(ctx, route, fingerprints, path.Join(remote, "input-folder"), outputFolder, "folder"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(outputFolder, "nested.txt")); err != nil || string(data) != "nested content" {
		t.Fatalf("promised folder: %q %v", data, err)
	}
	missing := filepath.Join(destination, "missing")
	if err := service.deliverPromise(ctx, route, fingerprints, path.Join(remote, "missing"), missing, "failure"); err == nil {
		t.Fatal("failed promise reported success")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("failed promise created destination: %v", err)
	}
	scheduler.SetNetworkAvailable(false)
	canceledTarget := filepath.Join(destination, "canceled.txt")
	resultChannel := make(chan error, 1)
	go func() {
		resultChannel <- service.deliverPromise(ctx, route, fingerprints, path.Join(remote, "input-file.txt"), canceledTarget, "cancel")
	}()
	var canceledID string
	for canceledID == "" {
		tasks, err := q.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, pending := range tasks {
			if pending.Target == canceledTarget && pending.Status == storage.WaitingNetwork {
				canceledID = pending.ID
				break
			}
		}
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
	if err := scheduler.Cancel(ctx, canceledID); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-resultChannel:
		if err == nil {
			t.Fatal("canceled promise reported success")
		}
	case <-ctx.Done():
		t.Fatal("canceled promise did not finish")
	}
	if _, err := os.Stat(canceledTarget); !os.IsNotExist(err) {
		t.Fatalf("canceled promise created destination: %v", err)
	}
}
