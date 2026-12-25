// Package outbox moves stored messages to the queue in the background.
package outbox

import (
	"context"
	"log/slog"
	"time"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
)

type Source interface {
	Relay(ctx context.Context, limit int, send func(context.Context, postgres.Message) error) (int, error)
}

type Relay struct {
	Source     Source
	Send       func(context.Context, postgres.Message) error
	Batch      int
	Interval   time.Duration
	MaxBackoff time.Duration
	Logger     *slog.Logger
}

// Run relays messages until ctx ends. After failures it waits longer each time,
// so a queue that is down is not flooded with attempts.
func (r Relay) Run(ctx context.Context) {
	wait := r.Interval
	for {
		sent, err := r.Source.Relay(ctx, r.Batch, r.Send)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			wait = min(wait*2, r.MaxBackoff)
			r.Logger.ErrorContext(ctx, "messages not relayed", "sent", sent, "retry_in", wait.String(), "error", err)
		case sent == r.Batch:
			wait = r.Interval
			continue // there may be more messages waiting
		default:
			wait = r.Interval
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}
