// Package telemetry sets up logs, traces and metrics.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"os"

	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	"go.opentelemetry.io/otel/sdk/trace"
)

// Setup configures OpenTelemetry through its standard OTEL_* variables. Without an
// endpoint nothing is exported, but trace IDs still reach the logs and the queue.
// The returned function sends what is still in memory.
func Setup(ctx context.Context, service, version string) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(propagation.TraceContext{})

	res, err := resource.New(ctx,
		resource.WithAttributes(attribute.String("service.name", service), attribute.String("service.version", version)),
		resource.WithFromEnv(), // OTEL_RESOURCE_ATTRIBUTES wins over the defaults above
	)
	if err != nil {
		return nil, fmt.Errorf("describe service: %w", err)
	}
	traceOptions := []trace.TracerProviderOption{trace.WithResource(res)}
	metricOptions := []metric.Option{metric.WithResource(res)}

	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" {
		spans, err := otlptracehttp.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("create trace exporter: %w", err)
		}
		metrics, err := otlpmetrichttp.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("create metric exporter: %w", err)
		}
		traceOptions = append(traceOptions, trace.WithBatcher(spans))
		metricOptions = append(metricOptions, metric.WithReader(metric.NewPeriodicReader(metrics)))
	}

	tracers := trace.NewTracerProvider(traceOptions...)
	meters := metric.NewMeterProvider(metricOptions...)
	otel.SetTracerProvider(tracers)
	otel.SetMeterProvider(meters)
	if err := runtime.Start(); err != nil {
		return nil, fmt.Errorf("start runtime metrics: %w", err)
	}
	return func(ctx context.Context) error {
		return errors.Join(tracers.Shutdown(ctx), meters.Shutdown(ctx))
	}, nil
}
