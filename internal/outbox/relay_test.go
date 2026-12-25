package outbox_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/outbox"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
)

type sourceFunc func() (int, error)

func (f sourceFunc) Relay(context.Context, int, func(context.Context, postgres.Message) error) (int, error) {
	return f()
}

func run(t *testing.T, source sourceFunc, during time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), during)
	defer cancel()
	r := outbox.Relay{
		Source: source, Batch: 10, Interval: time.Second, MaxBackoff: 8 * time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	r.Run(ctx)
}

func TestIdleRelayPollsAtTheInterval(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		run(t, func() (int, error) { calls.Add(1); return 0, nil }, 5*time.Second-time.Millisecond)
		if got := calls.Load(); got != 5 {
			t.Errorf("%d polls in 5 seconds, want 5", got)
		}
	})
}

func TestFullBatchIsFollowedByAnotherWithoutWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		run(t, func() (int, error) {
			if calls.Add(1) <= 3 {
				return 10, nil
			}
			return 0, nil
		}, time.Millisecond)
		if got := calls.Load(); got != 4 {
			t.Errorf("%d calls before the first wait, want 4", got)
		}
	})
}

func TestFailuresBackOffUpToTheMaximum(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var at []time.Duration
		run(t, func() (int, error) {
			at = append(at, time.Since(start))
			return 0, errors.New("queue is down")
		}, 32*time.Second)
		// Waits of 2, 4, 8 and then always 8 seconds.
		want := []time.Duration{0, 2 * time.Second, 6 * time.Second, 14 * time.Second, 22 * time.Second, 30 * time.Second}
		if len(at) != len(want) {
			t.Fatalf("attempts at %v, want %v", at, want)
		}
		for i := range want {
			if at[i] != want[i] {
				t.Errorf("attempt %d at %v, want %v", i, at[i], want[i])
			}
		}
	})
}
