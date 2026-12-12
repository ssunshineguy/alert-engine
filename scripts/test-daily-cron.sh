#!/usr/bin/env bash
# Exercise the real scheduler with an empty database and no provider access.
set -euo pipefail

unset MAKEFLAGS MAKEOVERRIDES MFLAGS GNUMAKEFLAGS
temp=$(mktemp -d)
export COMPOSE_PROJECT_NAME="daily-cron-test-$(openssl rand -hex 8)"
export DB_SECRET_DIR="$temp/db" PG_HOST_PORT=0 API_HOST_PORT=0 WORKER_HOST_PORT=0 FRONTEND_HOST_PORT=0 LOG_LEVEL=info
export TWELVE_DATA_KEY_FILE="$temp/key" DAILY_CRON_UID="$(id -u)"
compose=(docker compose -f compose.yaml)
cleanup() {
    "${compose[@]}" down --volumes --rmi local
    rm -rf "$temp"
}
trap cleanup EXIT

if make up; then
    echo "Expected make up to reject a missing key" >&2
    exit 1
fi
(umask 077; printf 'fixture' > "$TWELVE_DATA_KEY_FILE")
make up
[[ $("${compose[@]}" port postgres 5432) == 127.0.0.1:* ]]
[[ $("${compose[@]}" port api 8080) == 127.0.0.1:* ]]
id=$("${compose[@]}" ps -q daily-cron)
[[ $(docker inspect -f '{{.HostConfig.RestartPolicy.Name}}' "$id") == unless-stopped ]]

wait_for_cycles() {
    local expected=$1 started=$2 deadline=$((SECONDS + $3))
    while (( SECONDS < deadline )); do
        if docker logs --since "$started" "$id" 2>&1 | awk -v n="$expected" \
            '/daily refresh complete/ {count++} END {exit (count < n)}'; then
            return
        fi
        sleep 1
    done
    echo "Timed out waiting for $expected refresh cycles" >&2
    return 1
}

started=$(docker inspect -f '{{.State.StartedAt}}' "$id")
wait_for_cycles 2 "$started" 75
[[ $(docker inspect -f '{{.RestartCount}}' "$id") == 0 ]]
docker kill --signal=SIGABRT "$id" >/dev/null
for attempt in {1..30}; do
    if [[ $(docker inspect -f '{{.RestartCount}} {{.State.Running}}' "$id") == "1 true" ]]; then
        break
    fi
    sleep 1
done
restarted=$(docker inspect -f '{{.State.StartedAt}}' "$id")
[[ $restarted != "$started" ]]
wait_for_cycles 1 "$restarted" 20
[[ $(docker inspect -f '{{.RestartCount}}' "$id") == 1 ]]
echo "PASS: automatic startup, scheduled refresh and recovery after a crash"
