// Package payment holds the payment rules. It knows nothing about HTTP, SQL or queues.
package payment

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	// MaxAmountCents is the largest amount one payment may carry: R$ 1,000,000.00.
	MaxAmountCents = 100_000_000
	maxPartyLength = 64
	currency       = "BRL"
)

type Status string

const (
	Pending  Status = "pending"
	Approved Status = "approved"
	Declined Status = "declined"
)

// ErrAlreadyDecided means the payment already has a different final status.
var ErrAlreadyDecided = errors.New("payment already has a different decision")

// ValidationError points to the field the caller must fix.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string { return fmt.Sprintf("%s: %s", e.Field, e.Message) }

// Request is what a client asks for. Amounts are integers in cents, never floats.
type Request struct {
	AmountCents int64
	Currency    string
	PayerID     string
	MerchantID  string
}

type Payment struct {
	ID string
	Request
	Status    Status
	Reason    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

type Decision struct {
	Status Status
	Reason string
}

// New validates the request and returns a pending payment.
func New(r Request) (Payment, error) {
	switch {
	case r.AmountCents <= 0:
		return Payment{}, &ValidationError{"amount_cents", "must be greater than zero"}
	case r.AmountCents > MaxAmountCents:
		return Payment{}, &ValidationError{"amount_cents", fmt.Sprintf("must be at most %d", MaxAmountCents)}
	case r.Currency != currency:
		return Payment{}, &ValidationError{"currency", "must be " + currency}
	}
	if err := validateParty("payer_id", r.PayerID); err != nil {
		return Payment{}, err
	}
	if err := validateParty("merchant_id", r.MerchantID); err != nil {
		return Payment{}, err
	}

	// Version 7 IDs grow with time, which keeps the primary key index compact.
	id, err := uuid.NewV7()
	if err != nil {
		return Payment{}, fmt.Errorf("generate payment ID: %w", err)
	}
	return Payment{ID: id.String(), Request: r, Status: Pending}, nil
}

func validateParty(field, value string) error {
	if strings.TrimSpace(value) == "" {
		return &ValidationError{field, "is required"}
	}
	if len(value) > maxPartyLength {
		return &ValidationError{field, fmt.Sprintf("must have at most %d bytes", maxPartyLength)}
	}
	return nil
}

// Decide applies a final status. Repeating the same decision is accepted, because
// the queue may deliver the same message more than once.
func (p *Payment) Decide(d Decision) error {
	switch {
	case d.Status != Approved && d.Status != Declined:
		return &ValidationError{"status", "must be approved or declined"}
	case d.Status == Declined && d.Reason == "":
		return &ValidationError{"reason", "is required when declined"}
	case d.Status == Approved && d.Reason != "":
		return &ValidationError{"reason", "must be empty when approved"}
	}
	if p.Status != Pending {
		if p.Status == d.Status && p.Reason == d.Reason {
			return nil
		}
		return ErrAlreadyDecided
	}
	p.Status, p.Reason = d.Status, d.Reason
	return nil
}
