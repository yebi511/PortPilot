package transfers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
)

const DefaultConcurrency = 8
const concurrencySetting = "transfer_concurrency"

type TaskRunner func(context.Context, *storage.TransferTask, *connections.Session) error

type activeJob struct {
	cancel   context.CancelFunc
	done     chan struct{}
	scanning bool
}

type Scheduler struct {
	queue            *Queue
	pool             *connections.Pool
	run              TaskRunner
	ctx              context.Context
	cancel           context.CancelFunc
	wake             chan struct{}
	wg               sync.WaitGroup
	mu               sync.Mutex
	limit            int
	active           map[string]activeJob
	pendingPreviews  []storage.TransferTask
	canceling        map[string]bool
	targets          map[string]string
	blockedRoutes    map[string]time.Time
	secrets          map[string]string
	networkAvailable bool
	sleeping         bool
	interrupted      map[string]bool
	challenges       map[string]TaskAuthentication
}

// NewScheduler starts an application session. Create it before enqueuing
// new work so disk records belong only to the previous session.
func NewScheduler(ctx context.Context, queue *Queue, pool *connections.Pool, runner TaskRunner) (*Scheduler, error) {
	value, err := queue.store.Setting(ctx, concurrencySetting)
	if err != nil {
		return nil, err
	}
	limit := DefaultConcurrency
	if value != "" {
		if count, err := strconv.Atoi(value); err == nil && count > 0 && count <= 64 {
			limit = count
		}
	}
	if err := queue.store.DeleteUnfinishedTransfers(ctx); err != nil {
		return nil, fmt.Errorf("清理上次未完成的传输任务: %w", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Scheduler{queue: queue, pool: pool, run: runner, ctx: ctx, cancel: cancel,
		wake: make(chan struct{}, 1), limit: limit, active: make(map[string]activeJob), canceling: make(map[string]bool), targets: make(map[string]string), blockedRoutes: make(map[string]time.Time), secrets: make(map[string]string), networkAvailable: true, interrupted: make(map[string]bool), challenges: make(map[string]TaskAuthentication)}
	s.wg.Add(1)
	go s.loop()
	return s, nil
}

func (s *Scheduler) Notify() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Scheduler) Limit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.limit
}

func (s *Scheduler) SetLimit(ctx context.Context, limit int) error {
	if limit < 1 || limit > 64 {
		return errors.New("并行传输数量必须在 1 至 64 之间")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.queue.store.SetSetting(ctx, concurrencySetting, strconv.Itoa(limit)); err != nil {
		return err
	}
	s.limit = limit
	s.Notify()
	return nil
}

func secretKey(profile storage.ServerProfile) string {
	return fmt.Sprintf("%s\x00%s\x00%d\x00%s\x00%s", profile.ID, profile.Host, profile.Port, profile.Username, profile.AuthMethod)
}

func (s *Scheduler) RememberSecrets(profiles []storage.ServerProfile, secrets map[string]string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, profile := range profiles {
		if secret, ok := secrets[profile.ID]; ok {
			s.secrets[secretKey(profile)] = secret
		}
	}
	s.Notify()
}

func (s *Scheduler) loop() {
	defer s.wg.Done()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
			s.dispatch(false)
		case <-tick.C:
			s.dispatch(true)
		}
	}
}

func (s *Scheduler) dispatch(aggregate bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	// Directory totals only need to be persisted on the regular tick, even
	// when many short-lived files wake the scheduler between ticks.
	if aggregate {
		if err := s.queue.aggregateDirectories(s.ctx); err != nil && s.ctx.Err() == nil {
			log.Printf("Aggregate transfer directories: %v", err)
		}
	}
	now := time.Now()
	for route, until := range s.blockedRoutes {
		if !until.After(now) {
			delete(s.blockedRoutes, route)
		}
	}
	available := s.networkAvailable && !s.sleeping
	// Give a discovered subdirectory first choice of a free slot. The regular
	// queue can use every remaining slot, including this one when no scan is ready.
	if available && len(s.active) < s.limit && !s.hasActiveScan() {
		if !s.dispatchPreview(now) {
			s.dispatchPending(now, true, true)
		}
	}
	s.dispatchPending(now, available, false)
}

// After a network interruption, resume the source-only scan
// without changing the outstanding conflict or its revision.
func (s *Scheduler) dispatchPreview(now time.Time) bool {
	for i := 0; i < len(s.pendingPreviews); {
		task := s.pendingPreviews[i]
		if s.blockedRoutes[transferRouteKey(task)].After(now) || s.canceling[task.ID] {
			i++
			continue
		}
		current, err := s.queue.store.Transfer(s.ctx, task.ID)
		if err != nil || current.Status != storage.WaitingConflict || current.Revision != task.Revision {
			s.pendingPreviews = slices.Delete(s.pendingPreviews, i, i+1)
			continue
		}
		if s.startJob(task) {
			s.pendingPreviews = slices.Delete(s.pendingPreviews, i, i+1)
			return true
		}
		i++
	}
	return false
}

func (s *Scheduler) hasActiveScan() bool {
	for _, job := range s.active {
		if job.scanning {
			return true
		}
	}
	return false
}

func (s *Scheduler) dispatchPending(now time.Time, available, scanFirst bool) {
	pageSize := max(32, s.limit*2)
	ancestors := make(map[string]storage.TransferTask)
	var after *storage.TransferTask
	for !available || len(s.active) < s.limit {
		var tasks []storage.TransferTask
		var err error
		if scanFirst {
			tasks, err = s.queue.store.DispatchableSubdirectories(s.ctx, after, pageSize)
		} else {
			tasks, err = s.queue.store.DispatchableTransfers(s.ctx, after, pageSize, available)
		}
		if err != nil {
			if s.ctx.Err() == nil {
				log.Printf("Transfer queue read failed: %v", err)
			}
			return
		}
		for _, task := range tasks {
			if !available {
				task.Status = storage.WaitingNetwork
				task.Error = "等待网络恢复"
				if s.sleeping {
					task.Error = "等待系统唤醒"
				}
				_ = s.queue.store.UpdateTransfer(s.ctx, &task)
				continue
			}
			if len(s.active) >= s.limit {
				return
			}
			if task.Status == storage.WaitingNetwork {
				task.Status = storage.Reconnecting
				task.NextAttempt = now
				if err := s.queue.store.UpdateTransfer(s.ctx, &task); err != nil {
					continue
				}
			}
			if task.NextAttempt.After(now) || (len(s.blockedRoutes) > 0 && s.blockedRoutes[transferRouteKey(task)].After(now)) {
				continue
			}
			if _, ok := s.active[task.ID]; ok {
				continue
			}
			if !s.ancestorsReady(task, ancestors) {
				continue
			}
			if s.startJob(task) && scanFirst {
				return
			}
		}
		if len(tasks) < pageSize {
			return
		}
		after = &tasks[len(tasks)-1]
	}
}

func (s *Scheduler) startJob(task storage.TransferTask) bool {
	target := targetKey(task)
	if _, busy := s.targets[target]; busy {
		return false
	}
	ctx, cancel := context.WithCancel(s.ctx)
	s.active[task.ID] = activeJob{cancel: cancel, done: make(chan struct{}), scanning: task.Kind == "directory"}
	s.targets[target] = task.ID
	s.wg.Add(1)
	go s.worker(ctx, task, target)
	return true
}

func (s *Scheduler) ancestorsReady(task storage.TransferTask, ancestors map[string]storage.TransferTask) bool {
	if s.canceling[task.ID] {
		return false
	}
	parent := task.ParentID
	for parent != "" {
		if s.canceling[parent] {
			return false
		}
		ancestor, ok := ancestors[parent]
		if !ok {
			var err error
			ancestor, err = s.queue.store.Transfer(s.ctx, parent)
			if err != nil {
				return false
			}
			ancestors[parent] = ancestor
		}
		if !ancestor.ScanComplete || ancestor.Terminal() || ancestor.Status == storage.WaitingRecovery || ancestor.Status == storage.WaitingConflict {
			return false
		}
		parent = ancestor.ParentID
	}
	return true
}

func transferRouteKey(task storage.TransferTask) string {
	var key strings.Builder
	for _, hop := range task.Route {
		key.WriteString(hop.Profile.ID)
		key.WriteByte(0)
		key.WriteString(hop.Fingerprint)
		key.WriteByte(0)
	}
	return key.String()
}

func (s *Scheduler) resolvedRoute(ctx context.Context, task storage.TransferTask) ([]storage.ServerProfile, error) {
	profiles := make([]storage.ServerProfile, 0, len(task.Route))
	for _, hop := range task.Route {
		p := hop.Profile
		key, err := s.queue.store.TrustedKey(ctx, strings.ToLower(strings.TrimSuffix(p.Host, ".")), p.Port)
		if err != nil {
			return nil, err
		}
		if key == nil || key.Fingerprint != hop.Fingerprint {
			return nil, connections.ErrTrustedIdentityChanged
		}
		current, err := s.queue.store.Profile(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		if current.Host == p.Host && current.Port == p.Port && current.Username == p.Username {
			p.AuthMethod = current.AuthMethod
			p.PrivateKeyPath = current.PrivateKeyPath
			p.CredentialID = current.CredentialID
			p.ConnectionLimit = current.ConnectionLimit
		}
		profiles = append(profiles, p)
	}
	return profiles, nil
}

func (s *Scheduler) worker(ctx context.Context, task storage.TransferTask, target string) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		job := s.active[task.ID]
		if task.Status == storage.WaitingConflict && task.Kind == "directory" && s.interrupted[task.ID] {
			s.pendingPreviews = append(s.pendingPreviews, task)
		}
		delete(s.active, task.ID)
		delete(s.interrupted, task.ID)
		delete(s.targets, target)
		s.mu.Unlock()
		job.cancel()
		close(job.done)
		s.Notify()
	}()
	if task.Status == storage.WaitingConflict && task.Direction == storage.Upload {
		s.queue.previewDirectory(ctx, task, FileSystem{})
		return
	}
	profiles, err := s.resolvedRoute(ctx, task)
	if err != nil {
		s.finish(ctx, &task, err)
		return
	}
	s.mu.Lock()
	secrets := make(map[string]string)
	for _, profile := range profiles {
		if value, ok := s.secrets[secretKey(profile)]; ok {
			secrets[profile.ID] = value
		}
	}
	s.mu.Unlock()
	fingerprints := make([]string, len(task.Route))
	for index, hop := range task.Route {
		fingerprints[index] = hop.Fingerprint
	}
	lease, err := s.pool.TryAcquireVerified(ctx, profiles, secrets, fingerprints)
	clear(secrets)
	if errors.Is(err, connections.ErrCapacity) {
		s.mu.Lock()
		// One failed lease indicates insufficient capacity for the same route.
		// Avoid attempting every queued file on that route before retrying.
		s.blockedRoutes[transferRouteKey(task)] = time.Now().Add(200 * time.Millisecond)
		if task.Status == storage.WaitingConflict {
			s.pendingPreviews = append(s.pendingPreviews, task)
		}
		s.mu.Unlock()
		return
	}
	if err != nil {
		s.finish(ctx, &task, err)
		return
	}
	// A successful lease opens new channel capacity, and releasing it makes a
	// session reusable. Wake this route instead of waiting out a stale backoff.
	s.routeAvailable(task)
	defer func() {
		lease.Release()
		s.routeAvailable(task)
	}()
	if task.Status == storage.WaitingConflict {
		s.queue.previewDirectory(ctx, task, FileSystem{Remote: lease.Session})
		return
	}
	task.Status = storage.Running
	task.Error = ""
	if task.Kind == "file" && task.PartPath == "" {
		task.PartPath = defaultPartPath(task)
	}
	if err := s.queue.store.UpdateTransfer(ctx, &task); err != nil {
		if !errors.Is(err, storage.ErrStaleTransfer) && ctx.Err() == nil {
			log.Printf("Persist transfer start: %v", err)
		}
		if ctx.Err() != nil {
			s.finish(ctx, &task, err)
		}
		return
	}
	err = s.run(ctx, &task, lease.Session)
	if connections.IsTransient(err) {
		lease.Session.Close()
	}
	s.finish(ctx, &task, err)
}

func (s *Scheduler) routeAvailable(task storage.TransferTask) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.blockedRoutes) > 0 {
		delete(s.blockedRoutes, transferRouteKey(task))
		s.Notify()
	}
}

func (s *Scheduler) finish(ctx context.Context, task *storage.TransferTask, err error) {
	if task.Status == storage.WaitingConflict {
		return
	}
	s.mu.Lock()
	available := s.networkAvailable && !s.sleeping
	interrupted := s.interrupted[task.ID]
	s.mu.Unlock()
	if ctx.Err() != nil {
		if !interrupted || task.Terminal() {
			return
		}
		task.Status = storage.WaitingNetwork
		task.Error = "网络连接中断，等待恢复"
		ctx = context.WithoutCancel(ctx)
	} else if err != nil {
		recoverFailure(task, err, available, time.Now())
	} else if task.Status == storage.Running {
		task.Status = storage.Completed
		task.Error = ""
	} else {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if saveErr := s.queue.store.UpdateTransfer(ctx, task); saveErr != nil {
		if !errors.Is(saveErr, storage.ErrStaleTransfer) {
			log.Printf("Persist transfer result: %v", saveErr)
		}
		return
	}
	delete(s.challenges, task.ID)
	if task.Status == storage.WaitingAuth {
		var challenge TaskAuthentication
		errors.As(err, &challenge.HostKey)
		errors.As(err, &challenge.Authentication)
		s.challenges[task.ID] = challenge
	}
}

func (s *Scheduler) Close() {
	s.cancel()
	s.wg.Wait()
	s.mu.Lock()
	clear(s.secrets)
	clear(s.challenges)
	s.mu.Unlock()
}
