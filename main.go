package main

import (
	"context"
	"embed"
	"log"
	"os"
	"sync"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/yebi511/PortPilot/internal/connections"
	"github.com/yebi511/PortPilot/internal/credentials"
	"github.com/yebi511/PortPilot/internal/macos/network"
	"github.com/yebi511/PortPilot/internal/macos/power"
	"github.com/yebi511/PortPilot/internal/profiles"
	"github.com/yebi511/PortPilot/internal/storage"
	"github.com/yebi511/PortPilot/internal/transfers"
)

//go:embed all:frontend/dist
var assets embed.FS

func init() {
	application.RegisterEvent[ApplicationInfo]("application:ready")
	application.RegisterEvent[TransferSnapshot]("transfers:snapshot")
	application.RegisterEvent[FinderDropResult]("finder:drop")
	application.RegisterEvent[FinderExportEvent]("finder:export")
}

func main() {
	store, storeErr := openApplicationStore(context.Background())
	servers := &ServerService{initErr: storeErr}
	files := &FileService{initErr: storeErr}
	transferService := &TransferService{initErr: storeErr}
	var scheduler *transfers.Scheduler
	var monitor *network.Monitor
	var observer *power.Observer
	var shutdownOnce sync.Once
	shutdown := func() {
		shutdownOnce.Do(func() {
			transferService.stop()
			if observer != nil {
				observer.Close()
			}
			if monitor != nil {
				monitor.Close()
			}
			if scheduler != nil {
				scheduler.Close()
			}
			if files.manager != nil {
				files.manager.Close()
			}
			if store != nil {
				_ = store.Close()
			}
		})
	}
	defer shutdown()
	if storeErr == nil {
		keychain := credentials.Default()
		servers.profiles = profiles.NewService(store, keychain)
		files.profiles = servers.profiles
		files.trust = connections.NewTrustService(store)
		connector := connections.NewConnector(files.trust, keychain)
		pool := connections.NewPool(connector, 2*time.Minute)
		servers.pool = pool
		files.manager = connections.NewManager(pool)
		queue := transfers.NewQueue(store)
		var err error
		scheduler, err = transfers.NewScheduler(context.Background(), queue, pool, queue.Run)
		transferService.queue = queue
		transferService.scheduler = scheduler
		transferService.manager = files.manager
		transferService.trust = files.trust
		transferService.initErr = err
		if err != nil {
			log.Printf("Transfer scheduler initialization: %v", err)
		} else {
			monitor, err = network.Start(scheduler.SetNetworkAvailable)
			if err != nil {
				log.Printf("Network monitor initialization: %v", err)
			}
		}
		observer, err = power.Start(func(sleeping bool) {
			if scheduler != nil {
				scheduler.SetSleeping(sleeping)
			} else if sleeping {
				pool.Suspend()
			} else {
				pool.Resume()
			}
		})
		if err != nil {
			log.Printf("Power observer initialization: %v", err)
		}
		go func() {
			if err := servers.profiles.CleanupPending(context.Background()); err != nil {
				log.Printf("Pending credential cleanup: %v", err)
			}
		}()
	}
	var app *application.App
	transferService.emit = func(snapshot TransferSnapshot) { app.Event.Emit("transfers:snapshot", snapshot) }
	service := &AppService{
		emitReady: func(info ApplicationInfo) {
			app.Event.Emit("application:ready", info)
		},
	}
	app = application.New(application.Options{
		Name:        "PortPilot",
		Description: "SFTP client for macOS",
		OnShutdown:  shutdown,
		Services: []application.Service{
			application.NewService(service),
			application.NewService(servers),
			application.NewService(files),
			application.NewService(transferService),
		},
		Assets: application.AssetOptions{
			Handler: application.AssetFileServerFS(assets),
		},
		Mac: application.MacOptions{
			ApplicationShouldTerminateAfterLastWindowClosed: true,
		},
	})

	window := app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title:          "PortPilot",
		Width:          1100,
		Height:         720,
		MinWidth:       720,
		MinHeight:      480,
		URL:            "/",
		EnableFileDrop: true,
	})
	transferService.window = window
	transferService.exportEvent = func(event FinderExportEvent) { app.Event.Emit("finder:export", event) }
	window.OnWindowEvent(events.Common.WindowFilesDropped, func(event *application.WindowEvent) {
		details := event.Context().DropTargetDetails()
		if details == nil || details.Attributes["data-pp-connection"] == "" || details.Attributes["data-pp-target"] == "" {
			return
		}
		result := transferService.finderDrop(context.Background(), details.Attributes, event.Context().DroppedFiles())
		app.Event.Emit("finder:drop", result)
	})

	if err := app.Run(); err != nil {
		shutdown()
		log.Fatal(err)
	}
}

func openApplicationStore(ctx context.Context) (*storage.Store, error) {
	if path := os.Getenv("PORTPILOT_DB_PATH"); path != "" {
		return storage.Open(ctx, path)
	}
	return storage.OpenDefault(ctx)
}
