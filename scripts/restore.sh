#!/usr/bin/env sh
# Restore a gzipped MIC PostgreSQL backup created by scripts/backup.sh.
set -eu

if [ "${1:-}" = "" ] || [ ! -f "$1" ]; then
  echo "Usage: ./scripts/restore.sh backups/mic-YYYYMMDD-HHMMSSZ.sql.gz" >&2
  exit 1
fi

CONTAINER="${MIC_DB_CONTAINER:-mic-postgres}"
if ! docker ps --format '{{.Names}}' | grep -qx "$CONTAINER"; then
  CONTAINER="mic-selfhost-db"
fi

DB_USER="${POSTGRES_USER:-mic}"
DB_NAME="${POSTGRES_DB:-mic}"

gunzip -c "$1" | docker exec -i "$CONTAINER" psql -v ON_ERROR_STOP=1 -U "$DB_USER" -d "$DB_NAME"
echo "[MIC] Restored backup from: $1"
