package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/payment"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
)

// newStore gives each test its own schema on a real PostgreSQL.
func newStore(t *testing.T) *postgres.Store {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("TEST_DATABASE_URL must be set in CI")
		}
		t.Skip("TEST_DATABASE_URL is not set; run make test")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	var schema string
	if err := admin.QueryRow(ctx, "SELECT 'test_' || replace(gen_random_uuid()::text, '-', '')").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(ctx)
	})
	if err := postgres.Migrate(ctx, pool); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return postgres.NewStore(pool)
}

func newPayment(t *testing.T) payment.Payment {
	t.Helper()
	p, err := payment.New(payment.Request{AmountCents: 1990, Currency: "BRL", PayerID: "payer-1", MerchantID: "merchant-1"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func drain(t *testing.T, s *postgres.Store) []postgres.Message {
	t.Helper()
	var sent []postgres.Message
	if _, err := s.Relay(t.Context(), 100, func(_ context.Context, m postgres.Message) error {
		sent = append(sent, m)
		return nil
	}); err != nil {
		t.Fatalf("Relay: %v", err)
	}
	return sent
}

func TestCreatedPaymentCanBeRead(t *testing.T) {
	s := newStore(t)
	p := newPayment(t)

	created, isNew, err := s.Create(t.Context(), p, "key-1")
	if err != nil || !isNew {
		t.Fatalf("Create = new %v, err %v", isNew, err)
	}
	got, err := s.Get(t.Context(), p.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != created {
		t.Errorf("Get = %+v, want %+v", got, created)
	}
	if got.Request != p.Request || got.Status != payment.Pending || got.CreatedAt.IsZero() {
		t.Errorf("stored payment is wrong: %+v", got)
	}
}

func TestGetUnknownPayment(t *testing.T) {
	s := newStore(t)
	for _, id := range []string{newPayment(t).ID, "not-a-uuid"} {
		if _, err := s.Get(t.Context(), id); !errors.Is(err, postgres.ErrNotFound) {
			t.Errorf("Get(%q) err = %v, want ErrNotFound", id, err)
		}
	}
}

func TestRepeatedKeyReturnsTheFirstPayment(t *testing.T) {
	s := newStore(t)
	first, _, err := s.Create(t.Context(), newPayment(t), "key-1")
	if err != nil {
		t.Fatal(err)
	}
	second, isNew, err := s.Create(t.Context(), newPayment(t), "key-1")
	if err != nil {
		t.Fatalf("second Create: %v", err)
	}
	if isNew || second.ID != first.ID {
		t.Errorf("second Create = new %v, ID %s; want the first payment %s", isNew, second.ID, first.ID)
	}
	if n := len(drain(t, s)); n != 1 {
		t.Errorf("%d messages queued, want 1", n)
	}
}

func TestRepeatedKeyWithOtherDataIsRefused(t *testing.T) {
	s := newStore(t)
	if _, _, err := s.Create(t.Context(), newPayment(t), "key-1"); err != nil {
		t.Fatal(err)
	}
	other := newPayment(t)
	other.AmountCents++
	if _, _, err := s.Create(t.Context(), other, "key-1"); !errors.Is(err, postgres.ErrKeyReused) {
		t.Errorf("err = %v, want ErrKeyReused", err)
	}
}

func TestMerchantsDoNotShareKeys(t *testing.T) {
	s := newStore(t)
	if _, _, err := s.Create(t.Context(), newPayment(t), "key-1"); err != nil {
		t.Fatal(err)
	}
	other := newPayment(t)
	other.MerchantID = "merchant-2"
	if _, isNew, err := s.Create(t.Context(), other, "key-1"); err != nil || !isNew {
		t.Errorf("Create = new %v, err %v; want a new payment", isNew, err)
	}
}

func TestConcurrentRequestsWithTheSameKeyCreateOnePayment(t *testing.T) {
	s := newStore(t)
	var wg sync.WaitGroup
	var mu sync.Mutex
	ids, created := map[string]bool{}, 0
	for range 8 {
		p := newPayment(t)
		wg.Go(func() {
			got, isNew, err := s.Create(context.Background(), p, "key-1")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				t.Errorf("Create: %v", err)
				return
			}
			ids[got.ID] = true
			if isNew {
				created++
			}
		})
	}
	wg.Wait()
	if len(ids) != 1 || created != 1 {
		t.Errorf("%d IDs and %d creations, want 1 and 1", len(ids), created)
	}
}

func TestDecisionIsStored(t *testing.T) {
	s := newStore(t)
	p, _, err := s.Create(t.Context(), newPayment(t), "key-1")
	if err != nil {
		t.Fatal(err)
	}
	d := payment.Decision{Status: payment.Declined, Reason: "limit_exceeded"}
	if _, err := s.Decide(t.Context(), p.ID, d); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	got, err := s.Get(t.Context(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != payment.Declined || got.Reason != "limit_exceeded" {
		t.Errorf("stored decision = %s/%s", got.Status, got.Reason)
	}
	if _, err := s.Decide(t.Context(), p.ID, payment.Decision{Status: payment.Approved}); !errors.Is(err, payment.ErrAlreadyDecided) {
		t.Errorf("conflicting decision err = %v, want ErrAlreadyDecided", err)
	}
	if _, err := s.Decide(t.Context(), newPayment(t).ID, d); !errors.Is(err, postgres.ErrNotFound) {
		t.Errorf("unknown payment err = %v, want ErrNotFound", err)
	}
}

func TestRelaySendsEachMessageOnce(t *testing.T) {
	s := newStore(t)
	p, _, err := s.Create(t.Context(), newPayment(t), "key-1")
	if err != nil {
		t.Fatal(err)
	}
	sent := drain(t, s)
	if len(sent) != 1 {
		t.Fatalf("%d messages sent, want 1", len(sent))
	}
	var event struct {
		PaymentID   string `json:"payment_id"`
		AmountCents int64  `json:"amount_cents"`
	}
	if err := json.Unmarshal(sent[0].Payload, &event); err != nil {
		t.Fatal(err)
	}
	if event.PaymentID != p.ID || event.AmountCents != 1990 {
		t.Errorf("event = %+v", event)
	}
	if again := drain(t, s); len(again) != 0 {
		t.Errorf("%d messages sent again", len(again))
	}
}

func TestRelayKeepsMessagesThatFailed(t *testing.T) {
	s := newStore(t)
	if _, _, err := s.Create(t.Context(), newPayment(t), "key-1"); err != nil {
		t.Fatal(err)
	}
	down := errors.New("queue is down")
	n, err := s.Relay(t.Context(), 10, func(context.Context, postgres.Message) error { return down })
	if n != 0 || !errors.Is(err, down) {
		t.Errorf("Relay = %d, %v; want 0 and the queue error", n, err)
	}
	if left := drain(t, s); len(left) != 1 {
		t.Errorf("%d messages left, want 1", len(left))
	}
}

func TestRelayKeepsWhatWasSentBeforeAFailure(t *testing.T) {
	s := newStore(t)
	for _, key := range []string{"key-1", "key-2"} {
		if _, _, err := s.Create(t.Context(), newPayment(t), key); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	n, err := s.Relay(t.Context(), 10, func(context.Context, postgres.Message) error {
		calls++
		if calls == 2 {
			return errors.New("queue is down")
		}
		return nil
	})
	if n != 1 || err == nil {
		t.Errorf("Relay = %d, %v; want 1 sent and an error", n, err)
	}
	if left := drain(t, s); len(left) != 1 {
		t.Errorf("%d messages left, want only the failed one", len(left))
	}
}

func TestMigrateCanRunAgain(t *testing.T) {
	s := newStore(t)
	if err := s.Migrate(t.Context()); err != nil {
		t.Errorf("second Migrate: %v", err)
	}
}

func TestOldestPending(t *testing.T) {
	s := newStore(t)
	if age, err := s.OldestPending(t.Context()); err != nil || age != 0 {
		t.Errorf("without payments = %v, %v; want zero", age, err)
	}
	old, _, err := s.Create(t.Context(), newPayment(t), "key-1")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if _, _, err := s.Create(t.Context(), newPayment(t), "key-2"); err != nil {
		t.Fatal(err)
	}
	if age, err := s.OldestPending(t.Context()); err != nil || age < 20*time.Millisecond || age > time.Minute {
		t.Errorf("with two pending = %v, %v; want the age of the first", age, err)
	}
	before, err := s.OldestPending(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Decide(t.Context(), old.ID, payment.Decision{Status: payment.Approved}); err != nil {
		t.Fatal(err)
	}
	if after, err := s.OldestPending(t.Context()); err != nil || after >= before {
		t.Errorf("after deciding the first = %v, %v; want less than %v", after, err, before)
	}
}
