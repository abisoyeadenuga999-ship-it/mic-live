#!/usr/bin/env sh
# One-command clean-machine self-hosting launcher for My Incurred Cost (MIC).
set -eu

ROOT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT_DIR"

if [ ! -f .env ]; then
  cp .env.example .env
  if command -v openssl >/dev/null 2>&1; then
    RAND_PW=$(openssl rand -hex 16)
    sed "s/^POSTGRES_PASSWORD=.*/POSTGRES_PASSWORD=${RAND_PW}/" .env > .env.tmp && mv .env.tmp .env
  fi
  echo "[MIC] Created .env from .env.example with a fresh PostgreSQL password."
fi

PORT_OUT="${MIC_SELFHOST_PORT:-8090}"
echo "[MIC] Building and starting self-hosted MIC (2 containers: PostgreSQL 16 + single-binary MIC app)..."
docker compose -p mic-selfhost -f docker-compose.selfhost.yml up --build -d

echo "[MIC] Waiting for http://localhost:${PORT_OUT}/api/health ..."
i=0
while [ "$i" -lt 30 ]; do
  if curl -fsS "http://localhost:${PORT_OUT}/api/health" >/dev/null 2>&1; then
    echo "[MIC] Self-hosted MIC is live at: http://localhost:${PORT_OUT}"
    exit 0
  fi
  i=$((i + 1))
  sleep 1
done

echo "[MIC] Containers started; check 'docker compose -p mic-selfhost -f docker-compose.selfhost.yml logs' if still warming up."
