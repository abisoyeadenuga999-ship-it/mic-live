package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/bisoye/mic/backend/internal/auth"
	"github.com/bisoye/mic/backend/internal/metering"
)

type siteKeyHandler func(w http.ResponseWriter, r *http.Request, siteID, ownerUserID string)

func (s *Server) requireSiteKey(next siteKeyHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rawKey := extractSiteAPIKey(r)
		if rawKey == "" {
			writeError(w, http.StatusUnauthorized, "Per-site API key required in Authorization: Bearer <site_key> or X-API-Key header")
			return
		}
		keyHash := auth.HashToken(rawKey)

		// Rate limit per site key: 600 requests/minute (bounded map — TB-1)
		if !s.checkRateLimit("sk:"+keyHash[:16], 600, 1*time.Minute) {
			writeError(w, http.StatusTooManyRequests, "Rate limit exceeded for this site API key")
			return
		}

		var siteID, ownerUserID string
		err := s.db.QueryRowContext(r.Context(), `
			SELECT k.site_id, s.user_id
			FROM api_keys k
			JOIN sites s ON s.id = k.site_id
			WHERE k.key_hash = $1 AND k.revoked_at IS NULL
		`, keyHash).Scan(&siteID, &ownerUserID)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "Invalid or revoked site API key")
			return
		}
		next(w, r, siteID, ownerUserID)
	}
}

func extractSiteAPIKey(r *http.Request) string {
	if xk := strings.TrimSpace(r.Header.Get("X-API-Key")); xk != "" {
		return xk
	}
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(hdr), "bearer ") {
		return strings.TrimSpace(hdr[7:])
	}
	if strings.HasPrefix(hdr, "mic_live_") {
		return hdr
	}
	return ""
}

// --- Per-Site API Key Management (User Session Auth) ---

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT k.id, k.site_id, s.name, k.prefix, k.created_at, k.revoked_at
		FROM api_keys k
		JOIN sites s ON s.id = k.site_id
		WHERE s.user_id = $1
		ORDER BY (k.revoked_at IS NULL) DESC, k.created_at DESC
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load API keys")
		return
	}
	defer rows.Close()

	keys := make([]map[string]any, 0)
	for rows.Next() {
		var id, siteID, siteName, prefix string
		var createdAt time.Time
		var revokedAt sql.NullTime
		if err := rows.Scan(&id, &siteID, &siteName, &prefix, &createdAt, &revokedAt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read API key row")
			return
		}
		keys = append(keys, map[string]any{
			"id":         id,
			"site_id":    siteID,
			"site_name":  siteName,
			"prefix":     prefix,
			"active":     !revokedAt.Valid,
			"created_at": createdAt.UTC().Format(time.RFC3339),
			"revoked_at": nullableTime(revokedAt),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"keys": keys})
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	siteID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(siteID) {
		writeError(w, http.StatusBadRequest, "Invalid site ID")
		return
	}

	var siteName string
	err := s.db.QueryRowContext(r.Context(), `
		SELECT name FROM sites WHERE id = $1 AND user_id = $2
	`, siteID, userID).Scan(&siteName)
	if errors.Is(err, sql.ErrNoRows) || err != nil {
		writeError(w, http.StatusNotFound, "Site not found")
		return
	}

	rawKey, prefix, keyHash, err := auth.NewSiteAPIKey()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to generate API key")
		return
	}

	var id string
	var createdAt time.Time
	err = s.db.QueryRowContext(r.Context(), `
		INSERT INTO api_keys (site_id, key_hash, prefix)
		VALUES ($1, $2, $3)
		RETURNING id, created_at
	`, siteID, keyHash, prefix).Scan(&id, &createdAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to store API key")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         id,
		"site_id":    siteID,
		"site_name":  siteName,
		"prefix":     prefix,
		"raw_key":    rawKey, // Shown once; only SHA-256 key_hash is persisted
		"active":     true,
		"created_at": createdAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	keyID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(keyID) {
		writeError(w, http.StatusBadRequest, "Invalid API key ID")
		return
	}

	res, err := s.db.ExecContext(r.Context(), `
		UPDATE api_keys k
		SET revoked_at = now()
		FROM sites s
		WHERE k.id = $1
		  AND k.site_id = s.id
		  AND s.user_id = $2
		  AND k.revoked_at IS NULL
	`, keyID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to revoke API key")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeError(w, http.StatusNotFound, "Active API key not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked"})
}

// --- Event Ingestion (Site API Key Auth) ---

func (s *Server) handleIngestEvent(w http.ResponseWriter, r *http.Request, siteID, ownerUserID string) {
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	var in metering.EventIn
	if err := dec.Decode(&in); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	nowUTC := time.Now().UTC()
	ev, err := metering.Validate(in, nowUTC)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	dup, err := metering.Insert(r.Context(), s.db, siteID, ownerUserID, ev, nowUTC)
	if err != nil {
		var ve *metering.ValidationError
		if errors.As(err, &ve) {
			writeError(w, http.StatusBadRequest, ve.Error())
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to record event")
		return
	}

	if dup {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":   "duplicate",
			"counted":  false,
			"site_id":  siteID,
			"event_id": ev.EventID,
		})
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"status":      "accepted",
		"counted":     true,
		"site_id":     siteID,
		"event_id":    ev.EventID,
		"event_type":  ev.EventType,
		"amount":      ev.Amount,
		"unit":        ev.Unit,
		"received_at": nowUTC.Format(time.RFC3339),
	})
}

func (s *Server) handleIngestBatch(w http.ResponseWriter, r *http.Request, siteID, ownerUserID string) {
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Failed to read request body")
		return
	}
	trimmed := bytes.TrimSpace(bodyBytes)
	if len(trimmed) == 0 {
		writeError(w, http.StatusBadRequest, "Empty batch payload")
		return
	}

	var rawItems []metering.EventIn
	if trimmed[0] == '[' {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&rawItems); err != nil {
			writeError(w, http.StatusBadRequest, "Invalid JSON events array")
			return
		}
	} else {
		var wrapper struct {
			Events []metering.EventIn `json:"events"`
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&wrapper); err != nil {
			writeError(w, http.StatusBadRequest, "Invalid JSON payload; expected {\"events\": [...]}")
			return
		}
		rawItems = wrapper.Events
	}

	if len(rawItems) == 0 {
		writeError(w, http.StatusBadRequest, "events array cannot be empty")
		return
	}
	if len(rawItems) > 500 {
		writeError(w, http.StatusBadRequest, "Maximum 500 events allowed per batch")
		return
	}

	nowUTC := time.Now().UTC()
	validated := make([]metering.Event, len(rawItems))
	for i, item := range rawItems {
		ev, err := metering.Validate(item, nowUTC)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("events[%d]: %s", i, err.Error()))
			return
		}
		validated[i] = ev
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to start batch transaction")
		return
	}
	defer func() { _ = tx.Rollback() }()

	accepted := 0
	duplicates := 0
	for i, ev := range validated {
		dup, err := metering.Insert(r.Context(), tx, siteID, ownerUserID, ev, nowUTC)
		if err != nil {
			var ve *metering.ValidationError
			if errors.As(err, &ve) {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("events[%d]: %s", i, ve.Error()))
				return
			}
			writeError(w, http.StatusInternalServerError, "Failed to store batch event")
			return
		}
		if dup {
			duplicates++
		} else {
			accepted++
		}
	}

	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to commit batch")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":     "ok",
		"site_id":    siteID,
		"accepted":   accepted,
		"duplicates": duplicates,
		"total":      len(validated),
	})
}

// --- Rollup Trigger & Usage Time-Series (User Session Auth) ---

func (s *Server) handleTriggerRollup(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	res, err := metering.RunRollupForUser(r.Context(), s.db, userID)
	if err != nil {
		log.Printf("manual rollup failed: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to complete usage rollup right now. Please try again.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events_rolled": res.EventsRolled,
		"usage_as_of":   res.RanAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleGetUsage(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	q := r.URL.Query()
	siteID := strings.TrimSpace(q.Get("site_id"))
	granularity := strings.ToLower(strings.TrimSpace(q.Get("granularity")))
	if granularity == "" {
		granularity = "hour"
	}
	if granularity != "hour" && granularity != "day" && granularity != "month" {
		writeError(w, http.StatusBadRequest, "granularity must be hour, day, or month")
		return
	}

	if siteID != "" {
		if !isValidUUID(siteID) {
			writeError(w, http.StatusBadRequest, "Invalid site_id")
			return
		}
		var owned bool
		_ = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, siteID, userID).Scan(&owned)
		if !owned {
			writeError(w, http.StatusNotFound, "Site not found")
			return
		}
	}

	nowUTC := time.Now().UTC()
	var defaultFrom, defaultTo time.Time
	switch granularity {
	case "hour":
		defaultTo = nowUTC.Truncate(time.Hour).Add(time.Hour)
		defaultFrom = defaultTo.Add(-48 * time.Hour)
	case "day":
		defaultFrom = time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
		defaultTo = defaultFrom.AddDate(0, 1, 0)
	case "month":
		curMonth := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
		defaultFrom = curMonth.AddDate(-1, 1, 0)
		defaultTo = curMonth.AddDate(0, 1, 0)
	}

	fromUTC, err := parseFlexibleTime(q.Get("from"), defaultFrom, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid 'from' timestamp (use RFC3339 or YYYY-MM-DD)")
		return
	}
	toUTC, err := parseFlexibleTime(q.Get("to"), defaultTo, true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Invalid 'to' timestamp (use RFC3339 or YYYY-MM-DD)")
		return
	}
	if !toUTC.After(fromUTC) {
		writeError(w, http.StatusBadRequest, "'to' must be after 'from'")
		return
	}
	if toUTC.Sub(fromUTC) > 366*24*time.Hour {
		writeError(w, http.StatusBadRequest, "Date range cannot exceed 366 days")
		return
	}

	var usageAsOf sql.NullTime
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT COALESCE(
			(SELECT MAX(e.rolled_up_at) FROM usage_events e JOIN sites s ON s.id = e.site_id WHERE s.user_id = $1),
			(SELECT last_run_at FROM rollup_state WHERE id = true)
		)
	`, userID).Scan(&usageAsOf)

	// Pending raw events not yet rolled up
	var unrolledCount int64
	if siteID != "" {
		_ = s.db.QueryRowContext(r.Context(), `
			SELECT COUNT(*) FROM usage_events WHERE site_id = $1 AND rolled_up_at IS NULL
		`, siteID).Scan(&unrolledCount)
	} else {
		_ = s.db.QueryRowContext(r.Context(), `
			SELECT COUNT(*)
			FROM usage_events e
			JOIN sites s ON s.id = e.site_id
			WHERE s.user_id = $1 AND e.rolled_up_at IS NULL
		`, userID).Scan(&unrolledCount)
	}

	whereSQL := `s.user_id = $1 AND r.granularity = $2 AND r.bucket_start >= $3 AND r.bucket_start < $4`
	args := []any{userID, granularity, fromUTC, toUTC}
	if siteID != "" {
		whereSQL += ` AND r.site_id = $5`
		args = append(args, siteID)
	}

	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT r.bucket_start,
		       r.site_id,
		       s.name,
		       r.event_type,
		       MAX(r.unit),
		       (CASE WHEN r.event_type = 'storage_snapshot' THEN AVG(r.amount) ELSE SUM(r.amount) END)::numeric(20,8)::text,
		       SUM(r.event_count)::bigint
		FROM usage_rollups r
		JOIN sites s ON s.id = r.site_id
		WHERE %s
		GROUP BY r.bucket_start, r.site_id, s.name, r.event_type
		ORDER BY r.bucket_start DESC, s.name ASC, r.event_type ASC
		LIMIT 2000
	`, whereSQL), args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query usage rollups")
		return
	}
	defer rows.Close()

	buckets := make([]map[string]any, 0)
	for rows.Next() {
		var bStart time.Time
		var sID, sName, evType, unit, amt string
		var cnt int64
		if err := rows.Scan(&bStart, &sID, &sName, &evType, &unit, &amt, &cnt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to scan rollup bucket")
			return
		}
		buckets = append(buckets, map[string]any{
			"bucket_start": bStart.UTC().Format(time.RFC3339),
			"site_id":      sID,
			"site_name":    sName,
			"event_type":   evType,
			"unit":         unit,
			"amount":       amt,
			"event_count":  cnt,
		})
	}

	// BUG-4: For storage_snapshot across multiple sites, average over time per site first, then SUM across sites.
	totRows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		WITH per_site AS (
			SELECT r.site_id,
			       r.event_type,
			       MAX(r.unit) AS unit,
			       (CASE WHEN r.event_type = 'storage_snapshot' THEN AVG(r.amount) ELSE SUM(r.amount) END)::numeric(20,8) AS site_amount,
			       SUM(r.event_count)::bigint AS site_events
			FROM usage_rollups r
			JOIN sites s ON s.id = r.site_id
			WHERE %s
			GROUP BY r.site_id, r.event_type
		)
		SELECT event_type,
		       MAX(unit),
		       SUM(site_amount)::numeric(20,8)::text,
		       SUM(site_events)::bigint
		FROM per_site
		GROUP BY event_type
		ORDER BY event_type ASC
	`, whereSQL), args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to compute usage totals")
		return
	}
	defer totRows.Close()

	totals := make([]map[string]any, 0)
	for totRows.Next() {
		var evType, unit, amt string
		var cnt int64
		if err := totRows.Scan(&evType, &unit, &amt, &cnt); err == nil {
			totals = append(totals, map[string]any{
				"event_type":  evType,
				"unit":        unit,
				"amount":      amt,
				"event_count": cnt,
			})
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"site_id":         siteID,
		"granularity":     granularity,
		"from":            fromUTC.Format(time.RFC3339),
		"to":              toUTC.Format(time.RFC3339),
		"usage_as_of":     nullableTime(usageAsOf),
		"unrolled_events": unrolledCount,
		"totals":          totals,
		"buckets":         buckets,
	})
}

func parseFlexibleTime(raw string, fallback time.Time, isEnd bool) (time.Time, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return fallback, nil
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t.UTC(), nil
	}
	if d, err := time.Parse("2006-01-02", s); err == nil {
		d = d.UTC()
		if isEnd {
			return d.AddDate(0, 0, 1), nil
		}
		return d, nil
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q", s)
}
