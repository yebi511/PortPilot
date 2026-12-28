package sshfixture

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/sshroute"
	"golang.org/x/crypto/ssh"
)

func TestDirectRouteLifecycle(t *testing.T) {
	f := loadFixture(t)
	route, client := connectRoute(t, []sshroute.Hop{
		{Address: f.endpoints.Direct, Config: f.config(ssh.Password(fixturePassword))},
	})
	assertServer(t, client, "direct")
	verifyContinuousTransfer(t, client)
	if err := route.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-route.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("closed route did not release resources")
	}
	if _, err := client.ReadDir("files"); err == nil {
		t.Fatal("SFTP request was accepted on closed route")
	}

	_, err := sshroute.Dial(context.Background(), []sshroute.Hop{{
		Address: f.endpoints.Direct, Config: f.config(ssh.Password("incorrect-fixture-password")),
	}})
	if sshroute.Classify(err) != sshroute.ErrorAuth {
		t.Fatalf("wrong password: %v", err)
	}
}

func TestStalledHandshakeTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	for _, cancelEarly := range []bool{false, true} {
		closed := make(chan error, 1)
		go func() {
			conn, err := listener.Accept()
			if err == nil {
				defer conn.Close()
				_, err = io.Copy(io.Discard, conn)
			}
			closed <- err
		}()
		ctx, cancel := context.WithCancel(context.Background())
		if cancelEarly {
			timer := time.AfterFunc(50*time.Millisecond, cancel)
			defer timer.Stop()
		}
		route, err := sshroute.Dial(ctx, []sshroute.Hop{{
			Address: listener.Addr().String(),
			Config: &ssh.ClientConfig{
				User: "fixture", HostKeyCallback: func(string, net.Addr, ssh.PublicKey) error { return errors.New("unexpected key") },
				Timeout: 150 * time.Millisecond,
			},
		}})
		cancel()
		if route != nil {
			route.Close()
			t.Fatal("unexpected connection")
		}
		want := sshroute.ErrorTimeout
		if cancelEarly {
			want = sshroute.ErrorCanceled
		}
		if sshroute.Classify(err) != want {
			t.Fatalf("stalled handshake: wanted %s, got %v", want, err)
		}
		select {
		case err := <-closed:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("connection remained open after canceled handshake")
		}
	}
}
