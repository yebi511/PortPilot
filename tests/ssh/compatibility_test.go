package sshfixture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"
)

const fixtureUsername = "portpilot"
const fixturePassword = "portpilot-fixture"
const fixturePassphrase = "portpilot-fixture-passphrase"

type endpoints struct {
	Direct       string `json:"direct"`
	JumpA        string `json:"jumpA"`
	SingleTarget string `json:"singleTarget"`
	JumpB        string `json:"jumpB"`
	Target       string `json:"target"`
	DenyJump     string `json:"denyJump"`
	NoSFTP       string `json:"noSftp"`
}

type fixture struct {
	dir       string
	endpoints endpoints
	verifyKey ssh.HostKeyCallback
}

func loadFixture(t *testing.T) fixture {
	t.Helper()
	dir := os.Getenv("PORTPILOT_SSH_FIXTURE")
	if dir == "" {
		t.Skip("set PORTPILOT_SSH_FIXTURE to the running tests/ssh/fixture.sh directory")
	}
	data, err := os.ReadFile(filepath.Join(dir, "endpoints.json"))
	if err != nil {
		t.Fatal(err)
	}
	var hosts endpoints
	if err := json.Unmarshal(data, &hosts); err != nil {
		t.Fatal(err)
	}
	verifyKey, err := knownhosts.New(filepath.Join(dir, "known_hosts"))
	if err != nil {
		t.Fatalf("load verified fixture host keys (run fixture.sh verify first): %v", err)
	}
	return fixture{dir: dir, endpoints: hosts, verifyKey: verifyKey}
}

func (f fixture) config(auth ssh.AuthMethod) *ssh.ClientConfig {
	return &ssh.ClientConfig{
		User:            fixtureUsername,
		Auth:            []ssh.AuthMethod{auth},
		HostKeyCallback: f.verifyKey,
		// The OpenSSH fixture verification enrolled the servers' Ed25519 keys.
		HostKeyAlgorithms: []string{ssh.KeyAlgoED25519},
		Timeout:           10 * time.Second,
	}
}

func (f fixture) privateKey(t *testing.T, name, passphrase string) ssh.AuthMethod {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, name))
	if err != nil {
		t.Fatal(err)
	}
	var signer ssh.Signer
	if passphrase == "" {
		signer, err = ssh.ParsePrivateKey(data)
	} else {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(passphrase))
	}
	if err != nil {
		t.Fatal(err)
	}
	return ssh.PublicKeys(signer)
}

func (f fixture) agentSocket(t *testing.T) string {
	t.Helper()
	// Darwin Unix sockets have a short path limit; use a dedicated path in /tmp.
	dir, err := os.MkdirTemp("/tmp", "portpilot-agent-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "agent.sock")
	command := exec.Command("ssh-agent", "-D", "-a", socket)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	var connection net.Conn
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		connection, err = net.DialTimeout("unix", socket, 100*time.Millisecond)
		if err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	add := exec.Command("ssh-add", filepath.Join(f.dir, "id_ed25519"))
	for _, variable := range os.Environ() {
		if !strings.HasPrefix(variable, "SSH_AUTH_SOCK=") {
			add.Env = append(add.Env, variable)
		}
	}
	add.Env = append(add.Env, "SSH_AUTH_SOCK="+socket)
	if output, err := add.CombinedOutput(); err != nil {
		t.Fatalf("add key to isolated test agent: %v: %s", err, output)
	}
	return socket
}

func (f fixture) agentAuth(t *testing.T) ssh.AuthMethod {
	t.Helper()
	connection, err := net.Dial("unix", f.agentSocket(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { connection.Close() })
	return ssh.PublicKeysCallback(agent.NewClient(connection).Signers)
}

func connectSFTP(t *testing.T, address string, config *ssh.ClientConfig) *sftp.Client {
	t.Helper()
	client, err := ssh.Dial("tcp", address, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	remote, err := sftp.NewClient(client)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { remote.Close() })
	return remote
}

func assertServer(t *testing.T, client *sftp.Client, expected string) {
	t.Helper()
	file, err := client.Open("files/server.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(data)) != expected {
		t.Fatalf("expected %q, got %q", expected, data)
	}
	entries, err := client.ReadDir("files")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() == "server.txt" {
			return
		}
	}
	t.Fatal("SFTP listing is missing server.txt")
}

func TestOpenSSHAuthentication(t *testing.T) {
	f := loadFixture(t)
	methods := []struct {
		name string
		auth func(*testing.T) ssh.AuthMethod
	}{
		{"password", func(*testing.T) ssh.AuthMethod { return ssh.Password(fixturePassword) }},
		{"ed25519", func(t *testing.T) ssh.AuthMethod { return f.privateKey(t, "id_ed25519", "") }},
		{"encrypted_ed25519", func(t *testing.T) ssh.AuthMethod {
			return f.privateKey(t, "id_ed25519_encrypted", fixturePassphrase)
		}},
		{"rsa", func(t *testing.T) ssh.AuthMethod { return f.privateKey(t, "id_rsa", "") }},
		{"agent", f.agentAuth},
	}
	for _, method := range methods {
		t.Run(method.name, func(t *testing.T) {
			client := connectSFTP(t, f.endpoints.Direct, f.config(method.auth(t)))
			assertServer(t, client, "direct")
		})
	}
}

func TestSFTP64BitOffset(t *testing.T) {
	f := loadFixture(t)
	client := connectSFTP(t, f.endpoints.Direct, f.config(f.privateKey(t, "id_ed25519", "")))
	name := path.Join("files", fmt.Sprintf("offset-%d.bin", time.Now().UnixNano()))
	file, err := client.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Remove(name) })
	t.Cleanup(func() { file.Close() })

	const offset = int64(1<<32) + 123
	payload := []byte("PortPilot 64-bit SFTP offset")
	position, err := file.Seek(offset, io.SeekStart)
	if err != nil || position != offset {
		t.Fatalf("seek to >4 GiB: %d, %v", position, err)
	}
	if n, err := file.Write(payload); err != nil || n != len(payload) {
		t.Fatalf("write at 64-bit offset: %d, %v", n, err)
	}
	info, err := file.Stat()
	if err != nil || info.Size() != offset+int64(len(payload)) {
		t.Fatalf("unexpected sparse file size: %v, %v", info, err)
	}
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	actual := make([]byte, len(payload))
	if _, err := io.ReadFull(file, actual); err != nil || !bytes.Equal(payload, actual) {
		t.Fatalf("read at 64-bit offset: %q, %v", actual, err)
	}
}
