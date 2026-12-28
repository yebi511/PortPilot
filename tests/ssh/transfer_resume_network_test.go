package sshfixture

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

func TestBidirectionalNetworkResume(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	jumpA := profileFor(t, "jump-a", f.endpoints.JumpA, storage.AuthPrivateKey)
	jumpB := profileFor(t, "jump-b", f.endpoints.JumpB, storage.AuthPrivateKey)
	profile := profileFor(t, "target", f.endpoints.Target, storage.AuthPrivateKey)
	for _, p := range []*storage.ServerProfile{&jumpA, &jumpB, &profile} {
		p.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
		if err := store.SaveProfile(ctx, *p); err != nil {
			t.Fatal(err)
		}
	}
	chain := []storage.ServerProfile{jumpA, jumpB, profile}
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	connectApproved(t, ctx, connector, trust, chain, nil).Close()
	openClient := func() *sftp.Client {
		route := connectApproved(t, ctx, connector, trust, chain, nil)
		client, err := sftp.NewClient(route.Destination())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close() })
		return client
	}
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	queue := transfers.NewQueue(store)
	scheduler, err := transfers.NewScheduler(ctx, queue, pool, queue.Run)
	if err != nil {
		t.Fatal(err)
	}
	defer scheduler.Close()
	size := int64(512 << 20)
	prefixSize := int64(4 << 20)
	name := fmt.Sprintf("network-resume-%d.bin", time.Now().UnixNano())
	source := filepath.Join(t.TempDir(), name)
	local, err := os.OpenFile(source, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.Truncate(size); err != nil {
		t.Fatal(err)
	}
	for _, offset := range []int64{0, size / 2, size - 20} {
		if _, err := local.WriteAt([]byte("portpilot-network"), offset); err != nil {
			t.Fatal(err)
		}
	}
	defer local.Close()
	remoteDir := "/home/portpilot/files"
	remote := remoteDir + "/" + name
	openSeed := func() (func() error, func() (int64, error)) {
		c := openClient()
		return func() error { return c.Remove(remote) }, func() (int64, error) {
			info, err := c.Stat(remote)
			if err != nil {
				return 0, err
			}
			return info.Size(), nil
		}
	}
	c := openClient()
	prefix, err := c.OpenFile(remote, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(prefix, io.NewSectionReader(local, 0, prefixSize), prefixSize); err != nil {
		t.Fatal(err)
	}
	if err := prefix.Close(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	defer func() {
		if stopped {
			_ = f.compose("up", "-d", "--no-build", "--wait", "target")
		}
		deleteRemote, _ := openSeed()
		_ = deleteRemote()
	}()
	interrupt := func(task storage.TransferTask, check func()) {
		t.Helper()
		scheduler.Notify()
		waitTask(t, store, task.ID, storage.WaitingConflict)
		state, err := store.Transfer(ctx, task.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !state.CanResume {
			t.Fatal("existing valid prefix did not offer resume")
		}
		if err := queue.ResolveConflict(ctx, task.ID, storage.Resume); err != nil {
			t.Fatal(err)
		}
		scheduler.Notify()
		before := waitCheckpoint(t, store, task.ID)
		if err := f.compose("stop", "--timeout", "1", "target"); err != nil {
			t.Fatal(err)
		}
		stopped = true
		waiting := waitTask(t, store, task.ID, storage.Reconnecting)
		if waiting.Bytes <= 0 || waiting.PartPath != before.PartPath {
			t.Fatalf("lost checkpoint: %+v", waiting)
		}
		if err := f.compose("up", "-d", "--no-build", "--wait", "target"); err != nil {
			t.Fatal(err)
		}
		stopped = false
		check()
		deadline := time.Now().Add(60 * time.Second)
		for time.Now().Before(deadline) {
			latest, err := store.Transfer(ctx, task.ID)
			if err != nil {
				t.Fatal(err)
			}
			if latest.Status == storage.Completed {
				if latest.Bytes != size || latest.PartPath != before.PartPath {
					t.Fatalf("resumed identity: %+v", latest)
				}
				return
			}
			if latest.Status == storage.Failed || latest.Status == storage.WaitingRecovery || latest.Status == storage.WaitingAuth {
				t.Fatalf("resume stopped: %+v", latest)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("resumed transfer did not complete")
	}
	enqueue := func(direction storage.TransferDirection, source, target string) storage.TransferTask {
		t.Helper()
		tasks, err := queue.Enqueue(ctx, chain, transfers.Request{Direction: direction, Sources: []string{source}, TargetDirectory: target})
		if err != nil {
			t.Fatal(err)
		}
		return tasks[0]
	}
	up := enqueue(storage.Upload, source, remoteDir)
	interrupt(up, func() {
		_, stat := openSeed()
		if actual, err := stat(); err != nil || actual != prefixSize {
			t.Fatalf("original remote prefix was changed before commit: %d %v", actual, err)
		}
	})
	targetDir := t.TempDir()
	downloadTarget := filepath.Join(targetDir, name)
	existing, err := os.OpenFile(downloadTarget, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.CopyN(existing, io.NewSectionReader(local, 0, prefixSize), prefixSize); err != nil {
		t.Fatal(err)
	}
	if err := existing.Close(); err != nil {
		t.Fatal(err)
	}
	down := enqueue(storage.Download, remote, targetDir)
	interrupt(down, func() {
		if info, err := os.Stat(downloadTarget); err != nil || info.Size() != prefixSize {
			t.Fatalf("original local prefix was changed: %v %v", info, err)
		}
	})
	result, err := os.Open(downloadTarget)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	hash := func(r io.ReaderAt) string {
		h := sha256.New()
		if _, err := io.Copy(h, io.NewSectionReader(r, 0, size)); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%x", h.Sum(nil))
	}
	if hash(local) != hash(result) {
		t.Fatal("resumed upload/download content mismatch")
	}
}
