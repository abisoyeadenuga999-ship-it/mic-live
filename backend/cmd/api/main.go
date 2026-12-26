package main

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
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

	go runScheduledCloudAutoSync(ctx, conn)
	go runHourlyUsageRollup(ctx, conn)
	go runDailyRetentionCleanup(ctx, conn)

	srv := server.New(conn, frontendOrigin)
	httpServer := &http.Server{
		Addr:              ":" + port,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpServer.Shutdown(shutdownCtx)
	}()

	log.Printf("MIC v4 Phase 5 API listening on http://localhost:%s", port)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http server stopped: %v", err)
	}
}

// runScheduledCloudAutoSync checks every 15 minutes for active cloud integrations (AWS, GCP, Azure, Cloudflare, Vercel) due for sync.
func runScheduledCloudAutoSync(ctx context.Context, conn *sql.DB) {
	ticker := time.NewTicker(15 * time.Minute)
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

// runHourlyUsageRollup folds unrolled raw usage_events into hour/day/month usage_rollups every hour.
func runHourlyUsageRollup(ctx context.Context, conn *sql.DB) {
	runOnce := func() {
		rCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		res, err := metering.RunRollup(rCtx, conn)
		if err != nil {
			log.Printf("hourly usage rollup error: %v", err)
		} else if res.EventsRolled > 0 {
			log.Printf("hourly usage rollup folded %d event(s)", res.EventsRolled)
		}
		if _, err := billing.RecomputeOpenTotals(rCtx, conn, ""); err != nil {
			log.Printf("hourly billing totals recompute error: %v", err)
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
