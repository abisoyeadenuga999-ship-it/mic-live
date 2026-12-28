package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bisoye/mic/backend/internal/billing"
	"github.com/bisoye/mic/backend/internal/db"
	"github.com/bisoye/mic/backend/internal/metering"
	"github.com/bisoye/mic/backend/internal/providers"
	"github.com/bisoye/mic/backend/internal/server"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	port := envOr("PORT", "8080")
	dbURL := envOr("DATABASE_URL", "postgres://mic:mic_local_dev@localhost:5432/mic?sslmode=disable")
	frontendOrigin := envOr("FRONTEND_ORIGIN", "http://localhost:5173")

	conn, err := db.Connect(ctx, dbURL)
	if err != nil {
		log.Fatalf("database connection failed: %v", err)
	}
	defer conn.Close()

	if err := db.EnsureSchema(ctx, conn); err != nil {
		log.Fatalf("schema migration failed: %v", err)
	}
	log.Println("PostgreSQL 15+ v4 schema verified")

	go runScheduledCloudAutoSync(ctx, conn, dbURL)
	go runHourlyUsageRollup(ctx, conn)
	go runDailyRetentionCleanup(ctx, conn)

	srv := server.New(conn, frontendOrigin)
	go srv.StartMaintenance(ctx)
	httpServer := &http.Server{
		Addr:              ":" + port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("MIC v4 Phase 6 API listening on http://localhost:%s", port)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http server stopped: %v", err)
	}
}

// syncPollInterval selects a Neon-friendly cloud sync cadence (TB-2):
// defaults to 6h on Render/Neon serverless Postgres so idle DB compute scales to zero,
// or 60m on local/self-hosted Postgres, overridable via SYNC_POLL_INTERVAL_MINUTES.
func syncPollInterval(dbURL string) time.Duration {
	if raw := strings.TrimSpace(os.Getenv("SYNC_POLL_INTERVAL_MINUTES")); raw != "" {
		if mins, err := strconv.Atoi(raw); err == nil && mins >= 5 {
			return time.Duration(mins) * time.Minute
		}
	}
	if strings.TrimSpace(os.Getenv("RENDER")) != "" || strings.Contains(strings.ToLower(dbURL), "neon.tech") {
		return 6 * time.Hour
	}
	return 1 * time.Hour
}

// runScheduledCloudAutoSync periodically checks for active cloud integrations due for sync.
func runScheduledCloudAutoSync(ctx context.Context, conn *sql.DB, dbURL string) {
	interval := syncPollInterval(dbURL)
	log.Printf("cloud auto-sync scheduler interval: %s", interval)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			syncDueIntegrations(ctx, conn)
		}
	}
}

func syncDueIntegrations(ctx context.Context, conn *sql.DB) {
	rows, err := conn.QueryContext(ctx, `
		SELECT id, user_id, provider
		FROM integrations
		WHERE status = 'active'
		  AND (
		        last_synced_at IS NULL
		     OR last_synced_at <= now() - (sync_interval_hours * interval '1 hour')
		  )
	`)
	if err != nil {
		log.Printf("scheduler query error: %v", err)
		return
	}
	defer rows.Close()

	type due struct {
		id       string
		userID   string
		provider string
	}
	var list []due
	for rows.Next() {
		var d due
		if err := rows.Scan(&d.id, &d.userID, &d.provider); err == nil {
			list = append(list, d)
		}
	}

	for _, d := range list {
		syncCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		res, err := providers.SyncIntegration(syncCtx, conn, d.id, d.userID)
		cancel()
		if err != nil {
			log.Printf("scheduled %s sync failed for integration %s: %v", d.provider, d.id, err)
		} else {
			log.Printf("scheduled %s sync succeeded for integration %s (%d lines, %d snapshots)", d.provider, d.id, res.LinesUpserted, res.Snapshots)
		}
	}
}

// runHourlyUsageRollup folds unrolled raw usage_events into hour/day/month usage_rollups every hour,
// skipping database writes completely during idle hours when no new events arrived (TB-2).
func runHourlyUsageRollup(ctx context.Context, conn *sql.DB) {
	runOnce := func() {
		if !metering.ConsumeEventsPending() {
			return
		}
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		res, err := metering.RunRollup(rCtx, conn)
		if err != nil {
			metering.MarkEventsPending()
			log.Printf("hourly usage rollup error: %v", err)
			return
		}
		if res.EventsRolled > 0 {
			log.Printf("hourly usage rollup folded %d event(s)", res.EventsRolled)
			if _, err := billing.RecomputeOpenTotals(rCtx, conn, ""); err != nil {
				log.Printf("hourly billing totals recompute error: %v", err)
			}
		}
	}

	runOnce()
	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			runOnce()
		}
	}
}

// runDailyRetentionCleanup enforces Rule 9 raw event expiration every 24 hours.
func runDailyRetentionCleanup(ctx context.Context, conn *sql.DB) {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			deleted, err := billing.RunRetentionCleanup(cCtx, conn)
			cancel()
			if err != nil {
				log.Printf("daily retention cleanup error: %v", err)
			} else if deleted > 0 {
				log.Printf("daily retention cleanup removed %d expired raw event(s)", deleted)
			}
		}
	}
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
