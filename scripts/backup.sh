#!/usr/bin/env sh
# Create a timestamped gzipped PostgreSQL backup of MIC.
set -eu

ROOT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT_DIR"

CONTAINER="${MIC_DB_CONTAINER:-mic-postgres}"
if ! docker ps --format '{{.Names}}' | grep -qx "$CONTAINER"; then
  CONTAINER="mic-selfhost-db"
fi

DB_USER="${POSTGRES_USER:-mic}"
DB_NAME="${POSTGRES_DB:-mic}"
mkdir -p backups
OUT_FILE="backups/mic-$(date -u +%Y%m%d-%H%M%SZ).sql.gz"

docker exec "$CONTAINER" pg_dump -U "$DB_USER" -d "$DB_NAME" --clean --if-exists | gzip > "$OUT_FILE"
echo "[MIC] Database backup saved to: $OUT_FILE"
