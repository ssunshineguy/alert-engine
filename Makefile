.DEFAULT_GOAL := ai-check

.PHONY: ai-setup ai-check

ai-setup:
	bash scripts/ai-setup.sh

ai-check:
	python3 -B scripts/ai-check.py

COMPOSE := docker compose -f compose.yaml
export DB_SECRET_DIR ?= $(CURDIR)/.local/db

.PHONY: up db-up db-migrate migrate psql down test-db

up: db-migrate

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
	go test -mod=readonly -tags=integration -count=1 -timeout=4m -v ./backend/cmd/migrate ./backend/cmd/daily-cron

.PHONY: daily-cron
daily-cron: db-migrate
	PGHOST=127.0.0.1 PGPORT=$${PG_HOST_PORT:-15433} PGDATABASE=alert_engine PGUSER=rules_worker \
	PGSSLMODE=disable PGPASSWORD_FILE="$(DB_SECRET_DIR)/rules_worker" \
	TWELVE_DATA_KEY_FILE="$${TWELVE_DATA_KEY_FILE:-$$HOME/.tokens/twelwedata}" \
	go run -mod=readonly ./backend/cmd/daily-cron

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
