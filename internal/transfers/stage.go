package transfers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"os"
	"path"
	"time"

	"github.com/yebi511/PortPilot/internal/storage"
)

const checkpointBytes = int64(8 << 20)

func defaultPartPath(task storage.TransferTask) string {
	return path.Join(path.Dir(task.Target), ".portpilot-"+task.ID+".part")
}

// stageFile writes only a task-owned partial file. The original target is
// never opened for writing until a separate, validated commit.
func (q *Queue) stageFile(ctx context.Context, task *storage.TransferTask, source, target FileSystem) error {
	if task.SourceIdentity == nil {
		return errors.New("missing source identity")
	}
	input, err := source.Open(ctx, task.Source, os.O_RDONLY)
	if err != nil {
		return err
	}
	defer input.Close()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if !sameIdentity(task.SourceIdentity, identity(info)) {
		return fmt.Errorf("%w: 源文件已变化", ErrRecoveryRequired)
	}
	if task.PartPath == "" {
		task.PartPath = defaultPartPath(*task)
		if err := q.store.UpdateTransfer(ctx, task); err != nil {
			return err
		}
	}
	output, part, err := openPartial(ctx, task, target)
	if err != nil {
		return err
	}
	outputClosed := false
	defer func() {
		if !outputClosed {
			_ = output.Close()
		}
	}()
	if part == nil {
		info, err := preparePartial(ctx, target, task.PartPath, output)
		if err != nil {
			return err
		}
		task.PartIdentity = info
		if err := q.store.UpdateTransfer(ctx, task); err != nil {
			return err
		}
	} else {
		actual, err := output.Stat()
		if err != nil {
			return err
		}
		if !sameIdentity(part, identity(actual)) {
			return fmt.Errorf("%w: 部分文件已被替换", ErrRecoveryRequired)
		}
		if err := verifyPrefix(ctx, input, output, part.Size); err != nil {
			return err
		}
		task.Bytes = part.Size
	}
	lastBytes, lastTime := task.Bytes, time.Now()
	stableSince := lastTime
	initialBytes := task.Bytes
	q.beginProgress(task.ID, task.Bytes, lastTime)
	defer q.endProgress(task.ID)
	progress := func(offset int64) error {
		task.Bytes = offset
		q.recordProgress(task.ID, offset, time.Now())
		if task.RetryCount > 0 && offset > initialBytes && time.Since(stableSince) >= 10*time.Second {
			task.RetryCount = 0
		}
		if offset-lastBytes >= checkpointBytes || time.Since(lastTime) >= time.Second {
			if err := q.store.UpdateTransfer(ctx, task); err != nil {
				return err
			}
			lastBytes, lastTime = offset, time.Now()
		}
		return nil
	}
	if part == nil && task.Decision == storage.Resume && task.TargetIdentity != nil {
		existing, err := target.Open(ctx, task.Target, os.O_RDONLY)
		if err != nil {
			return err
		}
		defer existing.Close()
		info, err := existing.Stat()
		if err != nil {
			return err
		}
		if !sameIdentity(task.TargetIdentity, identity(info)) {
			return fmt.Errorf("%w: 已有部分目标文件已变化", ErrRecoveryRequired)
		}
		if err := verifyPrefix(ctx, input, existing, task.TargetIdentity.Size); err != nil {
			return err
		}
		offset, err := CopyBytes(ctx, existing, output, 0, task.TargetIdentity.Size, progress)
		task.Bytes = offset
		if err != nil {
			return errors.Join(err, q.store.UpdateTransfer(context.WithoutCancel(ctx), task))
		}
	}
	// Only a fresh copy reads every source byte in order. Resumed transfers
	// still compare the entire source and partial, including the saved prefix.
	var transferred hash.Hash
	if part == nil && task.Decision != storage.Resume {
		transferred = sha256.New()
	}
	offset, copyErr := copyBytes(ctx, input, output, task.Bytes, task.SourceIdentity.Size, progress, transferred)
	task.Bytes = offset
	if copyErr != nil {
		if err := q.store.UpdateTransfer(context.WithoutCancel(ctx), task); err != nil {
			return errors.Join(copyErr, err)
		}
		return copyErr
	}
	if err := output.Sync(); err != nil {
		return err
	}
	actual, err := output.Stat()
	if err != nil {
		return err
	}
	if actual.Size() != task.SourceIdentity.Size {
		return fmt.Errorf("部分文件大小不一致：%d", actual.Size())
	}
	if transferred != nil {
		// Keep the streaming digest for interrupted commits without reading
		// either file again on the normal path.
		task.Digest = hex.EncodeToString(transferred.Sum(nil))
	} else {
		verified, err := verifiedDigest(ctx, input, output, task.SourceIdentity.Size)
		if err != nil {
			return err
		}
		task.Digest = verified
		beforeVerification := identity(actual)
		actual, err = output.Stat()
		if err != nil {
			return err
		}
		if !sameIdentity(beforeVerification, identity(actual)) {
			return fmt.Errorf("%w: 部分文件在校验期间发生变化", ErrRecoveryRequired)
		}
	}
	current, err := source.Identity(ctx, task.Source)
	if err != nil {
		return err
	}
	if !sameIdentity(current, task.SourceIdentity) {
		return fmt.Errorf("%w: 传输期间源文件已变化", ErrRecoveryRequired)
	}
	task.PartIdentity = identity(actual)
	if err := output.Close(); err != nil {
		return err
	}
	outputClosed = true
	task.Status = storage.Finalizing
	task.CommitPending = true
	return q.store.UpdateTransfer(ctx, task)
}

// A fresh remote handle can be inspected while the server sets its permissions.
// Both replies must arrive before the first byte is written.
func preparePartial(ctx context.Context, target FileSystem, name string, output StreamFile) (*storage.TransferIdentity, error) {
	if target.Remote == nil {
		if err := target.Private(ctx, name); err != nil {
			return nil, err
		}
		info, err := output.Stat()
		if err != nil {
			return nil, err
		}
		return identity(info), nil
	}
	private := make(chan error, 1)
	go func() { private <- target.Private(ctx, name) }()
	info, err := output.Stat()
	if err := errors.Join(err, <-private); err != nil {
		return nil, err
	}
	part := identity(info)
	part.Mode = 0600
	return part, nil
}

// A fresh task can create its private partial exclusively, avoiding a separate
// remote existence check. An unexpected existing partial still requires recovery.
func openPartial(ctx context.Context, task *storage.TransferTask, target FileSystem) (StreamFile, *storage.TransferIdentity, error) {
	if task.PartIdentity == nil && task.Bytes == 0 {
		file, err := target.Open(ctx, task.PartPath, os.O_RDWR|os.O_CREATE|os.O_EXCL)
		if err != nil {
			if part, statErr := target.Identity(ctx, task.PartPath); statErr == nil && part != nil {
				return nil, nil, fmt.Errorf("%w: 部分文件身份无法确认", ErrRecoveryRequired)
			}
		}
		return file, nil, err
	}
	part, err := target.Identity(ctx, task.PartPath)
	if err != nil {
		return nil, nil, err
	}
	flags := os.O_RDWR
	if part == nil {
		if task.Bytes > 0 {
			return nil, nil, fmt.Errorf("%w: 已记录的部分文件不存在", ErrRecoveryRequired)
		}
		flags |= os.O_CREATE | os.O_EXCL
	} else {
		if task.PartIdentity == nil || part.Kind != "file" || part.FileID != "" && part.FileID != task.PartIdentity.FileID {
			return nil, nil, fmt.Errorf("%w: 部分文件身份无法确认", ErrRecoveryRequired)
		}
		if part.Size > task.SourceIdentity.Size {
			return nil, nil, fmt.Errorf("%w: 部分文件超过源文件大小", ErrRecoveryRequired)
		}
	}
	file, err := target.Open(ctx, task.PartPath, flags)
	return file, part, err
}
