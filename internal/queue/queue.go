// Package queue publishes payment events to SQS.
package queue

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sqs"
	"github.com/aws/aws-sdk-go-v2/service/sqs/types"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
)

type Publisher struct {
	client *sqs.Client
	url    string
	tracer trace.Tracer
}

func New(client *sqs.Client, url string) *Publisher {
	return &Publisher{client: client, url: url, tracer: otel.Tracer("payments-api/queue")}
}

// Send publishes the message inside the trace of the request that created it.
func (p *Publisher) Send(ctx context.Context, m postgres.Message) error {
	propagator := otel.GetTextMapPropagator()
	ctx = propagator.Extract(ctx, propagation.MapCarrier(m.TraceContext))
	ctx, span := p.tracer.Start(ctx, "send payments", trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithAttributes(attribute.String("messaging.system", "aws_sqs"), attribute.String("messaging.operation.type", "send")))
	defer span.End()

	carrier := propagation.MapCarrier{}
	propagator.Inject(ctx, carrier)
	attributes := make(map[string]types.MessageAttributeValue, len(carrier))
	for name, value := range carrier {
		attributes[name] = types.MessageAttributeValue{DataType: aws.String("String"), StringValue: aws.String(value)}
	}

	_, err := p.client.SendMessage(ctx, &sqs.SendMessageInput{
		QueueUrl: aws.String(p.url), MessageBody: aws.String(string(m.Payload)), MessageAttributes: attributes,
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "message not sent")
		return fmt.Errorf("send to SQS: %w", err)
	}
	return nil
}
