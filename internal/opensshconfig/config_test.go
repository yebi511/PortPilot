package opensshconfig

import (
	"strings"
	"testing"
)

func TestParseNamedHostsDefaultsAndJumps(t *testing.T) {
	config := `
Host production
  HostName=10.0.0.10
  User deploy
  IdentityFile "~/keys/production key" # quoted path
  ProxyJump gateway,relay
  ServerAliveInterval 30
Host gateway
  HostName public.example.test
  Port 2222
Host relay
  HostName relay.internal
Host * !gateway
  User default-user
  Port 22
  IdentityFile ~/.ssh/id_ed25519
Match exec "never execute this"
  User ignored
`
	parsed, err := Parse(strings.NewReader(config), Environment{Home: "/Users/test", Username: "local-user"})
	if err != nil || len(parsed.Hosts) != 3 {
		t.Fatalf("parse hosts: %+v, %v", parsed, err)
	}
	production := parsed.Hosts[0]
	if production.Hostname != "10.0.0.10" || production.User != "deploy" || production.Port != 22 || production.IdentityFile != "/Users/test/keys/production key" {
		t.Fatalf("incorrect production settings: %+v", production)
	}
	if len(production.Jumps) != 2 || production.Jumps[0].Host != "gateway" || production.Jumps[1].Host != "relay" {
		t.Fatalf("incorrect jump order: %+v", production.Jumps)
	}
	if len(production.Warnings) != 2 || len(parsed.Warnings) != 1 {
		t.Fatalf("missing unsupported directive or multiple-key warnings: %+v", parsed)
	}
	if parsed.Hosts[1].User != "local-user" || parsed.Hosts[1].Port != 2222 || parsed.Hosts[2].User != "default-user" {
		t.Fatalf("wildcard or default values not resolved: %+v", parsed.Hosts)
	}
}

func TestParseProxyJumpEndpointSyntax(t *testing.T) {
	config := `Host target
ProxyJump ssh://operator@gate.example:2200,deploy@[2001:db8::8]:2222
`
	parsed, err := Parse(strings.NewReader(config), Environment{Username: "local"})
	if err != nil || len(parsed.Hosts) != 1 {
		t.Fatalf("parse endpoints: %+v, %v", parsed, err)
	}
	jumps := parsed.Hosts[0].Jumps
	if len(jumps) != 2 || jumps[0] != (Jump{Host: "gate.example", User: "operator", Port: 2200}) || jumps[1] != (Jump{Host: "2001:db8::8", User: "deploy", Port: 2222}) {
		t.Fatalf("incorrect endpoints: %+v", jumps)
	}
}

func TestUnsupportedIncludeDoesNotLoadFiles(t *testing.T) {
	parsed, err := Parse(strings.NewReader("Include /nonexistent/path\nHost target\nHostName target.example\nProxyCommand command-that-must-not-run\n"), Environment{Username: "local"})
	if err != nil || len(parsed.Hosts) != 1 || len(parsed.Hosts[0].Warnings) != 2 {
		t.Fatalf("unexpected unsupported directive handling: %+v, %v", parsed, err)
	}
}

func TestRejectMalformedConfig(t *testing.T) {
	for _, config := range []string{"Host target\nPort 70000", "Host target\nIdentityFile \"unclosed", "Host target\nProxyJump gate:bad"} {
		if _, err := Parse(strings.NewReader(config), Environment{}); err == nil {
			t.Fatalf("malformed config was accepted: %q", config)
		}
	}
}
