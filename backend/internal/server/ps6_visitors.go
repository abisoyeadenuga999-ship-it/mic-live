package server

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

func initPulseSalt() string {
	if s := strings.TrimSpace(os.Getenv("MIC_PULSE_SALT")); s != "" {
		return s
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "mic-default-daily-pulse-salt"
	}
	return hex.EncodeToString(buf)
}

func (s *Server) computeAnonymousVisitorHash(dayUTC, siteID, clientIP, userAgent string) string {
	ua := strings.TrimSpace(userAgent)
	if len(ua) > 160 {
		ua = ua[:160]
	}
	raw := s.pulseSalt + "|" + dayUTC + "|" + siteID + "|" + clientIP + "|" + ua
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:16]) // 128-bit daily-rotating anonymous hash
}

func cleanVisitorPath(raw string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "/"
	}
	if q := strings.IndexAny(p, "?#"); q >= 0 {
		p = p[:q]
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if len(p) > 200 {
		p = p[:200]
	}
	return p
}

// pulseScriptJS is a zero-cookie, <1.3 KB vanilla JS presence & page-hit beacon (Ps6 #2).
// Uses text/plain payloads via sendBeacon/fetch to avoid CORS preflight overhead on third-party sites.
const pulseScriptJS = `(function(){
  try{
    var s=document.currentScript;
    if(!s)return;
    var tok=(s.getAttribute("data-site")||"").trim();
    if(!tok||tok.indexOf("mic_pub_")!==0)return;
    var src=s.getAttribute("src")||"";
    var ep=(s.getAttribute("data-endpoint")||(src?new URL(src,location.href).origin:"")+"/api/pulse");
    var lastPath="";
    function send(hb){
      if(hb&&document.visibilityState!=="visible")return;
      var p=(location.pathname||"/").slice(0,200);
      var body=JSON.stringify({site_token:tok,path:p,heartbeat:!!hb});
      if(navigator.sendBeacon){
        try{
          var b=new Blob([body],{type:"text/plain;charset=UTF-8"});
          if(navigator.sendBeacon(ep,b))return;
        }catch(_){}
      }
      fetch(ep,{method:"POST",mode:"cors",credentials:"omit",keepalive:true,headers:{"Content-Type":"text/plain;charset=UTF-8"},body:body}).catch(function(){});
    }
    function pingRoute(){
      var p=location.pathname||"/";
      if(p!==lastPath){lastPath=p;send(false);}
    }
    pingRoute();
    setInterval(function(){send(true);},60000);
    window.addEventListener("popstate",pingRoute);
    document.addEventListener("visibilitychange",function(){if(document.visibilityState==="visible")send(true);});
  }catch(_){}
})();
`

// GET /pulse.js — Serves the lightweight embeddable visitor presence script.
func (s *Server) handlePulseScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, pulseScriptJS)
}

// POST /api/pulse — Public, zero-cookie anonymous visitor presence & hit beacon (Ps6 #2).
func (s *Server) handlePulseBeacon(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if !s.checkRateLimit("pulse:"+ip, 120, 1*time.Minute) {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil || len(bodyBytes) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	var req struct {
		SiteToken string `json:"site_token"`
		Path      string `json:"path"`
		Heartbeat bool   `json:"heartbeat"`
	}
	if err := json.Unmarshal(bodyBytes, &req); err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	tok := strings.TrimSpace(req.SiteToken)
	if !strings.HasPrefix(tok, "mic_pub_") || len(tok) > 64 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	var siteID string
	err = s.db.QueryRowContext(r.Context(), `SELECT id FROM sites WHERE pulse_token = $1`, tok).Scan(&siteID)
	if err != nil {
		w.WriteHeader(http.StatusNotFound)
		return
	}

	nowUTC := time.Now().UTC()
	dayUTC := nowUTC.Format("2006-01-02")
	vHash := s.computeAnonymousVisitorHash(dayUTC, siteID, ip, r.UserAgent())
	cleanPath := cleanVisitorPath(req.Path)
	hitInc := 1
	if req.Heartbeat {
		hitInc = 0
	}

	_, err = s.db.ExecContext(r.Context(), `
		INSERT INTO site_visitors (site_id, visitor_hash, day_utc, last_path, first_seen, last_seen_at, hits)
		VALUES ($1, $2, $3::date, $4, $5, $5, 1)
		ON CONFLICT (site_id, visitor_hash, day_utc) DO UPDATE SET
			last_seen_at = EXCLUDED.last_seen_at,
			last_path    = EXCLUDED.last_path,
			hits         = site_visitors.hits + $6
	`, siteID, vHash, dayUTC, cleanPath, nowUTC, hitInc)
	if err != nil {
		log.Printf("pulse upsert error: %v", err)
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/visitors/test — Sends a simulated live visitor ping for one of the user's sites so they can verify Active Now immediately.
func (s *Server) handleTestVisitorPing(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req struct {
		SiteID string `json:"site_id"`
		Path   string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	siteID := strings.TrimSpace(req.SiteID)
	if !isValidUUID(siteID) {
		writeError(w, http.StatusBadRequest, "Invalid site_id")
		return
	}

	var owned bool
	if err := s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, siteID, userID).Scan(&owned); err != nil || !owned {
		writeError(w, http.StatusNotFound, "Site not found")
		return
	}

	nowUTC := time.Now().UTC()
	dayUTC := nowUTC.Format("2006-01-02")
	vHash := s.computeAnonymousVisitorHash(dayUTC, siteID, s.clientIP(r), fmt.Sprintf("mic-test-%d", nowUTC.UnixNano()))
	cleanPath := cleanVisitorPath(req.Path)

	_, err := s.db.ExecContext(r.Context(), `
		INSERT INTO site_visitors (site_id, visitor_hash, day_utc, last_path, first_seen, last_seen_at, hits)
		VALUES ($1, $2, $3::date, $4, $5, $5, 1)
		ON CONFLICT (site_id, visitor_hash, day_utc) DO UPDATE SET
			last_seen_at = EXCLUDED.last_seen_at,
			last_path    = EXCLUDED.last_path,
			hits         = site_visitors.hits + 1
	`, siteID, vHash, dayUTC, cleanPath, nowUTC)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to record test visit")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"status":   "recorded",
		"site_id":  siteID,
		"path":     cleanPath,
		"recorded": nowUTC.Format(time.RFC3339),
	})
}

// GET /api/visitors?site_id=... — Returns Active Now (5m), Today (DAU), Month Unique (MAU),
// Page Hits, and exact numeric(20,8) Cost per Visitor across every registered site (Ps6 #2).
func (s *Server) handleGetVisitors(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	siteFilter := strings.TrimSpace(r.URL.Query().Get("site_id"))
	if siteFilter != "" && !isValidUUID(siteFilter) {
		writeError(w, http.StatusBadRequest, "Invalid site_id")
		return
	}

	nowUTC := time.Now().UTC()
	todayUTC := nowUTC.Format("2006-01-02")
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)
	monthStartDate := monthStart.Format("2006-01-02")
	nextMonthDate := nextMonth.Format("2006-01-02")

	rows, err := s.db.QueryContext(r.Context(), `
		WITH target_sites AS (
			SELECT id, name, cloud_tag_key, cloud_tag_value, pulse_token, created_at
			FROM sites
			WHERE user_id = $1
			  AND ($6 = '' OR id::text = $6)
		),
		vis_agg AS (
			SELECT v.site_id,
			       COUNT(*) FILTER (WHERE v.last_seen_at >= now() - interval '5 minutes')::bigint AS active_now,
			       COUNT(*) FILTER (WHERE v.day_utc = $2::date)::bigint AS today_unique,
			       COUNT(DISTINCT v.visitor_hash) FILTER (WHERE v.day_utc >= $3::date AND v.day_utc < $4::date)::bigint AS month_unique,
			       COALESCE(SUM(v.hits) FILTER (WHERE v.day_utc >= $3::date AND v.day_utc < $4::date), 0)::bigint AS month_hits,
			       MAX(v.last_seen_at) AS last_visit_at
			FROM site_visitors v
			JOIN target_sites ts ON ts.id = v.site_id
			WHERE v.day_utc >= $3::date - 1
			GROUP BY v.site_id
		),
		cloud_agg AS (
			SELECT c.site_id,
			       COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS mtd_cost_usd
			FROM cloud_costs c
			JOIN target_sites ts ON ts.id = c.site_id
			WHERE c.usage_start >= $5 AND c.usage_start < ($5 + interval '1 month')
			GROUP BY c.site_id
		)
		SELECT ts.id,
		       ts.name,
		       ts.cloud_tag_key,
		       ts.cloud_tag_value,
		       ts.pulse_token,
		       COALESCE(va.active_now, 0),
		       COALESCE(va.today_unique, 0),
		       COALESCE(va.month_unique, 0),
		       COALESCE(va.month_hits, 0),
		       va.last_visit_at,
		       COALESCE(ca.mtd_cost_usd, 0)::numeric(20,8)::text,
		       (CASE
		           WHEN COALESCE(va.month_unique, 0) > 0
		           THEN (COALESCE(ca.mtd_cost_usd, 0) / va.month_unique)
		           ELSE 0
		       END)::numeric(20,8)::text AS cost_per_visitor,
		       (CASE
		           WHEN COALESCE(va.month_hits, 0) > 0
		           THEN (COALESCE(ca.mtd_cost_usd, 0) * 1000 / va.month_hits)
		           ELSE 0
		       END)::numeric(20,8)::text AS cost_per_1k_hits
		FROM target_sites ts
		LEFT JOIN vis_agg va ON va.site_id = ts.id
		LEFT JOIN cloud_agg ca ON ca.site_id = ts.id
		ORDER BY COALESCE(va.active_now, 0) DESC, COALESCE(va.month_unique, 0) DESC, ts.created_at ASC
	`, userID, todayUTC, monthStartDate, nextMonthDate, monthStart, siteFilter)
	if err != nil {
		log.Printf("visitors query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to load visitor metrics")
		return
	}
	defer rows.Close()

	sitesOut := make([]map[string]any, 0)
	var totalActive, totalToday, totalMonth, totalHits int64
	for rows.Next() {
		var id, name, tagKey, tagVal, pulseToken, mtdCost, costPerVis, costPer1k string
		var activeNow, todayUniq, monthUniq, monthHits int64
		var lastVisit sql.NullTime
		if err := rows.Scan(
			&id, &name, &tagKey, &tagVal, &pulseToken,
			&activeNow, &todayUniq, &monthUniq, &monthHits, &lastVisit,
			&mtdCost, &costPerVis, &costPer1k,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read visitor metrics")
			return
		}
		totalActive += activeNow
		totalToday += todayUniq
		totalMonth += monthUniq
		totalHits += monthHits

		sitesOut = append(sitesOut, map[string]any{
			"site_id":          id,
			"site_name":        name,
			"cloud_tag_key":    tagKey,
			"cloud_tag_value":  tagVal,
			"pulse_token":      pulseToken,
			"active_now":       activeNow,
			"today_unique":     todayUniq,
			"month_unique":     monthUniq,
			"month_hits":       monthHits,
			"last_visit_at":    nullableTime(lastVisit),
			"mtd_cloud_cost":   mtdCost,
			"cost_per_visitor": costPerVis,
			"cost_per_1k_hits": costPer1k,
		})
	}

	// Account-wide allocated cloud cost + exact cost per visitor
	var totalCloudUSD, avgCostPerVisitor string
	_ = s.db.QueryRowContext(r.Context(), `
		WITH scoped_sites AS (
			SELECT id FROM sites WHERE user_id = $1 AND ($4 = '' OR id::text = $4)
		),
		spend AS (
			SELECT COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS total_usd
			FROM cloud_costs c
			JOIN scoped_sites ss ON ss.id = c.site_id
			WHERE c.usage_start >= $2 AND c.usage_start < ($2 + interval '1 month')
		)
		SELECT total_usd::text,
		       (CASE WHEN $3 > 0 THEN (total_usd / $3) ELSE 0 END)::numeric(20,8)::text
		FROM spend
	`, userID, monthStart, totalMonth, siteFilter).Scan(&totalCloudUSD, &avgCostPerVisitor)
	if totalCloudUSD == "" {
		totalCloudUSD = "0.00000000"
	}
	if avgCostPerVisitor == "" {
		avgCostPerVisitor = "0.00000000"
	}

	// Top visited paths this month
	pathRows, err := s.db.QueryContext(r.Context(), `
		SELECT v.site_id, s.name, v.last_path, SUM(v.hits)::bigint AS hits, COUNT(DISTINCT v.visitor_hash)::bigint AS visitors
		FROM site_visitors v
		JOIN sites s ON s.id = v.site_id
		WHERE s.user_id = $1
		  AND ($4 = '' OR s.id::text = $4)
		  AND v.day_utc >= $2::date AND v.day_utc < $3::date
		GROUP BY v.site_id, s.name, v.last_path
		ORDER BY hits DESC
		LIMIT 12
	`, userID, monthStartDate, nextMonthDate, siteFilter)
	topPaths := make([]map[string]any, 0)
	if err == nil {
		defer pathRows.Close()
		for pathRows.Next() {
			var sid, sname, p string
			var h, vis int64
			if pathRows.Scan(&sid, &sname, &p, &h, &vis) == nil {
				topPaths = append(topPaths, map[string]any{
					"site_id":   sid,
					"site_name": sname,
					"path":      p,
					"hits":      h,
					"visitors":  vis,
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"period":     monthStart.Format("2006-01"),
		"checked_at": nowUTC.Format(time.RFC3339),
		"summary": map[string]any{
			"active_now":           totalActive,
			"today_unique":         totalToday,
			"month_unique":         totalMonth,
			"month_hits":           totalHits,
			"allocated_cloud_cost": totalCloudUSD,
			"avg_cost_per_visitor": avgCostPerVisitor,
		},
		"sites":     sitesOut,
		"top_paths": topPaths,
	})
}
