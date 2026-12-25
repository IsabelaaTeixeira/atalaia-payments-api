package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"go.opentelemetry.io/otel/trace"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/telemetry"
)

func logLine(t *testing.T, ctx context.Context) map[string]any {
	t.Helper()
	var out bytes.Buffer
	telemetry.NewLogger(&out, "payments-api").With("a", 1).InfoContext(ctx, "hello")
	var line map[string]any
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatalf("log is not JSON: %v", err)
	}
	return line
}

func TestLogsCarryTheTrace(t *testing.T) {
	traceID, _ := trace.TraceIDFromHex("4bf92f3577b34da6a3ce929d0e0e4736")
	spanID, _ := trace.SpanIDFromHex("00f067aa0ba902b7")
	ctx := trace.ContextWithSpanContext(t.Context(), trace.NewSpanContext(trace.SpanContextConfig{TraceID: traceID, SpanID: spanID}))

	line := logLine(t, ctx)
	if line["trace_id"] != traceID.String() || line["span_id"] != spanID.String() {
		t.Errorf("trace fields = %v / %v", line["trace_id"], line["span_id"])
	}
	if line["service"] != "payments-api" || line["msg"] != "hello" || line["a"] != 1.0 {
		t.Errorf("line = %v", line)
	}
}

func TestLogsOutsideATraceHaveNoTraceFields(t *testing.T) {
	if _, ok := logLine(t, t.Context())["trace_id"]; ok {
		t.Error("trace_id present without a trace")
	}
}
