package transfers

import (
	"context"
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/yebi511/PortPilot/internal/storage"
)

type Queue struct {
	store      *storage.Store
	conflictMu sync.Mutex
	batchRules map[string]batchRules
	progressMu sync.Mutex
	progress   map[string]progressSample
	previews   map[string]*directoryPreview
}

type Request struct {
	Direction       storage.TransferDirection `json:"direction"`
	Sources         []string                  `json:"sources"`
	TargetDirectory string                    `json:"targetDirectory"`
}

func NewQueue(store *storage.Store) *Queue {
	return &Queue{store: store, batchRules: make(map[string]batchRules), progress: make(map[string]progressSample), previews: make(map[string]*directoryPreview)}
}

func (q *Queue) Snapshot(ctx context.Context) ([]storage.TransferTask, error) {
	return q.store.Transfers(ctx)
}

func (q *Queue) routeSnapshot(ctx context.Context, profiles []storage.ServerProfile) ([]storage.TransferHop, error) {
	if len(profiles) == 0 {
		return nil, errors.New("传输服务器路径为空")
	}
	route := make([]storage.TransferHop, 0, len(profiles))
	for _, profile := range profiles {
		key, err := q.store.TrustedKey(ctx, strings.ToLower(strings.TrimSuffix(profile.Host, ".")), profile.Port)
		if err != nil {
			return nil, err
		}
		if key == nil {
			return nil, errors.New("请先确认各级服务器的 SSH 主机密钥")
		}
		route = append(route, storage.TransferHop{Profile: profile, Fingerprint: key.Fingerprint})
	}
	return route, nil
}

// Enqueue durably records every requested source and exact destination before
// the scheduler can open any source or destination file.
func (q *Queue) Enqueue(ctx context.Context, profiles []storage.ServerProfile, request Request) ([]storage.TransferTask, error) {
	return q.EnqueueVerified(ctx, profiles, nil, request)
}

func (q *Queue) EnqueueVerified(ctx context.Context, profiles []storage.ServerProfile, expected []string, request Request) ([]storage.TransferTask, error) {
	return q.enqueue(ctx, profiles, expected, request, "")
}

// EnqueuePromise records Finder's exact destination, including a name
// disambiguated by the receiving application.
func (q *Queue) EnqueuePromise(ctx context.Context, profiles []storage.ServerProfile, expected []string, source, destination string) (storage.TransferTask, error) {
	if !path.IsAbs(destination) || path.Clean(destination) == "/" {
		return storage.TransferTask{}, errors.New("Finder 目标路径无效")
	}
	tasks, err := q.enqueue(ctx, profiles, expected, Request{Direction: storage.Download, Sources: []string{source}, TargetDirectory: path.Dir(destination)}, path.Clean(destination))
	if err != nil {
		return storage.TransferTask{}, err
	}
	return tasks[0], nil
}

func (q *Queue) Task(ctx context.Context, id string) (storage.TransferTask, error) {
	return q.store.Transfer(ctx, id)
}

func (q *Queue) enqueue(ctx context.Context, profiles []storage.ServerProfile, expected []string, request Request, exactTarget string) ([]storage.TransferTask, error) {
	if request.Direction != storage.Upload && request.Direction != storage.Download {
		return nil, errors.New("无效的传输方向")
	}
	if !path.IsAbs(request.TargetDirectory) || len(request.Sources) == 0 {
		return nil, errors.New("请选择传输源和绝对目标目录")
	}
	route, err := q.routeSnapshot(ctx, profiles)
	if err != nil {
		return nil, err
	}
	if expected != nil {
		if len(expected) != len(route) {
			return nil, errors.New("SSH 路径身份不完整")
		}
		for index, hop := range route {
			if hop.Fingerprint != expected[index] {
				return nil, errors.New("浏览器连接的服务器身份已变化，请重新连接后传输")
			}
		}
	}
	tasks := make([]storage.TransferTask, 0, len(request.Sources))
	batchID := uuid.NewString()
	for _, source := range request.Sources {
		if !path.IsAbs(source) || path.Clean(source) == "/" {
			return nil, errors.New("请选择文件或目录的绝对路径")
		}
		source = path.Clean(source)
		target := path.Join(request.TargetDirectory, path.Base(source))
		if exactTarget != "" {
			target = exactTarget
		}
		task := newTask(request.Direction, source, target, route, "")
		task.BatchID = batchID
		tasks = append(tasks, task)
	}
	if err := q.store.CreateTransfers(ctx, tasks); err != nil {
		return nil, err
	}
	return tasks, nil
}

func newTask(direction storage.TransferDirection, source, target string, route []storage.TransferHop, parent string) storage.TransferTask {
	now := time.Now().UTC()
	return storage.TransferTask{ID: uuid.NewString(), ParentID: parent, Direction: direction, Name: path.Base(source), Source: source,
		Target: target, OriginalTarget: target, Route: route, Status: storage.Queued, Total: -1, Revision: 1, CreatedAt: now, UpdatedAt: now}
}
