//go:build darwin && cgo

package main

import (
	"embed"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/yebi511/PortPilot/internal/macos/filepromise"
)

//go:embed assets
var assets embed.FS

type ProbeService struct {
	window *application.WebviewWindow
	app    *application.App
}

func (s *ProbeService) Arm(kind string) error {
	if s.window == nil {
		return errors.New("probe window is not ready")
	}
	name, fileType := "portpilot-promised.txt", "public.utf8-plain-text"
	if kind == "folder" {
		name, fileType = "portpilot-promised-folder", "public.directory"
	}
	return filepromise.Arm(s.window.NativeWindow(), name, fileType, func(destination string) error {
		time.Sleep(300 * time.Millisecond) // Simulate an asynchronous SFTP download.
		var err error
		switch kind {
		case "failure":
			err = errors.New("Intentional test transfer failure")
		case "folder":
			if err = os.Mkdir(destination, 0755); err == nil {
				err = writeTestFile(filepath.Join(destination, "result.txt"))
			}
		default:
			err = writeTestFile(destination)
		}
		if err != nil {
			s.app.Event.Emit("probe:result", err.Error())
		} else {
			s.app.Event.Emit("probe:result", "Delivered "+filepath.Base(destination))
		}
		return err
	}, func(state filepromise.DragState) {
		go s.app.Event.Emit("probe:drag-state", string(state))
	})
}

func writeTestFile(destination string) error {
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString("PortPilot asynchronous file promise verification\n")
	return errors.Join(writeErr, file.Close())
}

func main() {
	service := &ProbeService{}
	app := application.New(application.Options{
		Name: "PortPilot Drag Probe",
		Mac:  application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
		Assets: application.AssetOptions{
			Handler: application.BundledAssetFileServer(assets),
		},
		Services: []application.Service{application.NewService(service)},
	})
	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:          "PortPilot Drag Probe",
		Width:          440,
		Height:         420,
		EnableFileDrop: true,
	})
	service.window, service.app = window, app
	window.OnWindowEvent(events.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		app.Event.Emit("probe:dropped", event.Context().DroppedFiles())
	})
	if err := app.Run(); err != nil {
		log.Fatal(err)
	}
}
