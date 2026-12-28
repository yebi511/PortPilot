package transfers

import (
	"testing"
	"time"

	"github.com/yebi511/PortPilot/internal/storage"
)

func TestProgressViews(t *testing.T) {
	now := time.Now()
	q := &Queue{progress: make(map[string]progressSample)}
	q.beginProgress("a", 0, now)
	q.beginProgress("b", 100, now)
	q.recordProgress("a", 500, now.Add(time.Second))
	q.recordProgress("b", 200, now.Add(time.Second))
	tasks := []storage.TransferTask{
		{ID: "root", Kind: "directory", Status: storage.Scanning, ScanComplete: true, Total: -1},
		{ID: "a", ParentID: "root", Kind: "file", Status: storage.Running, Total: 1000},
		{ID: "b", ParentID: "root", Kind: "file", Status: storage.Running, Total: 1000, Bytes: 100},
		{ID: "scan", ParentID: "root", Kind: "directory", Status: storage.Scanning, Total: -1},
		{ID: "complete", Kind: "file", Status: storage.Completed, Total: 10, Bytes: 10},
	}
	results := views(tasks, q.progress, now.Add(time.Second))
	if results[1].Rate != 500 || results[2].Rate != 100 || *results[1].ETASeconds != 1 || *results[2].ETASeconds != 8 {
		t.Fatalf("independent rates and ETAs: %+v", results)
	}
	if !results[0].Scanning || results[0].Percent != nil || results[0].Task.Bytes != 700 || results[0].DiscoveredTotal != 2000 {
		t.Fatalf("scanning directory progress: %+v", results[0])
	}
	if *results[4].Percent != 100 || results[4].Rate != 0 {
		t.Fatalf("completed progress: %+v", results[4])
	}
	tasks[3].ScanComplete = true
	tasks[3].Status = storage.Completed
	tasks[3].Total = 0
	results = views(tasks, q.progress, now.Add(time.Second))
	if results[0].Scanning || *results[0].Percent != 35 || results[0].Rate != 600 {
		t.Fatalf("known directory aggregation: %+v", results[0])
	}
}

func TestProgressRateHandlesSlowAcknowledgements(t *testing.T) {
	now := time.Now()
	q := &Queue{progress: make(map[string]progressSample)}
	q.beginProgress("slow", 0, now)
	q.recordProgress("slow", 1<<20, now.Add(4*time.Second))
	task := storage.TransferTask{ID: "slow", Kind: "file", Status: storage.Running, Total: 4 << 20}
	const rate = 256 << 10

	view := views([]storage.TransferTask{task}, q.progress, now.Add(7*time.Second))[0]
	if view.Rate != rate || view.ETASeconds == nil || *view.ETASeconds != 12 {
		t.Fatalf("rate disappeared between slow writes: %+v", view)
	}
	view = views([]storage.TransferTask{task}, q.progress, now.Add(10*time.Second))[0]
	if view.Rate != rate {
		t.Fatalf("rate disappeared during a slightly longer write: %+v", view)
	}
	view = views([]storage.TransferTask{task}, q.progress, now.Add(13*time.Second))[0]
	if view.Rate != 0 || view.ETASeconds != nil {
		t.Fatalf("stale rate remained after a long pause: %+v", view)
	}
	q.recordProgress("slow", 2<<20, now.Add(14*time.Second))
	view = views([]storage.TransferTask{task}, q.progress, now.Add(15*time.Second))[0]
	if view.Rate <= 0 || view.ETASeconds == nil {
		t.Fatalf("rate did not recover after resuming: %+v", view)
	}
	task.Status = storage.Finalizing
	view = views([]storage.TransferTask{task}, q.progress, now.Add(15*time.Second))[0]
	if view.Rate != 0 || view.ETASeconds != nil {
		t.Fatalf("rate remained during finalization: %+v", view)
	}
}
