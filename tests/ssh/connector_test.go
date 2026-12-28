package sshfixture

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/credentials"
	"github.com/yebi511/PortPilot/internal/storage"
)

func profileFor(t *testing.T, id, address string, auth storage.AuthMethod) storage.ServerProfile {
	t.Helper()
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	return storage.ServerProfile{ID: id, Name: id, Host: host, Port: port, Username: fixtureUsername, AuthMethod: auth}
}

func TestConnectorAuthentication(t *testing.T) {
	f := loadFixture(t)
	ctx := context.Background()
	db, err := storage.Open(ctx, ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	trust := connections.NewTrustService(db)
	keychain := credentials.NewKeychain("io.github.yebi511.PortPilot.connector-test." + uuid.NewString())
	connector := connections.NewConnector(trust, keychain)
	profile := profileFor(t, "direct", f.endpoints.Direct, storage.AuthPassword)
	_, err = connector.Dial(ctx, []storage.ServerProfile{profile}, nil)
	var hostKey *connections.HostKeyChallenge
	if !errors.As(err, &hostKey) {
		t.Fatalf("expected host key challenge, got %v", err)
	}
	if err := trust.Confirm(ctx, hostKey.ID, true); err != nil {
		t.Fatal(err)
	}

	expectChallenge := func(overrides map[string]string) {
		t.Helper()
		_, err := connector.Dial(ctx, []storage.ServerProfile{profile}, overrides)
		var auth *connections.AuthenticationChallenge
		if !errors.As(err, &auth) || auth.ProfileID != profile.ID || auth.Method != profile.AuthMethod {
			t.Fatalf("expected authentication prompt, got %v", err)
		}
	}
	expectConnected := func(overrides map[string]string) {
		t.Helper()
		route, err := connector.Dial(ctx, []storage.ServerProfile{profile}, overrides)
		if err != nil {
			t.Fatal(err)
		}
		route.Close()
	}

	expectChallenge(nil)
	expectChallenge(map[string]string{profile.ID: "wrong-password"})
	expectConnected(map[string]string{profile.ID: fixturePassword})

	if os.Getenv("PORTPILOT_TEST_KEYCHAIN") == "1" {
		profile.CredentialID = uuid.NewString()
		if err := keychain.Put(ctx, profile.CredentialID, fixturePassword); err != nil {
			t.Fatal(err)
		}
		id := profile.CredentialID
		t.Cleanup(func() { _ = keychain.Delete(ctx, id) })
		expectConnected(nil)
		profile.CredentialID = ""
	}

	profile.AuthMethod = storage.AuthPrivateKey
	profile.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519")
	expectConnected(nil)
	profile.PrivateKeyPath = filepath.Join(f.dir, "id_ed25519_encrypted")
	expectChallenge(nil)
	expectChallenge(map[string]string{profile.ID: "wrong-passphrase"})
	expectConnected(map[string]string{profile.ID: fixturePassphrase})
	if os.Getenv("PORTPILOT_TEST_KEYCHAIN") == "1" {
		profile.CredentialID = uuid.NewString()
		if err := keychain.Put(ctx, profile.CredentialID, fixturePassphrase); err != nil {
			t.Fatal(err)
		}
		id := profile.CredentialID
		t.Cleanup(func() { _ = keychain.Delete(ctx, id) })
		expectConnected(nil)
		profile.CredentialID = ""
	}

	profile.AuthMethod = storage.AuthAgent
	t.Setenv("SSH_AUTH_SOCK", "")
	expectChallenge(nil)
	t.Setenv("SSH_AUTH_SOCK", f.agentSocket(t))
	expectConnected(nil)
}
