.DEFAULT_GOAL := ai-check

.PHONY: ai-setup ai-check

ai-setup:
	bash scripts/ai-setup.sh

ai-check:
	python3 -B scripts/ai-check.py

COMPOSE := docker compose -f compose.yaml
export DB_SECRET_DIR ?= $(CURDIR)/.local/db

.PHONY: up frontend-up api-up db-up db-migrate migrate psql down test-db

up: check-daily-key
	@bash backend/scripts/db-secrets.sh
	$(COMPOSE) up --detach --build --wait --wait-timeout 90 daily-cron api frontend

frontend-up:
	@bash backend/scripts/db-secrets.sh
	$(COMPOSE) up --detach --build --wait --wait-timeout 90 frontend

api-up:
	@bash backend/scripts/db-secrets.sh
	$(COMPOSE) up --detach --build --wait --wait-timeout 90 api

db-up:
	@bash backend/scripts/db-secrets.sh
	$(COMPOSE) up --detach --wait --wait-timeout 60 postgres

db-migrate: db-up
	$(COMPOSE) run --rm --build --no-deps migrate

migrate: db-migrate
	bash backend/scripts/schema-dump.sh db/schema

psql:
	$(COMPOSE) exec postgres psql -X -U migrator -d alert_engine

down:
	$(COMPOSE) down

test-db:
	go test -mod=readonly -tags=integration -count=1 -timeout=4m -v ./backend/cmd/migrate ./backend/cmd/daily-cron ./backend/app/daily

export TWELVE_DATA_KEY_FILE ?= $(HOME)/.tokens/twelwedata
export API_UID ?= $(shell id -u)
export API_MARKET_KEY_FILE ?= $(if $(wildcard $(TWELVE_DATA_KEY_FILE)),$(TWELVE_DATA_KEY_FILE),$(CURDIR)/backend/build/offline)
export DAILY_CRON_UID ?= $(shell id -u)

.PHONY: daily-cron check-daily-key
check-daily-key:
	@test -f "$(TWELVE_DATA_KEY_FILE)" && test -r "$(TWELVE_DATA_KEY_FILE)" && test -s "$(TWELVE_DATA_KEY_FILE)" || { echo "Set TWELVE_DATA_KEY_FILE to a readable, non-empty key file" >&2; exit 1; }

daily-cron: check-daily-key
	@bash backend/scripts/db-secrets.sh
	$(COMPOSE) up --detach --build --wait --wait-timeout 60 daily-cron

export EVAL_TOKEN_FILE ?= $(HOME)/.tokens/alert-engine-eval
export WORKER_UID ?= $(shell id -u)

.PHONY: rules-worker test-worker
rules-worker: check-daily-key
	@test -f "$(EVAL_TOKEN_FILE)" && test -r "$(EVAL_TOKEN_FILE)" && test -s "$(EVAL_TOKEN_FILE)" || { echo "Set EVAL_TOKEN_FILE to a readable, non-empty token file" >&2; exit 1; }
	@bash backend/scripts/db-secrets.sh
	$(COMPOSE) up --detach --build --wait --wait-timeout 60 rules-worker

test-worker:
	go test -race -mod=readonly -tags=integration -count=1 -timeout=5m ./backend/app/stream/... ./backend/cmd/rules-worker

REDOCLY_VERSION := 2.78.0
REDOCLY_CONFIG := backend/build/openapi/redocly.yaml
OPENAPI_BUNDLE := backend/api/bundle/openapi.yaml
export REDOCLY_TELEMETRY := off
export REDOCLY_SUPPRESS_UPDATE_NOTICE := true

.PHONY: api-bundle gen api-docs

api-bundle:
	@test "$$(redocly --version)" = "$(REDOCLY_VERSION)" || { echo "Install @redocly/cli@$(REDOCLY_VERSION)" >&2; exit 1; }
	redocly lint --config $(REDOCLY_CONFIG) alert-engine
	redocly bundle --config $(REDOCLY_CONFIG) alert-engine

gen: api-bundle
	go tool ogen --config backend/build/openapi/ogen.yaml --target backend/api/codegen --package codegen --clean $(OPENAPI_BUNDLE)

api-docs: api-bundle
	mkdir -p .local/api-docs
	cp $(OPENAPI_BUNDLE) .local/api-docs/openapi.yaml
	redocly build-docs --config $(REDOCLY_CONFIG) --inlineBundle --output .local/api-docs/index.html $(OPENAPI_BUNDLE)

.PHONY: test-api
test-api:
	go test -mod=readonly -tags=integration -count=1 -timeout=5m -v ./backend/cmd/api
