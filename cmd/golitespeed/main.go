package main

import (
	"context"
	"flag"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"golitespeed/admin/api"
	"golitespeed/internal/cache"
	"golitespeed/internal/config"
	"golitespeed/internal/logging"
	"golitespeed/internal/lsapi"
	"golitespeed/internal/metrics"
	"golitespeed/internal/security"
	"golitespeed/internal/server"
	"golitespeed/internal/vhost"
)

func main() {
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(400)
	}
	cfgPath := flag.String("config", "configs/golitespeed.yaml", "Path to GoLiteSpeed YAML configuration")
	flag.Parse()

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		logger := logging.New("info", 100)
		logger.Slog.Warn("failed to load config file, using defaults", "path", *cfgPath, "error", err)
		cfg = config.Default()
	}

	logger := logging.New(cfg.Logging.Level, 250)
	collector := metrics.New()
	vhostMgr := vhost.NewManager(cfg.VHosts, cfg.PHP)
	cacheStore := cache.NewWithLimits(
		cfg.Cache.Enabled,
		time.Duration(cfg.Cache.TTLSeconds)*time.Second,
		cfg.Cache.BypassCookies,
		cfg.Cache.Directory,
		cache.ParseSize(cfg.Cache.MaxSize),
	)

	supervisor := lsapi.NewSupervisor(logger.Slog)
	workerLimits := make(map[string]int)
	if cfg.PHP.Enabled {
		for ver, pv := range cfg.PHP.Versions {
			if pv.Binary == "" {
				if pv.Children > 0 {
					workerLimits[pv.Socket] = pv.Children
				}
				continue
			}
			spec := lsapi.WorkerSpec{
				Name:        "php-" + ver,
				Binary:      pv.Binary,
				Socket:      pv.Socket,
				Children:    pv.Children,
				MaxIdleSecs: pv.MaxIdleSecs,
			}
			if err := supervisor.Ensure(spec); err != nil {
				logger.Slog.Warn("lsphp supervisor skipped", "version", ver, "error", err)
			} else {
				workerLimits[spec.Socket] = spec.WorkerCount()
			}
		}
		for _, vh := range cfg.VHosts {
			if vh.Enabled && (vh.MemoryMB > 0 || vh.CPUPercent > 0 || vh.PIDsMax > 0) {
				if err := security.ApplyTenantCgroup(vh.Domain, vh.MemoryMB, vh.CPUPercent, vh.PIDsMax); err != nil {
					logger.Slog.Warn("cgroup limits not applied", "domain", vh.Domain, "error", err)
				}
			}
		}
	}

	timeout := time.Duration(cfg.PHP.TimeoutSeconds) * time.Second
	phpBack := lsapi.NewClientWithSocketLimits(cfg.PHP.PoolSize, timeout, workerLimits)
	logger.Slog.Info("php backend initialized", "handler", "lsapi")

	webSrv := server.New(cfg, vhostMgr, phpBack, cacheStore, collector, logger)
	if err := webSrv.Start(); err != nil {
		logger.Slog.Error("failed to start web server", "error", err)
		os.Exit(1)
	}

	adminSrv := api.New(cfg, vhostMgr, cacheStore, collector, logger)
	if err := adminSrv.Start(); err != nil {
		logger.Slog.Error("failed to start admin server", "error", err)
		os.Exit(1)
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	<-sigCh

	logger.Slog.Info("shutting down GoLiteSpeed...")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_ = adminSrv.Shutdown(ctx)
	_ = webSrv.Shutdown(ctx)
	_ = phpBack.Close()
	supervisor.Stop()
}
