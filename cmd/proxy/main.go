package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/iceyio/go-proxy-server/internal/admin"
	"github.com/iceyio/go-proxy-server/internal/config"
	"github.com/iceyio/go-proxy-server/internal/proxy"
)

func main() {
	configPath := flag.String("config", "config.yaml", "path to YAML configuration file")
	logFormat := flag.String("log-format", "text", "log format: text or json")
	flag.Parse()

	logger := newLogger(*logFormat)

	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("failed to load config", "path", *configPath, "err", err)
		os.Exit(1)
	}

	router, err := proxy.NewReloadableRouter(cfg, logger)
	if err != nil {
		logger.Error("failed to build router", "err", err)
		os.Exit(1)
	}

	var certStore *proxy.CertStore
	proxySrv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           router,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout.Duration,
		IdleTimeout:       cfg.IdleTimeout.Duration,
	}
	if cfg.TLS != nil {
		certStore, err = proxy.NewCertStore(cfg.TLS.CertFile, cfg.TLS.KeyFile)
		if err != nil {
			logger.Error("failed to load tls certificate", "err", err)
			os.Exit(1)
		}
		proxySrv.TLSConfig = certStore.TLSConfig()
	}

	var adminSrv *http.Server
	if cfg.AdminListen != "" {
		adminSrv = &http.Server{
			Addr:              cfg.AdminListen,
			Handler:           admin.NewHandler(router),
			ReadHeaderTimeout: cfg.ReadHeaderTimeout.Duration,
			IdleTimeout:       cfg.IdleTimeout.Duration,
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	sighupCh := make(chan os.Signal, 1)
	signal.Notify(sighupCh, syscall.SIGHUP)
	defer signal.Stop(sighupCh)

	errCh := make(chan error, 2)

	go func() {
		logger.Info("proxy server listening", "addr", proxySrv.Addr, "tls", certStore != nil)
		var serveErr error
		if certStore != nil {
			serveErr = proxySrv.ListenAndServeTLS("", "")
		} else {
			serveErr = proxySrv.ListenAndServe()
		}
		if serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
	}()

	if adminSrv != nil {
		go func() {
			logger.Info("admin server listening", "addr", adminSrv.Addr)
			if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errCh <- err
			}
		}()
	}

loop:
	for {
		select {
		case err := <-errCh:
			logger.Error("server error", "err", err)
			stop()
			break loop
		case <-sighupCh:
			reloadConfig(*configPath, cfg, router, certStore, logger)
		case <-ctx.Done():
			logger.Info("shutdown signal received")
			break loop
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var exitCode int
	if err := proxySrv.Shutdown(shutdownCtx); err != nil {
		logger.Error("proxy shutdown error", "err", err)
		exitCode = 1
	}
	if adminSrv != nil {
		if err := adminSrv.Shutdown(shutdownCtx); err != nil {
			logger.Error("admin shutdown error", "err", err)
			exitCode = 1
		}
	}
	router.Close()
	if exitCode != 0 {
		os.Exit(exitCode)
	}
	logger.Info("shutdown complete")
}

func reloadConfig(path string, activeCfg *config.Config, router *proxy.ReloadableRouter, certStore *proxy.CertStore, logger *slog.Logger) {
	newCfg, err := config.Load(path)
	if err != nil {
		logger.Error("config reload failed", "path", path, "err", err)
		return
	}
	if newCfg.Listen != activeCfg.Listen || newCfg.AdminListen != activeCfg.AdminListen || (newCfg.TLS != nil) != (activeCfg.TLS != nil) {
		logger.Warn("listener or tls mode change requires restart",
			"listen", newCfg.Listen,
			"admin_listen", newCfg.AdminListen,
			"tls_enabled", newCfg.TLS != nil,
		)
	}
	if certStore != nil && newCfg.TLS != nil {
		if err := certStore.Reload(newCfg.TLS.CertFile, newCfg.TLS.KeyFile); err != nil {
			logger.Error("tls certificate reload failed", "err", err)
			return
		}
	}
	if err := router.Reload(newCfg); err != nil {
		logger.Error("router reload failed", "err", err)
		return
	}
	logger.Info("config reloaded", "routes", len(newCfg.Routes))
}

func newLogger(format string) *slog.Logger {
	if format == "json" {
		return slog.New(slog.NewJSONHandler(os.Stdout, nil))
	}
	return slog.New(slog.NewTextHandler(os.Stdout, nil))
}
