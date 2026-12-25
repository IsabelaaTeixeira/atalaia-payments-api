package postgres

import (
	"context"
	"fmt"
	"time"
)

// WaitReady calls ping until it works or the limit passes. In Kubernetes, a pod that has just
// started may be refused for an instant, until the network rules know its address.
func WaitReady(ctx context.Context, ping func(context.Context) error, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	for {
		err := ping(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("database not ready: %w", err)
		case <-time.After(500 * time.Millisecond):
		}
	}
}
