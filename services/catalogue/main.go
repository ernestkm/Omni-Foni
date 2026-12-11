package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/reflection"

	pb "omnifoni/catalogue/gen/cataloguepb"
	mnogatewaypb "omnifoni/mnogateway/gen/mnogatewaypb"
	"omnifoni/observability"
)

func main() {
	observability.SetupLogging("catalogue")
	shutdown, err := observability.Init(context.Background(), "catalogue")
	if err != nil {
		slog.Warn("tracing disabled", "err", err)
	}
	defer func() { _ = shutdown(context.Background()) }()

	dsn := os.Getenv("CATALOGUE_DSN")
	if dsn == "" {
		// ponytail: dev default; production composes the DSN from secrets
		dsn = "postgres://postgres:dev-only@localhost:5432/catalogue"
	}
	addr := os.Getenv("CATALOGUE_ADDR")
	if addr == "" {
		addr = ":50053"
	}

	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		slog.Error("db pool", "err", err)
		os.Exit(1)
	}
	if err := Migrate(ctx, pool); err != nil {
		slog.Error("migrate", "err", err)
		os.Exit(1)
	}

	// Opt-in background provisioning: acknowledged orders are provisioned
	// oldest first and failed orders are retried under a bounded cap. A zero
	// interval (the default) keeps on-demand behaviour.
	workerOpts, err := orderWorkerOptions(os.Getenv)
	if err != nil {
		slog.Error("order worker options", "err", err)
		os.Exit(1)
	}
	if workerOpts.Interval > 0 {
		go RunOrderWorker(ctx, pool, workerOpts)
		slog.Info("catalogue order worker up", "interval", workerOpts.Interval, "batch", workerOpts.Batch,
			"max_attempts", workerOpts.MaxAttempts, "retry_after", workerOpts.RetryAfter)
	}

	// Opt-in background SLA evaluation: records one breach event per ticket
	// and kind instead of only computing the status on read.
	slaEvery, err := slaInterval(os.Getenv)
	if err != nil {
		slog.Error("sla scheduler options", "err", err)
		os.Exit(1)
	}
	if slaEvery > 0 {
		go RunSLAScheduler(ctx, pool, slaEvery)
		slog.Info("catalogue sla scheduler up", "interval", slaEvery)
	}

	// Opt-in TMF event delivery to subscriber callbacks.
	deliveryOpts, err := eventDeliveryOptions(os.Getenv)
	if err != nil {
		slog.Error("event delivery options", "err", err)
		os.Exit(1)
	}
	if deliveryOpts.Interval > 0 {
		go RunEventDelivery(ctx, pool, deliveryOpts)
		slog.Info("catalogue event delivery up",
			"interval", deliveryOpts.Interval, "batch", deliveryOpts.Batch, "max_attempts", deliveryOpts.MaxAttempts)
	}

	// Admin-only HTTP facade for the operator console (gRPC stays the API for
	// Charging). Empty CATALOGUE_HTTP_ADDR disables it.
	if httpAddr := os.Getenv("CATALOGUE_HTTP_ADDR"); httpAddr != "" {
		identityAddr := os.Getenv("CATALOGUE_IDENTITY_ADDR")
		if identityAddr == "" {
			identityAddr = "http://identity:50056"
		}
		mnoAddr := os.Getenv("MNOGATEWAY_ADDR")
		if mnoAddr == "" {
			mnoAddr = "mnogateway:50072"
		}
		mnoConn, err := grpc.NewClient(mnoAddr, append([]grpc.DialOption{
			grpc.WithTransportCredentials(insecure.NewCredentials()),
		}, observability.ClientOptions()...)...)
		if err != nil {
			slog.Error("mno gateway client", "err", err)
			os.Exit(1)
		}
		mnoClient := mnogatewaypb.NewMNOGatewayClient(mnoConn)
		go func() {
			srv := &http.Server{Addr: httpAddr, Handler: observability.Middleware(
				NewHTTPHandler(pool, identityAddr, WithMNOGateway(mnoClient)))}
			slog.Info("catalogue http up", "addr", httpAddr, "identity", identityAddr, "mnogateway", mnoAddr)
			if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
				slog.Error("catalogue http failed", "err", err)
			}
		}()
	}

	lis, err := net.Listen("tcp", addr)
	if err != nil {
		slog.Error("listen failed", "err", err)
		os.Exit(1)
	}
	srv := grpc.NewServer(observability.ServerOptions()...)
	pb.RegisterCatalogueServer(srv, NewServer(pool))
	if os.Getenv("CATALOGUE_REFLECTION") == "1" {
		reflection.Register(srv)
	}
	slog.Info("catalogue up", "addr", addr)
	if err := srv.Serve(lis); err != nil {
		slog.Error("serve failed", "err", err)
		os.Exit(1)
	}
}
