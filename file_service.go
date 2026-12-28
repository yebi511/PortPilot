package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/filesystem"
	"github.com/yebi511/PortPilot/internal/profiles"
)

// FileService exposes filesystem navigation and logical SFTP connections.
type FileService struct {
	local    filesystem.Local
	profiles *profiles.Service
	manager  *connections.Manager
	trust    *connections.TrustService
	initErr  error
}

type ConnectResult struct {
	Directory      filesystem.Directory                 `json:"directory"`
	State          connections.ConnectionState          `json:"state"`
	HostKey        *connections.HostKeyChallenge        `json:"hostKey"`
	Authentication *connections.AuthenticationChallenge `json:"authentication"`
	Error          string                               `json:"error"`
}

func (s *FileService) ListLocal(ctx context.Context, current, requested string) (filesystem.Directory, error) {
	return s.local.List(ctx, current, requested)
}

func (s *FileService) CreateConnection(ctx context.Context, serverID string) (connections.ConnectionState, error) {
	if s.initErr != nil {
		return connections.ConnectionState{}, s.initErr
	}
	route, err := s.profiles.ResolveRoute(ctx, serverID)
	if err != nil {
		return connections.ConnectionState{}, err
	}
	return s.manager.Create(route)
}

func (s *FileService) Connect(ctx context.Context, connectionID string, secrets map[string]string) (ConnectResult, error) {
	if s.initErr != nil {
		return ConnectResult{}, s.initErr
	}
	dir, err := s.manager.Connect(ctx, connectionID, secrets)
	state, stateErr := s.manager.State(connectionID)
	if stateErr != nil {
		return ConnectResult{}, stateErr
	}
	result := ConnectResult{Directory: dir, State: state}
	if err != nil {
		switch {
		case errors.As(err, &result.HostKey):
		case errors.As(err, &result.Authentication):
		default:
			result.Error = err.Error()
		}
	}
	return result, nil
}

func (s *FileService) ConfirmHostKey(ctx context.Context, challengeID string, accepted bool) error {
	if s.initErr != nil {
		return s.initErr
	}
	return s.trust.Confirm(ctx, challengeID, accepted)
}

func (s *FileService) ConnectionState(connectionID string) (connections.ConnectionState, error) {
	if s.initErr != nil {
		return connections.ConnectionState{}, s.initErr
	}
	return s.manager.State(connectionID)
}

func (s *FileService) DismissConnectionPrompt(connectionID string) {
	if s.manager != nil {
		s.manager.DismissPrompt(connectionID)
	}
}

func (s *FileService) CloseConnection(connectionID string) {
	if s.manager != nil {
		s.manager.CloseLogical(connectionID)
	}
}

func (s *FileService) ListRemote(ctx context.Context, connectionID, current, requested string) (filesystem.Directory, error) {
	var result filesystem.Directory
	err := s.withRemote(ctx, connectionID, func(ctx context.Context, session *connections.Session) error {
		var err error
		result, err = session.List(ctx, current, requested)
		return err
	})
	return result, err
}

func (s *FileService) withRemote(ctx context.Context, id string, action func(context.Context, *connections.Session) error) error {
	if s.initErr != nil {
		return s.initErr
	}
	if id == "" {
		return fmt.Errorf("请选择远程服务器")
	}
	return s.manager.WithSession(ctx, id, action)
}

type FileOperationResult struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

// Empty connectionID addresses the local filesystem.
func (s *FileService) CreateEntry(ctx context.Context, connectionID, directory, name string, isDirectory bool) error {
	if connectionID == "" {
		return s.local.Create(ctx, directory, name, isDirectory)
	}
	return s.withRemote(ctx, connectionID, func(ctx context.Context, session *connections.Session) error {
		return session.Create(ctx, directory, name, isDirectory)
	})
}

func (s *FileService) RenameEntry(ctx context.Context, connectionID, target, name string) error {
	if connectionID == "" {
		return s.local.Rename(ctx, target, name)
	}
	return s.withRemote(ctx, connectionID, func(ctx context.Context, session *connections.Session) error {
		return session.Rename(ctx, target, name)
	})
}

func (s *FileService) DeleteEntries(ctx context.Context, connectionID string, targets []string) ([]FileOperationResult, error) {
	results := make([]FileOperationResult, 0, len(targets))
	remove := func(ctx context.Context, deleteEntry func(context.Context, string) error) {
		for _, target := range targets {
			result := FileOperationResult{Path: target}
			if err := deleteEntry(ctx, target); err != nil {
				result.Error = err.Error()
			}
			results = append(results, result)
		}
	}
	if connectionID == "" {
		remove(ctx, s.local.Delete)
		return results, nil
	}
	err := s.withRemote(ctx, connectionID, func(ctx context.Context, session *connections.Session) error {
		remove(ctx, session.Delete)
		return nil
	})
	return results, err
}

func (s *FileService) StatEntry(ctx context.Context, connectionID, target string) (filesystem.Entry, error) {
	if connectionID == "" {
		return s.local.Stat(ctx, target)
	}
	var info filesystem.Entry
	err := s.withRemote(ctx, connectionID, func(ctx context.Context, session *connections.Session) error {
		var err error
		info, err = session.Stat(ctx, target)
		return err
	})
	return info, err
}

func (s *FileService) SetPermissions(ctx context.Context, connectionID, target string, mode uint32) error {
	return s.withRemote(ctx, connectionID, func(ctx context.Context, session *connections.Session) error {
		return session.Chmod(ctx, target, mode)
	})
}
