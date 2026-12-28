package transfers

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/yebi511/PortPilot/internal/filesystem"
	"github.com/yebi511/PortPilot/internal/storage"
)

func (q *Queue) runDirectory(ctx context.Context, task *storage.TransferTask, source, target FileSystem) error {
	if err := q.prepareDirectory(ctx, task, source, target); err != nil {
		return err
	}
	if task.Status == storage.WaitingConflict {
		q.previewDirectory(ctx, *task, source)
		return nil
	}
	if task.Terminal() {
		q.stopPreview(task.ID, true)
	}
	if !task.DirectoryPrepared {
		return nil
	}
	return q.scanDirectory(ctx, task, source)
}

func (q *Queue) prepareDirectory(ctx context.Context, task *storage.TransferTask, source, target FileSystem) error {
	if !task.DirectoryPrepared {
		ok, err := q.prepareConflict(ctx, task, source, target)
		if err != nil || !ok {
			return err
		}
		task.Status = storage.Scanning
		if err := q.store.UpdateTransfer(ctx, task); err != nil {
			return err
		}
		if task.TargetIdentity == nil {
			if err := target.Mkdir(ctx, task.Target); err != nil {
				if actual, statErr := target.Identity(ctx, task.Target); statErr == nil && actual != nil {
					return q.pauseConflict(ctx, task, source, target, actual)
				}
				return err
			}
		} else if task.Decision != storage.Merge || task.TargetIdentity.Kind != "directory" {
			return errors.New("需要确认目录合并方式")
		}
		actual, err := target.Identity(ctx, task.Target)
		if err != nil {
			return err
		}
		if actual == nil || actual.Kind != "directory" {
			return errors.New("目标目录无法确认")
		}
		task.TargetIdentity = actual
		task.DirectoryPrepared = true
		if err := q.store.UpdateTransfer(ctx, task); err != nil {
			return err
		}
	} else {
		actual, err := target.Identity(ctx, task.Target)
		if err != nil {
			return err
		}
		if !sameDirectory(task.TargetIdentity, actual) {
			return fmt.Errorf("%w: 目标目录已变化或不存在", ErrRecoveryRequired)
		}
	}
	return nil
}

func (q *Queue) scanDirectory(ctx context.Context, task *storage.TransferTask, source FileSystem) error {
	preview := q.takePreview(task)
	if task.ScanComplete {
		task.Status = storage.Scanning
		return q.store.UpdateTransfer(ctx, task)
	}
	var entries []directoryItem
	if preview != nil {
		entries = preview.entries
	} else {
		var err error
		entries, err = source.ReadDir(ctx, task.Source)
		if err != nil {
			return err
		}
	}
	saved, err := q.store.TransferChildren(ctx, task.ID)
	if err != nil {
		return err
	}
	bySource := make(map[string]storage.TransferTask, len(saved))
	for _, child := range saved {
		bySource[child.Source] = child
	}
	children := make([]storage.TransferTask, 0, len(entries))
	updates := make([]storage.TransferTask, 0)
	for _, entry := range entries {
		if err := filesystem.ValidateName(entry.name); err != nil {
			return fmt.Errorf("无效目录条目：%w", err)
		}
		sourcePath := path.Join(task.Source, entry.name)
		if previous, ok := bySource[sourcePath]; ok {
			delete(bySource, sourcePath)
			if previous.Terminal() {
				continue
			}
			if entry.err != nil || (!sameIdentity(previous.SourceIdentity, entry.info) && !sameDirectory(previous.SourceIdentity, entry.info)) {
				previous.Status = storage.WaitingRecovery
				previous.Error = "恢复扫描时发现未完成源条目发生变化或无法读取"
				updates = append(updates, previous)
			}
			continue
		}
		child := newTask(task.Direction, sourcePath, path.Join(task.Target, entry.name), task.Route, task.ID)
		child.BatchID = task.BatchID
		child.SourceIdentity = entry.info
		if entry.err != nil {
			if child.Direction == storage.Upload {
				skipUpload(&child, entry.err)
			} else {
				child.Status = storage.Failed
				child.Error = entry.err.Error()
			}
		} else {
			child.Kind = entry.info.Kind
			if child.Kind == "file" {
				child.Total = entry.info.Size
			}
			if child.Kind != "file" && child.Kind != "directory" {
				child.Status = storage.Skipped
				child.Total = 0
			}
		}
		children = append(children, child)
	}
	for _, missing := range bySource {
		if missing.Terminal() {
			continue
		}
		missing.Status = storage.WaitingRecovery
		missing.Error = "恢复扫描时发现未完成源条目已不存在"
		updates = append(updates, missing)
	}
	task.Status = storage.Scanning
	if preview != nil {
		// Publish cached child listings before the scheduler can dispatch them.
		q.progressMu.Lock()
		defer q.progressMu.Unlock()
		if err := q.store.CompleteScan(ctx, task, children, updates); err != nil {
			return err
		}
		for _, child := range children {
			if sub := preview.children[child.Name]; sub != nil && sub.entries != nil {
				q.previews[child.ID] = sub
			}
		}
		return nil
	}
	return q.store.CompleteScan(ctx, task, children, updates)
}

// aggregateDirectories reads child totals directly from SQLite. Reverse
// creation order visits nested directories before their parents.
func (q *Queue) aggregateDirectories(ctx context.Context) error {
	tasks, err := q.store.AggregatableDirectories(ctx)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		summary, err := q.store.TransferChildSummary(ctx, task.ID)
		if err != nil {
			return err
		}
		status := storage.Scanning
		message := ""
		if summary.Pending == 0 {
			if summary.Failed > 0 {
				status = storage.Failed
				message = "部分子条目失败、被取消或跳过"
			} else {
				status = storage.Completed
				if summary.Skipped > 0 {
					message = "部分项目上传失败，已跳过"
				}
			}
		}
		if task.Bytes != summary.Bytes || task.Total != summary.Total || task.Status != status || task.Error != message {
			task.Bytes, task.Total, task.Status, task.Error = summary.Bytes, summary.Total, status, message
			if err := q.store.UpdateTransfer(ctx, &task); err != nil && !errors.Is(err, storage.ErrStaleTransfer) {
				return err
			}
		}
	}
	return nil
}
