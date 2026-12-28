package sshfixture

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
	"golang.org/x/crypto/ssh"
)

func enqueueFile(t *testing.T, q *transfers.Queue, profile storage.ServerProfile, direction storage.TransferDirection, source, target string) storage.TransferTask {
	t.Helper()
	tasks, err := q.Enqueue(context.Background(), []storage.ServerProfile{profile}, transfers.Request{Direction: direction, Sources: []string{source}, TargetDirectory: target})
	if err != nil {
		t.Fatal(err)
	}
	return tasks[0]
}

func TestSafeFileCommit(t *testing.T) {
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
	dir := t.TempDir()
	name := fmt.Sprintf("commit-%d.txt", time.Now().UnixNano())
	src := filepath.Join(dir, name)
	remoteDir := "/home/portpilot/files"
	target := path.Join(remoteDir, name)
	defer session.Do(ctx, func(c *sftp.Client) error { return c.Remove(target) })
	q := transfers.NewQueue(store)
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(src, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	readRemote := func(want string) {
		t.Helper()
		err := session.Do(ctx, func(c *sftp.Client) error {
			file, err := c.Open(target)
			if err != nil {
				return err
			}
			defer file.Close()
			data, err := io.ReadAll(file)
			if err == nil && string(data) != want {
				return fmt.Errorf("target mismatch: %q", data)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	write("first")
	task := enqueueFile(t, q, profile, storage.Upload, src, remoteDir)
	if err := q.Run(ctx, &task, session); err != nil || task.Status != storage.Completed {
		t.Fatalf("new file commit: %v %s", err, task.Status)
	}
	readRemote("first")
	write("second content")
	overwrite := enqueueFile(t, q, profile, storage.Upload, src, remoteDir)
	if err := q.Run(ctx, &overwrite, session); err != nil || overwrite.Status != storage.WaitingConflict {
		t.Fatalf("overwrite conflict: %v %s", err, overwrite.Status)
	}
	readRemote("first")
	if err := q.ResolveConflict(ctx, overwrite.ID, storage.Overwrite); err != nil {
		t.Fatal(err)
	}
	overwrite, err = store.Transfer(ctx, overwrite.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Run(ctx, &overwrite, session); err != nil || overwrite.Status != storage.Completed {
		t.Fatalf("safe overwrite: %v %s", err, overwrite.Status)
	}
	readRemote("second content")
	download := enqueueFile(t, q, profile, storage.Download, target, t.TempDir())
	if err := q.Run(ctx, &download, session); err != nil || download.Status != storage.Completed {
		t.Fatalf("download commit: %v %s", err, download.Status)
	}
	if data, err := os.ReadFile(download.Target); err != nil || string(data) != "second content" {
		t.Fatalf("download content: %q %v", data, err)
	}
}

// A real SSH/SFTP protocol server advertising no safe rename extension.
// Its files live only in the test's temporary directory.
func noRenameServer(t *testing.T) (string, ssh.PublicKey) {
	t.Helper()
	if err := sftp.SetSFTPExtensions(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sftp.SetSFTPExtensions("hardlink@openssh.com", "posix-rename@openssh.com", "statvfs@openssh.com")
	})
	return localSFTPServer(t)
}

func localSFTPServer(t *testing.T) (string, ssh.PublicKey) {
	return localSFTPServerWithHook(t, nil)
}

func localSFTPServerWithHook(t *testing.T, beforeAccept func()) (string, ssh.PublicKey) {
	t.Helper()
	_, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatal(err)
	}
	config := &ssh.ServerConfig{NoClientAuth: true}
	config.AddHostKey(signer)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	t.Cleanup(func() { listener.Close(); <-done })
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				server, channels, requests, err := ssh.NewServerConn(conn, config)
				if err != nil {
					return
				}
				defer server.Close()
				go ssh.DiscardRequests(requests)
				for channel := range channels {
					if channel.ChannelType() != "session" {
						channel.Reject(ssh.UnknownChannelType, "session required")
						continue
					}
					if beforeAccept != nil {
						beforeAccept()
					}
					data, requests, err := channel.Accept()
					if err != nil {
						continue
					}
					go func() {
						defer data.Close()
						for req := range requests {
							if req.Type == "subsystem" {
								req.Reply(true, nil)
								srv, err := sftp.NewServer(data)
								if err == nil {
									_ = srv.Serve()
									_ = srv.Close()
								}
								return
							}
							req.Reply(false, nil)
						}
					}()
				}
			}()
		}
	}()
	return listener.Addr().String(), signer.PublicKey()
}

func TestUnsafeRemoteOverwriteRetainsBothFiles(t *testing.T) {
	address, _ := noRenameServer(t)
	ctx := context.Background()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile := profileFor(t, "no-rename", address, storage.AuthPassword)
	if err := store.SaveProfile(ctx, profile); err != nil {
		t.Fatal(err)
	}
	trust := connections.NewTrustService(store)
	route := connectApproved(t, ctx, connections.NewConnector(trust, nil), trust, []storage.ServerProfile{profile}, nil)
	session, err := connections.OpenSFTP(ctx, route)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	sourceDir, targetDir := t.TempDir(), t.TempDir()
	source, target := filepath.Join(sourceDir, "same.txt"), filepath.Join(targetDir, "same.txt")
	if err := os.WriteFile(source, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	q := transfers.NewQueue(store)
	task := enqueueFile(t, q, profile, storage.Upload, source, targetDir)
	if err := q.Run(ctx, &task, session); err != nil || task.Status != storage.WaitingConflict {
		t.Fatalf("initial conflict: %v %s", err, task.Status)
	}
	if err := q.ResolveConflict(ctx, task.ID, storage.Overwrite); err != nil {
		t.Fatal(err)
	}
	task, err = store.Transfer(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := q.Run(ctx, &task, session); err != nil || task.Status != storage.Skipped || task.Error != transfers.ErrUnsafeReplace.Error() {
		t.Fatalf("unsafe overwrite: %v %+v", err, task)
	}
	for name, want := range map[string]string{target: "original", task.PartPath: "replacement"} {
		if data, err := os.ReadFile(name); err != nil || string(data) != want {
			t.Fatalf("retained file %q: %q %v", name, data, err)
		}
	}
}
