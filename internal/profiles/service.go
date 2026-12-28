package profiles

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/google/uuid"
	"github.com/yebi511/PortPilot/internal/storage"
)

type Credentials interface {
	Put(context.Context, string, string) error
	Get(context.Context, string) (string, error)
	Delete(context.Context, string) error
}

type Service struct {
	store       *storage.Store
	credentials Credentials
	mu          sync.Mutex
}

func NewService(store *storage.Store, credentials Credentials) *Service {
	return &Service{store: store, credentials: credentials}
}

type SaveRequest struct {
	Profile            storage.ServerProfile `json:"profile"`
	RememberCredential bool                  `json:"rememberCredential"`
	Credential         *string               `json:"credential"`
}

type SaveResult struct {
	Profile storage.ServerProfile `json:"profile"`
	Warning string                `json:"warning"`
}

type DeleteResult struct {
	Warning string `json:"warning"`
}

func (s *Service) List(ctx context.Context) ([]storage.ServerProfile, error) {
	return s.store.Profiles(ctx)
}

func (s *Service) Get(ctx context.Context, id string) (storage.ServerProfile, error) {
	return s.store.Profile(ctx, id)
}

func (s *Service) SetConnectionLimit(ctx context.Context, id string, limit int) (storage.ServerProfile, error) {
	if limit < 0 || limit > 64 {
		return storage.ServerProfile{}, errors.New("服务器连接上限必须在 0 至 64 之间")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	profile, err := s.store.Profile(ctx, id)
	if err != nil {
		return storage.ServerProfile{}, err
	}
	profile.ConnectionLimit = limit
	return profile, s.store.SaveProfile(ctx, profile)
}

func (s *Service) Save(ctx context.Context, request SaveRequest) (SaveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	profile := request.Profile
	var previous storage.ServerProfile
	if profile.ID == "" {
		profile.ID = uuid.NewString()
	} else {
		var err error
		previous, err = s.store.Profile(ctx, profile.ID)
		if err != nil {
			return SaveResult{}, fmt.Errorf("load server profile: %w", err)
		}
	}
	if err := normalizeProfile(&profile, previous); err != nil {
		return SaveResult{}, err
	}
	profiles, err := s.store.Profiles(ctx)
	if err != nil {
		return SaveResult{}, err
	}
	if err := validateProfileRoutes(profiles, profile); err != nil {
		return SaveResult{}, err
	}

	// Credential IDs from the UI are never used as input. Only IDs allocated by
	// this service or previously stored for the same profile are eligible.
	profile.CredentialID = ""
	if request.RememberCredential {
		if profile.AuthMethod == storage.AuthAgent {
			return SaveResult{}, errors.New("SSH agent authentication does not use a saved password or passphrase")
		}
		if request.Credential == nil {
			if previous.AuthMethod != profile.AuthMethod || previous.CredentialID == "" {
				return SaveResult{}, errors.New("provide a credential to remember")
			}
			profile.CredentialID = previous.CredentialID
		} else {
			profile.CredentialID = uuid.NewString()
			// A crash after Keychain writes and before the database commit leaves
			// a durable cleanup record for the unreferenced secret.
			if err := s.store.TrackCredentialCleanup(ctx, profile.CredentialID); err != nil {
				return SaveResult{}, err
			}
			if err := s.credentials.Put(ctx, profile.CredentialID, *request.Credential); err != nil {
				return SaveResult{}, errors.Join(err, s.cleanupLocked(context.WithoutCancel(ctx)))
			}
		}
	}
	if err := s.store.SaveProfile(ctx, profile); err != nil {
		return SaveResult{}, errors.Join(err, s.cleanupLocked(context.WithoutCancel(ctx)))
	}
	result := SaveResult{Profile: profile}
	if err := s.cleanupLocked(ctx); err != nil {
		result.Warning = "Profile saved; obsolete Keychain credential cleanup is pending: " + err.Error()
	}
	return result, nil
}

func (s *Service) Delete(ctx context.Context, id string) (DeleteResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.DeleteProfile(ctx, id); err != nil {
		return DeleteResult{}, err
	}
	result := DeleteResult{}
	if err := s.cleanupLocked(ctx); err != nil {
		result.Warning = "Profile deleted; obsolete Keychain credential cleanup is pending: " + err.Error()
	}
	return result, nil
}

func (s *Service) CleanupPending(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cleanupLocked(ctx)
}

func (s *Service) cleanupLocked(ctx context.Context) error {
	ids, err := s.store.PendingCredentialCleanup(ctx)
	if err != nil {
		return err
	}
	var cleanupErrors error
	for _, id := range ids {
		if err := s.credentials.Delete(ctx, id); err != nil {
			cleanupErrors = errors.Join(cleanupErrors, err)
			continue
		}
		cleanupErrors = errors.Join(cleanupErrors, s.store.CompleteCredentialCleanup(ctx, id))
	}
	return cleanupErrors
}

func normalizeProfile(profile *storage.ServerProfile, previous storage.ServerProfile) error {
	profile.Name = strings.TrimSpace(profile.Name)
	profile.Host = strings.TrimSpace(profile.Host)
	profile.Username = strings.TrimSpace(profile.Username)
	if strings.HasPrefix(profile.Host, "[") && strings.HasSuffix(profile.Host, "]") {
		profile.Host = profile.Host[1 : len(profile.Host)-1]
	}
	if profile.Name == "" || profile.Host == "" || profile.Username == "" {
		return errors.New("server name, host and username are required")
	}
	if strings.ContainsAny(profile.Host, "/\\\x00") || strings.ContainsFunc(profile.Host, unicode.IsSpace) {
		return errors.New("invalid server hostname")
	}
	if strings.ContainsRune(profile.Host, ':') {
		if _, err := netip.ParseAddr(profile.Host); err != nil {
			return errors.New("host must contain an address without an SSH port")
		}
	}
	if profile.Port == 0 {
		profile.Port = 22
	}
	if profile.Port < 1 || profile.Port > 65535 {
		return errors.New("SSH port must be between 1 and 65535")
	}
	if profile.ConnectionLimit < 0 {
		return errors.New("connection limit cannot be negative")
	}
	if profile.JumpHostIDs == nil {
		profile.JumpHostIDs = []string{}
	}
	if profile.AuthMethod == "" {
		profile.AuthMethod = storage.AuthPassword
	}
	switch profile.AuthMethod {
	case storage.AuthPassword, storage.AuthAgent:
		profile.PrivateKeyPath = ""
	case storage.AuthPrivateKey:
		if !filepath.IsAbs(profile.PrivateKeyPath) {
			return errors.New("select an absolute private key file path")
		}
		profile.PrivateKeyPath = filepath.Clean(profile.PrivateKeyPath)
		if previous.PrivateKeyPath != profile.PrivateKeyPath || previous.AuthMethod != storage.AuthPrivateKey {
			info, err := os.Stat(profile.PrivateKeyPath)
			if err != nil {
				return fmt.Errorf("access private key file: %w", err)
			}
			if !info.Mode().IsRegular() {
				return errors.New("private key path must identify a file")
			}
		}
	default:
		return errors.New("unsupported SSH authentication method")
	}
	return nil
}
