package main

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/synctest"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// When a callback fails, the SDK throws away every metric of that cycle. During a database
// outage that would hide the errors that the alerts need.
func TestPendingAgeNeverHidesOtherMetrics(t *testing.T) {
	sources := map[string]func(context.Context) (time.Duration, error){
		"works": func(context.Context) (time.Duration, error) { return 3 * time.Second, nil },
		"fails": func(context.Context) (time.Duration, error) { return 0, errors.New("no database") },
		"hangs": func(ctx context.Context) (time.Duration, error) {
			select {
			case <-ctx.Done():
				return 0, ctx.Err()
			case <-time.After(time.Hour):
				return 0, nil
			}
		},
	}
	for name, source := range sources {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				reader := metric.NewManualReader()
				otel.SetMeterProvider(metric.NewMeterProvider(metric.WithReader(reader)))
				requests, err := otel.Meter("test").Int64Counter("requests")
				if err != nil {
					t.Fatal(err)
				}
				requests.Add(t.Context(), 1)
				if err := reportPendingAge(source, slog.New(slog.DiscardHandler)); err != nil {
					t.Fatal(err)
				}

				start := time.Now()
				var data metricdata.ResourceMetrics
				if err := reader.Collect(t.Context(), &data); err != nil {
					t.Errorf("collect = %v, which discards every metric", err)
				}
				if took := time.Since(start); took > 5*time.Second {
					t.Errorf("collect took %v", took)
				}
				found := map[string]bool{}
				for _, scope := range data.ScopeMetrics {
					for _, m := range scope.Metrics {
						found[m.Name] = true
					}
				}
				if !found["requests"] {
					t.Error("the other metric is missing")
				}
				if found["payments.pending.age"] != (name == "works") {
					t.Errorf("pending age reported = %v", found["payments.pending.age"])
				}
			})
		})
	}
}
