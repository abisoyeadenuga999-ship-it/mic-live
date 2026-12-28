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
TMP_SQL="${OUT_FILE%.gz}.tmp"

cleanup() {
  rm -f "$TMP_SQL"
}
trap cleanup EXIT INT TERM

# TB-7: Verify pg_dump succeeds with non-empty SQL before compressing (POSIX sh has no pipefail)
docker exec "$CONTAINER" pg_dump -U "$DB_USER" -d "$DB_NAME" --clean --if-exists > "$TMP_SQL"
if [ ! -s "$TMP_SQL" ]; then
  echo "[MIC] ERROR: pg_dump produced an empty backup file." >&2
  exit 1
fi
gzip -c "$TMP_SQL" > "$OUT_FILE"
rm -f "$TMP_SQL"
echo "[MIC] Database backup saved to: $OUT_FILE"
