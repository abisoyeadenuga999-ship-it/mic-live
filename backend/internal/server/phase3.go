package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/bisoye/mic/backend/internal/billing"
	"github.com/bisoye/mic/backend/internal/metering"
)

var rateDecimalRe = regexp.MustCompile(`^\d{1,12}(\.\d{1,8})?$`)

// --- Billing Rates (Rule 4: Append-Only with effective_date, Never Edited) ---

func (s *Server) handleListRates(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT r.id,
		       r.site_id,
		       COALESCE(s.name, ''),
		       r.event_type,
		       r.rate_per_unit::numeric(20,8)::text,
		       r.unit,
		       r.currency,
		       r.effective_date,
		       r.created_at
		FROM billing_rates r
		LEFT JOIN sites s ON s.id = r.site_id
		WHERE r.user_id = $1
		ORDER BY r.event_type ASC, (r.site_id IS NOT NULL) DESC, r.effective_date DESC, r.created_at DESC
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load rate table")
		return
	}
	defer rows.Close()

	rates := make([]map[string]any, 0)
	for rows.Next() {
		var id, siteName, evType, rateStr, unit, curr string
		var siteID sql.NullString
		var effDate, createdAt time.Time
		if err := rows.Scan(&id, &siteID, &siteName, &evType, &rateStr, &unit, &curr, &effDate, &createdAt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read rate row")
			return
		}
		var siteOut any
		if siteID.Valid {
			siteOut = siteID.String
		}
		rates = append(rates, map[string]any{
			"id":             id,
			"site_id":        siteOut,
			"site_name":      siteName,
			"event_type":     evType,
			"rate_per_unit":  rateStr,
			"unit":           unit,
			"currency":       curr,
			"effective_date": effDate.UTC().Format(time.RFC3339),
			"created_at":     createdAt.UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"rates": rates})
}

func (s *Server) handleCreateRate(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()

	var req struct {
		SiteID        string      `json:"site_id"`
		EventType     string      `json:"event_type"`
		RatePerUnit   json.Number `json:"rate_per_unit"`
		EffectiveDate string      `json:"effective_date"`
	}
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	evType := strings.ToLower(strings.TrimSpace(req.EventType))
	unit, ok := metering.AllowedUnits[evType]
	if !ok {
		writeError(w, http.StatusBadRequest, "event_type must be one of: bandwidth, storage_snapshot, api_call, page_view, compute")
		return
	}

	rateStr := strings.TrimSpace(req.RatePerUnit.String())
	if !rateDecimalRe.MatchString(rateStr) {
		writeError(w, http.StatusBadRequest, "rate_per_unit must be a non-negative decimal (up to 8 decimal places)")
		return
	}

	var siteID sql.NullString
	if sid := strings.TrimSpace(req.SiteID); sid != "" {
		if !isValidUUID(sid) {
			writeError(w, http.StatusBadRequest, "Invalid site_id")
			return
		}
		var owned bool
		_ = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, sid, userID).Scan(&owned)
		if !owned {
			writeError(w, http.StatusNotFound, "Target site not found")
			return
		}
		siteID = sql.NullString{String: sid, Valid: true}
	}

	effUTC := time.Now().UTC()
	if rawEff := strings.TrimSpace(req.EffectiveDate); rawEff != "" {
		parsed, err := parseFlexibleTime(rawEff, effUTC, false)
		if err != nil {
			writeError(w, http.StatusBadRequest, "effective_date must be RFC3339 or YYYY-MM-DD")
			return
		}
		effUTC = parsed
	}

	var id string
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		INSERT INTO billing_rates (user_id, site_id, event_type, rate_per_unit, unit, currency, effective_date)
		VALUES ($1, $2, $3, $4::numeric(20,8), $5, 'USD', $6)
		RETURNING id, created_at
	`, userID, siteID, evType, rateStr, unit, effUTC).Scan(&id, &createdAt)
	if err != nil {
		log.Printf("create billing rate error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to save rate")
		return
	}

	_, _ = billing.RecomputeOpenTotals(r.Context(), s.db, userID)

	var siteOut any
	if siteID.Valid {
		siteOut = siteID.String
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":             id,
		"site_id":        siteOut,
		"event_type":     evType,
		"rate_per_unit":  rateStr,
		"unit":           unit,
		"currency":       "USD",
		"effective_date": effUTC.Format(time.RFC3339),
		"created_at":     createdAt.UTC().Format(time.RFC3339),
	})
}

// --- Optional Customers / Tenants Directory ---

func (s *Server) handleListCustomers(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT c.id, c.site_id, COALESCE(s.name, ''), c.name, c.created_at
		FROM customers c
		LEFT JOIN sites s ON s.id = c.site_id
		WHERE c.user_id = $1
		ORDER BY c.created_at ASC
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load customers")
		return
	}
	defer rows.Close()

	list := make([]map[string]any, 0)
	for rows.Next() {
		var id, siteName, name string
		var siteID sql.NullString
		var createdAt time.Time
		if err := rows.Scan(&id, &siteID, &siteName, &name, &createdAt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read customer row")
			return
		}
		var siteOut any
		if siteID.Valid {
			siteOut = siteID.String
		}
		list = append(list, map[string]any{
			"id":         id,
			"site_id":    siteOut,
			"site_name":  siteName,
			"name":       name,
			"created_at": createdAt.UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"customers": list})
}

func (s *Server) handleCreateCustomer(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req struct {
		Name   string `json:"name"`
		SiteID string `json:"site_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 120 {
		writeError(w, http.StatusBadRequest, "Customer name is required (max 120 characters)")
		return
	}

	var siteID sql.NullString
	if sid := strings.TrimSpace(req.SiteID); sid != "" {
		if !isValidUUID(sid) {
			writeError(w, http.StatusBadRequest, "Invalid site_id")
			return
		}
		var owned bool
		_ = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, sid, userID).Scan(&owned)
		if !owned {
			writeError(w, http.StatusNotFound, "Site not found")
			return
		}
		siteID = sql.NullString{String: sid, Valid: true}
	}

	var id string
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		INSERT INTO customers (user_id, site_id, name)
		VALUES ($1, $2, $3)
		RETURNING id, created_at
	`, userID, siteID, name).Scan(&id, &createdAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create customer")
		return
	}

	var siteOut any
	if siteID.Valid {
		siteOut = siteID.String
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":         id,
		"site_id":    siteOut,
		"name":       name,
		"created_at": createdAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleDeleteCustomer(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	custID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(custID) {
		writeError(w, http.StatusBadRequest, "Invalid customer ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM customers WHERE id = $1 AND user_id = $2`, custID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete customer")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeError(w, http.StatusNotFound, "Customer not found")
		return
	}
	_, _ = billing.RecomputeOpenTotals(r.Context(), s.db, userID)
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// --- Period Totals History, Manual Recompute, Finalize & Retention ---

func (s *Server) handleCostHistory(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	siteFilter := strings.TrimSpace(r.URL.Query().Get("site_id"))

	if siteFilter != "" {
		if !isValidUUID(siteFilter) {
			writeError(w, http.StatusBadRequest, "Invalid site_id")
			return
		}
		var owned bool
		_ = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, siteFilter, userID).Scan(&owned)
		if !owned {
			writeError(w, http.StatusNotFound, "Site not found")
			return
		}
	}

	// Ensure open period rows reflect latest events, rates, and cloud syncs
	_, _ = billing.RecomputeOpenTotals(r.Context(), s.db, userID)

	whereSQL := "s.user_id = $1"
	args := []any{userID}
	if siteFilter != "" {
		whereSQL += " AND bt.site_id = $2"
		args = append(args, siteFilter)
	}

	rows, err := s.db.QueryContext(r.Context(), `
		SELECT bt.id,
		       bt.site_id,
		       s.name,
		       bt.customer_id,
		       COALESCE(c.name, ''),
		       bt.period_start,
		       bt.period_end,
		       bt.usage_charges::numeric(20,8)::text,
		       bt.cloud_cost::numeric(20,8)::text,
		       bt.margin::numeric(20,8)::text,
		       bt.breakdown,
		       bt.usage_as_of,
		       bt.cost_as_of,
		       bt.status,
		       bt.currency
		FROM billing_totals bt
		JOIN sites s ON s.id = bt.site_id
		LEFT JOIN customers c ON c.id = bt.customer_id
		WHERE `+whereSQL+`
		ORDER BY bt.period_start DESC, s.name ASC, c.name ASC NULLS FIRST
	`, args...)
	if err != nil {
		log.Printf("cost history query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to load period totals")
		return
	}
	defer rows.Close()

	periods := make([]map[string]any, 0)
	for rows.Next() {
		var id, siteID, siteName, custName, usageChg, cloudCost, margin, status, curr string
		var custID sql.NullString
		var pStart, pEnd time.Time
		var breakdownBytes []byte
		var usageAsOf, costAsOf sql.NullTime

		if err := rows.Scan(
			&id, &siteID, &siteName, &custID, &custName,
			&pStart, &pEnd, &usageChg, &cloudCost, &margin,
			&breakdownBytes, &usageAsOf, &costAsOf, &status, &curr,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read period row")
			return
		}
		var custOut any
		if custID.Valid {
			custOut = custID.String
		}
		var bd any
		_ = json.Unmarshal(breakdownBytes, &bd)

		periods = append(periods, map[string]any{
			"id":            id,
			"site_id":       siteID,
			"site_name":     siteName,
			"customer_id":   custOut,
			"customer_name": custName,
			"period_start":  pStart.UTC().Format(time.RFC3339),
			"period_end":    pEnd.UTC().Format(time.RFC3339),
			"usage_charges": usageChg,
			"cloud_cost":    cloudCost,
			"margin":        margin,
			"breakdown":     bd,
			"usage_as_of":   nullableTime(usageAsOf),
			"cost_as_of":    nullableTime(costAsOf),
			"status":        status,
			"currency":      curr,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"periods": periods})
}

func (s *Server) handleRecomputeTotals(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rollRes, err := metering.RunRollupForUser(r.Context(), s.db, userID)
	if err != nil {
		log.Printf("recompute rollup step failed: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to recompute totals right now. Please try again.")
		return
	}
	compRes, err := billing.RecomputeOpenTotals(r.Context(), s.db, userID)
	if err != nil {
		log.Printf("recompute billing totals failed: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to recompute totals right now. Please try again.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"events_rolled": rollRes.EventsRolled,
		"rows_updated":  compRes.RowsUpdated,
		"computed_at":   compRes.ComputedAt.Format(time.RFC3339),
	})
}

func (s *Server) handleFinalizePeriod(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req struct {
		SiteID      string `json:"site_id"`
		PeriodStart string `json:"period_start"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	sid := strings.TrimSpace(req.SiteID)
	if sid == "" || strings.TrimSpace(req.PeriodStart) == "" {
		writeError(w, http.StatusBadRequest, "site_id and period_start are required")
		return
	}
	if !isValidUUID(sid) {
		writeError(w, http.StatusBadRequest, "Invalid site_id")
		return
	}
	pStart, err := parseFlexibleTime(req.PeriodStart, time.Time{}, false)
	if err != nil {
		writeError(w, http.StatusBadRequest, "period_start must be YYYY-MM-DD or RFC3339")
		return
	}

	updated, err := billing.FinalizePeriod(r.Context(), s.db, userID, sid, pStart)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || strings.Contains(err.Error(), "not found") {
			writeError(w, http.StatusNotFound, "Site not found")
			return
		}
		log.Printf("finalize period error: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to finalize period right now.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":         "final",
		"rows_finalized": updated,
	})
}

func (s *Server) handleRunRetention(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	deleted, err := billing.RunRetentionCleanupForUser(r.Context(), s.db, userID)
	if err != nil {
		log.Printf("manual retention cleanup error: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to run retention cleanup right now.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"deleted_events": deleted,
	})
}
