package transfers

import (
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
)

func TestRecoveryClassificationAndBudget(t *testing.T) {
	now := time.Now()
	task := storage.TransferTask{}
	for attempt := 1; attempt <= MaxAutoRetries; attempt++ {
		recoverFailure(&task, context.DeadlineExceeded, true, now)
		base := time.Second * time.Duration(1<<(attempt-1))
		delay := task.NextAttempt.Sub(now)
		if task.Status != storage.Reconnecting || task.RetryCount != attempt || delay < time.Duration(float64(base)*.8) || delay > time.Duration(float64(base)*1.2) {
			t.Fatalf("retry %d: %+v", attempt, task)
		}
	}
	recoverFailure(&task, io.EOF, true, now)
	if task.Status != storage.Failed {
		t.Fatal("retry budget did not stop")
	}
	task = storage.TransferTask{RetryCount: 2}
	recoverFailure(&task, io.EOF, false, now)
	if task.Status != storage.WaitingNetwork || task.RetryCount != 2 {
		t.Fatal("offline period spent retry budget")
	}
	for _, test := range []struct {
		err  error
		want storage.TransferStatus
	}{
		{os.ErrPermission, storage.Failed},
		{errors.New("disk full"), storage.Failed},
		{&connections.AuthenticationChallenge{Reason: "password"}, storage.WaitingAuth},
		{&connections.HostKeyChallenge{Host: "host", Fingerprint: "key"}, storage.WaitingAuth},
		{ErrPrefixMismatch, storage.WaitingRecovery},
	} {
		recoverFailure(&task, test.err, true, now)
		if task.Status != test.want {
			t.Fatalf("%v: %s", test.err, task.Status)
		}
	}
}
