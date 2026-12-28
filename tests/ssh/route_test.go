package sshfixture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"golang.org/x/crypto/ssh"
)

func (f fixture) singleHop(t *testing.T) []sshroute.Hop {
	t.Helper()
	return []sshroute.Hop{
		{Address: f.endpoints.JumpA, Config: f.config(ssh.Password(fixturePassword))},
		{Address: f.endpoints.SingleTarget, Config: f.config(f.privateKey(t, "id_ed25519", ""))},
	}
}

func (f fixture) doubleHop(t *testing.T) []sshroute.Hop {
	t.Helper()
	return []sshroute.Hop{
		{Address: f.endpoints.JumpA, Config: f.config(ssh.Password(fixturePassword))},
		{Address: f.endpoints.JumpB, Config: f.config(f.privateKey(t, "id_ed25519", ""))},
		{Address: f.endpoints.Target, Config: f.config(f.privateKey(t, "id_ed25519_encrypted", fixturePassphrase))},
	}
}

func connectRoute(t *testing.T, hops []sshroute.Hop) (*sshroute.Route, *sftp.Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	route, err := sshroute.Dial(ctx, hops)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { route.Close() })
	client, err := sftp.NewClient(route.Destination())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return route, client
}

func verifyContinuousTransfer(t *testing.T, client *sftp.Client) {
	t.Helper()
	payload := bytes.Repeat([]byte("PortPilot SSH route verification 0123456789\n"), 200000)
	name := path.Join("files", fmt.Sprintf("route-%d.bin", time.Now().UnixNano()))
	file, err := client.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Remove(name)
	n, writeErr := io.Copy(file, bytes.NewReader(payload))
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil || n != int64(len(payload)) {
		t.Fatalf("upload: %d, %v, %v", n, writeErr, closeErr)
	}
	file, err = client.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	actual, err := io.ReadAll(file)
	if err != nil || !bytes.Equal(actual, payload) {
		t.Fatalf("download mismatch: %d bytes, %v", len(actual), err)
	}
}

func TestJumpRoutes(t *testing.T) {
	f := loadFixture(t)
	for _, test := range []struct {
		name string
		hops []sshroute.Hop
	}{
		{"single-target", f.singleHop(t)},
		{"target", f.doubleHop(t)},
	} {
		t.Run(test.name, func(t *testing.T) {
			route, client := connectRoute(t, test.hops)
			assertServer(t, client, test.name)
			verifyContinuousTransfer(t, client)
			_ = client.Close()
			_ = route.Close()
			closed := make(chan struct{})
			go func() {
				_ = route.Destination().Wait()
				close(closed)
			}()
			select {
			case <-closed:
			case <-time.After(3 * time.Second):
				t.Fatal("destination SSH connection did not close")
			}
		})
	}
}

func TestCancelJumpRouteHandshake(t *testing.T) {
	f := loadFixture(t)
	hops := f.doubleHop(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	verifier := hops[len(hops)-1].Config.HostKeyCallback
	hops[len(hops)-1].Config.HostKeyCallback = func(host string, remote net.Addr, key ssh.PublicKey) error {
		if err := verifier(host, remote, key); err != nil {
			return err
		}
		close(entered)
		<-ctx.Done() // Simulate awaiting user host-key confirmation.
		return ctx.Err()
	}
	result := make(chan error, 1)
	go func() {
		route, err := sshroute.Dial(ctx, hops)
		if route != nil {
			_ = route.Close()
		}
		result <- err
	}()
	select {
	case <-entered:
		cancel()
	case err := <-result:
		t.Fatalf("chain did not reach final host-key verification: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("chain handshake timed out")
	}
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected canceled route, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled route did not return")
	}
	_, client := connectRoute(t, f.doubleHop(t))
	assertServer(t, client, "target")
}

func (f fixture) compose(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "docker", append([]string{"compose", "--project-name", "portpilot-ssh-fixture", "-f", "compose.yml"}, args...)...)
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "PORTPILOT_FIXTURE_DIR=") {
			command.Env = append(command.Env, variable)
		}
	}
	command.Env = append(command.Env, "PORTPILOT_FIXTURE_DIR="+f.dir)
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("fixture compose %v: %w: %s", args, err, output)
	}
	return nil
}

func TestJumpHostDisconnectAndReconnect(t *testing.T) {
	f := loadFixture(t)
	route, client := connectRoute(t, f.doubleHop(t))
	assertServer(t, client, "target")
	// Restart only the intermediate host belonging to this test fixture.
	restarted := false
	t.Cleanup(func() {
		if !restarted {
			if err := f.compose("up", "-d", "--no-build", "--wait", "jump-b"); err != nil {
				t.Error(err)
			}
		}
	})
	if err := f.compose("stop", "jump-b"); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := client.ReadDir("files")
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Error("read unexpectedly succeeded after intermediate host shutdown")
		}
	case <-time.After(10 * time.Second):
		t.Error("SFTP request did not return after intermediate host shutdown")
	}
	_ = route.Close()
	if err := f.compose("up", "-d", "--no-build", "--wait", "jump-b"); err != nil {
		t.Fatal(err)
	}
	restarted = true
	_, reconnected := connectRoute(t, f.doubleHop(t))
	assertServer(t, reconnected, "target")
}
