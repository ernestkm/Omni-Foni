package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/reflection"

	fraudpb "omnifoni/fraud/gen/fraudpb"
	"omnifoni/observability"
	"omnifoni/retention"
	sbcpb "omnifoni/sbc/gen/sbcpb"
)

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func main() {
	observability.SetupLogging("sbc")
	shutdown, err := observability.Init(context.Background(), "sbc")
	if err != nil {
		slog.Warn("tracing disabled", "err", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	dsn := env("SBC_DSN", "postgres://postgres:dev-only@postgres:5432/sbc")
	addr := env("SBC_ADDR", ":50058")
	reflectFlag := env("SBC_REFLECTION", "") == "1"

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		slog.Error("db pool", "err", err)
		os.Exit(1)
	}
	if err := Migrate(ctx, pool); err != nil {
		slog.Error("migrate", "err", err)
		os.Exit(1)
	}

	retentionOpts, err := retention.ParseOptions(os.Getenv)
	if err != nil {
		slog.Error("retention options", "err", err)
		os.Exit(1)
	}
	if retentionOpts.Interval > 0 {
		go RunRetentionTicker(ctx, pool, retentionOpts)
	}

	// Admin-only HTTP facade for the operator console (gRPC stays the call
	// path). Empty SBC_HTTP_ADDR disables it.
	if httpAddr := os.Getenv("SBC_HTTP_ADDR"); httpAddr != "" {
		identityAddr := env("SBC_IDENTITY_ADDR", "http://identity:50056")
		go func() {
			srv := &http.Server{Addr: httpAddr, Handler: observability.Middleware(NewHTTPHandler(pool, identityAddr))}
			slog.Info("sbc http up", "addr", httpAddr, "identity", identityAddr)
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("sbc http failed", "err", err)
			}
		}()
	}

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("listen", "err", err)
		os.Exit(1)
	}
	var fraudChecker []FraudChecker
	if fraudAddr := os.Getenv("SBC_FRAUD_ADDR"); fraudAddr != "" {
		fraudConn, err := grpc.NewClient(fraudAddr,
			append([]grpc.DialOption{grpc.WithTransportCredentials(insecure.NewCredentials())},
				observability.ClientOptions()...)...)
		if err != nil {
			slog.Error("fraud dial", "err", err)
			os.Exit(1)
		}
		defer fraudConn.Close()
		fraudChecker = append(fraudChecker, fraudClient{c: fraudpb.NewFraudClient(fraudConn)})
	}

	g := grpc.NewServer(observability.ServerOptions()...)
	sbcpb.RegisterSbcServer(g, NewSBCServer(pool, fraudChecker...))
	if reflectFlag {
		reflection.Register(g)
	}
	slog.Info("sbc up", "addr", addr)
	if err := g.Serve(lis); err != nil {
		slog.Error("serve failed", "err", err)
		os.Exit(1)
	}
}
