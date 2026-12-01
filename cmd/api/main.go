package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"backend-assesment/internal/database"
	"backend-assesment/internal/handler"
	"backend-assesment/internal/repository"
	"backend-assesment/internal/service"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)

	port := getEnv("PORT", "8080")
	dsn := getEnv("DATABASE_URL", "postgres://app_user:app_password@localhost:5432/article_db?sslmode=disable")
	redisAddr := getEnv("REDIS_ADDR", "localhost:6379")
	redisPass := getEnv("REDIS_PASSWORD", "")
	redisDB, _ := strconv.Atoi(getEnv("REDIS_DB", "0"))

	rootCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pgPool, err := database.NewPostgresPool(rootCtx, dsn)
	if err != nil {
		slog.Error("failed to initialize postgres pool", "error", err)
		os.Exit(1)
	}
	defer pgPool.Close()

	rdb, err := database.NewRedisClient(rootCtx, redisAddr, redisPass, redisDB)
	if err != nil {
		slog.Error("failed to initialize redis client", "error", err)
		os.Exit(1)
	}
	defer func() { _ = rdb.Close() }()

	articleRepo := repository.NewArticleRepository(pgPool)
	articleSvc := service.NewArticleService(articleRepo, rdb)
	articleHandler := handler.NewArticleHandler(articleSvc)

	mux := http.NewServeMux()
	articleHandler.RegisterRoutes(mux)

	srv := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	serverErr := make(chan error, 1)
	go func() {
		slog.Info("starting article service", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- err
		}
	}()

	select {
	case err := <-serverErr:
		slog.Error("http server error", "error", err)
		os.Exit(1)
	case <-rootCtx.Done():
		slog.Info("shutdown signal received, draining active connections...")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful shutdown failed", "error", err)
		os.Exit(1)
	}

	slog.Info("article service stopped cleanly")
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}