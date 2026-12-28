package transfers

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
)

func (q *Queue) waitRecovery(ctx context.Context, task *storage.TransferTask, err error) error {
	task.Status = storage.WaitingRecovery
	task.Error = err.Error()
	return q.store.UpdateTransfer(ctx, task)
}

func (q *Queue) recoverCommittedTarget(ctx context.Context, task *storage.TransferTask, target FileSystem) error {
	if task.Digest == "" {
		return q.waitRecovery(ctx, task, errors.New("缺少待提交文件的完整内容记录"))
	}
	if err := verifyCommitted(ctx, task, target); err != nil {
		if connections.IsTransient(err) || ctx.Err() != nil {
			return err
		}
		return q.waitRecovery(ctx, task, fmt.Errorf("无法确认中断前的提交结果: %w", err))
	}
	return q.markCompleted(ctx, task)
}

// reconcileCommit distinguishes a completed rename from a complete partial
// awaiting rename. It never retransfers or overwrites an uncertain destination.
func (q *Queue) reconcileCommit(ctx context.Context, task *storage.TransferTask, source, target FileSystem) error {
	if task.Digest == "" || task.PartIdentity == nil {
		return q.waitRecovery(ctx, task, errors.New("缺少待提交文件的校验记录"))
	}
	part, err := target.Identity(ctx, task.PartPath)
	if err != nil {
		return err
	}
	if part == nil {
		return q.recoverCommittedTarget(ctx, task, target)
	}
	if !sameIdentity(part, task.PartIdentity) {
		return q.waitRecovery(ctx, task, errors.New("待提交的部分文件身份已变化"))
	}
	file, err := target.Open(ctx, task.PartPath, os.O_RDONLY)
	if err != nil {
		return err
	}
	actual, err := digest(ctx, file, task.Total)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if actual != task.Digest {
		return q.waitRecovery(ctx, task, errors.New("待提交的部分文件内容已变化"))
	}
	if err := q.initializeSource(ctx, task, source); err != nil {
		return err
	}
	ok, err := q.prepareConflict(ctx, task, source, target)
	if err != nil || !ok {
		return err
	}
	task.Status = storage.Finalizing
	if err := q.store.UpdateTransfer(ctx, task); err != nil {
		return err
	}
	return q.commitFile(ctx, task, source, target, false)
}
