package server

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/bisoye/mic/backend/internal/metering"
)

var pctDecimalRe = regexp.MustCompile(`^\d{1,6}(\.\d{1,4})?$`)

var allowedCrossCheckProviders = map[string]bool{
	"*":          true,
	"aws":        true,
	"cpanel":     true,
	"gcp":        true,
	"azure":      true,
	"cloudflare": true,
	"vercel":     true,
	"custom":     true,
}

func parseMonthPeriod(raw string, nowUTC time.Time) (time.Time, time.Time, bool) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		pStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
		return pStart, pStart.AddDate(0, 1, 0), true
	}
	if len(clean) == 7 {
		if t, err := time.Parse("2006-01", clean); err == nil {
			pStart := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
			return pStart, pStart.AddDate(0, 1, 0), true
		}
	}
	if t, err := parseFlexibleTime(clean, time.Time{}, false); err == nil {
		pStart := time.Date(t.UTC().Year(), t.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
		return pStart, pStart.AddDate(0, 1, 0), true
	}
	return time.Time{}, time.Time{}, false
}

// GET /api/crosscheck?period=YYYY-MM&site_id=...
// Compares provider billed cloud_costs against app metered usage_rollups and billing_totals
// using set-based PostgreSQL numeric(20,8) queries (zero imperative event loops).
func (s *Server) handleGetCrossCheck(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	nowUTC := time.Now().UTC()

	pStart, pEnd, ok := parseMonthPeriod(r.URL.Query().Get("period"), nowUTC)
	if !ok {
		writeError(w, http.StatusBadRequest, "period must be YYYY-MM or YYYY-MM-DD")
		return
	}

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

	// BUG-2: Keep GET /api/crosscheck strictly read-only (no global write locks on dashboard page load).
	// Users can run explicit rollups via POST /api/usage/rollup or POST /api/costs/recompute.

	// 1. Set-based Site-Level Provider vs. Metered Reconciliation
	siteRows, err := s.db.QueryContext(r.Context(), `
		WITH target_sites AS (
			SELECT id, name, cloud_tag_key, cloud_tag_value
			FROM sites
			WHERE user_id = $1
			  AND ($4 = '' OR id::text = $4)
		),
		cloud_agg AS (
			SELECT c.site_id,
			       COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS provider_cost_usd,
			       COUNT(DISTINCT c.service)::int AS service_count
			FROM cloud_costs c
			JOIN target_sites ts ON ts.id = c.site_id
			WHERE c.usage_start >= $2 AND c.usage_start < $3
			GROUP BY c.site_id
		),
		usage_agg AS (
			SELECT ur.site_id,
			       COALESCE(SUM(ur.event_count), 0)::bigint AS event_count,
			       COUNT(DISTINCT ur.event_type)::int AS metric_count
			FROM usage_rollups ur
			JOIN target_sites ts ON ts.id = ur.site_id
			WHERE ur.granularity = 'month'
			  AND ur.bucket_start = $2
			GROUP BY ur.site_id
		),
		billed_agg AS (
			SELECT bt.site_id,
			       COALESCE(SUM(bt.usage_charges), 0)::numeric(20,8) AS priced_usage_usd
			FROM billing_totals bt
			JOIN target_sites ts ON ts.id = bt.site_id
			WHERE bt.period_start = $2
			GROUP BY bt.site_id
		),
		combined AS (
			SELECT ts.id AS site_id,
			       ts.name AS site_name,
			       ts.cloud_tag_key,
			       ts.cloud_tag_value,
			       COALESCE(ca.provider_cost_usd, 0)::numeric(20,8) AS provider_cost_usd,
			       COALESCE(ca.service_count, 0) AS service_count,
			       COALESCE(ua.event_count, 0) AS event_count,
			       COALESCE(ua.metric_count, 0) AS metric_count,
			       COALESCE(ba.priced_usage_usd, 0)::numeric(20,8) AS priced_usage_usd,
			       EXISTS (
			           SELECT 1 FROM billing_rates br
			           WHERE br.user_id = $1
			             AND (br.site_id = ts.id OR br.site_id IS NULL)
			             AND br.effective_date < $3
			       ) AS has_rates
			FROM target_sites ts
			LEFT JOIN cloud_agg ca ON ca.site_id = ts.id
			LEFT JOIN usage_agg ua ON ua.site_id = ts.id
			LEFT JOIN billed_agg ba ON ba.site_id = ts.id
		)
		SELECT site_id,
		       site_name,
		       cloud_tag_key,
		       cloud_tag_value,
		       provider_cost_usd::text,
		       priced_usage_usd::text,
		       (provider_cost_usd - priced_usage_usd)::numeric(20,8)::text AS drift_usd,
		       (CASE
		           WHEN GREATEST(provider_cost_usd, priced_usage_usd) = 0 THEN 0
		           ELSE (ABS(provider_cost_usd - priced_usage_usd) * 100 / GREATEST(provider_cost_usd, priced_usage_usd))
		       END)::numeric(10,2)::text AS drift_pct,
		       service_count,
		       event_count,
		       metric_count,
		       has_rates,
		       CASE
		           WHEN provider_cost_usd >= 0.50000000 AND event_count = 0 THEN 'unmetered_spend'
		           WHEN event_count > 0 AND provider_cost_usd = 0 THEN 'unbilled_usage'
		           WHEN provider_cost_usd > 0 AND event_count > 0 AND has_rates
		                AND ABS(provider_cost_usd - priced_usage_usd) >= 0.50000000
		                AND (ABS(provider_cost_usd - priced_usage_usd) * 100 / GREATEST(provider_cost_usd, priced_usage_usd)) > 10.0000
		                THEN 'cost_drift'
		           WHEN provider_cost_usd = 0 AND event_count = 0 THEN 'idle'
		           ELSE 'matched'
		       END AS flag_type
		FROM combined
		ORDER BY
		       (CASE
		           WHEN provider_cost_usd >= 0.50000000 AND event_count = 0 THEN 0
		           WHEN event_count > 0 AND provider_cost_usd = 0 THEN 0
		           WHEN provider_cost_usd > 0 AND event_count > 0 AND has_rates
		                AND ABS(provider_cost_usd - priced_usage_usd) >= 0.50000000
		                AND (ABS(provider_cost_usd - priced_usage_usd) * 100 / GREATEST(provider_cost_usd, priced_usage_usd)) > 10.0000
		                THEN 0
		           ELSE 1
		       END) ASC,
		       provider_cost_usd DESC,
		       site_name ASC
	`, userID, pStart, pEnd, siteFilter)
	if err != nil {
		log.Printf("crosscheck site query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to compute cross-check summary")
		return
	}
	defer siteRows.Close()

	siteChecks := make([]map[string]any, 0)
	mismatchCount := 0
	matchedCount := 0

	for siteRows.Next() {
		var siteID, siteName, tagKey, tagVal, provUSD, pricedUSD, driftUSD, driftPct, flagType string
		var svcCnt, metricCnt int
		var evCnt int64
		var hasRates bool
		if err := siteRows.Scan(
			&siteID, &siteName, &tagKey, &tagVal,
			&provUSD, &pricedUSD, &driftUSD, &driftPct,
			&svcCnt, &evCnt, &metricCnt, &hasRates, &flagType,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read site cross-check row")
			return
		}

		status := "matched"
		detail := "Provider billing and app metering are reconciled within threshold."
		switch flagType {
		case "unmetered_spend":
			status = "mismatch"
			mismatchCount++
			detail = "Cloud provider billed spend on this site, but 0 app metering events arrived."
		case "unbilled_usage":
			status = "mismatch"
			mismatchCount++
			detail = "App recorded live usage events, but $0.00 matched this site's cloud allocation tag."
		case "cost_drift":
			status = "mismatch"
			mismatchCount++
			detail = "Provider cloud spend diverges from priced metered usage by more than 10% ($0.50 floor)."
		case "idle":
			status = "idle"
			detail = "No cloud spend or metered events recorded in this period."
		default:
			matchedCount++
		}

		siteChecks = append(siteChecks, map[string]any{
			"site_id":           siteID,
			"site_name":         siteName,
			"cloud_tag_key":     tagKey,
			"cloud_tag_value":   tagVal,
			"provider_cost_usd": provUSD,
			"priced_usage_usd":  pricedUSD,
			"drift_usd":         driftUSD,
			"drift_pct":         driftPct,
			"service_count":     svcCnt,
			"event_count":       evCnt,
			"metric_count":      metricCnt,
			"has_rates":         hasRates,
			"flag_type":         flagType,
			"status":            status,
			"detail":            detail,
		})
	}

	// 2. Set-based Custom Service <-> Event Rule Checks
	ruleRows, err := s.db.QueryContext(r.Context(), `
		WITH rule_targets AS (
			SELECT r.id AS rule_id,
			       r.name AS rule_name,
			       r.provider,
			       r.service_filter,
			       r.event_type,
			       r.expected_usd_per_unit,
			       r.tolerance_pct,
			       r.min_drift_usd,
			       s.id AS site_id,
			       s.name AS site_name
			FROM crosscheck_rules r
			JOIN sites s
			  ON s.user_id = r.user_id
			 AND (r.site_id IS NULL OR r.site_id = s.id)
			WHERE r.user_id = $1
			  AND ($4 = '' OR s.id::text = $4)
		),
		evaluated AS (
			SELECT rt.rule_id,
			       rt.rule_name,
			       rt.site_id,
			       rt.site_name,
			       rt.provider,
			       rt.service_filter,
			       rt.event_type,
			       rt.expected_usd_per_unit,
			       rt.tolerance_pct,
			       rt.min_drift_usd,
			       COALESCE(cc.provider_cost_usd, 0)::numeric(20,8) AS provider_cost_usd,
			       COALESCE(ur.metered_qty, 0)::numeric(20,8) AS metered_qty,
			       COALESCE(ur.event_count, 0)::bigint AS event_count,
			       (COALESCE(ur.metered_qty, 0) * rt.expected_usd_per_unit)::numeric(20,8) AS expected_cost_usd
			FROM rule_targets rt
			LEFT JOIN LATERAL (
				SELECT COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS provider_cost_usd
				FROM cloud_costs c
				WHERE c.site_id = rt.site_id
				  AND c.usage_start >= $2 AND c.usage_start < $3
				  AND (rt.provider = '*' OR c.provider = rt.provider)
				  AND (rt.service_filter = '*' OR c.service ILIKE '%' || replace(replace(replace(rt.service_filter, '\', '\\'), '%', '\%'), '_', '\_') || '%' ESCAPE '\')
			) cc ON true
			LEFT JOIN LATERAL (
				SELECT COALESCE(SUM(u.amount), 0)::numeric(20,8) AS metered_qty,
				       COALESCE(SUM(u.event_count), 0)::bigint AS event_count
				FROM usage_rollups u
				WHERE u.site_id = rt.site_id
				  AND u.granularity = 'month'
				  AND u.bucket_start = $2
				  AND u.event_type = rt.event_type
			) ur ON true
		)
		SELECT rule_id,
		       rule_name,
		       site_id,
		       site_name,
		       provider,
		       service_filter,
		       event_type,
		       expected_usd_per_unit::text,
		       tolerance_pct::numeric(10,2)::text,
		       min_drift_usd::text,
		       provider_cost_usd::text,
		       metered_qty::text,
		       event_count,
		       expected_cost_usd::text,
		       (provider_cost_usd - expected_cost_usd)::numeric(20,8)::text AS drift_usd,
		       (CASE
		           WHEN GREATEST(provider_cost_usd, expected_cost_usd) = 0 THEN 0
		           ELSE (ABS(provider_cost_usd - expected_cost_usd) * 100 / GREATEST(provider_cost_usd, expected_cost_usd))
		       END)::numeric(10,2)::text AS drift_pct,
		       (ABS(provider_cost_usd - expected_cost_usd) >= min_drift_usd
		        AND (CASE
		                 WHEN GREATEST(provider_cost_usd, expected_cost_usd) = 0 THEN 0
		                 ELSE (ABS(provider_cost_usd - expected_cost_usd) * 100 / GREATEST(provider_cost_usd, expected_cost_usd))
		             END) > tolerance_pct) AS is_mismatch
		FROM evaluated
		ORDER BY is_mismatch DESC, ABS(provider_cost_usd - expected_cost_usd) DESC, rule_name ASC, site_name ASC
	`, userID, pStart, pEnd, siteFilter)
	if err != nil {
		log.Printf("crosscheck rule query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to evaluate cross-check rules")
		return
	}
	defer ruleRows.Close()

	ruleChecks := make([]map[string]any, 0)
	for ruleRows.Next() {
		var ruleID, ruleName, siteID, siteName, provider, svcFilter, evType string
		var expUnit, tolPct, minDrift, provUSD, metQty, expUSD, driftUSD, driftPct string
		var evCnt int64
		var isMismatch bool
		if err := ruleRows.Scan(
			&ruleID, &ruleName, &siteID, &siteName, &provider, &svcFilter, &evType,
			&expUnit, &tolPct, &minDrift, &provUSD, &metQty, &evCnt, &expUSD, &driftUSD, &driftPct, &isMismatch,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read rule evaluation row")
			return
		}
		status := "matched"
		if isMismatch {
			status = "mismatch"
			mismatchCount++
		} else {
			matchedCount++
		}
		unit := metering.AllowedUnits[evType]
		ruleChecks = append(ruleChecks, map[string]any{
			"rule_id":               ruleID,
			"rule_name":             ruleName,
			"site_id":               siteID,
			"site_name":             siteName,
			"provider":              provider,
			"service_filter":        svcFilter,
			"event_type":            evType,
			"unit":                  unit,
			"expected_usd_per_unit": expUnit,
			"tolerance_pct":         tolPct,
			"min_drift_usd":         minDrift,
			"provider_cost_usd":     provUSD,
			"metered_amount":        metQty,
			"event_count":           evCnt,
			"expected_cost_usd":     expUSD,
			"drift_usd":             driftUSD,
			"drift_pct":             driftPct,
			"status":                status,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"period":         pStart.Format("2006-01"),
		"period_start":   pStart.Format(time.RFC3339),
		"period_end":     pEnd.Format(time.RFC3339),
		"checked_at":     nowUTC.Format(time.RFC3339),
		"mismatch_count": mismatchCount,
		"matched_count":  matchedCount,
		"site_checks":    siteChecks,
		"rule_checks":    ruleChecks,
	})
}

func (s *Server) handleListCrossCheckRules(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT r.id,
		       r.site_id,
		       COALESCE(s.name, ''),
		       r.name,
		       r.provider,
		       r.service_filter,
		       r.event_type,
		       r.expected_usd_per_unit::numeric(20,8)::text,
		       r.tolerance_pct::numeric(10,2)::text,
		       r.min_drift_usd::numeric(20,8)::text,
		       r.created_at
		FROM crosscheck_rules r
		LEFT JOIN sites s ON s.id = r.site_id
		WHERE r.user_id = $1
		ORDER BY r.created_at DESC
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load cross-check rules")
		return
	}
	defer rows.Close()

	rules := make([]map[string]any, 0)
	for rows.Next() {
		var id, siteName, name, provider, svcFilter, evType, expUnit, tolPct, minDrift string
		var siteID sql.NullString
		var createdAt time.Time
		if err := rows.Scan(&id, &siteID, &siteName, &name, &provider, &svcFilter, &evType, &expUnit, &tolPct, &minDrift, &createdAt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read cross-check rule")
			return
		}
		var siteOut any
		if siteID.Valid {
			siteOut = siteID.String
		}
		rules = append(rules, map[string]any{
			"id":                    id,
			"site_id":               siteOut,
			"site_name":             siteName,
			"name":                  name,
			"provider":              provider,
			"service_filter":        svcFilter,
			"event_type":            evType,
			"unit":                  metering.AllowedUnits[evType],
			"expected_usd_per_unit": expUnit,
			"tolerance_pct":         tolPct,
			"min_drift_usd":         minDrift,
			"created_at":            createdAt.UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"rules": rules})
}

func (s *Server) handleCreateCrossCheckRule(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()

	var req struct {
		Name               string      `json:"name"`
		SiteID             string      `json:"site_id"`
		Provider           string      `json:"provider"`
		ServiceFilter      string      `json:"service_filter"`
		EventType          string      `json:"event_type"`
		ExpectedUSDPerUnit json.Number `json:"expected_usd_per_unit"`
		TolerancePct       json.Number `json:"tolerance_pct"`
		MinDriftUSD        json.Number `json:"min_drift_usd"`
	}
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 120 {
		writeError(w, http.StatusBadRequest, "Rule name is required (max 120 characters)")
		return
	}

	provider := strings.ToLower(strings.TrimSpace(req.Provider))
	if provider == "" {
		provider = "aws"
	}
	if !allowedCrossCheckProviders[provider] {
		writeError(w, http.StatusBadRequest, "provider must be aws, cpanel, gcp, azure, cloudflare, vercel, or *")
		return
	}

	svcFilter := strings.TrimSpace(req.ServiceFilter)
	if svcFilter == "" {
		svcFilter = "*"
	}
	if len(svcFilter) > 120 {
		svcFilter = svcFilter[:120]
	}

	evType := strings.ToLower(strings.TrimSpace(req.EventType))
	unit, ok := metering.AllowedUnits[evType]
	if !ok {
		writeError(w, http.StatusBadRequest, "event_type must be one of: bandwidth, storage_snapshot, api_call, page_view, compute")
		return
	}

	expStr := strings.TrimSpace(req.ExpectedUSDPerUnit.String())
	if !rateDecimalRe.MatchString(expStr) {
		writeError(w, http.StatusBadRequest, "expected_usd_per_unit must be a non-negative decimal (up to 8 decimal places)")
		return
	}

	tolStr := strings.TrimSpace(req.TolerancePct.String())
	if tolStr == "" {
		tolStr = "10"
	} else if !pctDecimalRe.MatchString(tolStr) {
		writeError(w, http.StatusBadRequest, "tolerance_pct must be a non-negative percentage")
		return
	}

	minDriftStr := strings.TrimSpace(req.MinDriftUSD.String())
	if minDriftStr == "" {
		minDriftStr = "0.50"
	} else if !rateDecimalRe.MatchString(minDriftStr) {
		writeError(w, http.StatusBadRequest, "min_drift_usd must be a non-negative decimal")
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

	var id string
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		INSERT INTO crosscheck_rules
			(user_id, site_id, name, provider, service_filter, event_type, expected_usd_per_unit, tolerance_pct, min_drift_usd)
		VALUES ($1, $2, $3, $4, $5, $6, $7::numeric(20,8), $8::numeric(10,4), $9::numeric(20,8))
		RETURNING id, created_at
	`, userID, siteID, name, provider, svcFilter, evType, expStr, tolStr, minDriftStr).Scan(&id, &createdAt)
	if err != nil {
		log.Printf("create crosscheck rule error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to save cross-check rule")
		return
	}

	var siteOut any
	if siteID.Valid {
		siteOut = siteID.String
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":                    id,
		"site_id":               siteOut,
		"name":                  name,
		"provider":              provider,
		"service_filter":        svcFilter,
		"event_type":            evType,
		"unit":                  unit,
		"expected_usd_per_unit": expStr,
		"tolerance_pct":         tolStr,
		"min_drift_usd":         minDriftStr,
		"created_at":            createdAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) handleDeleteCrossCheckRule(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	ruleID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(ruleID) {
		writeError(w, http.StatusBadRequest, "Invalid cross-check rule ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM crosscheck_rules WHERE id = $1 AND user_id = $2`, ruleID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete cross-check rule")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeError(w, http.StatusNotFound, "Cross-check rule not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
