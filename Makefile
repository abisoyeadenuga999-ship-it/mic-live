.PHONY: up down selfhost selfhost-down backup db logs migrate dev-api dev-web test

# Production single-command self-hosting (PostgreSQL 16 + single-binary Go API & compiled React SPA)
selfhost:
	./scripts/selfhost.sh

selfhost-down:
	docker compose -p mic-selfhost -f docker-compose.selfhost.yml down

backup:
	./scripts/backup.sh

# Local hot-reload development stack (:5173 Vite + :8080 Go API + :5432 Postgres 16)
up:
	docker compose up --build -d

down:
	docker compose down

db:
	docker compose up -d postgres

migrate:
	docker compose exec -T postgres psql -U $${POSTGRES_USER:-mic} -d $${POSTGRES_DB:-mic} < db/migrations/001_v4_schema.sql

logs:
	docker compose logs -f

dev-api:
	cd backend && DATABASE_URL=$${DATABASE_URL:-postgres://mic:mic_local_dev@localhost:5432/mic?sslmode=disable} go run ./cmd/api

dev-web:
	cd frontend && npm run dev

test:
	cd backend && go test ./...
