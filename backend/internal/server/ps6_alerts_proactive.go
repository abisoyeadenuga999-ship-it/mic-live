package server

import (
	"bytes"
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
	"os"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/bisoye/mic/backend/internal/auth"
)

var telegramChatIDRe = regexp.MustCompile(`^-?\d{5,20}$`)

// SSRF-safe outbound HTTP client for Slack/Discord/Telegram/Custom webhooks (blocks private/loopback/metadata IPs at socket level).
var proactiveWebhookClient = &http.Client{
	Timeout: 12 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
	Transport: &http.Transport{
		Proxy: nil,
		DialContext: (&net.Dialer{
			Timeout:   8 * time.Second,
			KeepAlive: 15 * time.Second,
			Control: func(network, address string, c syscall.RawConn) error {
				host, _, err := net.SplitHostPort(address)
				if err != nil {
					return fmt.Errorf("blocked invalid webhook target")
				}
				ip := net.ParseIP(host)
				if isBlockedOutboundIP(ip) {
					return fmt.Errorf("blocked private or reserved webhook IP")
				}
				return nil
			},
		}).DialContext,
	},
}

func isBlockedOutboundIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if v4[0] == 0 || (v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127) {
			return true
		}
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}

func validatePublicHTTPSWebhookURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return "", fmt.Errorf("webhook target must be a valid https:// URL")
	}
	if u.User != nil {
		return "", fmt.Errorf("webhook URL cannot contain embedded credentials")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return "", fmt.Errorf("private or localhost webhook URLs are not allowed")
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedOutboundIP(ip) {
		return "", fmt.Errorf("private IP webhook URLs are not allowed")
	}
	return u.String(), nil
}

func validateAlertChannelTarget(chType, rawTarget string) (string, error) {
	t := strings.TrimSpace(rawTarget)
	switch chType {
	case "email":
		clean := strings.ToLower(t)
		parts := strings.Split(clean, "@")
		if len(parts) != 2 || parts[0] == "" || !strings.Contains(parts[1], ".") {
			return "", fmt.Errorf("enter a valid alert email address")
		}
		if auth.IsDisposableEmail(clean) {
			return "", fmt.Errorf("disposable email addresses are not allowed for alerts")
		}
		return clean, nil
	case "slack":
		clean, err := validatePublicHTTPSWebhookURL(t)
		if err != nil {
			return "", err
		}
		if !strings.Contains(strings.ToLower(clean), "hooks.slack.com/") {
			return "", fmt.Errorf("Slack webhook must start with https://hooks.slack.com/services/...")
		}
		return clean, nil
	case "discord":
		clean, err := validatePublicHTTPSWebhookURL(t)
		if err != nil {
			return "", err
		}
		lower := strings.ToLower(clean)
		if !strings.Contains(lower, "discord.com/api/webhooks/") && !strings.Contains(lower, "discordapp.com/api/webhooks/") {
			return "", fmt.Errorf("Discord webhook must start with https://discord.com/api/webhooks/...")
		}
		return clean, nil
	case "telegram":
		if !telegramChatIDRe.MatchString(t) {
			return "", fmt.Errorf("Telegram target must be a numeric Chat ID (e.g. 123456789 or -1001234567890); set TELEGRAM_BOT_TOKEN in .env (Rule 7)")
		}
		return t, nil
	case "webhook":
		return validatePublicHTTPSWebhookURL(t)
	default:
		return "", fmt.Errorf("channel_type must be email, slack, discord, telegram, or webhook")
	}
}

type spendRadarSummary struct {
	TodayUSD   string `json:"today_usd"`
	Avg7dUSD   string `json:"avg_7d_usd"`
	MTDUSD     string `json:"mtd_usd"`
	SpikeRatio string `json:"spike_ratio"`
	IsSpiking  bool   `json:"is_spiking"`
	todayRat   *big.Rat
	avg7dRat   *big.Rat
	mtdRat     *big.Rat
}

func evaluateSpendSpike(todayRat, avg7dRat, mtdRat, multiplierRat, monthlyCapRat *big.Rat) (triggered bool, reasons []string) {
	// Spike trigger: today >= $1.00 noise floor AND today >= avg_7d * spike_multiplier
	oneDollar := big.NewRat(1, 1)
	if todayRat.Cmp(oneDollar) >= 0 && avg7dRat.Sign() > 0 && multiplierRat.Sign() > 0 {
		thresh := new(big.Rat).Mul(avg7dRat, multiplierRat)
		if todayRat.Cmp(thresh) >= 0 {
			ratio := new(big.Rat).Quo(todayRat, avg7dRat)
			reasons = append(reasons, fmt.Sprintf("Daily spend spike: today $%s is %sx your 7-day average ($%s/day)", todayRat.FloatString(2), ratio.FloatString(2), avg7dRat.FloatString(2)))
			triggered = true
		}
	}
	// Monthly cap trigger: cap > 0 AND MTD >= cap
	if monthlyCapRat.Sign() > 0 && mtdRat.Cmp(monthlyCapRat) >= 0 {
		reasons = append(reasons, fmt.Sprintf("Monthly spend cap reached: MTD $%s >= $%s cap", mtdRat.FloatString(2), monthlyCapRat.FloatString(2)))
		triggered = true
	}
	return triggered, reasons
}

func (s *Server) loadSpendRadar(ctx context.Context, userID string) spendRadarSummary {
	nowUTC := time.Now().UTC()
	todayStart := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	tomorrowStart := todayStart.AddDate(0, 0, 1)
	prev7Start := todayStart.AddDate(0, 0, -7)
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)

	var todayStr, prev7Str, mtdStr string
	_ = s.db.QueryRowContext(ctx, `
		SELECT
			COALESCE((SELECT SUM(cost_usd) FROM cloud_costs WHERE user_id = $1 AND usage_start >= $2 AND usage_start < $3), 0)::numeric(20,8)::text,
			COALESCE((SELECT SUM(cost_usd) FROM cloud_costs WHERE user_id = $1 AND usage_start >= $4 AND usage_start < $2), 0)::numeric(20,8)::text,
			COALESCE((SELECT SUM(cost_usd) FROM cloud_costs WHERE user_id = $1 AND usage_start >= $5 AND usage_start < $6), 0)::numeric(20,8)::text
	`, userID, todayStart, tomorrowStart, prev7Start, monthStart, nextMonth).Scan(&todayStr, &prev7Str, &mtdStr)

	todayR := ratFromStr(todayStr)
	prev7R := ratFromStr(prev7Str)
	avg7R := new(big.Rat).Quo(prev7R, big.NewRat(7, 1))
	mtdR := ratFromStr(mtdStr)

	ratioStr := "0.00"
	isSpiking := false
	if avg7R.Sign() > 0 {
		ratio := new(big.Rat).Quo(todayR, avg7R)
		ratioStr = ratio.FloatString(2)
		if todayR.Cmp(big.NewRat(1, 1)) >= 0 && ratio.Cmp(big.NewRat(2, 1)) >= 0 {
			isSpiking = true
		}
	}

	return spendRadarSummary{
		TodayUSD:   todayR.FloatString(2),
		Avg7dUSD:   avg7R.FloatString(2),
		MTDUSD:     mtdR.FloatString(2),
		SpikeRatio: ratioStr,
		IsSpiking:  isSpiking,
		todayRat:   todayR,
		avg7dRat:   avg7R,
		mtdRat:     mtdR,
	}
}

func deliverProactiveAlert(ctx context.Context, chType, target, subject, headline string, lines []string) (string, error) {
	switch chType {
	case "email":
		sent, err := auth.SendAlertEmail(target, subject, headline, lines)
		if err != nil {
			return "", err
		}
		if sent {
			return "email_sent", nil
		}
		return "logged_local", nil

	case "slack":
		bodyText := fmt.Sprintf("*%s*\n%s\n%s\n<https://mic-live.onrender.com/app/ranking|Open MIC Dashboard>", subject, headline, strings.Join(lines, "\n"))
		payload, _ := json.Marshal(map[string]any{"text": bodyText})
		return postOutboundWebhook(ctx, target, payload)

	case "discord":
		bodyText := fmt.Sprintf("**%s**\n%s\n%s\nhttps://mic-live.onrender.com/app/ranking", subject, headline, strings.Join(lines, "\n"))
		payload, _ := json.Marshal(map[string]any{"content": bodyText})
		return postOutboundWebhook(ctx, target, payload)

	case "telegram":
		botToken := strings.TrimSpace(os.Getenv("TELEGRAM_BOT_TOKEN"))
		if botToken == "" {
			return "", fmt.Errorf("TELEGRAM_BOT_TOKEN is not configured in server environment (Rule 7)")
		}
		endpoint := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
		bodyText := fmt.Sprintf("%s\n\n%s\n%s\n\nhttps://mic-live.onrender.com/app/ranking", subject, headline, strings.Join(lines, "\n"))
		payload, _ := json.Marshal(map[string]any{
			"chat_id": target,
			"text":    bodyText,
		})
		return postOutboundWebhook(ctx, endpoint, payload)

	case "webhook":
		payload, _ := json.Marshal(map[string]any{
			"source":    "mic",
			"subject":   subject,
			"headline":  headline,
			"details":   lines,
			"timestamp": time.Now().UTC().Format(time.RFC3339),
			"dashboard": "https://mic-live.onrender.com/app/ranking",
		})
		return postOutboundWebhook(ctx, target, payload)

	default:
		return "", fmt.Errorf("unsupported channel type")
	}
}

func postOutboundWebhook(ctx context.Context, endpoint string, payload []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "MIC-Proactive-Alerts/1.0")
	resp, err := proactiveWebhookClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("outbound delivery failed: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("webhook returned HTTP %d", resp.StatusCode)
	}
	return fmt.Sprintf("http_%d", resp.StatusCode), nil
}

func maskWebhookTarget(chType, target string) string {
	if chType == "email" || chType == "telegram" {
		return target
	}
	u, err := url.Parse(target)
	if err != nil || u.Host == "" {
		return "https://..."
	}
	p := u.Path
	if len(p) > 18 {
		p = p[:12] + "..." + p[len(p)-4:]
	}
	return u.Scheme + "://" + u.Host + p
}

// GET /api/alerts/channels — List proactive alert channels & current spend-spike radar (AI-8).
func (s *Server) handleListAlertChannels(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	_, effPlan, _ := s.getUserPlanLimits(r.Context(), userID)

	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, channel_type, label, target, spike_multiplier::text, monthly_cap_usd::text,
		       weekly_digest, enabled, last_notified_at, created_at
		FROM alert_channels
		WHERE user_id = $1
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load alert channels")
		return
	}
	defer rows.Close()

	channels := make([]map[string]any, 0)
	for rows.Next() {
		var id, chType, label, target, mult, capUSD string
		var weekly, enabled bool
		var lastNotified sql.NullTime
		var createdAt time.Time
		if rows.Scan(&id, &chType, &label, &target, &mult, &capUSD, &weekly, &enabled, &lastNotified, &createdAt) == nil {
			var lastISO any
			if lastNotified.Valid {
				lastISO = lastNotified.Time.UTC().Format(time.RFC3339)
			}
			channels = append(channels, map[string]any{
				"id":               id,
				"channel_type":     chType,
				"label":            label,
				"target_display":   maskWebhookTarget(chType, target),
				"spike_multiplier": mult,
				"monthly_cap_usd":  capUSD,
				"weekly_digest":    weekly,
				"enabled":          enabled,
				"last_notified_at": lastISO,
				"created_at":       createdAt.UTC().Format(time.RFC3339),
			})
		}
	}

	radar := s.loadSpendRadar(r.Context(), userID)
	writeJSON(w, http.StatusOK, map[string]any{
		"effective_plan": effPlan,
		"radar":          radar,
		"channels":       channels,
	})
}

// POST /api/alerts/channels — Create a proactive Email / Slack / Discord / Telegram / Webhook alert channel (AI-8).
func (s *Server) handleCreateAlertChannel(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	_, effPlan, _ := s.getUserPlanLimits(r.Context(), userID)

	var req struct {
		ChannelType     string `json:"channel_type"`
		Label           string `json:"label"`
		Target          string `json:"target"`
		SpikeMultiplier string `json:"spike_multiplier"`
		MonthlyCapUSD   string `json:"monthly_cap_usd"`
		WeeklyDigest    *bool  `json:"weekly_digest"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	chType := strings.ToLower(strings.TrimSpace(req.ChannelType))
	if chType == "" {
		chType = "email"
	}

	// Plan guard: Free users get 1 Email channel; Pro/Agency get unlimited Email + Slack/Discord/Telegram/Webhook
	if effPlan == "free" {
		if chType != "email" {
			writeError(w, http.StatusPaymentRequired, "Slack, Discord, Telegram, and custom webhook alerts unlock on Pro ($9/mo · ₦15,000/mo). Free includes 1 Email alert channel.")
			return
		}
		var cnt int
		_ = s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM alert_channels WHERE user_id = $1`, userID).Scan(&cnt)
		if cnt >= 1 {
			writeError(w, http.StatusPaymentRequired, "Free plan supports 1 Email alert channel. Upgrade to Pro for unlimited proactive channels.")
			return
		}
	}

	cleanTarget, err := validateAlertChannelTarget(chType, req.Target)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = strings.ToUpper(chType) + " Spend Alert"
	}
	if len([]rune(label)) > 100 {
		label = string([]rune(label)[:100])
	}

	multStr := strings.TrimSpace(req.SpikeMultiplier)
	if multStr == "" {
		multStr = "2.00"
	}
	multR, ok := new(big.Rat).SetString(multStr)
	if !ok || multR.Cmp(big.NewRat(11, 10)) < 0 || multR.Cmp(big.NewRat(100, 1)) > 0 {
		writeError(w, http.StatusBadRequest, "spike_multiplier must be between 1.10 and 100")
		return
	}

	capStr := strings.TrimSpace(req.MonthlyCapUSD)
	if capStr == "" {
		capStr = "0"
	}
	capR, ok := new(big.Rat).SetString(capStr)
	if !ok || capR.Sign() < 0 {
		writeError(w, http.StatusBadRequest, "monthly_cap_usd must be a non-negative number")
		return
	}

	weekly := true
	if req.WeeklyDigest != nil {
		weekly = *req.WeeklyDigest
	}

	var id string
	var createdAt time.Time
	err = s.db.QueryRowContext(r.Context(), `
		INSERT INTO alert_channels (user_id, channel_type, label, target, spike_multiplier, monthly_cap_usd, weekly_digest, enabled)
		VALUES ($1, $2, $3, $4, $5::numeric(10,2), $6::numeric(20,8), $7, true)
		RETURNING id, created_at
	`, userID, chType, label, cleanTarget, multR.FloatString(2), capR.FloatString(8), weekly).Scan(&id, &createdAt)
	if err != nil {
		log.Printf("create alert channel error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to save alert channel")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":               id,
		"channel_type":     chType,
		"label":            label,
		"target_display":   maskWebhookTarget(chType, cleanTarget),
		"spike_multiplier": multR.FloatString(2),
		"monthly_cap_usd":  capR.FloatString(8),
		"weekly_digest":    weekly,
		"enabled":          true,
		"created_at":       createdAt.UTC().Format(time.RFC3339),
	})
}

// PATCH /api/alerts/channels/{id} — Pause/resume or update thresholds on a proactive alert channel (AI-8).
func (s *Server) handleUpdateAlertChannel(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	chID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(chID) {
		writeError(w, http.StatusBadRequest, "Invalid channel ID")
		return
	}
	var req struct {
		Enabled      *bool `json:"enabled"`
		WeeklyDigest *bool `json:"weekly_digest"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	var curEn, curWk bool
	if err := s.db.QueryRowContext(r.Context(), `SELECT enabled, weekly_digest FROM alert_channels WHERE id = $1 AND user_id = $2`, chID, userID).Scan(&curEn, &curWk); err != nil {
		writeError(w, http.StatusNotFound, "Alert channel not found")
		return
	}
	if req.Enabled != nil {
		curEn = *req.Enabled
	}
	if req.WeeklyDigest != nil {
		curWk = *req.WeeklyDigest
	}
	if _, err := s.db.ExecContext(r.Context(), `UPDATE alert_channels SET enabled = $3, weekly_digest = $4 WHERE id = $1 AND user_id = $2`, chID, userID, curEn, curWk); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update alert channel")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "updated", "enabled": curEn, "weekly_digest": curWk})
}

// DELETE /api/alerts/channels/{id} — Remove a proactive alert channel (AI-8).
func (s *Server) handleDeleteAlertChannel(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	chID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(chID) {
		writeError(w, http.StatusBadRequest, "Invalid channel ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `DELETE FROM alert_channels WHERE id = $1 AND user_id = $2`, chID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete alert channel")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "Alert channel not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// POST /api/alerts/channels/{id}/test — Deliver a live test notification to verify channel setup (AI-8).
func (s *Server) handleTestAlertChannel(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	if !s.checkRateLimit("testch:"+userID, 10, 5*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Please wait a few minutes before sending another test alert.")
		return
	}
	chID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(chID) {
		writeError(w, http.StatusBadRequest, "Invalid channel ID")
		return
	}
	var chType, label, target, mult, capUSD string
	if err := s.db.QueryRowContext(r.Context(), `
		SELECT channel_type, label, target, spike_multiplier::text, monthly_cap_usd::text
		FROM alert_channels
		WHERE id = $1 AND user_id = $2
	`, chID, userID).Scan(&chType, &label, &target, &mult, &capUSD); err != nil {
		writeError(w, http.StatusNotFound, "Alert channel not found")
		return
	}

	radar := s.loadSpendRadar(r.Context(), userID)
	lines := []string{
		fmt.Sprintf("Channel: %s (%s)", label, strings.ToUpper(chType)),
		fmt.Sprintf("Today's Spend: $%s USD (7-day avg: $%s/day · Ratio: %sx)", radar.TodayUSD, radar.Avg7dUSD, radar.SpikeRatio),
		fmt.Sprintf("Month-to-Date Total: $%s USD", radar.MTDUSD),
		fmt.Sprintf("Active Triggers: Spike >= %sx daily avg · Monthly Cap: $%s USD", mult, ratFromStr(capUSD).FloatString(2)),
	}
	delivery, err := deliverProactiveAlert(r.Context(), chType, target, "MIC Test Spend Alert", "Your proactive MIC alert channel is connected and working.", lines)
	if err != nil {
		log.Printf("test alert channel %s (%s) failed: %v", chID, chType, err)
		writeError(w, http.StatusBadGateway, "Unable to deliver test notification to that destination. Verify your email or webhook URL.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":   "sent",
		"delivery": delivery,
	})
}

// POST /api/alerts/channels/evaluate — Evaluate all enabled proactive channels against live MTD/daily spend (AI-8).
func (s *Server) handleEvaluateAlertChannels(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	if !s.checkRateLimit("evalch:"+userID, 12, 5*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Please wait a few minutes before re-running evaluation.")
		return
	}
	radar := s.loadSpendRadar(r.Context(), userID)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, channel_type, label, target, spike_multiplier::text, monthly_cap_usd::text, last_notified_at
		FROM alert_channels
		WHERE user_id = $1 AND enabled = true
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to evaluate alert channels")
		return
	}
	defer rows.Close()

	type chRow struct {
		id, chType, label, target, mult, capUSD string
		lastNotified                            sql.NullTime
	}
	var list []chRow
	for rows.Next() {
		var c chRow
		if rows.Scan(&c.id, &c.chType, &c.label, &c.target, &c.mult, &c.capUSD, &c.lastNotified) == nil {
			list = append(list, c)
		}
	}

	nowUTC := time.Now().UTC()
	triggeredCount := 0
	sentCount := 0
	cooldownSkipped := 0

	for _, c := range list {
		hit, reasons := evaluateSpendSpike(radar.todayRat, radar.avg7dRat, radar.mtdRat, ratFromStr(c.mult), ratFromStr(c.capUSD))
		if !hit {
			continue
		}
		triggeredCount++
		if c.lastNotified.Valid && nowUTC.Sub(c.lastNotified.Time) < 12*time.Hour {
			cooldownSkipped++
			continue
		}
		lines := append([]string{fmt.Sprintf("Channel: %s", c.label)}, reasons...)
		lines = append(lines, fmt.Sprintf("MTD Total: $%s USD · Today: $%s USD · 7d Avg: $%s/day", radar.MTDUSD, radar.TodayUSD, radar.Avg7dUSD))
		if _, err := deliverProactiveAlert(r.Context(), c.chType, c.target, "MIC Spend Spike Alert", "Your cloud/hosting spend crossed an active alert threshold.", lines); err == nil {
			sentCount++
			_, _ = s.db.ExecContext(r.Context(), `UPDATE alert_channels SET last_notified_at = now() WHERE id = $1`, c.id)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"checked":          len(list),
		"triggered":        triggeredCount,
		"sent":             sentCount,
		"cooldown_skipped": cooldownSkipped,
		"radar":            radar,
	})
}
