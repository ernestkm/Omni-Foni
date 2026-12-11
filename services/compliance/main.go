package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"omnifoni/observability"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// DefaultDatabases are the contexts that own a legal_holds table. They all live
// on the same Postgres server, so one DSN plus the database name is enough.
const DefaultDatabases = "identity,charging,billing,payments,fraud,sbc,notifications,reports_sched,mediation"

func main() {
	observability.SetupLogging("compliance")
	shutdown, err := observability.Init(context.Background(), "compliance")
	if err != nil {
		slog.Warn("tracing disabled", "err", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	dsn := env("COMPLIANCE_DSN", "postgres://postgres:dev-only@localhost:5432/postgres")
	databases := env("COMPLIANCE_DATABASES", DefaultDatabases)
	addr := env("COMPLIANCE_ADDR", ":50068")
	identityAddr := env("COMPLIANCE_IDENTITY_ADDR", "http://identity:50056")

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	stores := map[string]*pgxpool.Pool{}
	defer func() {
		for _, pool := range stores {
			pool.Close()
		}
	}()
	for _, name := range strings.Split(databases, ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		cfg, err := pgxpool.ParseConfig(dsn)
		if err != nil {
			slog.Error("database config", "database", name, "err", err)
			os.Exit(1)
		}
		cfg.ConnConfig.Database = name
		pool, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			slog.Error("database pool", "database", name, "err", err)
			os.Exit(1)
		}
		stores[name] = pool
	}
	if len(stores) == 0 {
		slog.Error("no hold databases configured")
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              addr,
		Handler:           observability.Middleware(NewHoldsHandler(stores, identityAddr)),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	slog.Info("compliance up", "addr", addr, "databases", databases, "identity", identityAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		slog.Error("http serve failed", "err", err)
		os.Exit(1)
	}
}
