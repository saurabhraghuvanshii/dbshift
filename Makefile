SHELL := /usr/bin/env bash
export NEXT_TELEMETRY_DISABLED := 1

VERSION := $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/saurabhraghuvanshii/dbshift/internal/buildinfo.Version=$(VERSION)
GO_DIRS := cmd internal tests
COMPOSE := docker compose --env-file .env -f deploy/compose/compose.yaml

.PHONY: help bootstrap dev db-up db-down migrate build build-go build-web fmt fmt-check \
	lint typecheck test-unit test-integration test-e2e audit ci

help: ## Show available commands
	@grep -hE '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/' | expand -t 20

bootstrap: ## Prepare a fresh checkout: .env, dependencies, database, schema
	scripts/bootstrap.sh

dev: build-go ## Run the control plane, gateway and console
	scripts/dev.sh

db-up: ## Start the metadata database
	$(COMPOSE) up --detach --wait

db-down: ## Stop the metadata database and keep its data
	$(COMPOSE) down

migrate: ## Apply pending metadata migrations
	scripts/migrate.sh

build: build-go build-web ## Build everything

build-go:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/ ./cmd/...

build-web:
	pnpm --filter @dbshift/web build

fmt: ## Format all code
	gofmt -w $(GO_DIRS)
	pnpm format

fmt-check:
	@files=$$(gofmt -l $(GO_DIRS)); [[ -z "$$files" ]] || { echo "Run make fmt: $$files"; exit 1; }
	pnpm format:check

lint: ## Lint all code
	go mod tidy -diff
	go vet -tags integration ./...
	go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 -tags integration ./...
	pnpm --filter @dbshift/web lint

typecheck: ## Type-check the TypeScript code
	pnpm -r typecheck

test-unit: ## Run unit tests
	go test -race ./...
	pnpm --filter @dbshift/web test

test-integration: ## Run Go tests against a disposable PostgreSQL
	scripts/test-integration.sh

test-e2e: ## Run browser tests (needs make build)
	scripts/test-e2e.sh

audit: ## Check dependencies for known vulnerabilities
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...
	pnpm audit --audit-level moderate

ci: ## Run every check
	scripts/ci.sh
