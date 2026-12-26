# My Incurred Cost (MIC) — v4 Self-Hosted Platform

Unified per-site infrastructure cost attribution, live usage metering, shared-site tenant margins, provider-vs-metered cross-checking, cPanel space & multi-cloud syncing, and signed budget-alert webhooks — built on **Go 1.27 + PostgreSQL 16 + React 18**.

- **Zero External Phone-Home:** Fonts (`IBM Plex Sans` & `IBM Plex Mono`) are bundled locally in `/fonts/*.woff2`, `telemetry` is disabled (`false`), `Referrer-Policy: no-referrer` is enforced, and zero third-party analytics or tracking SDKs are loaded.
- **Exact Money Math:** Every currency amount, unit rate, rollup, and split uses PostgreSQL `numeric(20,8)` — never `float`.
- **Rule 7 Secret Isolation:** Raw cloud/cPanel/SMTP secrets live strictly in `.env` (never in PostgreSQL).

---

## 1. One-Command Self-Hosting (Clean Machine / Cloud VPS)

Requires only **Docker** (with Docker Compose v2):

```bash
./scripts/selfhost.sh
```

What `./scripts/selfhost.sh` does automatically:
1. Creates `.env` from `.env.example` (if missing) with a randomly generated `POSTGRES_PASSWORD`.
2. Compiles the React SPA + static Go binary inside `Dockerfile.selfhost` and launches **2 lightweight containers** (`mic-selfhost-db` + `mic-selfhost-app`).
3. Applies `db/migrations/001_v4_schema.sql` idempotently on boot and serves both the web UI and `/api/*` at **`http://localhost:8090`** (override port via `MIC_SELFHOST_PORT=80` in `.env`).

### Deploying 24/7 (So Your Laptop Can Stay Closed)
- **\$0/mo Serverless Option (Render / Koyeb + Neon Free Postgres):** Deploy `Dockerfile.selfhost` as a Docker Web Service, set `DATABASE_URL` to your Neon PostgreSQL connection string, and add any optional `.env` provider tokens in the host's environment settings.
- **24/7 Linux VM / VPS Option (Oracle Always-Free VM, Hetzner, Lightsail, DigitalOcean):**
  ```bash
  git clone <your-repo-url> mic && cd mic
  ./scripts/selfhost.sh
  ```
  Point Caddy (`reverse_proxy localhost:8090`) or a named Cloudflare Tunnel at `localhost:8090` for automatic `https://` TLS.

---

## 2. Database Backups & Restore

```bash
# Create timestamped gzipped backup in ./backups/
./scripts/backup.sh

# Restore from a backup archive
./scripts/restore.sh backups/mic-YYYYMMDD-HHMMSSZ.sql.gz
```

---

## 3. Local Development Mode (Hot-Reload)

```bash
cp .env.example .env
docker compose up --build -d
```
- **Web UI (Vite HMR):** `http://localhost:5173`
- **Go API:** `http://localhost:8080/api/health`
- **Supported Connections (`/app/integrations`):** `AWS` (STS `AssumeRole` + External ID), `cPanel Space` (UAPI `:2083` Disk GB, Bandwidth GB & pro-rated hosting plan), `Vercel`, `Cloudflare`, `GCP` (BigQuery Billing Export), and `Azure` (Cost Management Reader).
