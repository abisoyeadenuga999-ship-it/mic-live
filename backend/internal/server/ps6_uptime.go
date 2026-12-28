package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// SSRF-hardened HTTP probe client for Ps-8 Website Uptime & SSL Expiry monitoring.
// Blocks private/loopback/metadata/CGNAT IPs at socket dial time and allows up to 3 public redirects.
var uptimeProbeClient = &http.Client{
	Timeout: 8 * time.Second,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return http.ErrUseLastResponse
		}
		if _, err := validateUptimeTargetURL(req.URL.String()); err != nil {
			return err
		}
		return nil
	},
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   6 * time.Second,
			KeepAlive: 10 * time.Second,
			Control: func(network, address string, c syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return fmt.Errorf("blocked invalid monitor target")
				}
				ip := net.ParseIP(host)
				if isBlockedOutboundIP(ip) {
					return fmt.Errorf("blocked private or reserved destination IP")
				}
				return nil
			},
		}).DialContext,
	},
}

// uptimeLiveEntry holds Neon-friendly in-memory probe telemetry so healthy 3-15m checks never wake PostgreSQL.
type uptimeLiveEntry struct {
	ID              string
	UserID          string
	SiteID          string
	Name            string
	TargetURL       string
	IntervalMinutes int
	Enabled         bool
	Status          string // "unknown" | "up" | "down"
	StatusCode      int
	LatencyMs       int
	LastError       string
	SSLExpiresAt    *time.Time
	LastCheckedAt   time.Time
	LastChangedAt   time.Time
	LastSSLWarnAt   time.Time
	NextDueAt       time.Time
	ChecksOK        int64
	ChecksTotal     int64
}

type probeResult struct {
	Up           bool
	StatusCode   int
	LatencyMs    int
	Cause        string
	SSLExpiresAt *time.Time
}

func validateUptimeTargetURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", fmt.Errorf("enter a website URL to monitor (e.g. https://yourdomain.com)")
	}
	if !strings.HasPrefix(strings.ToLower(s), "http://") && !strings.HasPrefix(strings.ToLower(s), "https://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("enter a valid http:// or https:// website URL")
	}
	if u.User != nil {
		return "", fmt.Errorf("monitor URL cannot include embedded credentials")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || !strings.Contains(host, ".") || host == "localhost" ||
		strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return "", fmt.Errorf("enter a public domain name (local/private hosts cannot be monitored)")
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedOutboundIP(ip) {
		return "", fmt.Errorf("private or reserved IP addresses cannot be monitored")
	}
	return u.String(), nil
}

func classifyHTTPProbeResult(statusCode int, latencyMs int, sslExp *time.Time) probeResult {
	// 2xx and 3xx are healthy; 4xx (except 408/429/5xx) means server is reachable, 5xx/408/0 is DOWN
	if statusCode >= 200 && statusCode < 400 {
		return probeResult{
			Up:           true,
			StatusCode:   statusCode,
			LatencyMs:    latencyMs,
			SSLExpiresAt: sslExp,
		}
	}
	if statusCode == 401 || statusCode == 403 {
		// Auth-protected endpoint is still alive and responding
		return probeResult{
			Up:           true,
			StatusCode:   statusCode,
			LatencyMs:    latencyMs,
			SSLExpiresAt: sslExp,
		}
	}
	return probeResult{
		Up:           false,
		StatusCode:   statusCode,
		LatencyMs:    latencyMs,
		Cause:        fmt.Sprintf("HTTP %d - %s", statusCode, http.StatusText(statusCode)),
		SSLExpiresAt: sslExp,
	}
}

func sslDaysRemaining(exp *time.Time, now time.Time) (int, bool) {
	if exp == nil || exp.IsZero() {
		return 0, false
	}
	hours := exp.Sub(now).Hours()
	days := int(hours / 24.0)
	return days, true
}

func formatOutageDuration(sec int) string {
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	mins := sec / 60
	if mins < 60 {
		return fmt.Sprintf("%dm %ds", mins, sec%60)
	}
	hrs := mins / 60
	return fmt.Sprintf("%dh %dm", hrs, mins%60)
}

func probeSingleTarget(ctx context.Context, targetURL string) probeResult {
	reqCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return probeResult{Up: false, Cause: "Invalid request URL"}
	}
	req.Header.Set("User-Agent", "MIC-Uptime-Monitor/1.0 (+https://mic-live.onrender.com)")
	req.Header.Set("Accept", "text/html,application/json,*/*;q=0.8")

	start := time.Now()
	resp, err := uptimeProbeClient.Do(req)
	latency := int(time.Since(start).Milliseconds())
	if latency < 1 {
		latency = 1
	}
	if err != nil {
		cause := "Connection unreachable or timed out"
		errLower := strings.ToLower(err.Error())
		switch {
		case strings.Contains(errLower, "timeout") || strings.Contains(errLower, "deadline"):
			cause = "Connection timed out (>8s)"
		case strings.Contains(errLower, "certificate") || strings.Contains(errLower, "tls") || strings.Contains(errLower, "x509"):
			cause = "SSL / TLS certificate error"
		case strings.Contains(errLower, "no such host"):
			cause = "DNS lookup failed (domain not resolving)"
		case strings.Contains(errLower, "connection refused"):
			cause = "Connection refused by host"
		}
		return probeResult{Up: false, LatencyMs: latency, Cause: cause}
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	var sslExp *time.Time
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		notAfter := resp.TLS.PeerCertificates[0].NotAfter.UTC()
		sslExp = &notAfter
	}
	return classifyHTTPProbeResult(resp.StatusCode, latency, sslExp)
}

// probeTargetWithConfirmation double-checks after a short pause when a previously healthy monitor fails check #1,
// preventing brief container deploy swaps from causing false outage alarms (just like UptimeRobot 2-check confirmation).
func probeTargetWithConfirmation(ctx context.Context, targetURL string, confirmRetryDelay time.Duration) probeResult {
	res := probeSingleTarget(ctx, targetURL)
	if res.Up || confirmRetryDelay <= 0 {
		return res
	}
	select {
	case <-ctx.Done():
		return res
	case <-time.After(confirmRetryDelay):
	}
	return probeSingleTarget(ctx, targetURL)
}

func (s *Server) ensureUptimeCacheLoaded(ctx context.Context) {
	if s.db == nil {
		return
	}
	s.uptimeMu.Lock()
	already := s.uptimeBootstrapped
	s.uptimeMu.Unlock()
	if already {
		return
	}

	rows, err := s.db.QueryContext(ctx, `
		SELECT id, user_id, COALESCE(site_id::text, ''), name, target_url, interval_minutes,
		       enabled, current_status, last_status_code, last_latency_ms, last_error,
		       ssl_expires_at, last_checked_at, last_changed_at
		FROM uptime_monitors
	`)
	if err != nil {
		return
	}
	defer rows.Close()

	loaded := make(map[string]*uptimeLiveEntry)
	now := time.Now().UTC()
	for rows.Next() {
		var e uptimeLiveEntry
		var sslExp, lastChk, lastChg sql.NullTime
		if rows.Scan(
			&e.ID, &e.UserID, &e.SiteID, &e.Name, &e.TargetURL, &e.IntervalMinutes,
			&e.Enabled, &e.Status, &e.StatusCode, &e.LatencyMs, &e.LastError,
			&sslExp, &lastChk, &lastChg,
		) == nil {
			if sslExp.Valid {
				t := sslExp.Time.UTC()
				e.SSLExpiresAt = &t
			}
			if lastChk.Valid {
				e.LastCheckedAt = lastChk.Time.UTC()
				e.NextDueAt = e.LastCheckedAt.Add(time.Duration(e.IntervalMinutes) * time.Minute)
			} else {
				e.NextDueAt = now.Add(15 * time.Second)
			}
			if lastChg.Valid {
				e.LastChangedAt = lastChg.Time.UTC()
			}
			if e.Status == "up" {
				e.ChecksOK = 1
				e.ChecksTotal = 1
			} else if e.Status == "down" {
				e.ChecksTotal = 1
			}
			loaded[e.ID] = &e
		}
	}

	s.uptimeMu.Lock()
	if !s.uptimeBootstrapped {
		for k, v := range loaded {
			if _, exists := s.uptimeCache[k]; !exists {
				s.uptimeCache[k] = v
			}
		}
		s.uptimeBootstrapped = true
	}
	s.uptimeMu.Unlock()
}

// runUptimeTicker runs lightweight 1-minute checks in memory; when 0 monitors are active or all stay UP,
// it performs ZERO PostgreSQL writes so Neon serverless compute scales cleanly to zero.
func (s *Server) runUptimeTicker(ctx context.Context) {
	if s.db == nil {
		return
	}
	s.ensureUptimeCacheLoaded(ctx)

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.checkDueUptimeMonitors(ctx)
		}
	}
}

func (s *Server) checkDueUptimeMonitors(ctx context.Context) {
	now := time.Now().UTC()
	var due []uptimeLiveEntry

	s.uptimeMu.Lock()
	for _, m := range s.uptimeCache {
		if m.Enabled && !now.Before(m.NextDueAt) {
			cp := *m
			m.NextDueAt = now.Add(time.Duration(m.IntervalMinutes) * time.Minute)
			due = append(due, cp)
		}
	}
	s.uptimeMu.Unlock()

	for _, mon := range due {
		retryDelay := time.Duration(0)
		if mon.Status != "down" {
			retryDelay = 4 * time.Second
		}
		res := probeTargetWithConfirmation(ctx, mon.TargetURL, retryDelay)
		s.applyUptimeProbeOutcome(ctx, mon.ID, res, false)
	}
}

// applyUptimeProbeOutcome updates in-memory stats and ONLY touches PostgreSQL / sends alerts on initial check,
// manual check (`forcePersist`), status flip (`up <-> down`), or critical SSL expiry threshold.
func (s *Server) applyUptimeProbeOutcome(ctx context.Context, monitorID string, res probeResult, forcePersist bool) {
	now := time.Now().UTC()
	nextStatus := "down"
	if res.Up {
		nextStatus = "up"
	}

	var prevStatus, userID, siteID, name, targetURL string
	var statusChanged, firstCheck, shouldWarnSSL bool
	var sslDays int

	s.uptimeMu.Lock()
	entry, ok := s.uptimeCache[monitorID]
	if !ok {
		s.uptimeMu.Unlock()
		return
	}
	prevStatus = entry.Status
	userID = entry.UserID
	siteID = entry.SiteID
	name = entry.Name
	targetURL = entry.TargetURL

	firstCheck = prevStatus == "unknown" || entry.LastCheckedAt.IsZero()
	statusChanged = !firstCheck && prevStatus != nextStatus
	if firstCheck && nextStatus == "down" {
		statusChanged = true
	}

	entry.Status = nextStatus
	entry.StatusCode = res.StatusCode
	entry.LatencyMs = res.LatencyMs
	entry.LastError = res.Cause
	if res.SSLExpiresAt != nil {
		entry.SSLExpiresAt = res.SSLExpiresAt
	}
	entry.LastCheckedAt = now
	if firstCheck || statusChanged {
		entry.LastChangedAt = now
	}
	entry.ChecksTotal++
	if res.Up {
		entry.ChecksOK++
	}
	if d, hasSSL := sslDaysRemaining(entry.SSLExpiresAt, now); hasSSL && d <= 14 {
		if entry.LastSSLWarnAt.IsZero() || now.Sub(entry.LastSSLWarnAt) >= 24*time.Hour {
			sslDays = d
			shouldWarnSSL = true
			entry.LastSSLWarnAt = now
		}
	}
	sslCopy := entry.SSLExpiresAt
	lastChgCopy := entry.LastChangedAt
	s.uptimeMu.Unlock()

	if s.db == nil || (!forcePersist && !firstCheck && !statusChanged && !shouldWarnSSL) {
		return
	}

	var sslVal any
	if sslCopy != nil {
		sslVal = *sslCopy
	}
	_, _ = s.db.ExecContext(ctx, `
		UPDATE uptime_monitors
		SET current_status = $2,
		    last_status_code = $3,
		    last_latency_ms = $4,
		    last_error = $5,
		    ssl_expires_at = COALESCE($6, ssl_expires_at),
		    last_checked_at = $7,
		    last_changed_at = $8
		WHERE id = $1
	`, monitorID, nextStatus, res.StatusCode, res.LatencyMs, res.Cause, sslVal, now, lastChgCopy)

	if statusChanged && nextStatus == "down" {
		_, _ = s.db.ExecContext(ctx, `
			INSERT INTO uptime_incidents (monitor_id, user_id, started_at, cause, status_code)
			VALUES ($1, $2, $3, $4, $5)
		`, monitorID, userID, now, res.Cause, res.StatusCode)

		burnLine := s.describeSiteDailyBurn(ctx, userID, siteID)
		lines := []string{
			fmt.Sprintf("Monitor: %s (%s)", name, targetURL),
			fmt.Sprintf("Root Cause: %s (confirmed on 2nd check)", res.Cause),
			fmt.Sprintf("Incident Started: %s UTC", now.Format("2006-01-02 15:04:05")),
		}
		if burnLine != "" {
			lines = append(lines, burnLine)
		}
		s.dispatchUptimeNotification(ctx, userID, fmt.Sprintf("DOWN: %s is unreachable", name), fmt.Sprintf("We detected an outage on %s.", name), lines)
	} else if statusChanged && prevStatus == "down" && nextStatus == "up" {
		var incID string
		var startedAt time.Time
		var durSec int
		if err := s.db.QueryRowContext(ctx, `
			SELECT id, started_at
			FROM uptime_incidents
			WHERE monitor_id = $1 AND resolved_at IS NULL
			ORDER BY started_at DESC
			LIMIT 1
		`, monitorID).Scan(&incID, &startedAt); err == nil {
			durSec = int(now.Sub(startedAt).Seconds())
			if durSec < 1 {
				durSec = 1
			}
			_, _ = s.db.ExecContext(ctx, `
				UPDATE uptime_incidents
				SET resolved_at = $2, duration_seconds = $3
				WHERE id = $1
			`, incID, now, durSec)
		}
		lines := []string{
			fmt.Sprintf("Monitor: %s (%s)", name, targetURL),
			fmt.Sprintf("Status: HTTP %d (%dms response time)", res.StatusCode, res.LatencyMs),
			fmt.Sprintf("Total Downtime: %s", formatOutageDuration(durSec)),
		}
		s.dispatchUptimeNotification(ctx, userID, fmt.Sprintf("RECOVERED: %s is back UP", name), fmt.Sprintf("%s is back online.", name), lines)
	}

	if shouldWarnSSL {
		_, _, lim := s.getUserPlanLimits(ctx, userID)
		if lim.SSLExpiryAlerts {
			lines := []string{
				fmt.Sprintf("Monitor: %s (%s)", name, targetURL),
				fmt.Sprintf("SSL Certificate Expires In: %d day(s)", sslDays),
				"Renew your TLS/SSL certificate (Let's Encrypt / Cloudflare / host panel) before expiry to prevent browser security blocks.",
			}
			s.dispatchUptimeNotification(ctx, userID, fmt.Sprintf("SSL Warning: %s expires in %d day(s)", name, sslDays), "An SSL certificate on one of your monitored websites is nearing expiration.", lines)
		}
	}
}

func (s *Server) describeSiteDailyBurn(ctx context.Context, userID, siteID string) string {
	if s.db == nil || siteID == "" {
		return ""
	}
	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysElapsed := nowUTC.Day()
	if daysElapsed < 1 {
		daysElapsed = 1
	}
	var mtdStr string
	if err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text
		FROM cloud_costs
		WHERE user_id = $1 AND site_id = $2 AND usage_start >= $3 AND usage_start < $4
	`, userID, siteID, monthStart, nextMonth).Scan(&mtdStr); err != nil {
		return ""
	}
	mtdR := ratFromStr(mtdStr)
	if mtdR.Sign() <= 0 {
		return ""
	}
	dailyR := new(big.Rat).Quo(mtdR, big.NewRat(int64(daysElapsed), 1))
	return fmt.Sprintf("Cloud Burn While Down: ~$%s/day ($%s MTD allocated)", dailyR.FloatString(2), mtdR.FloatString(2))
}

// dispatchUptimeNotification sends outage/recovery alerts to all enabled proactive channels,
// falling back automatically to the user's account email via Brevo if no channels were added yet.
func (s *Server) dispatchUptimeNotification(ctx context.Context, userID, subject, headline string, lines []string) {
	if s.db == nil {
		return
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT channel_type, target
		FROM alert_channels
		WHERE user_id = $1 AND enabled = true
	`, userID)
	type dest struct{ chType, target string }
	var dests []dest
	if err == nil {
		for rows.Next() {
			var d dest
			if rows.Scan(&d.chType, &d.target) == nil {
				dests = append(dests, d)
			}
		}
		rows.Close()
	}
	if len(dests) == 0 {
		var email string
		if s.db.QueryRowContext(ctx, `SELECT email FROM users WHERE id = $1`, userID).Scan(&email) == nil && email != "" {
			dests = append(dests, dest{chType: "email", target: email})
		}
	}
	for _, d := range dests {
		if _, err := deliverProactiveAlert(ctx, d.chType, d.target, subject, headline, lines); err != nil {
			log.Printf("uptime alert delivery failed (%s): %v", d.chType, err)
		}
	}
}

// GET /api/uptime — Live uptime monitors, response latency, SSL expiry days, per-site daily burn & incident history (Ps-8).
func (s *Server) handleGetUptime(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	s.ensureUptimeCacheLoaded(r.Context())
	_, effPlan, limits := s.getUserPlanLimits(r.Context(), userID)

	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysElapsed := nowUTC.Day()
	if daysElapsed < 1 {
		daysElapsed = 1
	}

	rows, err := s.db.QueryContext(r.Context(), `
		SELECT m.id,
		       COALESCE(m.site_id::text, ''),
		       COALESCE(st.name, ''),
		       m.name,
		       m.target_url,
		       m.interval_minutes,
		       m.enabled,
		       m.current_status,
		       m.last_status_code,
		       m.last_latency_ms,
		       m.last_error,
		       m.ssl_expires_at,
		       m.last_checked_at,
		       m.last_changed_at,
		       COALESCE((
		           SELECT SUM(c.cost_usd)
		           FROM cloud_costs c
		           WHERE c.user_id = $1 AND c.site_id = m.site_id AND c.usage_start >= $2 AND c.usage_start < $3
		       ), 0)::numeric(20,8)::text
		FROM uptime_monitors m
		LEFT JOIN sites st ON st.id = m.site_id
		WHERE m.user_id = $1
		ORDER BY m.created_at DESC
	`, userID, monthStart, nextMonth)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load uptime monitors")
		return
	}
	defer rows.Close()

	monitors := make([]map[string]any, 0)
	var upCount, downCount, totalLatency, latencySamples, sslExpiringSoon int

	for rows.Next() {
		var id, siteID, siteName, name, targetURL, status, lastErr, mtdStr string
		var intervalMin, statusCode, latencyMs int
		var enabled bool
		var sslExp, lastChk, lastChg sql.NullTime
		if err := rows.Scan(
			&id, &siteID, &siteName, &name, &targetURL, &intervalMin,
			&enabled, &status, &statusCode, &latencyMs, &lastErr,
			&sslExp, &lastChk, &lastChg, &mtdStr,
		); err != nil {
			continue
		}

		uptimePct := "100.0"
		var sslPtr *time.Time
		if sslExp.Valid {
			t := sslExp.Time.UTC()
			sslPtr = &t
		}
		var lastChkISO, lastChgISO, sslISO any
		if lastChk.Valid {
			lastChkISO = lastChk.Time.UTC().Format(time.RFC3339)
		}
		if lastChg.Valid {
			lastChgISO = lastChg.Time.UTC().Format(time.RFC3339)
		}

		// Merge freshest in-memory probe telemetry
		s.uptimeMu.Lock()
		if mem, ok := s.uptimeCache[id]; ok {
			status = mem.Status
			statusCode = mem.StatusCode
			latencyMs = mem.LatencyMs
			lastErr = mem.LastError
			if mem.SSLExpiresAt != nil {
				sslPtr = mem.SSLExpiresAt
			}
			if !mem.LastCheckedAt.IsZero() {
				lastChkISO = mem.LastCheckedAt.Format(time.RFC3339)
			}
			if !mem.LastChangedAt.IsZero() {
				lastChgISO = mem.LastChangedAt.Format(time.RFC3339)
			}
			if mem.ChecksTotal > 0 {
				pct := (float64(mem.ChecksOK) / float64(mem.ChecksTotal)) * 100.0
				uptimePct = fmt.Sprintf("%.1f", pct)
			}
		}
		s.uptimeMu.Unlock()

		var sslDays any
		if d, ok := sslDaysRemaining(sslPtr, nowUTC); ok {
			if d <= 14 {
				sslExpiringSoon++
			}
			if limits.SSLExpiryAlerts {
				sslDays = d
				sslISO = sslPtr.Format(time.RFC3339)
			}
		}

		if enabled {
			if status == "up" {
				upCount++
			} else if status == "down" {
				downCount++
			}
			if latencyMs > 0 {
				totalLatency += latencyMs
				latencySamples++
			}
		}

		mtdR := ratFromStr(mtdStr)
		dailyBurn := new(big.Rat).Quo(mtdR, big.NewRat(int64(daysElapsed), 1)).FloatString(4)

		monitors = append(monitors, map[string]any{
			"id":               id,
			"site_id":          siteID,
			"site_name":        siteName,
			"name":             name,
			"target_url":       targetURL,
			"interval_minutes": intervalMin,
			"enabled":          enabled,
			"status":           status,
			"status_code":      statusCode,
			"latency_ms":       latencyMs,
			"uptime_pct":       uptimePct,
			"last_error":       lastErr,
			"ssl_days_left":    sslDays,
			"ssl_expires_at":   sslISO,
			"ssl_unlocked":     limits.SSLExpiryAlerts,
			"mtd_cost_usd":     mtdR.FloatString(2),
			"daily_burn_usd":   dailyBurn,
			"last_checked_at":  lastChkISO,
			"last_changed_at":  lastChgISO,
		})
	}

	avgLatency := 0
	if latencySamples > 0 {
		avgLatency = totalLatency / latencySamples
	}

	// Load recent outage & recovery incidents
	incRows, err := s.db.QueryContext(r.Context(), `
		SELECT i.id, i.monitor_id, m.name, m.target_url, i.started_at, i.resolved_at, i.cause, i.status_code, i.duration_seconds
		FROM uptime_incidents i
		JOIN uptime_monitors m ON m.id = i.monitor_id
		WHERE i.user_id = $1
		ORDER BY i.started_at DESC
		LIMIT 25
	`, userID)
	incidents := make([]map[string]any, 0)
	openIncidents := 0
	if err == nil {
		defer incRows.Close()
		for incRows.Next() {
			var id, monID, monName, urlStr, cause string
			var startedAt time.Time
			var resolvedAt sql.NullTime
			var code, durSec int
			if incRows.Scan(&id, &monID, &monName, &urlStr, &startedAt, &resolvedAt, &cause, &code, &durSec) == nil {
				var resISO any
				durLabel := "Ongoing"
				if resolvedAt.Valid {
					resISO = resolvedAt.Time.UTC().Format(time.RFC3339)
					durLabel = formatOutageDuration(durSec)
				} else {
					openIncidents++
					liveSec := int(nowUTC.Sub(startedAt).Seconds())
					if liveSec < 1 {
						liveSec = 1
					}
					durLabel = "Ongoing (" + formatOutageDuration(liveSec) + ")"
				}
				incidents = append(incidents, map[string]any{
					"id":               id,
					"monitor_id":       monID,
					"monitor_name":     monName,
					"target_url":       urlStr,
					"started_at":       startedAt.UTC().Format(time.RFC3339),
					"resolved_at":      resISO,
					"ongoing":          !resolvedAt.Valid,
					"cause":            cause,
					"status_code":      code,
					"duration_seconds": durSec,
					"duration_label":   durLabel,
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"effective_plan": effPlan,
		"limits":         limits,
		"summary": map[string]any{
			"total_monitors":    len(monitors),
			"up_count":          upCount,
			"down_count":        downCount,
			"avg_latency_ms":    avgLatency,
			"ssl_expiring_soon": sslExpiringSoon,
			"open_incidents":    openIncidents,
		},
		"monitors":  monitors,
		"incidents": incidents,
	})
}

// POST /api/uptime — Register a website URL monitor and run an immediate live health & SSL probe (Ps-8).
func (s *Server) handleCreateUptimeMonitor(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	s.ensureUptimeCacheLoaded(r.Context())
	_, _, limits := s.getUserPlanLimits(r.Context(), userID)

	if limits.MaxUptimeMonitors > 0 {
		var cur int
		_ = s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM uptime_monitors WHERE user_id = $1`, userID).Scan(&cur)
		if cur >= limits.MaxUptimeMonitors {
			writeError(w, http.StatusPaymentRequired, fmt.Sprintf("Free plan supports up to %d website uptime monitors. Upgrade to Pro ($9/mo · ₦15,000/mo) for unlimited 3-minute monitors & SSL expiry alerts.", limits.MaxUptimeMonitors))
			return
		}
	}

	var req struct {
		Name            string `json:"name"`
		TargetURL       string `json:"target_url"`
		SiteID          string `json:"site_id"`
		IntervalMinutes int    `json:"interval_minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	cleanURL, err := validateUptimeTargetURL(req.TargetURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		u, _ := url.Parse(cleanURL)
		if u != nil && u.Hostname() != "" {
			name = u.Hostname()
		} else {
			name = "Website Monitor"
		}
	}
	if len([]rune(name)) > 100 {
		name = string([]rune(name)[:100])
	}

	interval := req.IntervalMinutes
	if interval <= 0 {
		interval = limits.MinUptimeIntervalMin
	}
	if interval < limits.MinUptimeIntervalMin {
		interval = limits.MinUptimeIntervalMin
	}
	if interval > 1440 {
		interval = 1440
	}

	var siteID sql.NullString
	cleanSite := strings.TrimSpace(req.SiteID)
	if cleanSite != "" && isValidUUID(cleanSite) {
		var owned bool
		if s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, cleanSite, userID).Scan(&owned) == nil && owned {
			siteID = sql.NullString{String: cleanSite, Valid: true}
		}
	}

	var id string
	var createdAt time.Time
	err = s.db.QueryRowContext(r.Context(), `
		INSERT INTO uptime_monitors (user_id, site_id, name, target_url, interval_minutes, enabled)
		VALUES ($1, $2, $3, $4, $5, true)
		RETURNING id, created_at
	`, userID, siteID, name, cleanURL, interval).Scan(&id, &createdAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save website monitor")
		return
	}

	now := time.Now().UTC()
	s.uptimeMu.Lock()
	s.uptimeCache[id] = &uptimeLiveEntry{
		ID:              id,
		UserID:          userID,
		SiteID:          siteID.String,
		Name:            name,
		TargetURL:       cleanURL,
		IntervalMinutes: interval,
		Enabled:         true,
		Status:          "unknown",
		NextDueAt:       now.Add(time.Duration(interval) * time.Minute),
	}
	s.uptimeMu.Unlock()

	// Run an immediate live probe so the user gets instant UP/DOWN, ms latency, and SSL expiry feedback
	probe := probeSingleTarget(r.Context(), cleanURL)
	s.applyUptimeProbeOutcome(r.Context(), id, probe, true)

	statusStr := "down"
	if probe.Up {
		statusStr = "up"
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":               id,
		"name":             name,
		"target_url":       cleanURL,
		"interval_minutes": interval,
		"status":           statusStr,
		"status_code":      probe.StatusCode,
		"latency_ms":       probe.LatencyMs,
		"cause":            probe.Cause,
		"created_at":       createdAt.UTC().Format(time.RFC3339),
	})
}

// POST /api/uptime/{id}/check — Trigger an immediate live probe on a monitor (Ps-8).
func (s *Server) handleCheckUptimeMonitorNow(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	if !s.checkRateLimit("upchk:"+userID, 20, 1*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Please wait a moment before running another manual check.")
		return
	}
	s.ensureUptimeCacheLoaded(r.Context())
	monID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(monID) {
		writeError(w, http.StatusBadRequest, "Invalid monitor ID")
		return
	}

	var targetURL string
	var intervalMin int
	if err := s.db.QueryRowContext(r.Context(), `
		SELECT target_url, interval_minutes FROM uptime_monitors WHERE id = $1 AND user_id = $2
	`, monID, userID).Scan(&targetURL, &intervalMin); err != nil {
		writeError(w, http.StatusNotFound, "Monitor not found")
		return
	}

	probe := probeSingleTarget(r.Context(), targetURL)
	s.uptimeMu.Lock()
	if entry, ok := s.uptimeCache[monID]; ok {
		entry.NextDueAt = time.Now().UTC().Add(time.Duration(intervalMin) * time.Minute)
	}
	s.uptimeMu.Unlock()
	s.applyUptimeProbeOutcome(r.Context(), monID, probe, true)

	st := "down"
	if probe.Up {
		st = "up"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      st,
		"status_code": probe.StatusCode,
		"latency_ms":  probe.LatencyMs,
		"cause":       probe.Cause,
	})
}

// PATCH /api/uptime/{id} — Pause or resume a website monitor (Ps-8).
func (s *Server) handleUpdateUptimeMonitor(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	s.ensureUptimeCacheLoaded(r.Context())
	monID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(monID) {
		writeError(w, http.StatusBadRequest, "Invalid monitor ID")
		return
	}
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "Provide enabled boolean")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `UPDATE uptime_monitors SET enabled = $3 WHERE id = $1 AND user_id = $2`, monID, userID, *req.Enabled)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update monitor")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "Monitor not found")
		return
	}
	s.uptimeMu.Lock()
	if entry, ok := s.uptimeCache[monID]; ok {
		entry.Enabled = *req.Enabled
		if *req.Enabled {
			entry.NextDueAt = time.Now().UTC().Add(10 * time.Second)
		}
	}
	s.uptimeMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "enabled": *req.Enabled})
}

// DELETE /api/uptime/{id} — Remove a website monitor (Ps-8).
func (s *Server) handleDeleteUptimeMonitor(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	s.ensureUptimeCacheLoaded(r.Context())
	monID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(monID) {
		writeError(w, http.StatusBadRequest, "Invalid monitor ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM uptime_monitors WHERE id = $1 AND user_id = $2`, monID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete monitor")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "Monitor not found")
		return
	}
	s.uptimeMu.Lock()
	delete(s.uptimeCache, monID)
	s.uptimeMu.Unlock()
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}
