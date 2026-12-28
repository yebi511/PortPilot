package connections

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/yebi511/PortPilot/internal/storage"
	"golang.org/x/crypto/ssh"
)

type HostKeyChallenge struct {
	ID                  string `json:"id"`
	Host                string `json:"host"`
	Port                int    `json:"port"`
	Algorithm           string `json:"algorithm"`
	Fingerprint         string `json:"fingerprint"`
	PreviousFingerprint string `json:"previousFingerprint"`
}

func (c *HostKeyChallenge) Error() string {
	address := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	if c.PreviousFingerprint != "" {
		return fmt.Sprintf("SSH host key changed for %s (%s → %s)", address, c.PreviousFingerprint, c.Fingerprint)
	}
	return fmt.Sprintf("SSH host key confirmation required for %s (%s)", address, c.Fingerprint)
}

type pendingTrust struct {
	key      storage.TrustedHostKey
	previous []byte
	expires  time.Time
}

type TrustService struct {
	store   *storage.Store
	mu      sync.Mutex
	pending map[string]pendingTrust
}

var ErrTrustedIdentityChanged = errors.New("传输记录中的 SSH 服务器可信身份已变化")

func (s *TrustService) Fingerprints(ctx context.Context, profiles []storage.ServerProfile) ([]string, error) {
	result := make([]string, len(profiles))
	for i, profile := range profiles {
		key, err := s.store.TrustedKey(ctx, strings.ToLower(strings.TrimSuffix(profile.Host, ".")), profile.Port)
		if err != nil {
			return nil, err
		}
		if key != nil {
			result[i] = key.Fingerprint
		}
	}
	return result, nil
}

func NewTrustService(store *storage.Store) *TrustService {
	return &TrustService{store: store, pending: make(map[string]pendingTrust)}
}

func (s *TrustService) Verifier(ctx context.Context, host string, port int) ssh.HostKeyCallback {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	return func(_ string, _ net.Addr, publicKey ssh.PublicKey) error {
		old, err := s.store.TrustedKey(ctx, host, port)
		if err != nil {
			return err
		}
		key := storage.TrustedHostKey{
			Host: host, Port: port, Algorithm: publicKey.Type(),
			PublicKey: publicKey.Marshal(), Fingerprint: ssh.FingerprintSHA256(publicKey),
		}
		if old != nil && bytes.Equal(old.PublicKey, key.PublicKey) {
			return nil
		}
		challenge := &HostKeyChallenge{
			ID: uuid.NewString(), Host: host, Port: port,
			Algorithm: key.Algorithm, Fingerprint: key.Fingerprint,
		}
		pending := pendingTrust{key: key, expires: time.Now().Add(10 * time.Minute)}
		if old != nil {
			pending.previous = old.PublicKey
			challenge.PreviousFingerprint = old.Fingerprint
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.prune()
		s.pending[challenge.ID] = pending
		// Returning a challenge aborts the SSH handshake before authentication.
		// The caller retries after the user confirms the displayed key.
		return challenge
	}
}

func (s *TrustService) Confirm(ctx context.Context, id string, accepted bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune()
	pending, ok := s.pending[id]
	if !ok {
		return errors.New("host key confirmation expired or is no longer available")
	}
	delete(s.pending, id)
	if !accepted {
		return nil
	}
	return s.store.ConfirmTrustedKey(ctx, pending.key, pending.previous)
}

func (s *TrustService) prune() {
	now := time.Now()
	for id, pending := range s.pending {
		if now.After(pending.expires) {
			delete(s.pending, id)
		}
	}
}
