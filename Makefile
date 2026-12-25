.DEFAULT_GOAL := help
export TEST_DATABASE_URL ?= postgres://postgres:test@127.0.0.1:55432/payments?sslmode=disable
export TEST_SQS_ENDPOINT ?= http://127.0.0.1:59324
COMPOSE := docker compose -f compose.test.yaml

.PHONY: help deps test clean image

help: ## List the commands
	@grep -E '^[a-z-]+:.*## ' $(MAKEFILE_LIST) | awk -F ':.*## ' '{printf "  %-8s %s\n", $$1, $$2}'

deps: ## Start PostgreSQL and a local SQS for the tests
	$(COMPOSE) up -d --wait

test: deps ## Run every test, with the race detector
	go vet ./...
	go test -race ./...

clean: ## Stop the test dependencies
	$(COMPOSE) down -v

image: ## Build the container image
	docker build -t payments-api:dev .
