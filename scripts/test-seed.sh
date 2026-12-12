#!/usr/bin/env bash
# Run after generating .local/seed.sql. Use the same image as Compose.
set -euo pipefail
seed=.local/seed.sql
test -s "$seed"
image=$(docker compose config --images postgres)
db=$(docker run --rm -d --network none -e POSTGRES_HOST_AUTH_METHOD=trust "$image")
trap 'docker stop "$db" >/dev/null' EXIT
for attempt in {1..60}; do
    if docker exec "$db" pg_isready -U postgres >/dev/null 2>&1; then break; fi
    sleep 1
done
{
    echo 'CREATE ROLE migrator LOGIN; CREATE SCHEMA alert_engine AUTHORIZATION migrator; SET ROLE migrator;'
    cat db/migrations/*.sql
} | docker exec -i "$db" psql -X -1 -f - -v ON_ERROR_STOP=1 -U postgres

run_seed_psql() {
    docker exec -i "$db" psql -X -qAt -v ON_ERROR_STOP=1 -U migrator -d postgres "$@"
}
counts='SELECT (SELECT count(*) FROM alert_engine.t_instrument), count(*) FROM alert_engine.t_metric'
if sed 's/^rsi[[:space:]]/INVALID /' "$seed" | run_seed_psql; then exit 1; fi
test "$(run_seed_psql -c "$counts")" = '0|0'
run_seed_psql < "$seed"
before=$(run_seed_psql -c "$counts")
test "$(run_seed_psql -c "SELECT count(*) FROM alert_engine.t_instrument WHERE symbol IN ('AAPL','EUR/USD','BTC/USD')")" = 3
test "$(run_seed_psql -c "SELECT parameters->'time_period'->>'default' FROM alert_engine.t_metric WHERE code='rsi' AND is_active")" = 14
if run_seed_psql < "$seed"; then exit 1; fi
test "$(run_seed_psql -c "$counts")" = "$before"
echo "PASS: rollback, import and repeat protection ($before)"
