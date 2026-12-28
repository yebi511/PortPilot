package transfers

import (
	"context"
	"errors"
	"path"
	"time"

	"github.com/google/uuid"
	"github.com/yebi511/PortPilot/internal/storage"
)

func descendants(tasks []storage.TransferTask, root string) map[string]bool {
	ids := map[string]bool{root: true}
	children := make(map[string][]string)
	for _, task := range tasks {
		children[task.ParentID] = append(children[task.ParentID], task.ID)
	}
	pending := []string{root}
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, child := range children[current] {
			if !ids[child] {
				ids[child] = true
				pending = append(pending, child)
			}
		}
	}
	return ids
}

// Cancel first stops active owners, then persists cancellation for the whole
// selected subtree. Completed children and all partial file data are retained.
func (s *Scheduler) Cancel(ctx context.Context, id string) error {
	s.mu.Lock()
	task, err := s.queue.store.Transfer(ctx, id)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	if task.Terminal() {
		s.mu.Unlock()
		return nil
	}
	if s.canceling[id] {
		s.mu.Unlock()
		return errors.New("任务正在取消")
	}
	tasks, err := s.queue.Snapshot(ctx)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	s.canceling[id] = true
	ids := descendants(tasks, id)
	var pending []<-chan struct{}
	for child := range ids {
		if job, ok := s.active[child]; ok {
			pending = append(pending, job.done)
			job.cancel()
		}
	}
	s.mu.Unlock()
	for _, done := range pending {
		<-done
	}
	// A directory may have persisted more children while cancellation was
	// requested. Re-read the subtree after all active owners have stopped.
	s.mu.Lock()
	defer s.mu.Unlock()
	defer delete(s.canceling, id)
	defer s.Notify()
	ctx = context.WithoutCancel(ctx)
	tasks, err = s.queue.Snapshot(ctx)
	if err != nil {
		return err
	}
	ids = descendants(tasks, id)
	for _, task := range tasks {
		if !ids[task.ID] || task.Terminal() {
			continue
		}
		s.queue.stopPreview(task.ID, true)
		task.Status = storage.Canceled
		task.Error = "已取消"
		if err := s.queue.store.UpdateTransfer(ctx, &task); err != nil {
			return err
		}
		delete(s.challenges, task.ID)
	}
	return nil
}

// Retry preserves the source, target, route, conflict decision and partial
// file reference. The worker revalidates them before continuing.
func (s *Scheduler) Retry(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.queue.store.Transfer(ctx, id)
	if err != nil {
		return err
	}
	if _, active := s.active[id]; active || s.canceling[id] {
		return errors.New("任务仍在处理中")
	}
	if task.Status == storage.Skipped && task.Error != "" {
		// A skipped entry can be retried after its directory has completed.
		// Reopen its ancestors atomically so the scheduler can reach it.
		resetRetry(&task)
		updates := []storage.TransferTask{task}
		for id := task.ParentID; id != ""; {
			parent, err := s.queue.store.Transfer(ctx, id)
			if err != nil {
				return err
			}
			if parent.Status == storage.Completed {
				parent.Status = storage.Scanning
				parent.Error = ""
				updates = append(updates, parent)
			}
			id = parent.ParentID
		}
		if err := s.queue.store.UpdateTransfers(ctx, updates); err != nil {
			return err
		}
		s.Notify()
		return nil
	}
	if task.Status != storage.Failed && task.Status != storage.Canceled && task.Status != storage.WaitingRecovery {
		return errors.New("任务当前不可重试")
	}
	if task.Kind == "directory" && task.ScanComplete {
		tasks, err := s.queue.Snapshot(ctx)
		if err != nil {
			return err
		}
		ids := descendants(tasks, id)
		for _, child := range tasks {
			if child.ID == id || !ids[child.ID] {
				continue
			}
			if child.Status != storage.Failed && child.Status != storage.Canceled {
				continue
			}
			resetRetry(&child)
			if child.Kind == "directory" && child.ScanComplete {
				child.ScanComplete = false
			}
			if err := s.queue.store.UpdateTransfer(ctx, &child); err != nil {
				return err
			}
		}
	}
	resetRetry(&task)
	if task.Kind == "directory" && task.ScanComplete {
		task.ScanComplete = false
	}
	if err := s.queue.store.UpdateTransfer(ctx, &task); err != nil {
		return err
	}
	s.Notify()
	return nil
}

func resetRetry(task *storage.TransferTask) {
	task.Status = storage.Queued
	task.Error = ""
	task.RetryCount = 0
	task.NextAttempt = time.Time{}
}

// Restart explicitly abandons an unsafe partial-file identity while retaining
// the old file and its reference. It takes a fresh source and conflict snapshot.
func (s *Scheduler) Restart(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.queue.store.Transfer(ctx, id)
	if err != nil {
		return err
	}
	if _, active := s.active[id]; active || s.canceling[id] {
		return errors.New("任务仍在处理中")
	}
	if task.Status != storage.WaitingRecovery && task.Status != storage.Failed {
		return errors.New("任务当前无需重新开始")
	}
	if task.Kind == "directory" {
		return errors.New("目录任务可重新协调未完成子任务")
	}
	profiles := make([]storage.ServerProfile, len(task.Route))
	for i, hop := range task.Route {
		profiles[i] = hop.Profile
	}
	route, err := s.queue.routeSnapshot(ctx, profiles)
	if err != nil {
		return err
	}
	task.Route = route
	if task.PartPath != "" {
		task.PreviousParts = append(task.PreviousParts, task.PartPath)
	}
	task.PartPath = path.Join(path.Dir(task.Target), ".portpilot-"+task.ID+"-"+uuid.NewString()+".part")
	task.PartIdentity = nil
	task.SourceIdentity = nil
	task.TargetIdentity = nil
	task.TargetChanged = false
	task.BatchID = uuid.NewString()
	task.TargetDigest = ""
	task.Decision = ""
	task.Bytes = 0
	task.Total = -1
	task.Digest = ""
	task.CommitPending = false
	task.CanResume = false
	resetRetry(&task)
	if err := s.queue.store.UpdateTransfer(ctx, &task); err != nil {
		return err
	}
	s.Notify()
	return nil
}
