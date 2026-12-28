package sshfixture

import (
	"context"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/filesystem"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"golang.org/x/crypto/ssh"
)

func TestSlowServerDoesNotBlockOtherBrowsers(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	open := func(address string) *connections.Session {
		t.Helper()
		route, err := sshroute.Dial(ctx, []sshroute.Hop{{Address: address, Config: f.config(ssh.Password(fixturePassword))}})
		if err != nil {
			t.Fatal(err)
		}
		s, err := connections.OpenSFTP(ctx, route)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	first, second := open(f.endpoints.Direct), open(f.endpoints.JumpA)
	// Pause only the synthetic SFTP processes inside the direct fixture.
	signal := func(name string) error {
		return f.compose("exec", "-T", "direct", "sh", "-c",
			"pids=$(ps -o pid,args | awk '/[p]ortpilot@internal-sftp/{print $1}'); test -n \"$pids\" && kill -"+name+" $pids")
	}
	if err := signal("STOP"); err != nil {
		t.Fatal(err)
	}
	defer signal("CONT")
	type result struct {
		directory filesystem.Directory
		err       error
	}
	pending := make(chan result, 1)
	go func() {
		dir, err := first.List(ctx, "", "/home/portpilot/files")
		pending <- result{dir, err}
	}()
	select {
	case r := <-pending:
		t.Fatalf("stopped server unexpectedly responded: %+v", r)
	case <-time.After(150 * time.Millisecond):
	}
	checkCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if dir, err := second.List(checkCtx, "", "/home/portpilot/files"); err != nil || dir.Path == "" {
		t.Fatalf("other remote browser blocked: %+v %v", dir, err)
	}
	if _, err := (filesystem.Local{}).List(checkCtx, "", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if err := signal("CONT"); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-pending:
		if r.err != nil || r.directory.Path != "/home/portpilot/files" {
			t.Fatalf("delayed listing did not recover: %+v", r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("resumed server did not respond")
	}
}
