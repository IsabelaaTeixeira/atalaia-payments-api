// Package postgres stores payments and the messages waiting to be sent.
package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/payment"
)

var (
	ErrNotFound = errors.New("payment not found")
	// ErrKeyReused means the same idempotency key came with a different request.
	ErrKeyReused = errors.New("idempotency key was already used with different data")
)

const columns = "id, amount_cents, currency, payer_id, merchant_id, status, reason, created_at, updated_at"

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func (s *Store) Migrate(ctx context.Context) error { return Migrate(ctx, s.pool) }

func (s *Store) Ping(ctx context.Context) error { return s.pool.Ping(ctx) }

// Message is a payment event waiting for the queue.
type Message struct {
	ID           int64
	Payload      []byte
	TraceContext map[string]string
}

type paymentCreated struct {
	PaymentID   string `json:"payment_id"`
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency"`
	PayerID     string `json:"payer_id"`
	MerchantID  string `json:"merchant_id"`
}

// Create saves the payment and its message in one transaction, so neither exists
// without the other. If the merchant already used the key for the same request, it
// returns the first payment and false.
func (s *Store) Create(ctx context.Context, p payment.Payment, key string) (payment.Payment, bool, error) {
	var (
		saved payment.Payment
		isNew bool
	)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		saved, err = scan(tx.QueryRow(ctx, `
			INSERT INTO payments (id, idempotency_key, amount_cents, currency, payer_id, merchant_id, status)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (merchant_id, idempotency_key) DO NOTHING
			RETURNING `+columns,
			p.ID, key, p.AmountCents, p.Currency, p.PayerID, p.MerchantID, p.Status))
		if errors.Is(err, ErrNotFound) {
			saved, err = scan(tx.QueryRow(ctx,
				"SELECT "+columns+" FROM payments WHERE merchant_id = $1 AND idempotency_key = $2", p.MerchantID, key))
			if err == nil && saved.Request != p.Request {
				return ErrKeyReused
			}
			return err
		}
		if err != nil {
			return err
		}
		isNew = true
		return enqueue(ctx, tx, saved)
	})
	if err != nil {
		return payment.Payment{}, false, fmt.Errorf("create payment: %w", err)
	}
	return saved, isNew, nil
}

func enqueue(ctx context.Context, tx pgx.Tx, p payment.Payment) error {
	payload, err := json.Marshal(paymentCreated{p.ID, p.AmountCents, p.Currency, p.PayerID, p.MerchantID})
	if err != nil {
		return err
	}
	// The trace context travels with the message, so the trace continues on the other side.
	trace := propagation.MapCarrier{}
	otel.GetTextMapPropagator().Inject(ctx, trace)
	_, err = tx.Exec(ctx, "INSERT INTO outbox (payload, trace_context) VALUES ($1, $2)", payload, map[string]string(trace))
	return err
}

func (s *Store) Get(ctx context.Context, id string) (payment.Payment, error) {
	if uuid.Validate(id) != nil {
		return payment.Payment{}, ErrNotFound
	}
	p, err := scan(s.pool.QueryRow(ctx, "SELECT "+columns+" FROM payments WHERE id = $1", id))
	if err != nil {
		return payment.Payment{}, fmt.Errorf("get payment: %w", err)
	}
	return p, nil
}

// Decide locks the payment, applies the decision and saves it.
func (s *Store) Decide(ctx context.Context, id string, d payment.Decision) (payment.Payment, error) {
	if uuid.Validate(id) != nil {
		return payment.Payment{}, ErrNotFound
	}
	var p payment.Payment
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if p, err = scan(tx.QueryRow(ctx, "SELECT "+columns+" FROM payments WHERE id = $1 FOR UPDATE", id)); err != nil {
			return err
		}
		before := p.Status
		if err := p.Decide(d); err != nil {
			return err
		}
		if p.Status == before {
			return nil // repeated decision, nothing to save
		}
		p, err = scan(tx.QueryRow(ctx,
			"UPDATE payments SET status = $2, reason = $3, updated_at = now() WHERE id = $1 RETURNING "+columns,
			id, p.Status, p.Reason))
		return err
	})
	if err != nil {
		return payment.Payment{}, fmt.Errorf("decide payment: %w", err)
	}
	return p, nil
}

// Relay sends up to limit messages, oldest first, and removes the ones that were sent.
// It stops at the first failure. A crash between sending and removing repeats a message,
// so consumers must tolerate duplicates.
func (s *Store) Relay(ctx context.Context, limit int, send func(context.Context, Message) error) (int, error) {
	var (
		sent    []int64
		sendErr error
	)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// SKIP LOCKED lets several replicas relay at once without repeating messages.
		rows, err := tx.Query(ctx,
			"SELECT id, payload, trace_context FROM outbox ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED", limit)
		if err != nil {
			return err
		}
		messages, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Message])
		if err != nil {
			return err
		}
		for _, m := range messages {
			if sendErr = send(ctx, m); sendErr != nil {
				break
			}
			sent = append(sent, m.ID)
		}
		if len(sent) == 0 {
			return nil
		}
		_, err = tx.Exec(ctx, "DELETE FROM outbox WHERE id = ANY($1)", sent)
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("relay messages: %w", err)
	}
	if sendErr != nil {
		return len(sent), fmt.Errorf("send message: %w", sendErr)
	}
	return len(sent), nil
}

func scan(row pgx.Row) (payment.Payment, error) {
	var p payment.Payment
	err := row.Scan(&p.ID, &p.AmountCents, &p.Currency, &p.PayerID, &p.MerchantID,
		&p.Status, &p.Reason, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return payment.Payment{}, ErrNotFound
	}
	return p, err
}

// OldestPending returns for how long the oldest undecided payment has waited, or zero.
func (s *Store) OldestPending(ctx context.Context) (time.Duration, error) {
	var seconds float64
	err := s.pool.QueryRow(ctx,
		"SELECT coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8 FROM payments WHERE status = 'pending'",
	).Scan(&seconds)
	if err != nil {
		return 0, fmt.Errorf("find oldest pending payment: %w", err)
	}
	return time.Duration(seconds * float64(time.Second)), nil
}
