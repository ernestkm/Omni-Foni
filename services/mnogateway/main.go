package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/reflection"

	pb "omnifoni/mnogateway/gen/mnogatewaypb"
	"omnifoni/observability"
)

func env(key, def string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return def
}

func envInt(key string, def int) int {
	value := os.Getenv(key)
	if value == "" {
		return def
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 {
		slog.Error("invalid integer env", "key", key, "value", value)
		os.Exit(1)
	}
	return n
}

func envDuration(key string, def time.Duration) time.Duration {
	value := os.Getenv(key)
	if value == "" {
		return def
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		slog.Error("invalid duration env", "key", key, "value", value)
		os.Exit(1)
	}
	return d
}

func main() {
	observability.SetupLogging("mnogateway")
	shutdown, err := observability.Init(context.Background(), "mnogateway")
	if err != nil {
		slog.Warn("tracing disabled", "err", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	dsn := env("MNOGATEWAY_DSN", "postgres://postgres:dev-only@postgres:5432/mnogateway")
	addr := env("MNOGATEWAY_ADDR", ":50072")
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		slog.Error("db pool", "err", err)
		os.Exit(1)
	}
	defer pool.Close()
	if err := Migrate(ctx, pool); err != nil {
		slog.Error("migrate", "err", err)
		os.Exit(1)
	}
	registry, err := loadRegistry(ctx, pool)
	if err != nil {
		slog.Error("load mno adapters", "err", err)
		os.Exit(1)
	}
	fnoRegistry, err := loadFNORegistry(ctx, pool)
	if err != nil {
		slog.Error("load fno adapters", "err", err)
		os.Exit(1)
	}
	breakers := newBreakerSet()
	cfg := WorkerConfig{
		Interval:         envDuration("MNOGATEWAY_WORKER_INTERVAL", time.Second),
		Batch:            envInt("MNOGATEWAY_WORKER_BATCH", 20),
		MaxAttempts:      envInt("MNOGATEWAY_MAX_ATTEMPTS", 5),
		BackoffBase:      envDuration("MNOGATEWAY_BACKOFF_BASE", 2*time.Second),
		BackoffMax:       envDuration("MNOGATEWAY_BACKOFF_MAX", 5*time.Minute),
		BreakerThreshold: envInt("MNOGATEWAY_BREAKER_THRESHOLD", 5),
		BreakerOpen:      envDuration("MNOGATEWAY_BREAKER_OPEN", 30*time.Second),
	}
	go newWorker(pool, cfg, registry, breakers).run(ctx)
	go newFNOWorker(pool, cfg, fnoRegistry, breakers).run(ctx)

	if httpAddr := os.Getenv("MNOGATEWAY_HTTP_ADDR"); httpAddr != "" {
		identityAddr := env("MNOGATEWAY_IDENTITY_ADDR", "http://identity:50056")
		go func() {
			httpSrv := &http.Server{Addr: httpAddr, Handler: observability.Middleware(
				NewHTTPHandler(pool, registry, fnoRegistry, breakers, identityAddr))}
			slog.Info("mnogateway http up", "addr", httpAddr, "identity", identityAddr)
			if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("mnogateway http failed", "err", err)
			}
		}()
	}

	listener, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("listen", "addr", addr, "err", err)
		os.Exit(1)
	}
	server := grpc.NewServer(observability.ServerOptions()...)
	pb.RegisterMNOGatewayServer(server, &gatewayServer{pool: pool, registry: registry, fno: fnoRegistry, breakers: breakers})
	reflection.Register(server)
	go func() {
		<-ctx.Done()
		server.GracefulStop()
	}()
	slog.Info("mnogateway up", "addr", addr)
	if err := server.Serve(listener); err != nil {
		slog.Error("serve failed", "err", err)
		os.Exit(1)
	}
}
