package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

const completedTransferDisplayDuration = 3 * time.Second

type TransferSnapshot struct {
	Sequence  uint64                   `json:"sequence"`
	Transfers []transfers.TransferView `json:"transfers"`
}

type TransferService struct {
	queue       *transfers.Queue
	scheduler   *transfers.Scheduler
	manager     *connections.Manager
	trust       *connections.TrustService
	initErr     error
	emit        func(TransferSnapshot)
	mu          sync.Mutex
	sequence    uint64
	previous    []byte
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	window      *application.WebviewWindow
	exportEvent func(FinderExportEvent)
	lifetime    context.Context
}

func (s *TransferService) ready() error {
	if s.initErr != nil {
		return s.initErr
	}
	if s.queue == nil || s.scheduler == nil {
		return errors.New("传输队列不可用")
	}
	return nil
}

func (s *TransferService) snapshot(ctx context.Context, changedOnly bool) (TransferSnapshot, bool, error) {
	if err := s.ready(); err != nil {
		return TransferSnapshot{}, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cutoff := time.Now().Add(-completedTransferDisplayDuration)
	views, err := s.queue.VisibleProgressSnapshot(ctx, cutoff)
	if err != nil {
		return TransferSnapshot{}, false, err
	}
	// Filter after calculating directory progress so completed children still
	// contribute to their parent's totals.
	views = slices.DeleteFunc(views, func(view transfers.TransferView) bool {
		return view.Task.Status == storage.Completed && view.Task.Error == "" && !view.Task.UpdatedAt.After(cutoff)
	})
	encoded, err := json.Marshal(views)
	if err != nil {
		return TransferSnapshot{}, false, err
	}
	if changedOnly && bytes.Equal(encoded, s.previous) {
		return TransferSnapshot{}, false, nil
	}
	s.previous = encoded
	s.sequence++
	return TransferSnapshot{Sequence: s.sequence, Transfers: views}, true, nil
}

func (s *TransferService) Snapshot(ctx context.Context) (TransferSnapshot, error) {
	snapshot, _, err := s.snapshot(ctx, false)
	return snapshot, err
}

func (s *TransferService) Concurrency() (int, error) {
	if err := s.ready(); err != nil {
		return 0, err
	}
	return s.scheduler.Limit(), nil
}

func (s *TransferService) SetConcurrency(ctx context.Context, limit int) error {
	if err := s.ready(); err != nil {
		return err
	}
	return s.scheduler.SetLimit(ctx, limit)
}

func (s *TransferService) Authentication(ctx context.Context, id string) (transfers.TaskAuthentication, error) {
	if err := s.ready(); err != nil {
		return transfers.TaskAuthentication{}, err
	}
	return s.scheduler.Authentication(ctx, id)
}

func (s *TransferService) RetryAuthentication(ctx context.Context, id, profileID, secret string) error {
	if err := s.ready(); err != nil {
		return err
	}
	return s.scheduler.RetryAuthentication(ctx, id, profileID, secret)
}

func (s *TransferService) ConfirmAuthenticationHostKey(ctx context.Context, id, challengeID string, accepted bool) error {
	if err := s.ready(); err != nil {
		return err
	}
	return s.scheduler.ConfirmAuthenticationHostKey(ctx, s.trust, id, challengeID, accepted)
}

func (s *TransferService) Enqueue(ctx context.Context, connectionID string, request transfers.Request) ([]storage.TransferTask, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	route, secrets, fingerprints, err := s.manager.Snapshot(connectionID)
	if err != nil {
		return nil, err
	}
	defer clear(secrets)
	s.scheduler.RememberSecrets(route, secrets)
	tasks, err := s.queue.EnqueueVerified(ctx, route, fingerprints, request)
	if err != nil {
		return nil, err
	}
	s.scheduler.Notify()
	return tasks, nil
}

func (s *TransferService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	if s.ready() != nil {
		return nil
	}
	ctx, s.cancel = context.WithCancel(ctx)
	s.lifetime = ctx
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				snapshot, changed, err := s.snapshot(ctx, true)
				if err == nil && changed && s.emit != nil {
					s.emit(snapshot)
				}
			}
		}
	}()
	return nil
}

func (s *TransferService) stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.wg.Wait()
}

func (s *TransferService) ServiceShutdown() error { s.stop(); return nil }

func (s *TransferService) Cancel(ctx context.Context, id string) error {
	if err := s.ready(); err != nil {
		return err
	}
	return s.scheduler.Cancel(ctx, id)
}

func (s *TransferService) Retry(ctx context.Context, id string) error {
	if err := s.ready(); err != nil {
		return err
	}
	return s.scheduler.Retry(ctx, id)
}

func (s *TransferService) Restart(ctx context.Context, id string) error {
	if err := s.ready(); err != nil {
		return err
	}
	return s.scheduler.Restart(ctx, id)
}

func (s *TransferService) ResolveConflict(ctx context.Context, id string, decision storage.ConflictDecision) error {
	return s.ResolveConflicts(ctx, id, 0, decision, false)
}

func (s *TransferService) ResolveConflicts(ctx context.Context, id string, revision int64, decision storage.ConflictDecision, all bool) error {
	if err := s.ready(); err != nil {
		return err
	}
	err := s.queue.ResolveConflicts(ctx, id, revision, decision, all)
	if err == nil {
		s.scheduler.Notify()
	}
	return err
}

func (s *TransferService) ResolveBatchMerge(ctx context.Context, id string, revision int64, files storage.ConflictDecision) error {
	if err := s.ready(); err != nil {
		return err
	}
	if err := s.queue.ResolveBatchMerge(ctx, id, revision, files); err != nil {
		return err
	}
	s.scheduler.Notify()
	return nil
}
