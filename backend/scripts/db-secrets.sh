#!/usr/bin/env bash
# Generate the local Compose passwords once, before PostgreSQL initializes its volume.
set -euo pipefail

umask 077
mkdir -p "${DB_SECRET_DIR:?}"
if [[ -n $(find "$DB_SECRET_DIR" -prune ! -perm 0700 -print) ]]; then
    echo "DB_SECRET_DIR must be a private directory (mode 0700)" >&2
    exit 1
fi
for role in postgres migrator api rules_worker; do
    file="$DB_SECRET_DIR/$role"
    if [[ ! -e "$file" ]]; then
        temp=$(mktemp "$DB_SECRET_DIR/.password.XXXXXXXX")
        openssl rand -hex 32 > "$temp"
        # Compose mounts each file into containers with different UIDs. The parent stays private.
        chmod 0444 "$temp"
        mv -n "$temp" "$file"
        [[ ! -e "$temp" ]] || rm -f "$temp"
    fi
    [[ -s "$file" ]] || { echo "Empty database secret for $role" >&2; exit 1; }
done
