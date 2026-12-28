package sshfixture

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"github.com/yebi511/PortPilot/internal/storage"
	"golang.org/x/crypto/ssh"
)

func connectApproved(t *testing.T, ctx context.Context, connector *connections.Connector, trust *connections.TrustService, profiles []storage.ServerProfile, secrets map[string]string) *sshroute.Route {
	t.Helper()
	for range len(profiles) + 1 {
		route, err := connector.Dial(ctx, profiles, secrets)
		if err == nil {
			t.Cleanup(func() { route.Close() })
			return route
		}
		var challenge *connections.HostKeyChallenge
		if !errors.As(err, &challenge) {
			t.Fatal(err)
		}
		if err := trust.Confirm(ctx, challenge.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	t.Fatal("too many host key challenges")
	return nil
}

func TestConnectorJumpRoutes(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	trust := connections.NewTrustService(db)
	connector := connections.NewConnector(trust, nil)

	jumpA := profileFor(t, "jump-a", f.endpoints.JumpA, storage.AuthPassword)
	single := profileFor(t, "single-target", f.endpoints.SingleTarget, storage.AuthPrivateKey)
	single.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
	jumpB := profileFor(t, "jump-b", f.endpoints.JumpB, storage.AuthPrivateKey)
	jumpB.PrivateKeyPath = single.PrivateKeyPath
	target := profileFor(t, "target", f.endpoints.Target, storage.AuthPrivateKey)
	target.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519_encrypted")
	secrets := map[string]string{jumpA.ID: fixturePassword, target.ID: fixturePassphrase}
	for _, profiles := range [][]storage.ServerProfile{{jumpA, single}, {jumpA, jumpB, target}} {
		route := connectApproved(t, ctx, connector, trust, profiles, secrets)
		client, err := sftp.NewClient(route.Destination())
		if err != nil {
			t.Fatal(err)
		}
		assertServer(t, client, profiles[len(profiles)-1].Name)
		verifyContinuousTransfer(t, client)
		client.Close()
		route.Close()
		select {
		case <-route.Done():
		case <-time.After(3 * time.Second):
			t.Fatal("route did not close")
		}
	}
	for _, p := range []storage.ServerProfile{jumpA, single, jumpB, target} {
		key, err := db.TrustedKey(ctx, p.Host, p.Port)
		if err != nil || key == nil {
			t.Fatalf("missing independent host trust for %s: %v", p.Name, err)
		}
	}

	// The fixture forbids TCP forwarding on this dedicated SSH server.
	deny := profileFor(t, "deny-jump", f.endpoints.DenyJump, storage.AuthPassword)
	secrets[deny.ID] = fixturePassword
	route := connectApproved(t, ctx, connector, trust, []storage.ServerProfile{deny}, secrets)
	route.Close()
	_, err = connector.Dial(ctx, []storage.ServerProfile{deny, single}, secrets)
	var failure *sshroute.HopError
	var refused *ssh.OpenChannelError
	if !errors.As(err, &failure) || !errors.As(err, &refused) || refused.Reason != ssh.Prohibited ||
		sshroute.Classify(err) != sshroute.ErrorForward || failure.Via != net.JoinHostPort(deny.Host, strconv.Itoa(deny.Port)) {
		t.Fatalf("expected explicit forwarding rejection on jump host, got %v", err)
	}
}
