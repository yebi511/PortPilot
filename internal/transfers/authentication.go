package transfers

import (
	"context"
	"errors"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
)

// Authentication challenges are transient; credentials and live challenge
// tokens are never written to the transfer database.
type TaskAuthentication struct {
	HostKey        *connections.HostKeyChallenge        `json:"hostKey"`
	Authentication *connections.AuthenticationChallenge `json:"authentication"`
}

func (s *Scheduler) Authentication(ctx context.Context, id string) (TaskAuthentication, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.queue.store.Transfer(ctx, id)
	if err != nil {
		return TaskAuthentication{}, err
	}
	if task.Status != storage.WaitingAuth {
		return TaskAuthentication{}, errors.New("任务当前无需认证")
	}
	return s.challenges[id], nil
}

func (s *Scheduler) waitingAuthenticationLocked(ctx context.Context, id string) (storage.TransferTask, error) {
	task, err := s.queue.store.Transfer(ctx, id)
	if err != nil {
		return storage.TransferTask{}, err
	}
	if _, active := s.active[id]; active || s.canceling[id] || task.Status != storage.WaitingAuth {
		return storage.TransferTask{}, errors.New("任务当前无法处理认证")
	}
	return task, nil
}

// RetryAuthentication can request a fresh challenge or provide an in-memory
// credential for the exact challenged route profile.
func (s *Scheduler) RetryAuthentication(ctx context.Context, id, profileID, secret string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.waitingAuthenticationLocked(ctx, id)
	if err != nil {
		return err
	}
	if profileID != "" {
		challenge := s.challenges[id].Authentication
		if challenge == nil || challenge.ProfileID != profileID {
			return errors.New("认证请求已失效，请重新获取认证提示")
		}
		route, err := s.resolvedRoute(ctx, task)
		if err != nil {
			return err
		}
		matched := false
		for _, profile := range route {
			if profile.ID == profileID && profile.AuthMethod == challenge.Method {
				s.secrets[secretKey(profile)] = secret
				matched = true
				break
			}
		}
		if !matched {
			return errors.New("服务器认证配置已变化，请重新获取认证提示")
		}
	}
	resetRetry(&task)
	if err := s.queue.store.UpdateTransfer(ctx, &task); err != nil {
		return err
	}
	delete(s.challenges, id)
	s.Notify()
	return nil
}

func (s *Scheduler) ConfirmAuthenticationHostKey(ctx context.Context, trust *connections.TrustService, id, challengeID string, accepted bool) error {
	s.mu.Lock()
	task, err := s.waitingAuthenticationLocked(ctx, id)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	challenge := s.challenges[id].HostKey
	if challenge == nil || challenge.ID != challengeID {
		s.mu.Unlock()
		return errors.New("主机密钥确认请求已失效，请重新获取认证提示")
	}
	if err := trust.Confirm(ctx, challengeID, accepted); err != nil {
		s.mu.Unlock()
		return err
	}
	delete(s.challenges, id)
	if !accepted {
		s.mu.Unlock()
		return s.Cancel(ctx, id)
	}
	// Trust is updated explicitly, but the existing partial transfer remains
	// pinned to its original identity. The user must explicitly restart it.
	task.Status = storage.WaitingRecovery
	task.Error = "SSH 主机身份已变化。请重新开始传输或取消任务；已有部分文件将保留。"
	if task.Kind == "directory" || task.ScanComplete {
		task.Error = "SSH 主机身份已变化。请取消该目录任务并从已验证的服务器重新发起传输。"
	}
	err = s.queue.store.UpdateTransfer(ctx, &task)
	s.mu.Unlock()
	s.Notify()
	return err
}
