// Command payments-api receives payments, stores them and queues them for authorization.
//
// Usage:
//
//	payments-api           serve requests
//	payments-api migrate   apply pending database migrations and exit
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

	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/exaring/otelpgx"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"golang.org/x/sync/errgroup"

	settings "github.com/IsabelaaTeixeira/atalaia-payments-api/internal/config"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/httpapi"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/outbox"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/queue"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/telemetry"
)

const (
	service         = "payments-api"
	shutdownTimeout = 20 * time.Second
	flushTimeout    = 5 * time.Second

	databaseTimeout   = 30 * time.Second // how long a migration waits for the database
	pendingAgeTimeout = 2 * time.Second  // a slow database must not delay the other metrics
)

// version is replaced at build time with the commit.
var version = "dev"

func main() {
	logger := telemetry.NewLogger(os.Stdout, service)
	if err := run(logger); err != nil {
		logger.Error("stopped", "error", err)
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	cfg, err := settings.Load(os.Getenv)
	if err != nil {
		return err
	}
	flush, err := telemetry.Setup(ctx, service, version)
	if err != nil {
		return err
	}
	defer func() {
		// ctx is already cancelled here, so the last spans need a fresh one.
		ctx, cancel := context.WithTimeout(context.Background(), flushTimeout)
		defer cancel()
		if err := flush(ctx); err != nil {
			logger.Warn("telemetry lost at shutdown", "error", err)
		}
	}()

	poolConfig, err := pgxpool.ParseConfig(cfg.DatabaseURL)
	if err != nil {
		return fmt.Errorf("read DATABASE_URL: %w", err)
	}
	poolConfig.ConnConfig.Tracer = otelpgx.NewTracer()
	pool, err := pgxpool.NewWithConfig(ctx, poolConfig)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer pool.Close()
	store := postgres.NewStore(pool)

	if len(os.Args) > 1 {
		if os.Args[1] != "migrate" {
			return fmt.Errorf("unknown command %q", os.Args[1])
		}
		if err := postgres.WaitReady(ctx, pool.Ping, databaseTimeout); err != nil {
			return err
		}
		if err := store.Migrate(ctx); err != nil {
			return err
		}
		logger.Info("migrations applied")
		return nil
	}

	awsConfig, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return fmt.Errorf("load AWS settings: %w", err)
	}
	if err := reportPendingAge(store.OldestPending, logger); err != nil {
		return err
	}
	api := httpapi.New(store, logger)
	relay := outbox.Relay{
		Source: store, Send: queue.New(sqs.NewFromConfig(awsConfig), cfg.QueueURL).Send,
		Batch: 10, Interval: 500 * time.Millisecond, MaxBackoff: 30 * time.Second, Logger: logger,
	}

	group, ctx := errgroup.WithContext(ctx)
	group.Go(func() error { return serve(ctx, cfg.PublicAddr, otelhttp.NewHandler(api.Public(), service)) })
	group.Go(func() error {
		return serve(ctx, cfg.InternalAddr, otelhttp.NewHandler(api.Internal(), service, skipProbes()))
	})
	group.Go(func() error { relay.Run(ctx); return nil })
	logger.Info("started", "version", version, "public_addr", cfg.PublicAddr, "internal_addr", cfg.InternalAddr)
	return group.Wait()
}

// serve runs until ctx ends and then lets the requests in progress finish.
func serve(ctx context.Context, addr string, handler http.Handler) error {
	server := &http.Server{
		Addr: addr, Handler: handler,
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
	}
	failed := make(chan error, 1)
	go func() { failed <- server.ListenAndServe() }()
	select {
	case err := <-failed:
		return fmt.Errorf("listen on %s: %w", addr, err)
	case <-ctx.Done():
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("shut down %s: %w", addr, err)
	}
	return nil
}

// reportPendingAge measures payments that nobody decided. Other metrics only count what
// happened, so they stay silent when messages stop flowing.
func reportPendingAge(oldest func(context.Context) (time.Duration, error), logger *slog.Logger) error {
	_, err := otel.Meter(service).Float64ObservableGauge("payments.pending.age", metric.WithUnit("s"),
		metric.WithDescription("Time the oldest undecided payment has waited"),
		metric.WithFloat64Callback(func(ctx context.Context, observer metric.Float64Observer) error {
			ctx, cancel := context.WithTimeout(ctx, pendingAgeTimeout)
			defer cancel()
			age, err := oldest(ctx)
			if err != nil {
				// Returning the error would discard every other metric of this cycle.
				logger.WarnContext(ctx, "pending age not measured", "error", err)
				return nil
			}
			observer.Observe(age.Seconds())
			return nil
		}))
	if err != nil {
		return fmt.Errorf("create pending age metric: %w", err)
	}
	return nil
}

// skipProbes keeps the frequent cluster checks out of the traces.
func skipProbes() otelhttp.Option {
	return otelhttp.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/livez" && r.URL.Path != "/readyz" })
}
