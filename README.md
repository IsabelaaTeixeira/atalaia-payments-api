# payments-api

**English** | [Português](README.pt-BR.md)

Receives simulated payments, stores them in PostgreSQL and queues them for authorization. Example service of the [Atalaia](https://github.com/IsabelaaTeixeira/atalaia) platform. No real payment is processed.

## How it works

1. `POST /v1/payments` saves the payment as `pending`, together with a message, in one transaction.
2. A background loop sends the stored messages to SQS and removes them once SQS confirms.
3. [authorizer](https://github.com/IsabelaaTeixeira/atalaia-authorizer) reads the message and reports the decision.

Saving the message with the payment is the *transactional outbox* pattern. If the queue is down, payments are still accepted and the messages go out later. A message may be sent twice after a crash, so the decision endpoint accepts repeats.

## API

| Port | Route | Purpose |
|---|---|---|
| 8080 | `POST /v1/payments` | Create a payment. Requires the `Idempotency-Key` header |
| 8080 | `GET /v1/payments/{id}` | Read a payment |
| 8081 | `PUT /internal/v1/payments/{id}/decision` | Approve or decline |
| 8081 | `GET /livez`, `GET /readyz` | Probes |

Port 8081 must never be exposed outside the cluster. It has no authentication.

```bash
curl -i localhost:8080/v1/payments -H 'Idempotency-Key: order-42' \
  -d '{"amount_cents":1990,"currency":"BRL","payer_id":"ana","merchant_id":"bookstore"}'
```

Repeating a request with the same key returns the first payment. Errors follow RFC 9457.

## Settings

| Variable | Default | Meaning |
|---|---|---|
| `DATABASE_URL` | required | PostgreSQL address |
| `QUEUE_URL` | required | SQS queue address |
| `PUBLIC_ADDR` | `:8080` | Public port |
| `INTERNAL_ADDR` | `:8081` | Internal port |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | off | Where traces and metrics go |

## Development

Requirements: Go 1.27, Docker and `make`.

```bash
make test    # starts PostgreSQL and a local SQS, then runs every test
make clean   # stops them
```

To run it with the rest of the system, use `make services-up` in the platform repository.
