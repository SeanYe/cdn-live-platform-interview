package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/config"
	httpapi "github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/httpapi"
	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/observability"
	"github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository"
	sqliterepo "github.com/SeanYe/cdn-live-platform-interview/10-project-practice/project-01-node-control/internal/repository/sqlite"
)

func main() {
	if err := run(); err != nil {
		slog.Error("control service stopped", "error", err)
		os.Exit(1)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	repo, err := sqliterepo.Open(ctx, cfg.DatabasePath)
	if err != nil {
		return fmt.Errorf("open repository: %w", err)
	}
	defer func() {
		if closeErr := repo.Close(); closeErr != nil {
			slog.Error("close repository", "error", closeErr)
		}
	}()

	scannerCtx, stopScanner := context.WithCancel(ctx)
	defer stopScanner()
	go runLifecycleScanner(scannerCtx, repo, cfg)

	server := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: observability.NewHandler(repo, httpapi.New(repo, httpapi.Config{
			AgentTokens:          cfg.AgentTokens,
			AdminToken:           cfg.AdminToken,
			HeartbeatInterval:    cfg.HeartbeatInterval,
			OfflineAfter:         cfg.OfflineAfter,
			RecoveryWindow:       cfg.RecoveryWindow,
			RecoveryHeartbeatGap: cfg.RecoveryHeartbeatGap,
		})),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	serverErrors := make(chan error, 1)
	go func() {
		slog.Info("control service listening",
			"address", cfg.HTTPAddr,
			"database", cfg.DatabasePath,
			"suspect_after", cfg.SuspectAfter,
			"offline_after", cfg.OfflineAfter,
			"recovery_window", cfg.RecoveryWindow,
			"recovery_heartbeat_gap", cfg.RecoveryHeartbeatGap,
		)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrors <- err
		}
	}()

	select {
	case err := <-serverErrors:
		stopScanner()
		return fmt.Errorf("serve HTTP: %w", err)
	case <-ctx.Done():
		stopScanner()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		return nil
	}
}

func runLifecycleScanner(ctx context.Context, repo repository.Repository, cfg config.Config) {
	ticker := time.NewTicker(cfg.ScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			scanCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
			count, err := repo.ScanLifecycle(scanCtx, repository.ScanLifecycleParams{
				Now: now.UTC(),
				SuspectAfter: cfg.SuspectAfter,
				OfflineAfter: cfg.OfflineAfter,
				RecoveryHeartbeatGap: cfg.RecoveryHeartbeatGap,
				BatchSize: cfg.ScanBatchSize,
			})
			cancel()
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("node lifecycle scan failed", "error", err)
				}
				continue
			}
			if count > 0 {
				slog.Info("node lifecycle transitions applied", "count", count)
			}
		}
	}
}
