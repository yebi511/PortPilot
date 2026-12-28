package transfers

import (
	"context"
	"path"

	"github.com/yebi511/PortPilot/internal/filesystem"
	"github.com/yebi511/PortPilot/internal/storage"
)

// A preview contains only source metadata. Children become transfer tasks
// after the destination is authorized, when their final paths are known.
type directoryPreview struct {
	identity *storage.TransferIdentity
	entries  []directoryItem
	children map[string]*directoryPreview
	total    int64
	complete bool
	stop     context.CancelFunc
}

func (q *Queue) previewDirectory(ctx context.Context, task storage.TransferTask, source FileSystem) {
	// A decision can arrive between publishing the conflict and starting the scan.
	q.conflictMu.Lock()
	current, err := q.store.Transfer(ctx, task.ID)
	if err != nil || current.Status != storage.WaitingConflict || current.Revision != task.Revision {
		q.conflictMu.Unlock()
		return
	}
	q.progressMu.Lock()
	preview := q.previews[task.ID]
	if preview != nil && preview.complete && sameIdentity(preview.identity, task.SourceIdentity) {
		q.progressMu.Unlock()
		q.conflictMu.Unlock()
		return
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	preview = &directoryPreview{identity: task.SourceIdentity, stop: stop}
	q.previews[task.ID] = preview
	q.progressMu.Unlock()
	q.conflictMu.Unlock()

	// A failed preview leaves the conflict actionable. Normal transfer checks
	// handle unreadable entries after the user decides how to proceed.
	q.scanSource(ctx, source, task.Source, preview, preview)
}

func (q *Queue) scanSource(ctx context.Context, source FileSystem, name string, root, dir *directoryPreview) {
	if ctx.Err() != nil {
		return
	}
	info, err := source.Identity(ctx, name)
	if err != nil || !sameDirectory(info, dir.identity) {
		return
	}
	entries, err := source.ReadDir(ctx, name)
	if err != nil {
		return
	}
	var size int64
	complete := true
	for _, entry := range entries {
		if ctx.Err() != nil {
			return
		}
		if entry.err != nil || filesystem.ValidateName(entry.name) != nil {
			complete = false
			continue
		}
		switch entry.info.Kind {
		case "file":
			size += entry.info.Size
		case "directory":
			if dir.children == nil {
				dir.children = make(map[string]*directoryPreview)
			}
			dir.children[entry.name] = &directoryPreview{identity: entry.info}
		}
	}
	dir.identity = info
	dir.entries = entries
	q.progressMu.Lock()
	root.total += size
	q.progressMu.Unlock()
	for childName, child := range dir.children {
		if ctx.Err() != nil {
			return
		}
		q.scanSource(ctx, source, path.Join(name, childName), root, child)
		size += child.total
		complete = complete && child.complete
	}
	q.progressMu.Lock()
	dir.total = size
	dir.complete = complete
	q.progressMu.Unlock()
}

func (q *Queue) stopPreview(id string, discard bool) {
	q.progressMu.Lock()
	defer q.progressMu.Unlock()
	if preview := q.previews[id]; preview != nil {
		if preview.stop != nil {
			preview.stop()
		}
		if discard {
			delete(q.previews, id)
		}
	}
}

// Only the worker that owns the directory can consume its listing. A changed
// directory or a failed read falls back to the normal source scan.
func (q *Queue) takePreview(task *storage.TransferTask) *directoryPreview {
	q.progressMu.Lock()
	defer q.progressMu.Unlock()
	preview := q.previews[task.ID]
	delete(q.previews, task.ID)
	if preview != nil && preview.entries != nil && sameIdentity(preview.identity, task.SourceIdentity) {
		return preview
	}
	return nil
}
