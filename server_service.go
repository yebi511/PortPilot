package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/profiles"
	"github.com/yebi511/PortPilot/internal/storage"
)

// ServerService exposes the saved-server operations through Wails bindings.
type ServerService struct {
	profiles *profiles.Service
	pool     *connections.Pool
	initErr  error
	mu       sync.Mutex
}

type SSHConfigSelection struct {
	Canceled bool                   `json:"canceled"`
	Preview  profiles.ImportPreview `json:"preview"`
}

func (s *ServerService) ready() error {
	if s.initErr != nil {
		return fmt.Errorf("cannot open the server configuration database: %w", s.initErr)
	}
	return nil
}

func (s *ServerService) ListServers(ctx context.Context) ([]storage.ServerProfile, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	return s.profiles.List(ctx)
}

func (s *ServerService) SaveServer(ctx context.Context, request profiles.SaveRequest) (profiles.SaveResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return profiles.SaveResult{}, err
	}
	result, err := s.profiles.Save(ctx, request)
	if err == nil && s.pool != nil {
		s.pool.UpdateProfileLimit(result.Profile)
	}
	return result, err
}

func (s *ServerService) SetConnectionLimit(ctx context.Context, id string, limit int) (storage.ServerProfile, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return storage.ServerProfile{}, err
	}
	profile, err := s.profiles.SetConnectionLimit(ctx, id, limit)
	if err == nil && s.pool != nil {
		s.pool.UpdateProfileLimit(profile)
	}
	return profile, err
}

func (s *ServerService) DeleteServer(ctx context.Context, id string) (profiles.DeleteResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return profiles.DeleteResult{}, err
	}
	return s.profiles.Delete(ctx, id)
}

func (s *ServerService) PrepareConnection(ctx context.Context, id string) ([]storage.ServerProfile, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	return s.profiles.ResolveRoute(ctx, id)
}

func (s *ServerService) ChoosePrivateKey() (string, error) {
	return chooseSSHFile("选择 SSH 私钥")
}

func (s *ServerService) ChooseSSHConfig(ctx context.Context) (SSHConfigSelection, error) {
	if err := s.ready(); err != nil {
		return SSHConfigSelection{}, err
	}
	path, err := chooseSSHFile("选择 OpenSSH 配置文件")
	if err != nil {
		return SSHConfigSelection{}, err
	}
	if path == "" {
		return SSHConfigSelection{Canceled: true}, nil
	}
	preview, err := s.profiles.PreviewImport(ctx, path)
	return SSHConfigSelection{Preview: preview}, err
}

func (s *ServerService) ApplySSHConfig(ctx context.Context, selections []profiles.ImportSelection) (profiles.ImportResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ready(); err != nil {
		return profiles.ImportResult{}, err
	}
	result, err := s.profiles.ApplyImport(ctx, selections)
	if err == nil && s.pool != nil {
		for _, profile := range result.Profiles {
			s.pool.UpdateProfileLimit(profile)
		}
	}
	return result, err
}

func chooseSSHFile(title string) (string, error) {
	dialog := application.Get().Dialog.OpenFile().SetTitle(title).CanChooseFiles(true).ShowHiddenFiles(true)
	if home, err := os.UserHomeDir(); err == nil {
		sshDirectory := filepath.Join(home, ".ssh")
		if info, err := os.Stat(sshDirectory); err == nil && info.IsDir() {
			dialog.SetDirectory(sshDirectory)
		}
	}
	return dialog.PromptForSingleSelection()
}
