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
