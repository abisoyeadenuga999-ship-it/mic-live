package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/bisoye/mic/backend/internal/auth"
	"github.com/bisoye/mic/backend/internal/billing"
	"github.com/bisoye/mic/backend/internal/providers"
)

var phase5UUIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// GET /api/costs/ranking?rank_by=cost|billed_usage|margin
// Returns every site plus unallocated in one set-based PostgreSQL numeric(20,8) query,
// ranked by cost, billed_usage, or margin, with delta since last refresh and delta vs. previous period.
func (s *Server) handleCostRanking(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rankBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("rank_by")))
	if rankBy == "" {
		rankBy = "cost"
	}
	var orderExpr string
	switch rankBy {
	case "cost":
		orderExpr = "combined.cur_cost DESC, combined.is_unallocated ASC, combined.label ASC"
	case "billed_usage":
		orderExpr = "combined.cur_usage DESC, combined.cur_cost DESC, combined.is_unallocated ASC, combined.label ASC"
	case "margin":
		orderExpr = "combined.cur_margin DESC, combined.cur_cost DESC, combined.is_unallocated ASC, combined.label ASC"
	default:
		writeError(w, http.StatusBadRequest, "rank_by must be cost, billed_usage, or margin")
		return
	}

	nowUTC := time.Now().UTC()
	periodStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	periodEnd := periodStart.AddDate(0, 1, 0)
	prevStart := periodStart.AddDate(0, -1, 0)
	daysElapsed := nowUTC.Day()
	daysInMonth := int(periodEnd.Sub(periodStart).Hours() / 24)

	var costAsOf, lastSyncedAt, usageAsOf, lastSnapAt, prevSnapAt sql.NullTime
	var snapCount int
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT MAX(cost_as_of), MAX(last_synced_at)
		FROM integrations
		WHERE user_id = $1 AND status != 'revoked'
	`, userID).Scan(&costAsOf, &lastSyncedAt)
	_ = s.db.QueryRowContext(r.Context(), `SELECT last_run_at FROM rollup_state WHERE id = true`).Scan(&usageAsOf)
	_ = s.db.QueryRowContext(r.Context(), `
		WITH distinct_runs AS (
			SELECT DISTINCT taken_at
			FROM refresh_snapshots
			WHERE user_id = $1 AND period_start = $2
			ORDER BY taken_at DESC
		)
		SELECT COUNT(*),
		       MAX(taken_at),
		       (SELECT taken_at FROM distinct_runs OFFSET 1 LIMIT 1)
		FROM distinct_runs
	`, userID, periodStart).Scan(&snapCount, &lastSnapAt, &prevSnapAt)

	query := fmt.Sprintf(`
		WITH scope_rows AS (
			SELECT s.id AS site_id,
			       s.name AS label,
			       s.cloud_tag_key,
			       s.cloud_tag_value,
			       false AS is_unallocated
			FROM sites s
			WHERE s.user_id = $1
			UNION ALL
			SELECT NULL::uuid AS site_id,
			       'Unallocated'::text AS label,
			       ''::text AS cloud_tag_key,
			       ''::text AS cloud_tag_value,
			       true AS is_unallocated
		),
		live_cloud AS (
			SELECT c.site_id,
			       COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS running_cost,
			       ARRAY_AGG(DISTINCT c.provider ORDER BY c.provider) AS providers
			FROM cloud_costs c
			WHERE c.user_id = $1
			  AND c.usage_start >= $2
			  AND c.usage_start < $3
			GROUP BY c.site_id
		),
		live_usage AS (
			SELECT bt.site_id,
			       COALESCE(SUM(bt.usage_charges), 0)::numeric(20,8) AS usage_charges
			FROM billing_totals bt
			JOIN sites s ON s.id = bt.site_id
			WHERE s.user_id = $1
			  AND bt.period_start = $2
			GROUP BY bt.site_id
		),
		snaps_ranked AS (
			SELECT rs.site_id,
			       rs.running_cost,
			       rs.usage_charges,
			       rs.margin,
			       rs.taken_at,
			       ROW_NUMBER() OVER (PARTITION BY rs.site_id ORDER BY rs.taken_at DESC) AS rn
			FROM refresh_snapshots rs
			WHERE rs.user_id = $1
			  AND rs.period_start = $2
		),
		prev_final_totals AS (
			SELECT bt.site_id,
			       COALESCE(SUM(bt.cloud_cost), 0)::numeric(20,8) AS prev_cost,
			       COALESCE(SUM(bt.usage_charges), 0)::numeric(20,8) AS prev_usage,
			       COALESCE(SUM(bt.margin), 0)::numeric(20,8) AS prev_margin,
			       true AS has_prev
			FROM billing_totals bt
			JOIN sites s ON s.id = bt.site_id
			WHERE s.user_id = $1
			  AND bt.period_start = $4
			  AND bt.status = 'final'
			GROUP BY bt.site_id
		),
		prev_cloud_fallback AS (
			SELECT c.site_id,
			       COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS prev_cost,
			       true AS has_prev
			FROM cloud_costs c
			WHERE c.user_id = $1
			  AND c.usage_start >= $4
			  AND c.usage_start < $2
			GROUP BY c.site_id
		),
		combined AS (
			SELECT sr.site_id,
			       sr.label,
			       sr.cloud_tag_key,
			       sr.cloud_tag_value,
			       sr.is_unallocated,
			       COALESCE(lc.providers, ARRAY[]::text[]) AS providers,
			       COALESCE(lc.running_cost, s1.running_cost, 0)::numeric(20,8) AS cur_cost,
			       COALESCE(lu.usage_charges, s1.usage_charges, 0)::numeric(20,8) AS cur_usage,
			       (COALESCE(lu.usage_charges, s1.usage_charges, 0) - COALESCE(lc.running_cost, s1.running_cost, 0))::numeric(20,8) AS cur_margin,
			       (s1.taken_at IS NOT NULL AND s2.taken_at IS NOT NULL) AS has_refresh_delta,
			       COALESCE(s1.running_cost - s2.running_cost, 0)::numeric(20,8) AS delta_refresh_cost,
			       COALESCE(s1.usage_charges - s2.usage_charges, 0)::numeric(20,8) AS delta_refresh_usage,
			       COALESCE(s1.margin - s2.margin, 0)::numeric(20,8) AS delta_refresh_margin,
			       COALESCE(pf.has_prev, pcf.has_prev, false) AS has_prev_period,
			       COALESCE(pf.prev_cost, pcf.prev_cost, 0)::numeric(20,8) AS prev_cost,
			       COALESCE(pf.prev_usage, 0)::numeric(20,8) AS prev_usage,
			       COALESCE(pf.prev_margin, 0 - COALESCE(pcf.prev_cost, 0), 0)::numeric(20,8) AS prev_margin
			FROM scope_rows sr
			LEFT JOIN live_cloud lc ON lc.site_id IS NOT DISTINCT FROM sr.site_id
			LEFT JOIN live_usage lu ON lu.site_id IS NOT DISTINCT FROM sr.site_id
			LEFT JOIN snaps_ranked s1 ON s1.site_id IS NOT DISTINCT FROM sr.site_id AND s1.rn = 1
			LEFT JOIN snaps_ranked s2 ON s2.site_id IS NOT DISTINCT FROM sr.site_id AND s2.rn = 2
			LEFT JOIN prev_final_totals pf ON pf.site_id IS NOT DISTINCT FROM sr.site_id
			LEFT JOIN prev_cloud_fallback pcf ON pcf.site_id IS NOT DISTINCT FROM sr.site_id
		)
		SELECT combined.site_id,
		       combined.label,
		       combined.cloud_tag_key,
		       combined.cloud_tag_value,
		       combined.is_unallocated,
		       array_to_string(combined.providers, ','),
		       combined.cur_cost::text AS cur_cost_str,
		       combined.cur_usage::text AS cur_usage_str,
		       combined.cur_margin::text AS cur_margin_str,
		       combined.has_refresh_delta,
		       combined.delta_refresh_cost::text,
		       combined.delta_refresh_usage::text,
		       combined.delta_refresh_margin::text,
		       combined.has_prev_period,
		       combined.prev_cost::text,
		       combined.prev_usage::text,
		       combined.prev_margin::text,
		       (combined.cur_cost - combined.prev_cost)::numeric(20,8)::text AS delta_prev_cost,
		       (CASE
		           WHEN combined.prev_cost = 0 THEN 0
		           ELSE ((combined.cur_cost - combined.prev_cost) * 100 / ABS(combined.prev_cost))
		       END)::numeric(10,2)::text AS delta_prev_pct
		FROM combined
		ORDER BY %s
	`, orderExpr)

	rows, err := s.db.QueryContext(r.Context(), query, userID, periodStart, periodEnd, prevStart)
	if err != nil {
		log.Printf("cost ranking query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to compute site ranking")
		return
	}
	defer rows.Close()

	items := make([]map[string]any, 0)
	rank := 0
	for rows.Next() {
		var siteID sql.NullString
		var label, tagKey, tagVal, provCSV string
		var isUnalloc, hasRefreshDelta, hasPrevPeriod bool
		var curCost, curUsage, curMargin string
		var dRefCost, dRefUsage, dRefMargin string
		var prevCost, prevUsage, prevMargin, dPrevCost, dPrevPct string
		if err := rows.Scan(
			&siteID, &label, &tagKey, &tagVal, &isUnalloc, &provCSV,
			&curCost, &curUsage, &curMargin,
			&hasRefreshDelta, &dRefCost, &dRefUsage, &dRefMargin,
			&hasPrevPeriod, &prevCost, &prevUsage, &prevMargin, &dPrevCost, &dPrevPct,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to scan ranking row")
			return
		}
		rank++
		var sidOut any
		if siteID.Valid {
			sidOut = siteID.String
		}
		provList := []string{}
		if strings.TrimSpace(provCSV) != "" {
			provList = strings.Split(provCSV, ",")
		}
		items = append(items, map[string]any{
			"rank":                       rank,
			"site_id":                    sidOut,
			"name":                       label,
			"cloud_tag_key":              tagKey,
			"cloud_tag_value":            tagVal,
			"is_unallocated":             isUnalloc,
			"providers":                  provList,
			"running_cost":               curCost,
			"billed_usage":               curUsage,
			"margin":                     curMargin,
			"has_refresh_delta":          hasRefreshDelta,
			"delta_last_refresh_cost":    dRefCost,
			"delta_last_refresh_usage":   dRefUsage,
			"delta_last_refresh_margin":  dRefMargin,
			"has_prev_period":            hasPrevPeriod,
			"prev_period_cost":           prevCost,
			"prev_period_usage":          prevUsage,
			"prev_period_margin":         prevMargin,
			"delta_prev_period_cost":     dPrevCost,
			"delta_prev_period_cost_pct": dPrevPct,
		})
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed reading ranking results")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"rank_by":           rankBy,
		"currency":          "USD",
		"period_start":      periodStart.Format(time.RFC3339),
		"period_end":        periodEnd.Format(time.RFC3339),
		"prev_period_start": prevStart.Format(time.RFC3339),
		"days_elapsed":      daysElapsed,
		"days_in_month":     daysInMonth,
		"snapshot_count":    snapCount,
		"last_snapshot_at":  nullableTime(lastSnapAt),
		"prev_snapshot_at":  nullableTime(prevSnapAt),
		"cost_as_of":        nullableTime(costAsOf),
		"usage_as_of":       nullableTime(usageAsOf),
		"last_synced_at":    nullableTime(lastSyncedAt),
		"items":             items,
	})
}

// POST /api/costs/snapshots — Manually capture a refresh_snapshots point for current MTD.
func (s *Server) handleCaptureSnapshots(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	res, err := billing.CaptureRefreshSnapshots(r.Context(), s.db, userID, time.Now().UTC())
	if err != nil {
		log.Printf("manual snapshot capture failed: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to capture refresh snapshot right now.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"rows_inserted": res.RowsInserted,
		"taken_at":      res.TakenAt.UTC().Format(time.RFC3339),
		"period_start":  res.PeriodStart.UTC().Format(time.RFC3339),
	})
}

// --- Budget-Alert Webhook Endpoints (Rule 7: Hash + Secret Ref Only) ---

func (s *Server) handleListWebhookEndpoints(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, provider, label, prefix, secret_ref, created_at, revoked_at
		FROM webhook_endpoints
		WHERE user_id = $1
		ORDER BY (revoked_at IS NULL) DESC, created_at DESC
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load webhook endpoints")
		return
	}
	defer rows.Close()

	list := make([]map[string]any, 0)
	for rows.Next() {
		var id, provider, label, prefix, secretRef string
		var createdAt time.Time
		var revokedAt sql.NullTime
		if err := rows.Scan(&id, &provider, &label, &prefix, &secretRef, &createdAt, &revokedAt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read webhook endpoint")
			return
		}
		list = append(list, map[string]any{
			"id":         id,
			"provider":   provider,
			"label":      label,
			"prefix":     prefix,
			"secret_ref": secretRef,
			"active":     !revokedAt.Valid,
			"created_at": createdAt.UTC().Format(time.RFC3339),
			"revoked_at": nullableTime(revokedAt),
		})
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to read webhook endpoints")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"endpoints": list})
}

func (s *Server) handleCreateWebhookEndpoint(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req struct {
		Provider  string `json:"provider"`
		Label     string `json:"label"`
		SecretRef string `json:"secret_ref"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	if provider == "" {
		provider = "*"
	}
	if !allowedCrossCheckProviders[provider] {
		writeError(w, http.StatusBadRequest, "provider must be aws, cpanel, gcp, azure, cloudflare, vercel, or *")
		return
	}
	label := strings.TrimSpace(req.Label)
	if label == "" || len([]rune(label)) > 120 {
		writeError(w, http.StatusBadRequest, "Webhook label is required (max 120 characters)")
		return
	}
	secretRef := strings.TrimSpace(req.SecretRef)
	if secretRef != "" && secretRef != "env:MIC_WEBHOOK_SECRET" {
		writeError(w, http.StatusBadRequest, "secret_ref must be env:MIC_WEBHOOK_SECRET (Rule 7)")
		return
	}
	secretRef = "env:MIC_WEBHOOK_SECRET"

	rawToken, prefix, tokenHash, err := auth.NewWebhookToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to generate webhook token")
		return
	}

	var id string
	var createdAt time.Time
	err = s.db.QueryRowContext(r.Context(), `
		INSERT INTO webhook_endpoints (user_id, provider, label, prefix, token_hash, secret_ref)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, created_at
	`, userID, provider, label, prefix, tokenHash, secretRef).Scan(&id, &createdAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save webhook endpoint")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         id,
		"provider":   provider,
		"label":      label,
		"prefix":     prefix,
		"raw_token":  rawToken, // Shown once; only SHA-256 token_hash is stored
		"secret_ref": secretRef,
		"active":     true,
		"created_at": createdAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleRevokeWebhookEndpoint(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	id := strings.TrimSpace(r.PathValue("id"))
	if !phase5UUIDRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "Invalid webhook endpoint ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `
		UPDATE webhook_endpoints
		SET revoked_at = now()
		WHERE id = $1 AND user_id = $2 AND revoked_at IS NULL
	`, id, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to revoke webhook endpoint")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeError(w, http.StatusNotFound, "Active webhook endpoint not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

// --- Inbound Provider-Signed Budget Alert Webhook (POST /api/webhooks/budget-alerts) ---

func (s *Server) handleInboundBudgetAlertWebhook(w http.ResponseWriter, r *http.Request) {
	// SEC-4: Rate-limit inbound webhook traffic per IP and cap payload size to 64 KB.
	if !s.checkRateLimit("whip:"+s.clientIP(r), 120, 1*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Webhook rate limit exceeded")
		return
	}

	rawToken := extractWebhookToken(r)
	if rawToken == "" {
		writeError(w, http.StatusUnauthorized, "Missing webhook token (X-MIC-Webhook-Token or Authorization: Bearer mic_whk_...)")
		return
	}
	tokenHash := auth.HashToken(rawToken)
	if !s.checkRateLimit("wh:"+tokenHash[:16], 60, 1*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Rate limit exceeded for this webhook endpoint")
		return
	}

	var endpointID, userID, epProvider, secretRef string
	err := s.db.QueryRowContext(r.Context(), `
		SELECT id, user_id, provider, secret_ref
		FROM webhook_endpoints
		WHERE token_hash = $1 AND revoked_at IS NULL
	`, tokenHash).Scan(&endpointID, &userID, &epProvider, &secretRef)
	if err != nil {
		writeError(w, http.StatusUnauthorized, "Invalid or revoked webhook token")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 64<<10) // 64 KB max webhook payload
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusRequestEntityTooLarge, "Webhook payload exceeds 64 KB limit or could not be read")
		return
	}
	if len(rawBody) == 0 {
		writeError(w, http.StatusBadRequest, "Empty webhook body")
		return
	}

	// SEC-4: Unconditional HMAC-SHA256 verification.
	// Uses configured env:MIC_WEBHOOK_SECRET when set, otherwise verifies against rawToken.
	// Unsigned requests are never accepted.
	sigHeader := extractWebhookSignature(r)
	signingKey := rawToken
	if envSecret, _, envErr := providers.ResolveEnvSecret(secretRef, "env:MIC_WEBHOOK_SECRET"); envErr == nil && envSecret != "" {
		signingKey = envSecret
	}
	if !verifyHMACSHA256(rawBody, signingKey, sigHeader) {
		writeError(w, http.StatusUnauthorized, "Valid webhook HMAC-SHA256 signature is required (X-MIC-Signature)")
		return
	}
	sigValid := true

	alert, err := normalizeProviderAlert(rawBody, epProvider)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Optional site matching via site_id or tag value
	var siteID sql.NullString
	if alert.SiteID != "" && phase5UUIDRe.MatchString(alert.SiteID) {
		var owned bool
		_ = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, alert.SiteID, userID).Scan(&owned)
		if owned {
			siteID = sql.NullString{String: alert.SiteID, Valid: true}
		}
	} else if alert.SiteTagValue != "" {
		var matched string
		if err := s.db.QueryRowContext(r.Context(), `
			SELECT id FROM sites WHERE user_id = $1 AND LOWER(cloud_tag_value) = LOWER($2) LIMIT 1
		`, userID, alert.SiteTagValue).Scan(&matched); err == nil {
			siteID = sql.NullString{String: matched, Valid: true}
		}
	}

	var id string
	var receivedAt time.Time
	err = s.db.QueryRowContext(r.Context(), `
		INSERT INTO budget_alerts (
			user_id, site_id, endpoint_id, provider, budget_name,
			severity, threshold_usd, actual_usd, currency,
			message, signature_valid, raw_payload
		) VALUES (
			$1, $2, $3, $4, $5,
			$6, $7::numeric(20,8), $8::numeric(20,8), $9,
			$10, $11, $12::jsonb
		)
		RETURNING id, received_at
	`,
		userID, siteID, endpointID, alert.Provider, alert.BudgetName,
		alert.Severity, alert.ThresholdUSD, alert.ActualUSD, alert.Currency,
		alert.Message, sigValid, string(rawBody),
	).Scan(&id, &receivedAt)
	if err != nil {
		log.Printf("insert budget alert error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to record budget alert")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":              id,
		"provider":        alert.Provider,
		"budget_name":     alert.BudgetName,
		"severity":        alert.Severity,
		"threshold_usd":   alert.ThresholdUSD,
		"actual_usd":      alert.ActualUSD,
		"signature_valid": sigValid,
		"received_at":     receivedAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleListBudgetAlerts(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT a.id,
		       a.site_id,
		       COALESCE(s.name, ''),
		       a.provider,
		       a.budget_name,
		       a.severity,
		       a.threshold_usd::numeric(20,8)::text,
		       a.actual_usd::numeric(20,8)::text,
		       a.currency,
		       a.message,
		       a.signature_valid,
		       a.received_at,
		       a.acknowledged_at
		FROM budget_alerts a
		LEFT JOIN sites s ON s.id = a.site_id
		WHERE a.user_id = $1
		ORDER BY (a.acknowledged_at IS NULL) DESC, a.received_at DESC
		LIMIT 100
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load budget alerts")
		return
	}
	defer rows.Close()

	alerts := make([]map[string]any, 0)
	unacked := 0
	for rows.Next() {
		var id, siteName, provider, budgetName, severity, thresh, actual, curr, msg string
		var siteID sql.NullString
		var sigValid bool
		var receivedAt time.Time
		var ackAt sql.NullTime
		if err := rows.Scan(
			&id, &siteID, &siteName, &provider, &budgetName, &severity,
			&thresh, &actual, &curr, &msg, &sigValid, &receivedAt, &ackAt,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to scan budget alert")
			return
		}
		if !ackAt.Valid {
			unacked++
		}
		var sidOut any
		if siteID.Valid {
			sidOut = siteID.String
		}
		alerts = append(alerts, map[string]any{
			"id":              id,
			"site_id":         sidOut,
			"site_name":       siteName,
			"provider":        provider,
			"budget_name":     budgetName,
			"severity":        severity,
			"threshold_usd":   thresh,
			"actual_usd":      actual,
			"currency":        curr,
			"message":         msg,
			"signature_valid": sigValid,
			"received_at":     receivedAt.UTC().Format(time.RFC3339),
			"acknowledged_at": nullableTime(ackAt),
		})
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed reading budget alerts")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"unacknowledged_count": unacked,
		"alerts":               alerts,
	})
}

func (s *Server) handleAckBudgetAlert(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	id := strings.TrimSpace(r.PathValue("id"))
	if !phase5UUIDRe.MatchString(id) {
		writeError(w, http.StatusBadRequest, "Invalid alert ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `
		UPDATE budget_alerts
		SET acknowledged_at = now()
		WHERE id = $1 AND user_id = $2
	`, id, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to acknowledge alert")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeError(w, http.StatusNotFound, "Budget alert not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "acknowledged"})
}

// POST /api/alerts/test — Simulates a signed provider budget-alert webhook for UI verification.
func (s *Server) handleSendTestAlert(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req struct {
		Provider     string `json:"provider"`
		SiteID       string `json:"site_id"`
		BudgetName   string `json:"budget_name"`
		ThresholdUSD string `json:"threshold_usd"`
		ActualUSD    string `json:"actual_usd"`
		Severity     string `json:"severity"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	prov := strings.ToLower(strings.TrimSpace(req.Provider))
	if prov == "" || prov == "*" {
		prov = "aws"
	}
	if prov != "aws" && prov != "cpanel" && prov != "gcp" && prov != "azure" && prov != "cloudflare" && prov != "vercel" && prov != "custom" {
		writeError(w, http.StatusBadRequest, "provider must be aws, cpanel, gcp, azure, cloudflare, vercel, or custom")
		return
	}
	bName := strings.TrimSpace(req.BudgetName)
	if bName == "" {
		bName = strings.ToUpper(prov) + " Monthly Spend Guard"
	}
	thresh := cleanAlertAmount(req.ThresholdUSD, "25.00000000")
	actual := cleanAlertAmount(req.ActualUSD, "29.40000000")
	sev := strings.ToLower(strings.TrimSpace(req.Severity))
	if sev != "info" && sev != "warning" && sev != "critical" {
		sev = "warning"
	}

	var siteID sql.NullString
	if sid := strings.TrimSpace(req.SiteID); sid != "" && phase5UUIDRe.MatchString(sid) {
		var owned bool
		_ = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, sid, userID).Scan(&owned)
		if owned {
			siteID = sql.NullString{String: sid, Valid: true}
		}
	}

	msg := fmt.Sprintf("Simulated %s budget threshold alert: actual $%s vs $%s budget.", strings.ToUpper(prov), actual, thresh)
	rawBytes, _ := json.Marshal(map[string]any{
		"simulated":     true,
		"provider":      prov,
		"budget_name":   bName,
		"threshold_usd": thresh,
		"actual_usd":    actual,
		"severity":      sev,
	})

	var id string
	var receivedAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		INSERT INTO budget_alerts (
			user_id, site_id, provider, budget_name, severity,
			threshold_usd, actual_usd, currency, message, signature_valid, raw_payload
		) VALUES (
			$1, $2, $3, $4, $5,
			$6::numeric(20,8), $7::numeric(20,8), 'USD', $8, true, $9::jsonb
		)
		RETURNING id, received_at
	`, userID, siteID, prov, bName, sev, thresh, actual, msg, string(rawBytes)).Scan(&id, &receivedAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create test budget alert")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":              id,
		"provider":        prov,
		"budget_name":     bName,
		"severity":        sev,
		"threshold_usd":   thresh,
		"actual_usd":      actual,
		"signature_valid": true,
		"received_at":     receivedAt.UTC().Format(time.RFC3339),
	})
}

// --- Webhook Parsing & Constant-Time Signature Helpers ---

type normalizedAlert struct {
	Provider     string
	BudgetName   string
	Severity     string
	ThresholdUSD string
	ActualUSD    string
	Currency     string
	Message      string
	SiteID       string
	SiteTagValue string
}

func extractWebhookToken(r *http.Request) string {
	if tok := strings.TrimSpace(r.Header.Get("X-MIC-Webhook-Token")); tok != "" {
		return tok
	}
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(hdr), "bearer ") {
		return strings.TrimSpace(hdr[7:])
	}
	return ""
}

func extractWebhookSignature(r *http.Request) string {
	for _, h := range []string{"X-MIC-Signature", "X-Hub-Signature-256", "X-Vercel-Signature", "X-Cloudflare-Signature"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			return v
		}
	}
	return ""
}

func verifyHMACSHA256(body []byte, secret, sigHeader string) bool {
	sig := strings.TrimSpace(sigHeader)
	if sig == "" || secret == "" {
		return false
	}
	sig = strings.TrimPrefix(strings.ToLower(sig), "sha256=")
	provided, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := mac.Sum(nil)
	return hmac.Equal(expected, provided)
}

func normalizeProviderAlert(rawBody []byte, endpointProvider string) (normalizedAlert, error) {
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(string(rawBody)))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return normalizedAlert{}, fmt.Errorf("invalid JSON webhook payload")
	}

	// Unwrap GCP Pub/Sub base64 envelope if present
	if msgObj, ok := m["message"].(map[string]any); ok {
		if b64, ok := msgObj["data"].(string); ok && b64 != "" {
			if decoded, err := base64.StdEncoding.DecodeString(b64); err == nil {
				var inner map[string]any
				d2 := json.NewDecoder(strings.NewReader(string(decoded)))
				d2.UseNumber()
				if err := d2.Decode(&inner); err == nil {
					for k, v := range inner {
						m[k] = v
					}
					if _, hasProv := m["provider"]; !hasProv {
						m["provider"] = "gcp"
					}
				}
			}
		}
	}

	// Unwrap AWS SNS JSON envelope if present
	if snsMsg, ok := m["Message"].(string); ok && strings.HasPrefix(strings.TrimSpace(snsMsg), "{") {
		var inner map[string]any
		d2 := json.NewDecoder(strings.NewReader(snsMsg))
		d2.UseNumber()
		if err := d2.Decode(&inner); err == nil {
			for k, v := range inner {
				m[k] = v
			}
		}
		if _, hasProv := m["provider"]; !hasProv {
			m["provider"] = "aws"
		}
	}

	prov := strings.ToLower(firstString(m, "provider"))
	if prov == "" {
		if endpointProvider != "" && endpointProvider != "*" {
			prov = endpointProvider
		} else {
			prov = "aws"
		}
	}
	if prov != "aws" && prov != "cpanel" && prov != "gcp" && prov != "azure" && prov != "cloudflare" && prov != "vercel" && prov != "custom" {
		return normalizedAlert{}, fmt.Errorf("provider must be aws, cpanel, gcp, azure, cloudflare, vercel, or custom")
	}

	budgetName := firstString(m, "budget_name", "budgetDisplayName", "budgetName", "Subject", "name", "alertName")
	if budgetName == "" {
		budgetName = strings.ToUpper(prov) + " Budget Alert"
	}
	if rs := []rune(budgetName); len(rs) > 160 {
		budgetName = string(rs[:160])
	}

	thresh := cleanAlertAmount(firstString(m, "threshold_usd", "budgetAmount", "threshold", "limit"), "0.00000000")
	actual := cleanAlertAmount(firstString(m, "actual_usd", "costAmount", "actual", "currentSpend", "amount"), "0.00000000")

	sev := strings.ToLower(firstString(m, "severity"))
	if sev != "info" && sev != "warning" && sev != "critical" {
		tVal, _ := strconv.ParseFloat(thresh, 64)
		aVal, _ := strconv.ParseFloat(actual, 64)
		if tVal > 0 && aVal >= tVal {
			sev = "critical"
		} else {
			sev = "warning"
		}
	}

	curr := strings.ToUpper(firstString(m, "currency", "currencyCode"))
	if curr == "" {
		curr = "USD"
	}
	msg := firstString(m, "message", "Message", "text", "description")
	if msg == "" {
		msg = fmt.Sprintf("%s reported $%s spend against $%s budget (%s).", strings.ToUpper(prov), actual, thresh, budgetName)
	}
	if rs := []rune(msg); len(rs) > 500 {
		msg = string(rs[:500])
	}

	return normalizedAlert{
		Provider:     prov,
		BudgetName:   budgetName,
		Severity:     sev,
		ThresholdUSD: thresh,
		ActualUSD:    actual,
		Currency:     curr,
		Message:      msg,
		SiteID:       firstString(m, "site_id"),
		SiteTagValue: firstString(m, "site_tag_value", "site", "project"),
	}, nil
}

func firstString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}

// cleanAlertAmount parses non-negative decimal amounts with big.Rat (BUG-5: rejects NaN/Inf, zero float drift).
func cleanAlertAmount(raw, fallback string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() < 0 {
		return fallback
	}
	return r.FloatString(8)
}
