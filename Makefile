.PHONY: run-server run-pipeline test build migrate migrate-down sqlc-gen discover score top contacts draft send

# Auto-load .env so you never need to `source .env` manually
-include .env
export

GOOSE := $(shell go env GOPATH)/bin/goose

# ── Build ──────────────────────────────────────────────────────────────────────

build:
	go build -o bin/server   ./cmd/server
	go build -o bin/pipeline ./cmd/pipeline

# ── Run ───────────────────────────────────────────────────────────────────────

run-server:
	go run ./cmd/server

run-pipeline:
	go run ./cmd/pipeline $(ARGS)

discover:
	go run ./cmd/pipeline discover

score:
	go run ./cmd/pipeline score

top:
	go run ./cmd/pipeline top $(or $(N),30)

contacts:
	go run ./cmd/pipeline contacts $(or $(N),30)

draft:
	go run ./cmd/pipeline draft $(or $(N),20)

send:
	go run ./cmd/pipeline send

# ── Test ──────────────────────────────────────────────────────────────────────

test:
	go test ./...

# ── Migrations (goose) ────────────────────────────────────────────────────────

migrate:
	$(GOOSE) -dir migrations postgres "$(DATABASE_URL)" up

migrate-down:
	$(GOOSE) -dir migrations postgres "$(DATABASE_URL)" down

# ── SQLC ──────────────────────────────────────────────────────────────────────

sqlc-gen:
	sqlc generate
