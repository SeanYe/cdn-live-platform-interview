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

	server := &http.Server{
		Addr: cfg.HTTPAddr,
		Handler: httpapi.New(repo, httpapi.Config{
			AgentTokens:       cfg.AgentTokens,
			AdminToken:        cfg.AdminToken,
			HeartbeatInterval: cfg.HeartbeatInterval,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	serverErrors := make(chan error, 1)
	go func() {
		slog.Info("control service listening", "address", cfg.HTTPAddr, "database", cfg.DatabasePath)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErrors <- err
		}
	}()

	select {
	case err := <-serverErrors:
		return fmt.Errorf("serve HTTP: %w", err)
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			_ = server.Close()
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		return nil
	}
}
