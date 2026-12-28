package server

import (
	"log"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func clampTrendDays(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil {
		return 30
	}
	switch n {
	case 7, 14, 30, 90:
		return n
	default:
		if n < 7 {
			return 7
		}
		if n > 90 {
			return 90
		}
		return n
	}
}

func computeTrendDeltaPct(recent, prior *big.Rat) (direction, deltaUSD, deltaPct string) {
	if recent == nil {
		recent = new(big.Rat)
	}
	if prior == nil {
		prior = new(big.Rat)
	}
	diff := new(big.Rat).Sub(recent, prior)
	deltaUSD = diff.FloatString(4)

	if diff.Sign() > 0 {
		direction = "rising"
	} else if diff.Sign() < 0 {
		direction = "dropping"
	} else {
		direction = "flat"
	}

	if prior.Sign() == 0 {
		if recent.Sign() > 0 {
			return direction, deltaUSD, "100.0"
		}
		return direction, deltaUSD, "0.0"
	}
	absPrior := new(big.Rat).Abs(prior)
	pct := new(big.Rat).Mul(new(big.Rat).Quo(diff, absPrior), big.NewRat(100, 1))
	return direction, deltaUSD, pct.FloatString(1)
}

// GET /api/trends?days=7|14|30|90&site_id=... — Daily time-series for rising/dropping cloud spend,
// metered usage (api_call, bandwidth, page_view, compute, storage), visitors, and top cost drivers (Ps6 #4).
func (s *Server) handleGetTrends(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	_, _, limits := s.getUserPlanLimits(r.Context(), userID)
	days := clampTrendDays(r.URL.Query().Get("days"))
	if limits.MaxTrendDays > 0 && days > limits.MaxTrendDays {
		days = limits.MaxTrendDays
	}
	siteFilter := strings.TrimSpace(r.URL.Query().Get("site_id"))
	if siteFilter != "" && !strings.EqualFold(siteFilter, "unallocated") && !isValidUUID(siteFilter) {
		writeError(w, http.StatusBadRequest, "Invalid site_id")
		return
	}

	nowUTC := time.Now().UTC()
	endDay := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	startDay := endDay.AddDate(0, 0, -(days - 1))
	endExclusive := endDay.AddDate(0, 0, 1)

	// 1. Gap-free daily cloud spend, usage metrics, and live visitors via PostgreSQL generate_series
	seriesRows, err := s.db.QueryContext(r.Context(), `
		WITH calendar AS (
			SELECT gs::date AS day_utc
			FROM generate_series($2::date, $3::date, interval '1 day') AS gs
		),
		cloud_daily AS (
			SELECT (usage_start AT TIME ZONE 'UTC')::date AS day_utc,
			       COALESCE(SUM(cost_usd), 0)::numeric(20,8) AS cost_usd
			FROM cloud_costs
			WHERE user_id = $1
			  AND usage_start >= $2::timestamptz
			  AND usage_start < $4::timestamptz
			  AND (
			      $5 = ''
			      OR ($5 = 'unallocated' AND site_id IS NULL)
			      OR ($5 <> 'unallocated' AND site_id::text = $5)
			  )
			GROUP BY 1
		),
		usage_daily AS (
			SELECT (ur.bucket_start AT TIME ZONE 'UTC')::date AS day_utc,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'api_call'), 0)::numeric(20,8) AS api_call,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'bandwidth'), 0)::numeric(20,8) AS bandwidth,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'page_view'), 0)::numeric(20,8) AS page_view,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'compute'), 0)::numeric(20,8) AS compute,
			       COALESCE(AVG(ur.amount) FILTER (WHERE ur.event_type = 'storage_snapshot'), 0)::numeric(20,8) AS storage_snapshot
			FROM usage_rollups ur
			JOIN sites s ON s.id = ur.site_id
			WHERE s.user_id = $1
			  AND ur.granularity = 'day'
			  AND ur.bucket_start >= $2::timestamptz
			  AND ur.bucket_start < $4::timestamptz
			  AND ($5 = '' OR ($5 <> 'unallocated' AND ur.site_id::text = $5))
			GROUP BY 1
		),
		vis_daily AS (
			SELECT v.day_utc,
			       COUNT(DISTINCT v.visitor_hash)::bigint AS visitors,
			       COALESCE(SUM(v.hits), 0)::bigint AS hits
			FROM site_visitors v
			JOIN sites s ON s.id = v.site_id
			WHERE s.user_id = $1
			  AND v.day_utc >= $2::date
			  AND v.day_utc <= $3::date
			  AND ($5 = '' OR ($5 <> 'unallocated' AND v.site_id::text = $5))
			GROUP BY 1
		)
		SELECT to_char(cal.day_utc, 'YYYY-MM-DD') AS day_str,
		       COALESCE(cd.cost_usd, 0)::numeric(20,8)::text,
		       COALESCE(ud.api_call, 0)::numeric(20,8)::text,
		       COALESCE(ud.bandwidth, 0)::numeric(20,8)::text,
		       COALESCE(ud.page_view, 0)::numeric(20,8)::text,
		       COALESCE(ud.compute, 0)::numeric(20,8)::text,
		       COALESCE(ud.storage_snapshot, 0)::numeric(20,8)::text,
		       COALESCE(vd.visitors, 0),
		       COALESCE(vd.hits, 0)
		FROM calendar cal
		LEFT JOIN cloud_daily cd ON cd.day_utc = cal.day_utc
		LEFT JOIN usage_daily ud ON ud.day_utc = cal.day_utc
		LEFT JOIN vis_daily vd ON vd.day_utc = cal.day_utc
		ORDER BY cal.day_utc ASC
	`, userID, startDay.Format("2006-01-02"), endDay.Format("2006-01-02"), endExclusive, strings.ToLower(siteFilter))
	if err != nil {
		log.Printf("trends series query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to compute trend series")
		return
	}
	defer seriesRows.Close()

	points := make([]map[string]any, 0, days)
	dailyCosts := make([]*big.Rat, 0, days)
	totalSpend := new(big.Rat)
	peakCost := new(big.Rat)
	peakDate := ""
	var prevCost *big.Rat
	var totalVisitors, totalHits int64

	for seriesRows.Next() {
		var dayStr, costStr, apiStr, bwStr, pvStr, compStr, stStr string
		var vis, hits int64
		if err := seriesRows.Scan(&dayStr, &costStr, &apiStr, &bwStr, &pvStr, &compStr, &stStr, &vis, &hits); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to scan trend point")
			return
		}
		cRat := ratFromStr(costStr)
		dailyCosts = append(dailyCosts, cRat)
		totalSpend.Add(totalSpend, cRat)
		totalVisitors += vis
		totalHits += hits

		if cRat.Cmp(peakCost) > 0 {
			peakCost = new(big.Rat).Set(cRat)
			peakDate = dayStr
		}

		dayDelta := "0.0000"
		if prevCost != nil {
			dayDelta = new(big.Rat).Sub(cRat, prevCost).FloatString(4)
		}
		prevCost = cRat

		points = append(points, map[string]any{
			"date_utc":         dayStr,
			"cost_usd":         costStr,
			"day_delta_usd":    dayDelta,
			"api_call":         apiStr,
			"bandwidth":        bwStr,
			"page_view":        pvStr,
			"compute":          compStr,
			"storage_snapshot": stStr,
			"visitors":         vis,
			"hits":             hits,
		})
	}

	// Compare second half of window vs first half to determine rising / dropping direction
	half := len(dailyCosts) / 2
	firstHalf := new(big.Rat)
	secondHalf := new(big.Rat)
	for i, c := range dailyCosts {
		if i < half {
			firstHalf.Add(firstHalf, c)
		} else {
			secondHalf.Add(secondHalf, c)
		}
	}
	trendDir, trendDeltaUSD, trendDeltaPct := computeTrendDeltaPct(secondHalf, firstHalf)

	avgDaily := new(big.Rat)
	if len(dailyCosts) > 0 {
		avgDaily = new(big.Rat).Quo(totalSpend, big.NewRat(int64(len(dailyCosts)), 1))
	}

	// 2. Top Cost Drivers (services ranked by total USD over the selected window)
	drvRows, err := s.db.QueryContext(r.Context(), `
		WITH totals AS (
			SELECT service,
			       provider,
			       COALESCE(SUM(cost_usd), 0)::numeric(20,8) AS cost_usd
			FROM cloud_costs
			WHERE user_id = $1
			  AND usage_start >= $2::timestamptz
			  AND usage_start < $3::timestamptz
			  AND (
			      $4 = ''
			      OR ($4 = 'unallocated' AND site_id IS NULL)
			      OR ($4 <> 'unallocated' AND site_id::text = $4)
			  )
			GROUP BY service, provider
		),
		grand AS (
			SELECT COALESCE(SUM(cost_usd), 0)::numeric(20,8) AS g FROM totals
		)
		SELECT t.service,
		       t.provider,
		       t.cost_usd::text,
		       (CASE WHEN grand.g > 0 THEN (t.cost_usd * 100 / grand.g) ELSE 0 END)::numeric(10,1)::text AS share_pct
		FROM totals t, grand
		ORDER BY t.cost_usd DESC, t.service ASC
		LIMIT 10
	`, userID, startDay.Format("2006-01-02"), endExclusive, strings.ToLower(siteFilter))
	drivers := make([]map[string]any, 0)
	if err == nil {
		defer drvRows.Close()
		for drvRows.Next() {
			var svc, prov, usd, pct string
			if drvRows.Scan(&svc, &prov, &usd, &pct) == nil {
				drivers = append(drivers, map[string]any{
					"service":   svc,
					"provider":  prov,
					"cost_usd":  usd,
					"share_pct": pct,
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"days":    days,
		"site_id": siteFilter,
		"from":    startDay.Format("2006-01-02"),
		"to":      endDay.Format("2006-01-02"),
		"summary": map[string]any{
			"total_spend_usd": totalSpend.FloatString(2),
			"avg_daily_usd":   avgDaily.FloatString(4),
			"peak_day_usd":    peakCost.FloatString(4),
			"peak_date_utc":   peakDate,
			"trend_direction": trendDir,
			"trend_delta_usd": trendDeltaUSD,
			"trend_delta_pct": trendDeltaPct,
			"total_visitors":  totalVisitors,
			"total_hits":      totalHits,
		},
		"points":  points,
		"drivers": drivers,
	})
}
