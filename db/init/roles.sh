#!/bin/sh
# Set up login roles on a fresh volume without passing passwords as SQL or command arguments.
set -eu

for role in migrator api rules_worker; do
    password=$(cat "/run/secrets/${role}_password")
    test -n "$password"
    printf '%s\n%s\n' "$password" "$password" |
        psql -X -w -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB" \
            -c "CREATE ROLE $role LOGIN" -c "\\password $role"
done
