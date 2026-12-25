package queue_test

import (
	"context"
	"os"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/queue"
)

func newQueue(t *testing.T) (*sqs.Client, string) {
	t.Helper()
	endpoint := os.Getenv("TEST_SQS_ENDPOINT")
	if endpoint == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_SQS_ENDPOINT must be set in CI")
		}
		t.Skip("TEST_SQS_ENDPOINT is not set; run make test")
	}
	client := sqs.New(sqs.Options{
		BaseEndpoint: aws.String(endpoint), Region: "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider("test", "test", ""),
	})
	out, err := client.CreateQueue(t.Context(), &sqs.CreateQueueInput{QueueName: aws.String(t.Name())})
	if err != nil {
		t.Fatalf("CreateQueue: %v", err)
	}
	t.Cleanup(func() {
		_, _ = client.DeleteQueue(context.Background(), &sqs.DeleteQueueInput{QueueUrl: out.QueueUrl})
	})
	return client, *out.QueueUrl
}

func TestSendDeliversTheMessageAndContinuesItsTrace(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans)))
	otel.SetTextMapPropagator(propagation.TraceContext{})
	client, url := newQueue(t)

	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	message := postgres.Message{
		Payload:      []byte(`{"payment_id":"p-1"}`),
		TraceContext: map[string]string{"traceparent": "00-" + traceID + "-00f067aa0ba902b7-01"},
	}
	if err := queue.New(client, url).Send(t.Context(), message); err != nil {
		t.Fatalf("Send: %v", err)
	}

	out, err := client.ReceiveMessage(t.Context(), &sqs.ReceiveMessageInput{
		QueueUrl: aws.String(url), MessageAttributeNames: []string{"All"}, WaitTimeSeconds: 2,
	})
	if err != nil || len(out.Messages) != 1 {
		t.Fatalf("received %d messages, err %v", len(out.Messages), err)
	}
	got := out.Messages[0]
	if *got.Body != `{"payment_id":"p-1"}` {
		t.Errorf("body = %s", *got.Body)
	}
	if len(spans.Ended()) != 1 {
		t.Fatalf("%d spans, want 1", len(spans.Ended()))
	}
	span := spans.Ended()[0].SpanContext()
	if span.TraceID().String() != traceID {
		t.Errorf("trace ID = %s, want the one stored with the message", span.TraceID())
	}
	want := "00-" + traceID + "-" + span.SpanID().String() + "-01"
	if parent := aws.ToString(got.MessageAttributes["traceparent"].StringValue); parent != want {
		t.Errorf("traceparent = %q, want %q", parent, want)
	}
}

func TestSendReportsAMissingQueue(t *testing.T) {
	client, url := newQueue(t)
	if err := queue.New(client, url+"-missing").Send(t.Context(), postgres.Message{Payload: []byte("{}")}); err == nil {
		t.Error("Send succeeded on a queue that does not exist")
	}
}
