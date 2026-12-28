package transfers

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/yebi511/PortPilot/internal/storage"
)

func (q *Queue) ResolveConflict(ctx context.Context, id string, decision storage.ConflictDecision) error {
	return q.ResolveConflicts(ctx, id, 0, decision, false)
}

// A directory can be merged while its files follow a separate overwrite or
// resume rule. The other decisions apply to both kinds of entry.
type batchRules struct {
	files, directories storage.ConflictDecision
}

func (r batchRules) with(decision storage.ConflictDecision) batchRules {
	switch decision {
	case storage.Overwrite, storage.Resume:
		r.files = decision
	case storage.Merge:
		r.directories = decision
	default:
		r.files, r.directories = decision, decision
	}
	return r
}

func (r batchRules) apply(task *storage.TransferTask) {
	if task.TargetChanged {
		return
	}
	decision := r.files
	if task.Kind == "directory" {
		decision = r.directories
	}
	if decision != "" {
		// Incompatible targets stay in WaitingConflict for an individual choice.
		_ = applyDecision(task, decision)
	}
}

func (q *Queue) ResolveConflicts(ctx context.Context, id string, revision int64, decision storage.ConflictDecision, all bool) error {
	return q.resolveConflicts(ctx, id, revision, decision, all, "")
}

func (q *Queue) ResolveBatchMerge(ctx context.Context, id string, revision int64, files storage.ConflictDecision) error {
	switch files {
	case storage.KeepBoth, storage.Overwrite, storage.Skip:
		return q.resolveConflicts(ctx, id, revision, storage.Merge, true, files)
	default:
		return errors.New("请选择同名文件的处理方式")
	}
}

// Publish both rules together so pending and newly discovered conflicts see
// the same choice, even when the directory scan is still in progress.
func (q *Queue) resolveConflicts(ctx context.Context, id string, revision int64, decision storage.ConflictDecision, all bool, files storage.ConflictDecision) error {
	q.conflictMu.Lock()
	defer q.conflictMu.Unlock()
	task, err := q.store.Transfer(ctx, id)
	if err != nil {
		return err
	}
	if revision != 0 && task.Revision != revision {
		return storage.ErrStaleTransfer
	}
	if err := applyDecision(&task, decision); err != nil {
		return err
	}
	if !all || task.BatchID == "" {
		if err := q.store.UpdateTransfer(ctx, &task); err != nil {
			return err
		}
		q.stopPreview(task.ID, task.Terminal())
		return nil
	}
	waiting, err := q.store.WaitingConflicts(ctx)
	if err != nil {
		return err
	}
	rules := q.batchRules[task.BatchID].with(decision)
	if decision == storage.Merge {
		if files != "" {
			rules.files = files
		} else if rules.files == "" {
			rules.files = storage.Overwrite
		}
	}
	updates := []storage.TransferTask{task}
	for _, other := range waiting {
		if other.ID == id || other.BatchID != task.BatchID {
			continue
		}
		rules.apply(&other)
		if other.Status != storage.WaitingConflict {
			updates = append(updates, other)
		}
	}
	if err := q.store.UpdateTransfers(ctx, updates); err != nil {
		return err
	}
	for _, updated := range updates {
		q.stopPreview(updated.ID, updated.Terminal())
	}
	q.batchRules[task.BatchID] = rules
	return nil
}

func applyDecision(task *storage.TransferTask, decision storage.ConflictDecision) error {
	if task.Status != storage.WaitingConflict {
		return errors.New("任务没有待处理的目标冲突")
	}
	switch decision {
	case storage.Skip:
		task.Status = storage.Skipped
	case storage.Cancel:
		task.Status = storage.Canceled
	case storage.Overwrite:
		if task.OverwriteUnsupported {
			return errors.New("服务器不支持安全替换，请保留两者、跳过或取消")
		}
		if task.Kind != "file" || task.TargetIdentity == nil || task.TargetIdentity.Kind != "file" {
			return errors.New("仅支持安全覆盖同名普通文件")
		}
		if task.Direction == storage.Upload {
			task.TargetDigest = ""
			task.CanResume = false
		}
		task.Status = storage.Queued
	case storage.Resume:
		if !task.CanResume || task.OverwriteUnsupported {
			return errors.New("现有文件无法安全续传")
		}
		task.Status = storage.Queued
	case storage.Merge:
		if task.Kind != "directory" || task.TargetIdentity == nil || task.TargetIdentity.Kind != "directory" {
			return errors.New("只能合并两个目录")
		}
		task.Status = storage.Queued
	case storage.KeepBoth:
		task.Status = storage.Queued
	default:
		return errors.New("无效的冲突处理方式")
	}
	task.Decision = decision
	task.Error = ""
	return nil
}

func (q *Queue) initializeSource(ctx context.Context, task *storage.TransferTask, source FileSystem) error {
	info, err := source.Identity(ctx, task.Source)
	if err != nil {
		return err
	}
	if info == nil {
		if task.SourceIdentity != nil {
			return fmt.Errorf("%w: 源文件已不存在", ErrRecoveryRequired)
		}
		return fmt.Errorf("%s: %w", task.Source, os.ErrNotExist)
	}
	if task.SourceIdentity != nil && sameDirectory(info, task.SourceIdentity) {
		task.SourceIdentity = info
		return q.store.UpdateTransfer(ctx, task)
	}
	if task.SourceIdentity != nil && !sameIdentity(info, task.SourceIdentity) {
		return fmt.Errorf("%w: 源文件已发生变化", ErrRecoveryRequired)
	}
	if task.SourceIdentity == nil {
		task.SourceIdentity = info
		task.Kind = info.Kind
		if info.Kind == "file" {
			task.Total = info.Size
			if task.PartPath == "" {
				task.PartPath = defaultPartPath(*task)
			}
		}
		return q.store.UpdateTransfer(ctx, task)
	}
	return nil
}

func (q *Queue) pauseConflict(ctx context.Context, task *storage.TransferTask, source, target FileSystem, actual *storage.TransferIdentity) error {
	task.TargetChanged = task.TargetIdentity != nil || task.CommitPending || task.Decision != ""
	task.TargetIdentity = actual
	task.TargetDigest = ""
	task.Decision = ""
	task.CanResume = false
	if task.Direction == storage.Download && actual != nil && actual.Kind == "file" {
		file, err := target.Open(ctx, task.Target, os.O_RDONLY)
		if err == nil {
			task.TargetDigest, _ = digest(ctx, file, actual.Size)
			_ = file.Close()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if task.Kind == "file" && actual != nil && actual.Kind == "file" && actual.Size > 0 && actual.Size < task.SourceIdentity.Size {
		// Only offer resume after verifying every existing byte against the
		// source. Unreadable targets can still be skipped or kept separately.
		input, err := source.Open(ctx, task.Source, os.O_RDONLY)
		if err == nil {
			defer input.Close()
			existing, err := target.Open(ctx, task.Target, os.O_RDONLY)
			if err == nil {
				defer existing.Close()
				task.CanResume = verifyPrefix(ctx, input, existing, actual.Size) == nil
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	task.Status = storage.WaitingConflict
	task.Error = "目标位置已有同名条目，请选择处理方式"
	q.conflictMu.Lock()
	defer q.conflictMu.Unlock()
	q.batchRules[task.BatchID].apply(task)
	return q.store.UpdateTransfer(ctx, task)
}

func (q *Queue) prepareConflict(ctx context.Context, task *storage.TransferTask, source, target FileSystem) (bool, error) {
	// An approved upload replaces the destination by name, even if another
	// writer has replaced or removed the original since the decision.
	if task.Direction == storage.Upload && task.Decision == storage.Overwrite {
		return true, nil
	}
	actual, err := target.Identity(ctx, task.Target)
	if err != nil {
		return false, err
	}
	if task.Decision == storage.KeepBoth && task.TargetIdentity != nil {
		if equal, err := targetMatches(ctx, task, target, actual); err != nil {
			return false, err
		} else if !equal {
			return false, q.pauseConflict(ctx, task, source, target, actual)
		}
		alternative, err := availableName(ctx, target, task.OriginalTarget)
		if err != nil {
			return false, err
		}
		task.Target = alternative
		task.TargetIdentity = nil
		task.TargetDigest = ""
		task.CanResume = false
		return true, q.store.UpdateTransfer(ctx, task)
	}
	if actual == nil && task.TargetIdentity != nil {
		task.TargetIdentity = nil
		task.TargetDigest = ""
		task.Decision = ""
		task.CanResume = false
		return true, q.store.UpdateTransfer(ctx, task)
	}
	if actual == nil && task.TargetIdentity == nil {
		return true, nil
	}
	if task.Direction == storage.Upload && task.Kind == "file" && actual != nil &&
		actual.Kind == "file" && task.Decision == "" && task.TargetIdentity == nil {
		q.conflictMu.Lock()
		overwrite := q.batchRules[task.BatchID].files == storage.Overwrite
		q.conflictMu.Unlock()
		if overwrite {
			// Persist the authorization before writing, without pausing the
			// worker to inspect the old file or offer a resume.
			task.TargetIdentity = actual
			task.Decision = storage.Overwrite
			return true, q.store.UpdateTransfer(ctx, task)
		}
	}
	if task.Decision != "" {
		equal, err := targetMatches(ctx, task, target, actual)
		if err != nil {
			return false, err
		}
		if equal {
			return true, nil
		}
	}
	return false, q.pauseConflict(ctx, task, source, target, actual)
}

func availableName(ctx context.Context, filesystem FileSystem, original string) (string, error) {
	name := path.Base(original)
	ext := path.Ext(name)
	if ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	for n := 2; n < 100000; n++ {
		candidate := path.Join(path.Dir(original), fmt.Sprintf("%s %d%s", stem, n, ext))
		info, err := filesystem.Identity(ctx, candidate)
		if err != nil {
			return "", err
		}
		if info == nil {
			return candidate, nil
		}
	}
	return "", errors.New("无法找到可用的同名替代文件名")
}

// Only an explicit upload overwrite authorizes replacing a changed destination.
func (q *Queue) checkCommitConflict(ctx context.Context, task *storage.TransferTask, source, target FileSystem) (bool, error) {
	if task.Direction == storage.Upload && task.Decision == storage.Overwrite {
		return true, nil
	}
	actual, err := target.Identity(ctx, task.Target)
	if err != nil {
		return false, err
	}
	equal, err := targetMatches(ctx, task, target, actual)
	if err != nil {
		return false, err
	}
	if !equal {
		// A vanished target can safely become a new-file operation.
		if actual == nil {
			task.TargetIdentity = nil
			task.TargetDigest = ""
			task.Decision = ""
			return true, q.store.UpdateTransfer(ctx, task)
		}
		return false, q.pauseConflict(ctx, task, source, target, actual)
	}
	return true, nil
}

func targetMatches(ctx context.Context, task *storage.TransferTask, target FileSystem, actual *storage.TransferIdentity) (bool, error) {
	if !sameIdentity(task.TargetIdentity, actual) {
		return false, nil
	}
	if actual == nil || task.TargetDigest == "" {
		return true, nil
	}
	file, err := target.Open(ctx, task.Target, os.O_RDONLY)
	if err != nil {
		return false, err
	}
	defer file.Close()
	current, err := digest(ctx, file, actual.Size)
	if err != nil {
		return false, err
	}
	after, err := target.Identity(ctx, task.Target)
	if err != nil {
		return false, err
	}
	return current == task.TargetDigest && sameIdentity(actual, after), nil
}
