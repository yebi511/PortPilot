package transfers

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/storage"
)

func (q *Queue) commitFile(ctx context.Context, task *storage.TransferTask, source, target FileSystem, fresh bool) error {
	if task.Digest == "" || task.PartIdentity == nil {
		return errors.New("缺少部分文件的提交记录")
	}
	part, err := target.Identity(ctx, task.PartPath)
	if err != nil {
		return err
	}
	if part == nil {
		return q.recoverCommittedTarget(ctx, task, target)
	}
	if !sameIdentity(part, task.PartIdentity) {
		return fmt.Errorf("%w: 提交前部分文件已变化", ErrRecoveryRequired)
	}
	current, err := source.Identity(ctx, task.Source)
	if err != nil {
		return err
	}
	if !sameIdentity(current, task.SourceIdentity) {
		return fmt.Errorf("%w: 提交前源文件已变化", ErrRecoveryRequired)
	}
	ok, err := q.checkCommitConflict(ctx, task, source, target)
	if err != nil || !ok {
		return err
	}
	replace := task.Decision == storage.Overwrite || task.TargetIdentity != nil
	if replace && task.Decision != storage.Overwrite && task.Decision != storage.Resume {
		return errors.New("没有覆盖目标文件的授权")
	}
	// Finalizing and the complete digest were persisted before the rename.
	err = target.Commit(ctx, task.PartPath, task.Target, replace)
	if errors.Is(err, ErrUnsafeReplace) {
		if task.Direction == storage.Upload {
			skipUpload(task, err)
			return q.store.UpdateTransfer(ctx, task)
		}
		task.OverwriteUnsupported = true
		task.TargetChanged = true
		task.CanResume = false
		task.Decision = ""
		task.Status = storage.WaitingConflict
		task.Error = err.Error() + "，可选择保留两者"
		return q.store.UpdateTransfer(ctx, task)
	}
	if err != nil {
		if task.Direction == storage.Upload && task.Decision == storage.Overwrite {
			return err
		}
		// A competing creator may have appeared during an exclusive rename.
		if partial, statErr := target.Identity(ctx, task.PartPath); statErr == nil && partial == nil {
			return q.recoverCommittedTarget(ctx, task, target)
		}
		if now, statErr := target.Identity(ctx, task.Target); statErr == nil && now != nil && !sameIdentity(now, task.TargetIdentity) {
			return q.pauseConflict(ctx, task, source, target, now)
		}
		return err
	}
	if !fresh {
		if err := verifyCommitted(ctx, task, target); err != nil {
			return err
		}
	}
	return q.markCompleted(ctx, task)
}

func (q *Queue) markCompleted(ctx context.Context, task *storage.TransferTask) error {
	task.Status = storage.Completed
	task.CommitPending = false
	task.Error = ""
	task.Bytes = task.Total
	return q.store.UpdateTransfer(ctx, task)
}

func verifyCommitted(ctx context.Context, task *storage.TransferTask, target FileSystem) error {
	info, err := target.Identity(ctx, task.Target)
	if err != nil {
		return err
	}
	if info == nil || info.Kind != "file" || info.Size != task.Total {
		return fmt.Errorf("%w: 提交后目标文件大小无法确认", ErrRecoveryRequired)
	}
	file, err := target.Open(ctx, task.Target, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer file.Close()
	actual, err := digest(ctx, file, task.Total)
	if err != nil {
		return err
	}
	if actual != task.Digest {
		return fmt.Errorf("%w: 提交后目标内容校验失败", ErrRecoveryRequired)
	}
	after, err := target.Identity(ctx, task.Target)
	if err != nil {
		return err
	}
	if !sameIdentity(info, after) {
		return fmt.Errorf("%w: 目标在校验期间变化", ErrRecoveryRequired)
	}
	return nil
}

func (q *Queue) Run(ctx context.Context, task *storage.TransferTask, session *connections.Session) error {
	source, target := FileSystem{}, FileSystem{Remote: session}
	if task.Direction == storage.Download {
		source, target = target, source
	}
	if task.CommitPending {
		return q.reconcileCommit(ctx, task, source, target)
	}
	if err := q.initializeSource(ctx, task, source); err != nil {
		return err
	}
	if task.Kind == "directory" {
		return q.runDirectory(ctx, task, source, target)
	}
	if task.Kind != "file" {
		task.Status = storage.Skipped
		task.Total = 0
		task.Error = ""
		return q.store.UpdateTransfer(ctx, task)
	}
	ok, err := q.prepareConflict(ctx, task, source, target)
	if err != nil || !ok {
		return err
	}
	fresh := task.PartIdentity == nil && task.Bytes == 0 && task.Decision != storage.Resume
	if err := q.stageFile(ctx, task, source, target); err != nil {
		return err
	}
	return q.commitFile(ctx, task, source, target, fresh)
}
