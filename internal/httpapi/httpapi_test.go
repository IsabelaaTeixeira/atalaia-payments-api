package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/httpapi"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/payment"
	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/postgres"
)

// memoryStore keeps payments in a map, with the same contract as postgres.Store.
type memoryStore struct {
	byID  map[string]*payment.Payment
	byKey map[string]string
	fail  error
}

func newMemoryStore() *memoryStore {
	return &memoryStore{byID: map[string]*payment.Payment{}, byKey: map[string]string{}}
}

func (m *memoryStore) Create(_ context.Context, p payment.Payment, key string) (payment.Payment, bool, error) {
	if m.fail != nil {
		return payment.Payment{}, false, m.fail
	}
	if id, ok := m.byKey[key]; ok {
		if m.byID[id].Request != p.Request {
			return payment.Payment{}, false, postgres.ErrKeyReused
		}
		return *m.byID[id], false, nil
	}
	m.byKey[key], m.byID[p.ID] = p.ID, &p
	return p, true, nil
}

func (m *memoryStore) Get(_ context.Context, id string) (payment.Payment, error) {
	if m.fail != nil {
		return payment.Payment{}, m.fail
	}
	p, ok := m.byID[id]
	if !ok {
		return payment.Payment{}, postgres.ErrNotFound
	}
	return *p, nil
}

func (m *memoryStore) Decide(_ context.Context, id string, d payment.Decision) (payment.Payment, error) {
	p, ok := m.byID[id]
	if !ok {
		return payment.Payment{}, postgres.ErrNotFound
	}
	err := p.Decide(d)
	return *p, err
}

func (m *memoryStore) Ping(context.Context) error { return m.fail }

const validBody = `{"amount_cents":1990,"currency":"BRL","payer_id":"payer-1","merchant_id":"merchant-1"}`

type response struct {
	code   int
	header http.Header
	body   map[string]any
}

func do(t *testing.T, h http.Handler, method, path, body string, header ...string) response {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	r := response{code: rec.Code, header: rec.Header()}
	if rec.Body.Len() > 0 && strings.Contains(rec.Header().Get("Content-Type"), "json") {
		if err := json.Unmarshal(rec.Body.Bytes(), &r.body); err != nil {
			t.Fatalf("response is not JSON: %v", err)
		}
	}
	return r
}

func handlers(s httpapi.Store) (public, internal http.Handler) {
	api := httpapi.New(s, slog.New(slog.NewTextHandler(io.Discard, nil)))
	return api.Public(), api.Internal()
}

func TestCreatePayment(t *testing.T) {
	public, _ := handlers(newMemoryStore())
	r := do(t, public, "POST", "/v1/payments", validBody, "Idempotency-Key", "key-1")
	if r.code != http.StatusCreated {
		t.Fatalf("code = %d, body %v", r.code, r.body)
	}
	if r.body["status"] != "pending" || r.body["amount_cents"] != 1990.0 {
		t.Errorf("body = %v", r.body)
	}
	if want := "/v1/payments/" + r.body["id"].(string); r.header.Get("Location") != want {
		t.Errorf("Location = %q, want %q", r.header.Get("Location"), want)
	}
}

func TestRetryWithTheSameKeyReturnsTheSamePayment(t *testing.T) {
	public, _ := handlers(newMemoryStore())
	first := do(t, public, "POST", "/v1/payments", validBody, "Idempotency-Key", "key-1")
	second := do(t, public, "POST", "/v1/payments", validBody, "Idempotency-Key", "key-1")
	if second.code != http.StatusOK {
		t.Errorf("code = %d, want 200 for a repeated request", second.code)
	}
	if first.body["id"] != second.body["id"] {
		t.Errorf("IDs differ: %v and %v", first.body["id"], second.body["id"])
	}
}

func TestCreateRejectsBadRequests(t *testing.T) {
	cases := map[string]struct {
		body, key string
		code      int
		field     any
	}{
		"no key":        {validBody, "", 400, "Idempotency-Key"},
		"long key":      {validBody, strings.Repeat("k", 129), 400, "Idempotency-Key"},
		"broken JSON":   {`{"amount_cents":`, "k", 400, nil},
		"unknown field": {`{"amount_cents":1,"admin":true}`, "k", 400, nil},
		"float amount":  {`{"amount_cents":19.9}`, "k", 400, nil},
		"trailing data": {validBody + `{}`, "k", 400, nil},
		"zero amount":   {`{"amount_cents":0,"currency":"BRL","payer_id":"a","merchant_id":"b"}`, "k", 422, "amount_cents"},
		"huge body":     {`{"payer_id":"` + strings.Repeat("x", 20_000) + `"}`, "k", 413, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			public, _ := handlers(newMemoryStore())
			r := do(t, public, "POST", "/v1/payments", tc.body, "Idempotency-Key", tc.key)
			if r.code != tc.code {
				t.Errorf("code = %d, want %d (%v)", r.code, tc.code, r.body)
			}
			if got := r.header.Get("Content-Type"); got != "application/problem+json" {
				t.Errorf("Content-Type = %q", got)
			}
			if r.body["field"] != tc.field {
				t.Errorf("field = %v, want %v", r.body["field"], tc.field)
			}
		})
	}
}

func TestKeyReusedWithOtherDataIsAConflict(t *testing.T) {
	public, _ := handlers(newMemoryStore())
	do(t, public, "POST", "/v1/payments", validBody, "Idempotency-Key", "key-1")
	other := strings.Replace(validBody, "1990", "2990", 1)
	if r := do(t, public, "POST", "/v1/payments", other, "Idempotency-Key", "key-1"); r.code != http.StatusConflict {
		t.Errorf("code = %d, want 409", r.code)
	}
}

func TestGetPayment(t *testing.T) {
	public, _ := handlers(newMemoryStore())
	created := do(t, public, "POST", "/v1/payments", validBody, "Idempotency-Key", "key-1")
	if r := do(t, public, "GET", created.header.Get("Location"), ""); r.code != 200 || r.body["id"] != created.body["id"] {
		t.Errorf("Get = %d %v", r.code, r.body)
	}
	if r := do(t, public, "GET", "/v1/payments/unknown", ""); r.code != http.StatusNotFound {
		t.Errorf("unknown payment code = %d, want 404", r.code)
	}
}

func TestInternalErrorsDoNotLeakDetails(t *testing.T) {
	s := newMemoryStore()
	s.fail = errors.New("password authentication failed for user postgres")
	public, _ := handlers(s)
	r := do(t, public, "GET", "/v1/payments/x", "")
	if r.code != http.StatusInternalServerError {
		t.Errorf("code = %d, want 500", r.code)
	}
	if text, _ := json.Marshal(r.body); strings.Contains(string(text), "password") {
		t.Errorf("response leaks the cause: %s", text)
	}
}

func TestDecisionEndpoint(t *testing.T) {
	public, internal := handlers(newMemoryStore())
	created := do(t, public, "POST", "/v1/payments", validBody, "Idempotency-Key", "key-1")
	path := "/internal/v1/payments/" + created.body["id"].(string) + "/decision"

	steps := []struct {
		name, body string
		code       int
	}{
		{"decline without reason", `{"status":"declined"}`, 422},
		{"approve", `{"status":"approved"}`, 200},
		{"approve again", `{"status":"approved"}`, 200},
		{"conflicting decline", `{"status":"declined","reason":"limit_exceeded"}`, 409},
	}
	for _, step := range steps {
		if r := do(t, internal, "PUT", path, step.body); r.code != step.code {
			t.Errorf("%s: code = %d, want %d (%v)", step.name, r.code, step.code, r.body)
		}
	}
	if r := do(t, public, "GET", created.header.Get("Location"), ""); r.body["status"] != "approved" {
		t.Errorf("status = %v, want approved", r.body["status"])
	}
	if r := do(t, internal, "PUT", "/internal/v1/payments/unknown/decision", `{"status":"approved"}`); r.code != 404 {
		t.Errorf("unknown payment code = %d, want 404", r.code)
	}
}

func TestPublicPortDoesNotServeInternalRoutes(t *testing.T) {
	public, _ := handlers(newMemoryStore())
	for _, path := range []string{"/internal/v1/payments/x/decision", "/livez", "/readyz"} {
		if r := do(t, public, "PUT", path, `{"status":"approved"}`); r.code != http.StatusNotFound {
			t.Errorf("%s answered %d on the public port, want 404", path, r.code)
		}
	}
}

func TestProbes(t *testing.T) {
	s := newMemoryStore()
	_, internal := handlers(s)
	if r := do(t, internal, "GET", "/readyz", ""); r.code != 200 {
		t.Errorf("readyz = %d with a healthy database", r.code)
	}
	s.fail = errors.New("database is down")
	if r := do(t, internal, "GET", "/readyz", ""); r.code != http.StatusServiceUnavailable {
		t.Errorf("readyz = %d with the database down, want 503", r.code)
	}
	// Restarting the pod would not fix the database, so liveness must not depend on it.
	if r := do(t, internal, "GET", "/livez", ""); r.code != 200 {
		t.Errorf("livez = %d with the database down, want 200", r.code)
	}
}
