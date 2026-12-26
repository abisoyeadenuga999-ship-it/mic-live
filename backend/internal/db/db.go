package db

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func Connect(ctx context.Context, databaseURL string) (*sql.DB, error) {
	conn, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return nil, fmt.Errorf("open postgres: %w", err)
	}
	conn.SetMaxOpenConns(15)
	conn.SetMaxIdleConns(5)
	conn.SetConnMaxLifetime(30 * time.Minute)

	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := conn.PingContext(pingCtx); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	return conn, nil
}

// EnsureSchema idempotently applies 001_v4_schema.sql on startup so local and Docker runs always match.
func EnsureSchema(ctx context.Context, conn *sql.DB) error {
	candidates := []string{
		"/app/migrations/001_v4_schema.sql",
		"../db/migrations/001_v4_schema.sql",
		"db/migrations/001_v4_schema.sql",
	}
	var sqlBytes []byte
	var err error
	for _, p := range candidates {
		clean := filepath.Clean(p)
		sqlBytes, err = os.ReadFile(clean)
		if err == nil {
			break
		}
	}
	if len(sqlBytes) == 0 {
		return fmt.Errorf("could not locate 001_v4_schema.sql: %w", err)
	}
	if _, execErr := conn.ExecContext(ctx, string(sqlBytes)); execErr != nil {
		return fmt.Errorf("apply schema migration: %w", execErr)
	}
	return nil
}
