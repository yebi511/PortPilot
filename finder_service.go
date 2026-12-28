package main

import (
	"context"
	"errors"
	"fmt"
	"path"
	"time"

	"github.com/yebi511/PortPilot/internal/filesystem"
	"github.com/yebi511/PortPilot/internal/macos/filepromise"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

type FinderDropResult struct {
	Count int    `json:"count"`
	Error string `json:"error"`
}

type FinderExportEvent struct {
	Token   string `json:"token"`
	State   string `json:"state"`
	Message string `json:"message"`
}

func (s *TransferService) finderDrop(ctx context.Context, attributes map[string]string, paths []string) FinderDropResult {
	tasks, err := s.Enqueue(ctx, attributes["data-pp-connection"], transfers.Request{
		Direction: storage.Upload, Sources: paths, TargetDirectory: attributes["data-pp-target"],
	})
	if err != nil {
		return FinderDropResult{Error: err.Error()}
	}
	return FinderDropResult{Count: len(tasks)}
}

// ArmFinderExport captures the authenticated route before the native drag.
// Only Finder's asynchronous write callback creates a download task.
func (s *TransferService) ArmFinderExport(ctx context.Context, connectionID string, entries []filesystem.Entry, bounds filepromise.Bounds, token string) error {
	if err := s.ready(); err != nil {
		return err
	}
	if s.window == nil || s.lifetime == nil {
		return errors.New("Finder 拖出服务不可用")
	}
	if len(entries) == 0 || bounds.Width <= 0 || bounds.Height <= 0 {
		return errors.New("请选择需要拖出的远程文件或目录")
	}
	route, secrets, fingerprints, err := s.manager.Snapshot(connectionID)
	if err != nil {
		return err
	}
	defer clear(secrets)
	items := make([]filepromise.Item, 0, len(entries))
	for _, entry := range entries {
		if !path.IsAbs(entry.Path) || path.Clean(entry.Path) == "/" || path.Base(entry.Path) != entry.Name {
			return errors.New("无效的远程拖出路径")
		}
		kind := "public.data"
		switch entry.Kind {
		case "directory":
			kind = "public.directory"
		case "file":
		default:
			return fmt.Errorf("无法拖出不支持的条目：%s", entry.Name)
		}
		source := entry.Path
		items = append(items, filepromise.Item{
			Name: entry.Name, FileType: kind,
			Write: func(destination string) error {
				err := s.deliverPromise(s.lifetime, route, fingerprints, source, destination, token)
				if err != nil {
					s.emitFinderExport(FinderExportEvent{Token: token, State: "failed", Message: fmt.Sprintf("%s：%v", path.Base(source), err)})
				}
				return err
			},
		})
	}
	s.scheduler.RememberSecrets(route, secrets)
	return filepromise.ArmMany(s.window.NativeWindow(), items, bounds, func(state filepromise.DragState) {
		go s.emitFinderExport(FinderExportEvent{Token: token, State: string(state)})
	})
}

func (s *TransferService) CancelFinderExport() {
	if s.window != nil {
		filepromise.Cancel(s.window.NativeWindow())
	}
}

func (s *TransferService) emitFinderExport(event FinderExportEvent) {
	if s.exportEvent != nil {
		s.exportEvent(event)
	}
}

func (s *TransferService) deliverPromise(ctx context.Context, route []storage.ServerProfile, fingerprints []string, source, destination, token string) error {
	task, err := s.queue.EnqueuePromise(ctx, route, fingerprints, source, destination)
	if err != nil {
		return err
	}
	s.scheduler.Notify()
	s.emitFinderExport(FinderExportEvent{Token: token, State: "queued"})
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	for {
		task, err = s.queue.Task(ctx, task.ID)
		if err != nil {
			return err
		}
		switch task.Status {
		case storage.Completed:
			if task.Target != path.Clean(destination) {
				return errors.New("下载已保存到另一名称，未能交付 Finder 请求的路径")
			}
			s.emitFinderExport(FinderExportEvent{Token: token, State: "completed", Message: path.Base(destination)})
			return nil
		case storage.Failed, storage.Canceled, storage.Skipped:
			return fmt.Errorf("文件承诺未完成：%s", task.Error)
		}
		select {
		case <-ctx.Done():
			return errors.New("应用已退出，Finder 文件承诺未完成；传输记录已保留")
		case <-ticker.C:
		}
	}
}
