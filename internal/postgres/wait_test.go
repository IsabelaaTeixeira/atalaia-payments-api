package postgres_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
)

func TestWaitReady(t *testing.T) {
	refused := errors.New("connection refused")
	tests := map[string]struct {
		answersAfter time.Duration
		want         error
		wantTook     time.Duration
	}{
		"ready at once":         {0, nil, 0},
		"ready after a while":   {3 * time.Second, nil, 3 * time.Second},
		"never ready, so stops": {time.Hour, refused, 30 * time.Second},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				err := postgres.WaitReady(t.Context(), func(context.Context) error {
					if time.Since(start) < test.answersAfter {
						return refused
					}
					return nil
				}, 30*time.Second)
				if !errors.Is(err, test.want) {
					t.Errorf("error = %v, want %v", err, test.want)
				}
				if took := time.Since(start); took < test.wantTook || took > test.wantTook+time.Second {
					t.Errorf("took %v, want about %v", took, test.wantTook)
				}
			})
		})
	}
}

func TestWaitReadyStopsWhenAsked(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		start := time.Now()
		err := postgres.WaitReady(ctx, func(context.Context) error { return errors.New("refused") }, time.Hour)
		if err == nil || time.Since(start) > 3*time.Second {
			t.Errorf("error = %v after %v, want an error after 2s", err, time.Since(start))
		}
	})
}
