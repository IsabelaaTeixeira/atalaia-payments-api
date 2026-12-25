package payment_test

import (
	"errors"
	"testing"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/payment"
)

func validRequest() payment.Request {
	return payment.Request{AmountCents: 1990, Currency: "BRL", PayerID: "payer-1", MerchantID: "merchant-1"}
}

func TestNewPaymentStartsPending(t *testing.T) {
	p, err := payment.New(validRequest())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if p.Status != payment.Pending {
		t.Errorf("status = %q, want %q", p.Status, payment.Pending)
	}
	if p.ID == "" {
		t.Error("payment has no ID")
	}
	if p.AmountCents != 1990 || p.Currency != "BRL" || p.PayerID != "payer-1" || p.MerchantID != "merchant-1" {
		t.Errorf("request data was not kept: %+v", p)
	}
}

func TestNewPaymentsHaveDistinctIDs(t *testing.T) {
	a, _ := payment.New(validRequest())
	b, _ := payment.New(validRequest())
	if a.ID == b.ID {
		t.Errorf("both payments got ID %q", a.ID)
	}
}

func TestNewRejectsInvalidRequests(t *testing.T) {
	cases := map[string]struct {
		change func(*payment.Request)
		field  string
	}{
		"zero amount":          {func(r *payment.Request) { r.AmountCents = 0 }, "amount_cents"},
		"negative amount":      {func(r *payment.Request) { r.AmountCents = -1 }, "amount_cents"},
		"amount over maximum":  {func(r *payment.Request) { r.AmountCents = payment.MaxAmountCents + 1 }, "amount_cents"},
		"unsupported currency": {func(r *payment.Request) { r.Currency = "USD" }, "currency"},
		"blank payer":          {func(r *payment.Request) { r.PayerID = "  " }, "payer_id"},
		"blank merchant":       {func(r *payment.Request) { r.MerchantID = "" }, "merchant_id"},
		"oversized payer":      {func(r *payment.Request) { r.PayerID = string(make([]byte, 65)) }, "payer_id"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			req := validRequest()
			tc.change(&req)
			_, err := payment.New(req)
			var invalid *payment.ValidationError
			if !errors.As(err, &invalid) {
				t.Fatalf("err = %v, want a ValidationError", err)
			}
			if invalid.Field != tc.field {
				t.Errorf("field = %q, want %q", invalid.Field, tc.field)
			}
		})
	}
}

func TestDecide(t *testing.T) {
	approved := payment.Decision{Status: payment.Approved}
	declined := payment.Decision{Status: payment.Declined, Reason: "limit_exceeded"}

	cases := map[string]struct {
		first, second payment.Decision
		wantErr       error
	}{
		"same approval twice is accepted": {approved, approved, nil},
		"same decline twice is accepted":  {declined, declined, nil},
		"approval cannot become decline":  {approved, declined, payment.ErrAlreadyDecided},
		"decline cannot become approval":  {declined, approved, payment.ErrAlreadyDecided},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p, _ := payment.New(validRequest())
			if err := p.Decide(tc.first); err != nil {
				t.Fatalf("first decision: %v", err)
			}
			if err := p.Decide(tc.second); !errors.Is(err, tc.wantErr) {
				t.Errorf("second decision err = %v, want %v", err, tc.wantErr)
			}
			if p.Status != tc.first.Status || p.Reason != tc.first.Reason {
				t.Errorf("payment = %s/%s, want the first decision to stand", p.Status, p.Reason)
			}
		})
	}
}

func TestDecideRejectsMalformedDecisions(t *testing.T) {
	cases := map[string]payment.Decision{
		"back to pending":        {Status: payment.Pending},
		"unknown status":         {Status: "refunded"},
		"decline without reason": {Status: payment.Declined},
		"approval with a reason": {Status: payment.Approved, Reason: "why not"},
	}
	for name, d := range cases {
		t.Run(name, func(t *testing.T) {
			p, _ := payment.New(validRequest())
			var invalid *payment.ValidationError
			if err := p.Decide(d); !errors.As(err, &invalid) {
				t.Errorf("err = %v, want a ValidationError", err)
			}
			if p.Status != payment.Pending {
				t.Errorf("status = %q, want it to stay pending", p.Status)
			}
		})
	}
}
