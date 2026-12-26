package main

import (
	"context"
	"crypto/tls"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/viher3/gorat-server/config"
	"github.com/viher3/gorat-server/features/download"
	"github.com/viher3/gorat-server/features/filetransfer"
	"github.com/viher3/gorat-server/features/ping"
	"github.com/viher3/gorat-server/network"
	clientmodel "github.com/viher3/gorat-server/network/model"
	"github.com/viher3/gorat-server/network/socket"
	"github.com/viher3/gorat-server/panel"
	"github.com/viher3/gorat-server/shared/commandbus"
	"github.com/viher3/gorat-server/shared/logger"
	"github.com/viher3/gorat-server/shared/message"
	"github.com/viher3/gorat-server/storage"
)

func main() {
	appLog := logger.New("app")
	netLog := logger.New("network")
	panelLog := logger.New("panel")

	cfg := config.NewConfig()
	appLog.Info("starting gorat-server",
		"version", config.AppVersion,
		"address", cfg.GetFullServerAddress(),
		"mode", cfg.ServerMode,
		"panel", ":"+cfg.PanelPort,
		"auth", cfg.PanelToken != "",
		"db", cfg.DBPath,
		"tls", cfg.TLSCert != "",
	)

	// ── TLS ──────────────────────────────────────────────────
	var tlsCfg *tls.Config
	if cfg.TLSCert != "" && cfg.TLSKey != "" {
		cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			appLog.Error("failed to load TLS certificate", "error", err)
			os.Exit(1)
		}
		tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}}
		appLog.Info("TLS enabled", "cert", cfg.TLSCert)
	}

	// Graceful shutdown on SIGINT / SIGTERM.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// ── Persistence ──────────────────────────────────────────
	var store storage.Store
	if cfg.DBPath != "" {
		var err error
		store, err = storage.NewSQLiteStore(cfg.DBPath)
		if err != nil {
			appLog.Error("failed to open database", "error", err)
			os.Exit(1)
		}
		defer store.Close()
		appLog.Info("database opened", "path", cfg.DBPath)
	}

	// ── Core wiring ──────────────────────────────────────────
	bus := commandbus.New()
	router := message.NewRouter()
	clients := network.NewClients()

	ping.Register(bus, router, clients)

	// File transfer feature (requires persistence).
	var transferMgr *filetransfer.Manager
	if store != nil {
		ftLog := logger.New("filetransfer")
		transferMgr = filetransfer.Register(bus, router, clients, store, filetransfer.TransferConfig{
			TransferDir: cfg.TransferDir,
			MaxFileSize: cfg.MaxFileSize,
			ChunkSize:   cfg.ChunkSize,
		}, ftLog)
		transferMgr.StartTimeoutMonitor(ctx)
		appLog.Info("file transfer enabled", "dir", cfg.TransferDir)
	}

	// Restore previously-known clients from the DB (shown as offline
	// until they reconnect).
	if store != nil {
		known, err := store.ListKnownClients()
		if err != nil {
			appLog.Error("failed to load known clients", "error", err)
		} else {
			for _, rec := range known {
				c := clientmodel.NewClient(rec.ID, rec.Name, rec.PublicIP, rec.PrivateIP)
				c.Hostname = rec.Hostname
				c.OS = rec.OS
				c.LastSeen = rec.LastSeen
				c.IsConnected = false
				clients.AddClient(rec.ID, c)
			}
			appLog.Info("loaded known clients from DB", "count", len(known))
		}
	}

	// ── Panel hub ────────────────────────────────────────────
	hub := panel.NewHub(clients, panelLog, store)
	if transferMgr != nil {
		hub.SetTransferManager(transferMgr)
		transferMgr.SetBroadcaster(hub.Broadcast)
	}
	// Download feature.
	dlLog := logger.New("download")
	download.Register(bus, router, cfg.TransferDir, cfg.MaxFileSize, dlLog, hub.Broadcast)
	appLog.Info("download feature enabled", "dir", cfg.TransferDir)

	hub.StartHeartbeat(ctx, 30*time.Second)

	var wg sync.WaitGroup

	// TCP socket server (agents connect here).
	wg.Add(1)
	go func() {
		defer wg.Done()
		switch cfg.ServerMode {
		case "socket":
			if err := socket.StartServer(ctx, cfg.GetFullServerAddress(), netLog, bus, router, clients, hub, tlsCfg); err != nil {
				appLog.Error("socket server error", "error", err)
				stop()
			}
		default:
			appLog.Error("unknown server mode", "mode", cfg.ServerMode)
			stop()
		}
	}()

	// HTTP panel server (browsers connect here).
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := panel.StartServer(ctx, ":"+cfg.PanelPort, panelLog, clients, hub, cfg.PanelToken, store, cfg.PanelTLSCert, cfg.PanelTLSKey); err != nil {
			appLog.Error("panel server error", "error", err)
			stop()
		}
	}()

	wg.Wait()
	appLog.Info("all servers stopped — bye")
}
