# Developer entry points. `make check` is what CI runs.
GO      ?= go
SQLC    ?= sqlc
BIN     := bin/slotreminder
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -X main.version=$(VERSION)

.PHONY: build run vet test test-db check vendor generate generate-api generate-db \
        db-up db-down demo-local demo-local-down migrate-up migrate-reset schema-test lint-spec gen-keys clean

build:
	$(GO) build -ldflags '$(LDFLAGS)' -o $(BIN) ./cmd/slotreminder

run: build
	./$(BIN) serve

vet:
	$(GO) vet ./...

# Unit tests only (DB-backed tests skip themselves without TEST_DATABASE_URL).
test:
	$(GO) test ./...

# Everything, including the tests that need PostgreSQL (see .env.example).
test-db:
	@test -n "$$TEST_DATABASE_URL" || (echo "TEST_DATABASE_URL is not set" && exit 1)
	$(GO) test ./...

check: vet test lint-spec

# After changing imports: refresh go.mod/go.sum and the vendor/ tree that the
# offline build environment uses.
vendor:
	$(GO) mod tidy
	$(GO) mod vendor

generate: generate-db generate-api

# sqlc: brew install sqlc, or SQLC="docker run --rm -v $$(pwd):/src -w /src sqlc/sqlc"
generate-db:
	$(SQLC) generate

generate-api:
	$(GO) tool oapi-codegen -config oapi-codegen.yaml api/openapi.yaml

db-up:
	docker compose up -d --wait

db-down:
	docker compose down

# The whole stack on this machine without a 42 account or any secret (README
# "로컬에서 돌려 보기"): PostgreSQL, the fake intra, the migrations, the demo
# seed and the server, all built from this tree, then a curl walk-through.
demo-local:
	docker compose -f docker-compose.demo.yml up --build -d --wait
	scripts/demo-local-check.sh

demo-local-down:
	docker compose -f docker-compose.demo.yml down -v

migrate-up: build
	./$(BIN) migrate up

migrate-reset: build
	./$(BIN) migrate reset

# Runs the schema behaviour script against the test database (needs psql).
schema-test:
	psql "$$TEST_DATABASE_URL" -v ON_ERROR_STOP=1 -q -f db/model_test.sql | grep -E 'NOTICE:  ok|ERROR' || true

lint-spec:
	npx --yes @redocly/cli@1 lint api/openapi.yaml

gen-keys:
	@echo "STATE_HMAC_KEY=$$(openssl rand -base64 32)"
	@echo "TOKEN_ENC_KEYS=1:$$(openssl rand -base64 32)"

clean:
	rm -rf bin
