package transfers

import (
	"context"
	"time"

	"github.com/yebi511/PortPilot/internal/storage"
)

type progressSample struct {
	preview    bool
	complete   bool
	discovered int64
	bytes      int64
	lastBytes  int64
	lastTime   time.Time
	updated    time.Time
	rate       float64
	interval   time.Duration
}

type TransferView struct {
	Task            storage.TransferTask `json:"task"`
	Rate            float64              `json:"rate"`
	ETASeconds      *float64             `json:"etaSeconds"`
	Percent         *float64             `json:"percent"`
	Scanning        bool                 `json:"scanning"`
	DiscoveredTotal int64                `json:"discoveredTotal"`
}

func (q *Queue) beginProgress(id string, offset int64, now time.Time) {
	q.progressMu.Lock()
	q.progress[id] = progressSample{bytes: offset, lastBytes: offset, lastTime: now, updated: now}
	q.progressMu.Unlock()
}

func (q *Queue) recordProgress(id string, offset int64, now time.Time) {
	q.progressMu.Lock()
	defer q.progressMu.Unlock()
	sample := q.progress[id]
	sample.bytes = offset
	sample.updated = now
	if elapsed := now.Sub(sample.lastTime); elapsed >= 200*time.Millisecond {
		rate := float64(offset-sample.lastBytes) / elapsed.Seconds()
		if sample.rate == 0 {
			sample.rate = rate
		} else {
			sample.rate = .65*sample.rate + .35*rate
		}
		sample.lastTime = now
		sample.lastBytes = offset
		sample.interval = elapsed
	}
	q.progress[id] = sample
}

func (q *Queue) endProgress(id string) {
	q.progressMu.Lock()
	delete(q.progress, id)
	q.progressMu.Unlock()
}

func (q *Queue) ProgressSnapshot(ctx context.Context) ([]TransferView, error) {
	tasks, err := q.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	return views(tasks, q.progressSamples(), time.Now()), nil
}

func (q *Queue) VisibleProgressSnapshot(ctx context.Context, completedAfter time.Time) ([]TransferView, error) {
	q.conflictMu.Lock()
	defer q.conflictMu.Unlock()
	tasks, completed, err := q.store.VisibleTransferTrees(ctx, completedAfter)
	if err != nil {
		return nil, err
	}
	// Only retain rules for batches that can still discover new conflicts.
	if len(q.batchRules) > 0 {
		active := make(map[string]bool)
		for _, task := range tasks {
			if !task.Terminal() && task.Status != storage.Failed {
				active[task.BatchID] = true
			}
		}
		for id := range q.batchRules {
			if !active[id] {
				delete(q.batchRules, id)
			}
		}
	}
	return viewsWithCompletedTasks(tasks, q.progressSamples(), completed, time.Now()), nil
}

func (q *Queue) progressSamples() map[string]progressSample {
	q.progressMu.Lock()
	defer q.progressMu.Unlock()
	samples := make(map[string]progressSample, len(q.progress))
	for id, sample := range q.progress {
		samples[id] = sample
	}
	for id, preview := range q.previews {
		samples[id] = progressSample{preview: true, complete: preview.complete, discovered: preview.total}
	}
	return samples
}

func views(tasks []storage.TransferTask, samples map[string]progressSample, now time.Time) []TransferView {
	return viewsWithCompletedTasks(tasks, samples, nil, now)
}

func viewsWithCompletedTasks(tasks []storage.TransferTask, samples map[string]progressSample, completed map[string]storage.TransferTotals, now time.Time) []TransferView {
	result := make([]TransferView, len(tasks))
	children := make(map[string][]int)
	for index, task := range tasks {
		view := TransferView{Task: task, DiscoveredTotal: max(0, task.Total)}
		if sample, ok := samples[task.ID]; ok && task.Status == storage.Running {
			view.Task.Bytes = max(task.Bytes, sample.bytes)
			// Slow SFTP writes can take several seconds to acknowledge a buffer.
			// Allow for that cadence before treating the last rate as stale.
			if now.Sub(sample.updated) < max(5*time.Second, 2*sample.interval) {
				view.Rate = max(0, sample.rate)
			}
		}
		result[index] = view
		if task.ParentID != "" {
			children[task.ParentID] = append(children[task.ParentID], index)
		}
	}
	visited := make(map[int]bool, len(result))
	var aggregate func(int)
	aggregate = func(index int) {
		if visited[index] {
			return
		}
		visited[index] = true
		v := &result[index]
		if v.Task.Kind == "directory" {
			v.Scanning = !v.Task.ScanComplete
			v.Task.Bytes = completed[v.Task.ID].Bytes
			v.DiscoveredTotal = completed[v.Task.ID].Total
			if sample := samples[v.Task.ID]; sample.preview && !v.Task.ScanComplete {
				v.Scanning = !sample.complete
				v.DiscoveredTotal = sample.discovered
			}
			for _, childIndex := range children[v.Task.ID] {
				aggregate(childIndex)
				child := &result[childIndex]
				v.Task.Bytes += child.Task.Bytes
				v.Rate += child.Rate
				v.DiscoveredTotal += child.DiscoveredTotal
				v.Scanning = v.Scanning || child.Scanning || child.Task.Total < 0
			}
			if v.Scanning {
				v.Task.Total = -1
			} else {
				v.Task.Total = v.DiscoveredTotal
			}
			if v.Task.Terminal() || v.Task.Status == storage.Failed {
				v.Scanning = false
			}
		}
		if v.Task.Status == storage.Completed {
			percent := 100.0
			v.Percent = &percent
		} else if v.Task.Total > 0 && !v.Scanning {
			percent := min(100.0, float64(v.Task.Bytes)/float64(v.Task.Total)*100)
			v.Percent = &percent
		}
		if v.Task.Status == storage.Finalizing || v.Task.Terminal() || v.Task.Status == storage.Failed {
			v.Rate = 0
		}
		if v.Rate > 0 && v.Task.Total >= v.Task.Bytes && !v.Scanning {
			eta := float64(v.Task.Total-v.Task.Bytes) / v.Rate
			v.ETASeconds = &eta
		}
	}
	for i := range result {
		aggregate(i)
	}
	return result
}
