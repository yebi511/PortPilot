package sshfixture

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/sshroute"
	"github.com/yebi511/PortPilot/internal/storage"
	"golang.org/x/crypto/ssh"
)

func TestHostTrustLifecycle(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	trust := connections.NewTrustService(db)
	host, portString, _ := net.SplitHostPort(f.endpoints.Direct)
	port, _ := strconv.Atoi(portString)
	authRequests := 0
	config := f.config(ssh.PasswordCallback(func() (string, error) {
		authRequests++
		return fixturePassword, nil
	}))
	config.HostKeyCallback = trust.Verifier(ctx, host, port)
	dial := func() (*sshroute.Route, error) {
		return sshroute.Dial(ctx, []sshroute.Hop{{Address: f.endpoints.Direct, Config: config}})
	}
	_, err = dial()
	var first *connections.HostKeyChallenge
	if !errors.As(err, &first) || first.PreviousFingerprint != "" || first.Fingerprint == "" || authRequests != 0 {
		t.Fatalf("first handshake should stop before auth: %v, requests %d", err, authRequests)
	}
	if err := trust.Confirm(ctx, first.ID, false); err != nil {
		t.Fatal(err)
	}
	_, err = dial()
	if !errors.As(err, &first) || authRequests != 0 {
		t.Fatalf("rejected key was accepted: %v", err)
	}
	if err := trust.Confirm(ctx, first.ID, true); err != nil {
		t.Fatal(err)
	}
	route, err := dial()
	if err != nil || authRequests != 1 {
		t.Fatalf("approved handshake: %v, requests %d", err, authRequests)
	}
	route.Close()
	// Enroll a different key for the endpoint to simulate an unexpected host
	// identity change without altering the running fixture's actual host key.
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	alternate, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	old, err := db.TrustedKey(ctx, host, port)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ConfirmTrustedKey(ctx, storage.TrustedHostKey{
		Host: host, Port: port, Algorithm: alternate.Type(),
		PublicKey: alternate.Marshal(), Fingerprint: ssh.FingerprintSHA256(alternate),
	}, old.PublicKey); err != nil {
		t.Fatal(err)
	}
	_, err = dial()
	var changed *connections.HostKeyChallenge
	if !errors.As(err, &changed) || changed.PreviousFingerprint == "" || authRequests != 1 {
		t.Fatalf("changed key should stop authentication: %v", err)
	}
	if err := trust.Confirm(ctx, changed.ID, true); err != nil {
		t.Fatal(err)
	}
	route, err = dial()
	if err != nil || authRequests != 2 {
		t.Fatalf("explicit trust update: %v, requests %d", err, authRequests)
	}
	route.Close()
}

func TestPoolBindsLeaseToTrustedFingerprint(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	store, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	trust := connections.NewTrustService(store)
	connector := connections.NewConnector(trust, nil)
	profile := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPassword)
	secrets := map[string]string{profile.ID: fixturePassword}
	connectApproved(t, ctx, connector, trust, []storage.ServerProfile{profile}, secrets).Close()
	fingerprints, err := trust.Fingerprints(ctx, []storage.ServerProfile{profile})
	if err != nil {
		t.Fatal(err)
	}
	pool := connections.NewPool(connector, time.Minute)
	defer pool.Close()
	first, err := pool.TryAcquireVerified(ctx, []storage.ServerProfile{profile}, secrets, fingerprints)
	if err != nil {
		t.Fatal(err)
	}
	first.Release()
	old, err := store.TrustedKey(ctx, profile.Host, profile.Port)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	replacement := storage.TrustedHostKey{Host: profile.Host, Port: profile.Port, Algorithm: key.Type(), PublicKey: key.Marshal(), Fingerprint: ssh.FingerprintSHA256(key)}
	if err := store.ConfirmTrustedKey(ctx, replacement, old.PublicKey); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.TryAcquireVerified(ctx, []storage.ServerProfile{profile}, secrets, fingerprints); !errors.Is(err, connections.ErrTrustedIdentityChanged) {
		t.Fatalf("old task identity reused after trust change: %v", err)
	}
	// A new browser connection must also verify the current identity instead
	// of silently reusing the previously pooled, authenticated route.
	_, err = pool.Acquire(ctx, []storage.ServerProfile{profile}, secrets)
	var challenge *connections.HostKeyChallenge
	if !errors.As(err, &challenge) {
		t.Fatalf("changed trust did not trigger handshake: %v", err)
	}
}
