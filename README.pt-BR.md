# payments-api

[English](README.md) | **Português**

Recebe pagamentos simulados, grava no PostgreSQL e coloca na fila de autorização. Serviço de exemplo da plataforma [Atalaia](https://github.com/IsabelaaTeixeira/atalaia). Nenhum pagamento real é processado.

## Como funciona

1. `POST /v1/payments` grava o pagamento como `pending`, junto com uma mensagem, em uma única transação.
2. Um processo em segundo plano envia as mensagens gravadas ao SQS e as remove quando ele confirma.
3. O [authorizer](https://github.com/IsabelaaTeixeira/atalaia-authorizer) lê a mensagem e informa a decisão.

Gravar a mensagem junto com o pagamento é o padrão *transactional outbox*. Se a fila cair, os pagamentos continuam sendo aceitos, e as mensagens saem depois. Uma queda do serviço pode repetir uma mensagem, por isso a rota de decisão aceita repetições.

## API

| Porta | Rota | Para que serve |
|---|---|---|
| 8080 | `POST /v1/payments` | Criar um pagamento. Exige o cabeçalho `Idempotency-Key` |
| 8080 | `GET /v1/payments/{id}` | Consultar um pagamento |
| 8081 | `PUT /internal/v1/payments/{id}/decision` | Aprovar ou recusar |
| 8081 | `GET /livez`, `GET /readyz` | Sondas |

A porta 8081 nunca deve ser exposta fora do cluster. Ela não tem autenticação.

```bash
curl -i localhost:8080/v1/payments -H 'Idempotency-Key: pedido-42' \
  -d '{"amount_cents":1990,"currency":"BRL","payer_id":"ana","merchant_id":"livraria"}'
```

Repetir o pedido com a mesma chave devolve o primeiro pagamento. Os erros seguem a RFC 9457.

## Configuração

| Variável | Padrão | Significado |
|---|---|---|
| `DATABASE_URL` | obrigatória | Endereço do PostgreSQL |
| `QUEUE_URL` | obrigatória | Endereço da fila SQS |
| `PUBLIC_ADDR` | `:8080` | Porta pública |
| `INTERNAL_ADDR` | `:8081` | Porta interna |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | desligado | Destino de rastros e métricas |

## Desenvolvimento

Requisitos: Go 1.27, Docker e `make`.

```bash
make test    # sobe PostgreSQL e um SQS local e roda todos os testes
make clean   # desliga os dois
```

Para rodar com o resto do sistema, use `make services-up` no repositório da plataforma.
