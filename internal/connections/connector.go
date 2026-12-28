package connections

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"time"

	"github.com/yebi511/PortPilot/internal/sshroute"
	"github.com/yebi511/PortPilot/internal/storage"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

type CredentialReader interface {
	Get(context.Context, string) (string, error)
}

type AuthenticationChallenge struct {
	ProfileID string             `json:"profileId"`
	Name      string             `json:"name"`
	Method    storage.AuthMethod `json:"method"`
	Reason    string             `json:"reason"`
}

func (e *AuthenticationChallenge) Error() string {
	return fmt.Sprintf("SSH authentication for %s: %s", e.Name, e.Reason)
}

type Connector struct {
	trust       *TrustService
	credentials CredentialReader
	agentSocket func() string
}

func NewConnector(trust *TrustService, credentials CredentialReader) *Connector {
	return &Connector{trust: trust, credentials: credentials, agentSocket: func() string { return os.Getenv("SSH_AUTH_SOCK") }}
}

// Dial builds the route using each profile's own authentication. Overrides are
// one-attempt credentials supplied by the user, held only for this call.
func (c *Connector) Dial(ctx context.Context, profiles []storage.ServerProfile, overrides map[string]string) (*sshroute.Route, error) {
	return c.dial(ctx, profiles, overrides, nil)
}

func (c *Connector) dial(ctx context.Context, profiles []storage.ServerProfile, overrides map[string]string, expected []string) (*sshroute.Route, error) {
	hops := make([]sshroute.Hop, 0, len(profiles))
	var agentConnections []net.Conn
	defer func() {
		for _, conn := range agentConnections {
			_ = conn.Close()
		}
	}()
	for index, profile := range profiles {
		verifier := c.trust.Verifier(ctx, profile.Host, profile.Port)
		if len(expected) > index && expected[index] != "" {
			fingerprint := expected[index]
			check := verifier
			verifier = func(host string, remote net.Addr, key ssh.PublicKey) error {
				if err := check(host, remote, key); err != nil {
					return err
				}
				if ssh.FingerprintSHA256(key) != fingerprint {
					return ErrTrustedIdentityChanged
				}
				return nil
			}
		}
		hop := sshroute.Hop{
			Address: net.JoinHostPort(profile.Host, strconv.Itoa(profile.Port)),
			Config: &ssh.ClientConfig{
				User:            profile.Username,
				Timeout:         sshroute.DefaultTimeout,
				HostKeyCallback: verifier,
				Auth: []ssh.AuthMethod{c.authMethod(ctx, profile, overrides, func(conn net.Conn) {
					agentConnections = append(agentConnections, conn)
				})},
			},
		}
		hops = append(hops, hop)
	}
	route, err := sshroute.Dial(ctx, hops)
	if err != nil && sshroute.Classify(err) == sshroute.ErrorAuth {
		var failed *sshroute.HopError
		if errors.As(err, &failed) && failed.Index <= len(profiles) {
			return nil, challenge(profiles[failed.Index-1], "服务器拒绝认证，请检查凭据")
		}
	}
	return route, err
}

func challenge(profile storage.ServerProfile, reason string) *AuthenticationChallenge {
	return &AuthenticationChallenge{ProfileID: profile.ID, Name: profile.Name, Method: profile.AuthMethod, Reason: reason}
}

func (c *Connector) secret(ctx context.Context, profile storage.ServerProfile, overrides map[string]string) (string, error) {
	if secret, ok := overrides[profile.ID]; ok {
		return secret, nil
	}
	if profile.CredentialID != "" && c.credentials != nil {
		secret, err := c.credentials.Get(ctx, profile.CredentialID)
		if err == nil {
			return secret, nil
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", challenge(profile, "无法读取钥匙串凭据，请重新输入")
	}
	return "", challenge(profile, "需要输入认证凭据")
}

func (c *Connector) authMethod(ctx context.Context, profile storage.ServerProfile, overrides map[string]string, keepAgent func(net.Conn)) ssh.AuthMethod {
	switch profile.AuthMethod {
	case storage.AuthPassword:
		return ssh.PasswordCallback(func() (string, error) {
			return c.secret(ctx, profile, overrides)
		})
	case storage.AuthPrivateKey:
		return ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			data, err := os.ReadFile(profile.PrivateKeyPath)
			if err != nil {
				return nil, challenge(profile, "无法读取私钥文件，请检查路径和访问权限")
			}
			defer clear(data)
			signer, err := ssh.ParsePrivateKey(data)
			var missing *ssh.PassphraseMissingError
			if errors.As(err, &missing) {
				secret, err := c.secret(ctx, profile, overrides)
				if err != nil {
					return nil, err
				}
				signer, err = ssh.ParsePrivateKeyWithPassphrase(data, []byte(secret))
				if err != nil {
					return nil, challenge(profile, "私钥口令错误或密钥无法解锁")
				}
			} else if err != nil {
				return nil, challenge(profile, "无法解析 SSH 私钥")
			}
			return []ssh.Signer{signer}, nil
		})
	case storage.AuthAgent:
		return ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			socket := c.agentSocket()
			if socket == "" {
				return nil, challenge(profile, "SSH Agent 不可用")
			}
			conn, err := (&net.Dialer{Timeout: sshroute.DefaultTimeout}).DialContext(ctx, "unix", socket)
			if err != nil {
				return nil, challenge(profile, "无法连接 SSH Agent")
			}
			_ = conn.SetDeadline(time.Now().Add(sshroute.DefaultTimeout))
			keepAgent(conn)
			signers, err := agent.NewClient(conn).Signers()
			if err != nil || len(signers) == 0 {
				return nil, challenge(profile, "SSH Agent 中没有可用的密钥")
			}
			return signers, nil
		})
	default:
		return ssh.PasswordCallback(func() (string, error) {
			return "", challenge(profile, "不支持的认证方式")
		})
	}
}
