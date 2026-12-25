CREATE TABLE payments (
    id              uuid        PRIMARY KEY,
    idempotency_key text        NOT NULL,
    amount_cents    bigint      NOT NULL CHECK (amount_cents > 0),
    currency        text        NOT NULL,
    payer_id        text        NOT NULL,
    merchant_id     text        NOT NULL,
    status          text        NOT NULL CHECK (status IN ('pending', 'approved', 'declined')),
    reason          text        NOT NULL DEFAULT '',
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    UNIQUE (merchant_id, idempotency_key)
);

-- Messages wait here until the queue confirms them. A row is deleted once sent.
CREATE TABLE outbox (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    payload       jsonb       NOT NULL,
    trace_context jsonb       NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now()
);
