package transfers

import (
	"errors"
	"math/rand/v2"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
)

const MaxAutoRetries = 5

func skipUpload(task *storage.TransferTask, err error) {
	task.Status = storage.Skipped
	task.Error = err.Error()
	task.Total = max(0, task.Total)
}

func recoverFailure(task *storage.TransferTask, err error, available bool, now time.Time) {
	task.Error = err.Error()
	task.NextAttempt = time.Time{}
	var hostKey *connections.HostKeyChallenge
	var auth *connections.AuthenticationChallenge
	switch {
	case errors.As(err, &hostKey), errors.As(err, &auth):
		task.Status = storage.WaitingAuth
	case errors.Is(err, ErrPrefixMismatch), errors.Is(err, ErrRecoveryRequired), errors.Is(err, connections.ErrTrustedIdentityChanged):
		task.Status = storage.WaitingRecovery
	case connections.IsTransient(err):
		if !available {
			task.Status = storage.WaitingNetwork
			return
		}
		if task.RetryCount >= MaxAutoRetries {
			task.Status = storage.Failed
			return
		}
		task.RetryCount++
		task.Status = storage.Reconnecting
		base := time.Second * time.Duration(1<<(task.RetryCount-1))
		task.NextAttempt = now.Add(time.Duration(float64(base) * (.8 + .4*rand.Float64())))
	default:
		// Only skip entry errors after the worker has acquired a session.
		if task.Direction == storage.Upload && (task.Status == storage.Running || task.Status == storage.Scanning || task.Status == storage.Finalizing) {
			skipUpload(task, err)
		} else {
			task.Status = storage.Failed
		}
	}
}

// SetNetworkAvailable receives macOS network-path updates. Interruption wakes
// active leases so they can release their channels and save checkpoints.
func (s *Scheduler) SetNetworkAvailable(available bool) {
	s.mu.Lock()
	if s.networkAvailable == available {
		s.mu.Unlock()
		return
	}
	s.networkAvailable = available
	if !available {
		for id, job := range s.active {
			s.interrupted[id] = true
			job.cancel()
		}
	}
	s.mu.Unlock()
	s.Notify()
}

// SetSleeping coordinates checkpointing and route invalidation with native
// workspace power notifications, independently of network-path availability.
func (s *Scheduler) SetSleeping(sleeping bool) {
	s.mu.Lock()
	if s.sleeping == sleeping {
		s.mu.Unlock()
		return
	}
	if sleeping {
		s.sleeping = true
		for id, job := range s.active {
			s.interrupted[id] = true
			job.cancel()
		}
		s.pool.Suspend()
	} else {
		s.pool.Resume()
		s.sleeping = false
	}
	s.mu.Unlock()
	s.Notify()
}
