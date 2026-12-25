SHELL := /usr/bin/env bash
export NEXT_TELEMETRY_DISABLED := 1

VERSION := $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X github.com/saurabhraghuvanshii/dbshift/internal/buildinfo.Version=$(VERSION)
GO_DIRS := cmd internal scripts tests
COMPOSE := docker compose --env-file .env -f deploy/compose/compose.yaml

.PHONY: help bootstrap dev db-up db-down lab-up lab-fixtures lab-workload lab-check migrate build build-go build-web fmt fmt-check \
	lint typecheck test-unit test-integration test-e2e audit ci

help: ## Show available commands
	@grep -hE '^[a-z0-9-]+:.*## ' $(MAKEFILE_LIST) | sed 's/:.*## /\t/' | expand -t 20

bootstrap: ## Prepare a fresh checkout: .env, dependencies, database, schema
	scripts/bootstrap.sh

dev: build-go ## Run the control plane, gateway and console
	scripts/dev.sh

db-up: ## Start the metadata database and the lab identity provider
	$(COMPOSE) up --detach --wait

db-down: ## Stop all containers and keep their data
	$(COMPOSE) --profile lab down

lab-up: build-go ## Start a disposable source and target PostgreSQL
	scripts/lab-certs.sh .local/lab-tls .local/lab-agent
	$(COMPOSE) --profile lab up --detach --wait
	@# A target that follows the source has its role from there, and is read-only.
	@for server in lab-source lab-target; do \
		[[ "$$(scripts/lab-psql.sh $$server -tAc 'SELECT pg_is_in_recovery()')" == t ]] || \
		scripts/lab-psql.sh $$server --quiet <deploy/compose/lab-role.sql || exit 1; done
	@echo "Source 127.0.0.1:55441, replication address lab-source:5432"
	@echo "Target 127.0.0.1:55442, agent address 127.0.0.1:55443 (ports can be changed in .env)"
	@grep -q '^DBSHIFT_ALLOWED_DESTINATIONS=.*55443' .env || echo "Allow the agent: set DBSHIFT_ALLOWED_DESTINATIONS=127.0.0.1/32:55441-55443 in .env, then restart make dev"
	@echo "Database postgres, user dbshift, password DBSHIFT_LAB_POSTGRES_PASSWORD from .env"
	@echo "CA certificate: .local/lab-tls/ca.crt"

migrate: ## Apply pending metadata migrations
	scripts/migrate.sh

lab-fixtures: ## Add example databases to the lab source, some deliberately incompatible
	scripts/lab-psql.sh lab-source --quiet <tests/fixtures/source.sql
	@echo "Added fixture_ready and fixture_incompatible to the lab source"

lab-workload: build-go ## Write to the lab source for 30 seconds, recording every outcome
	scripts/lab-workload.sh run

lab-check: build-go ## Look on the lab target for writes that were lost
	scripts/lab-workload.sh check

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
