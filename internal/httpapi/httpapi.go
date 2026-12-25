// Package httpapi exposes payments over HTTP on two separate ports: one for
// clients and one for other services and the cluster.
package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/payment"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
)

const (
	maxBodyBytes = 16 << 10
	maxKeyLength = 128
	pingTimeout  = 2 * time.Second
	keyHeader    = "Idempotency-Key"
)

type Store interface {
	Create(ctx context.Context, p payment.Payment, key string) (payment.Payment, bool, error)
	Get(ctx context.Context, id string) (payment.Payment, error)
	Decide(ctx context.Context, id string, d payment.Decision) (payment.Payment, error)
	Ping(ctx context.Context) error
}

type API struct {
	store   Store
	logger  *slog.Logger
	created metric.Int64Counter
	decided metric.Int64Counter
}

func New(store Store, logger *slog.Logger) *API {
	// Instrument names are constants, so creating them can only fail on a typo.
	// The API still returns a working no-op instrument in that case.
	meter := otel.Meter("payments-api")
	created, _ := meter.Int64Counter("payments.created", metric.WithDescription("Payments accepted for processing"))
	decided, _ := meter.Int64Counter("payments.decided", metric.WithDescription("Decisions received, by final status"))
	return &API{store: store, logger: logger, created: created, decided: decided}
}

// Public returns the routes that clients may reach.
func (a *API) Public() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/payments", a.create)
	mux.HandleFunc("GET /v1/payments/{id}", a.get)
	return mux
}

// Internal returns the routes for other services and for the cluster probes.
func (a *API) Internal() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /internal/v1/payments/{id}/decision", a.decide)
	mux.HandleFunc("GET /livez", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", a.ready)
	return mux
}

type createRequest struct {
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency"`
	PayerID     string `json:"payer_id"`
	MerchantID  string `json:"merchant_id"`
}

type decisionRequest struct {
	Status string `json:"status"`
	Reason string `json:"reason"`
}

type paymentResponse struct {
	ID          string    `json:"id"`
	AmountCents int64     `json:"amount_cents"`
	Currency    string    `json:"currency"`
	PayerID     string    `json:"payer_id"`
	MerchantID  string    `json:"merchant_id"`
	Status      string    `json:"status"`
	Reason      string    `json:"reason,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// problem follows RFC 9457.
type problem struct {
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail,omitempty"`
	Field  string `json:"field,omitempty"`
}

func (a *API) create(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get(keyHeader)
	if key == "" || len(key) > maxKeyLength {
		a.writeProblem(w, r, problem{
			Status: http.StatusBadRequest, Field: keyHeader,
			Detail: "send a unique key of up to 128 bytes, and repeat it when retrying",
		})
		return
	}
	var body createRequest
	if !a.decode(w, r, &body) {
		return
	}
	p, err := payment.New(payment.Request(body))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	p, isNew, err := a.store.Create(r.Context(), p, key)
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	code := http.StatusOK
	if isNew {
		code = http.StatusCreated
		a.created.Add(r.Context(), 1)
		a.logger.InfoContext(r.Context(), "payment created", "payment_id", p.ID, "amount_cents", p.AmountCents)
	}
	w.Header().Set("Location", "/v1/payments/"+p.ID)
	a.writePayment(w, r, code, p)
}

func (a *API) get(w http.ResponseWriter, r *http.Request) {
	p, err := a.store.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.writePayment(w, r, http.StatusOK, p)
}

func (a *API) decide(w http.ResponseWriter, r *http.Request) {
	var body decisionRequest
	if !a.decode(w, r, &body) {
		return
	}
	p, err := a.store.Decide(r.Context(), r.PathValue("id"), payment.Decision{
		Status: payment.Status(body.Status), Reason: body.Reason,
	})
	if err != nil {
		a.writeError(w, r, err)
		return
	}
	a.decided.Add(r.Context(), 1, metric.WithAttributes(attribute.String("status", string(p.Status))))
	a.logger.InfoContext(r.Context(), "payment decided", "payment_id", p.ID, "status", p.Status, "reason", p.Reason)
	a.writePayment(w, r, http.StatusOK, p)
}

func (a *API) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), pingTimeout)
	defer cancel()
	if err := a.store.Ping(ctx); err != nil {
		a.logger.WarnContext(r.Context(), "not ready", "error", err)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// decode reads one JSON object. On failure it answers the client and returns false.
func (a *API) decode(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(into)
	if err == nil {
		if err = decoder.Decode(&struct{}{}); errors.Is(err, io.EOF) {
			return true
		}
		err = errors.New("the body must contain a single JSON object")
	}
	if tooLarge, ok := errors.AsType[*http.MaxBytesError](err); ok {
		a.writeProblem(w, r, problem{Status: http.StatusRequestEntityTooLarge, Detail: tooLarge.Error()})
		return false
	}
	a.writeProblem(w, r, problem{Status: http.StatusBadRequest, Detail: err.Error()})
	return false
}

func (a *API) writeError(w http.ResponseWriter, r *http.Request, err error) {
	if invalid, ok := errors.AsType[*payment.ValidationError](err); ok {
		a.writeProblem(w, r, problem{Status: http.StatusUnprocessableEntity, Field: invalid.Field, Detail: invalid.Message})
		return
	}
	switch {
	case errors.Is(err, postgres.ErrNotFound):
		a.writeProblem(w, r, problem{Status: http.StatusNotFound, Detail: "payment not found"})
	case errors.Is(err, postgres.ErrKeyReused):
		a.writeProblem(w, r, problem{Status: http.StatusConflict, Field: keyHeader, Detail: "key already used with different data"})
	case errors.Is(err, payment.ErrAlreadyDecided):
		a.writeProblem(w, r, problem{Status: http.StatusConflict, Detail: payment.ErrAlreadyDecided.Error()})
	default:
		// The cause goes to the log only. It may name hosts, users or queries.
		a.logger.ErrorContext(r.Context(), "request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		a.writeProblem(w, r, problem{Status: http.StatusInternalServerError})
	}
}

func (a *API) writeProblem(w http.ResponseWriter, r *http.Request, p problem) {
	p.Title = http.StatusText(p.Status)
	a.writeJSON(w, r, p.Status, "application/problem+json", p)
}

func (a *API) writePayment(w http.ResponseWriter, r *http.Request, code int, p payment.Payment) {
	a.writeJSON(w, r, code, "application/json", paymentResponse{
		ID: p.ID, AmountCents: p.AmountCents, Currency: p.Currency, PayerID: p.PayerID, MerchantID: p.MerchantID,
		Status: string(p.Status), Reason: p.Reason, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	})
}

func (a *API) writeJSON(w http.ResponseWriter, r *http.Request, code int, contentType string, body any) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		a.logger.WarnContext(r.Context(), "response not delivered", "error", err)
	}
}
