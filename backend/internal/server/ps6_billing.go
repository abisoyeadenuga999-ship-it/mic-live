package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type PlanLimits struct {
	MaxSites             int  `json:"max_sites"`               // -1 = unlimited
	MaxIntegrations      int  `json:"max_integrations"`        // -1 = unlimited
	MaxTrendDays         int  `json:"max_trend_days"`          // 14 or 90
	MaxMonthlyVisitors   int  `json:"max_monthly_visitors"`    // -1 = unlimited
	MaxUptimeMonitors    int  `json:"max_uptime_monitors"`     // 2 on Free, -1 unlimited on Pro/Agency
	MinUptimeIntervalMin int  `json:"min_uptime_interval_min"` // 15m on Free, 3m on Pro/Agency
	SSLExpiryAlerts      bool `json:"ssl_expiry_alerts"`       // Pro/Agency
	CustomFXEnabled      bool `json:"custom_fx_enabled"`
	WasteDetectorFull    bool `json:"waste_detector_full"` // Ps-7: Free gets teaser (top 1); Pro/Agency get full line-item detector
	WhiteLabelReports    bool `json:"white_label_reports"`
	AICircuitBreakers    bool `json:"ai_circuit_breakers"`
}

func limitsForPlan(plan string) PlanLimits {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "agency":
		return PlanLimits{
			MaxSites:             -1,
			MaxIntegrations:      -1,
			MaxTrendDays:         90,
			MaxMonthlyVisitors:   -1,
			MaxUptimeMonitors:    -1,
			MinUptimeIntervalMin: 3,
			SSLExpiryAlerts:      true,
			CustomFXEnabled:      true,
			WasteDetectorFull:    true,
			WhiteLabelReports:    true,
			AICircuitBreakers:    true,
		}
	case "pro":
		return PlanLimits{
			MaxSites:             -1,
			MaxIntegrations:      -1,
			MaxTrendDays:         90,
			MaxMonthlyVisitors:   250000,
			MaxUptimeMonitors:    -1,
			MinUptimeIntervalMin: 3,
			SSLExpiryAlerts:      true,
			CustomFXEnabled:      true,
			WasteDetectorFull:    true,
			WhiteLabelReports:    false,
			AICircuitBreakers:    false,
		}
	default: // "free"
		return PlanLimits{
			MaxSites:             2,
			MaxIntegrations:      1,
			MaxTrendDays:         14,
			MaxMonthlyVisitors:   5000,
			MaxUptimeMonitors:    2,
			MinUptimeIntervalMin: 15,
			SSLExpiryAlerts:      false,
			CustomFXEnabled:      false,
			WasteDetectorFull:    false,
			WhiteLabelReports:    false,
			AICircuitBreakers:    false,
		}
	}
}

func isValidPlanName(p string) bool {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "free", "pro", "agency":
		return true
	default:
		return false
	}
}

func isSelfHostUnlimited() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("MIC_SELFHOST_UNLIMITED")), "true")
}

func (s *Server) resolveEffectivePlan(rawPlan, email string) (storedPlan, effectivePlan string, limits PlanLimits) {
	storedPlan = strings.ToLower(strings.TrimSpace(rawPlan))
	if !isValidPlanName(storedPlan) {
		storedPlan = "free"
	}
	effectivePlan = storedPlan
	if isSelfHostUnlimited() || s.isAdminEmail(email) {
		effectivePlan = "agency"
	}
	return storedPlan, effectivePlan, limitsForPlan(effectivePlan)
}

func (s *Server) getUserPlanLimits(ctx context.Context, userID string) (storedPlan, effectivePlan string, limits PlanLimits) {
	var rawPlan, email string
	if err := s.db.QueryRowContext(ctx, `SELECT COALESCE(plan, 'free'), email FROM users WHERE id = $1`, userID).Scan(&rawPlan, &email); err != nil {
		return "free", "free", limitsForPlan("free")
	}
	return s.resolveEffectivePlan(rawPlan, email)
}

// GET /api/billing/plan — Current user plan, live quota usage, tier matrix, checkout URLs & plan audit trail (AI-9).
func (s *Server) handleGetBillingPlan(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	storedPlan, effectivePlan, limits := s.getUserPlanLimits(r.Context(), userID)

	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)

	var sitesUsed, integrationsUsed, monthVisitors int64
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT
			(SELECT COUNT(*) FROM sites WHERE user_id = $1),
			(SELECT COUNT(*) FROM integrations WHERE user_id = $1 AND status != 'revoked'),
			(SELECT COUNT(DISTINCT v.visitor_hash)
			 FROM site_visitors v
			 JOIN sites s ON s.id = v.site_id
			 WHERE s.user_id = $1 AND v.day_utc >= $2::date AND v.day_utc < $3::date)
	`, userID, monthStart.Format("2006-01-02"), nextMonth.Format("2006-01-02")).Scan(&sitesUsed, &integrationsUsed, &monthVisitors)

	evRows, err := s.db.QueryContext(r.Context(), `
		SELECT id, provider, event_type, from_plan, to_plan, amount_display, external_ref, created_at
		FROM plan_events
		WHERE user_id = $1
		ORDER BY created_at DESC
		LIMIT 20
	`, userID)
	history := make([]map[string]any, 0)
	if err == nil {
		defer evRows.Close()
		for evRows.Next() {
			var id, prov, evType, fromP, toP, amt, extRef string
			var createdAt time.Time
			if evRows.Scan(&id, &prov, &evType, &fromP, &toP, &amt, &extRef, &createdAt) == nil {
				history = append(history, map[string]any{
					"id":             id,
					"provider":       prov,
					"event_type":     evType,
					"from_plan":      fromP,
					"to_plan":        toP,
					"amount_display": amt,
					"external_ref":   extRef,
					"created_at":     createdAt.UTC().Format(time.RFC3339),
				})
			}
		}
	}

	tiers := []map[string]any{
		{
			"id":           "free",
			"name":         "Free",
			"price_usd":    "$0/mo",
			"price_ngn":    "₦0/mo",
			"description":  "Try MIC Cloud in 60 seconds with real cost tracking and live visitors.",
			"limits":       limitsForPlan("free"),
			"features":     []string{"Up to 2 sites & 2 uptime monitors (15m checks)", "1 cloud or cPanel connection", "14-day rising/dropping trend graphs", "Up to 5,000 monthly visitors (pulse.js)", "Multi-currency display (reference FX)", "Unneeded cost detector (headline + 1 teaser)", "Email outage & spend-spike alerts"},
			"paystack_url": "",
			"global_url":   "",
		},
		{
			"id":           "pro",
			"name":         "Pro",
			"price_usd":    "$9/mo",
			"price_ngn":    "₦15,000/mo",
			"description":  "For solo founders and developers running multiple sites & cloud providers.",
			"limits":       limitsForPlan("pro"),
			"features":     []string{"Unlimited sites & cloud connections", "Unlimited 3-min Website Uptime & SSL Expiry monitors", "90-day rising/dropping trend graphs", "250,000 monthly visitors (pulse.js)", "Full Unused / Unneeded Cost Detector", "Custom bank / virtual-card FX rates", "Slack, Discord, Telegram & Email alerts"},
			"paystack_url": strings.TrimSpace(os.Getenv("PAYSTACK_PRO_URL")),
			"global_url":   strings.TrimSpace(os.Getenv("LEMONSQUEEZY_PRO_URL")),
		},
		{
			"id":           "agency",
			"name":         "Agency",
			"price_usd":    "$29/mo",
			"price_ngn":    "₦45,000/mo",
			"description":  "For agencies, studios, and shared-hosting resellers billing multiple clients.",
			"limits":       limitsForPlan("agency"),
			"features":     []string{"Everything in Pro", "Unlimited live visitors & raw retention", "White-label client share links & PDF reports", "Unlimited per-customer margin splits", "Automated AI/agent HMAC circuit-breakers", "Priority support & manual onboarding"},
			"paystack_url": strings.TrimSpace(os.Getenv("PAYSTACK_AGENCY_URL")),
			"global_url":   strings.TrimSpace(os.Getenv("LEMONSQUEEZY_AGENCY_URL")),
		},
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"plan":                  storedPlan,
		"effective_plan":        effectivePlan,
		"is_selfhost_unlimited": isSelfHostUnlimited(),
		"limits":                limits,
		"usage": map[string]any{
			"sites_used":        sitesUsed,
			"integrations_used": integrationsUsed,
			"month_visitors":    monthVisitors,
		},
		"tiers":   tiers,
		"history": history,
	})
}

func (s *Server) applyPlanChangeByEmail(
	ctx context.Context,
	email, targetPlan, provider, eventType, amountDisplay, externalRef, billingCustID string,
) error {
	cleanEmail := strings.ToLower(strings.TrimSpace(email))
	cleanPlan := strings.ToLower(strings.TrimSpace(targetPlan))
	if cleanEmail == "" || !isValidPlanName(cleanPlan) {
		return fmt.Errorf("invalid email or plan")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	if externalRef != "" {
		var dup bool
		if err := tx.QueryRowContext(ctx, `
			SELECT EXISTS(
				SELECT 1 FROM plan_events
				WHERE provider = $1 AND event_type = $2 AND external_ref = $3
			)
		`, provider, eventType, externalRef).Scan(&dup); err == nil && dup {
			return nil
		}
	}

	var userID, prevPlan string
	err = tx.QueryRowContext(ctx, `
		SELECT id, COALESCE(plan, 'free')
		FROM users
		WHERE email = $1
		FOR UPDATE
	`, cleanEmail).Scan(&userID, &prevPlan)
	if err != nil {
		return fmt.Errorf("user not found for email %s", cleanEmail)
	}

	if _, err := tx.ExecContext(ctx, `
		UPDATE users
		SET plan = $2,
		    plan_updated_at = now(),
		    billing_customer_id = CASE WHEN $3 <> '' THEN $3 ELSE billing_customer_id END
		WHERE id = $1
	`, userID, cleanPlan, billingCustID); err != nil {
		return err
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO plan_events (user_id, provider, event_type, from_plan, to_plan, amount_display, external_ref)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
	`, userID, provider, eventType, prevPlan, cleanPlan, amountDisplay, externalRef); err != nil {
		return err
	}

	return tx.Commit()
}

func verifyPaystackHMAC512(body []byte, secret, sigHeader string) bool {
	if secret == "" || strings.TrimSpace(sigHeader) == "" {
		return false
	}
	provided, err := hex.DecodeString(strings.TrimSpace(sigHeader))
	if err != nil {
		return false
	}
	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), provided)
}

// verifyPaystackModernSignature verifies Paystack's modern `Paystack-Signature: t=<unix>,v1=<key_id>:<hex>`
// header signed with HMAC-SHA512 over "<timestamp>.<raw_body>" using `whsec_...` with a 5-minute replay guard.
func verifyPaystackModernSignature(body []byte, webhookSecret, sigHeader string, now time.Time) bool {
	secret := strings.TrimSpace(webhookSecret)
	hdr := strings.TrimSpace(sigHeader)
	if secret == "" || hdr == "" {
		return false
	}
	var tsStr string
	var sigCandidates []string
	for _, part := range strings.Split(hdr, ",") {
		p := strings.TrimSpace(part)
		if strings.HasPrefix(p, "t=") {
			tsStr = strings.TrimSpace(strings.TrimPrefix(p, "t="))
		} else if strings.HasPrefix(p, "v1=") {
			v := strings.TrimSpace(strings.TrimPrefix(p, "v1="))
			if idx := strings.LastIndex(v, ":"); idx >= 0 {
				v = strings.TrimSpace(v[idx+1:])
			}
			if v != "" {
				sigCandidates = append(sigCandidates, v)
			}
		}
	}
	if tsStr == "" || len(sigCandidates) == 0 {
		return false
	}
	tsUnix, err := strconv.ParseInt(tsStr, 10, 64)
	if err != nil {
		return false
	}
	drift := now.UTC().Unix() - tsUnix
	if drift < -300 || drift > 300 {
		return false
	}

	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write([]byte(tsStr))
	mac.Write([]byte("."))
	mac.Write(body)
	expected := mac.Sum(nil)

	for _, cand := range sigCandidates {
		provided, decErr := hex.DecodeString(cand)
		if decErr == nil && hmac.Equal(expected, provided) {
			return true
		}
	}
	return false
}

func verifyPaystackWebhookRequest(body []byte, webhookSecret, legacySecret, modernHdr, legacyHdr string, now time.Time) bool {
	if webhookSecret != "" && strings.TrimSpace(modernHdr) != "" {
		if verifyPaystackModernSignature(body, webhookSecret, modernHdr, now) {
			return true
		}
	}
	if legacySecret != "" && strings.TrimSpace(legacyHdr) != "" {
		if verifyPaystackHMAC512(body, legacySecret, legacyHdr) {
			return true
		}
	}
	// Some Paystack accounts send X-Paystack-Signature signed with the webhook secret during transition
	if webhookSecret != "" && strings.TrimSpace(legacyHdr) != "" {
		if verifyPaystackHMAC512(body, webhookSecret, legacyHdr) {
			return true
		}
	}
	return false
}

// inferPlanFromPaymentMetadata enforces strict minimum payment thresholds so underpaid/wrong amounts NEVER upgrade a plan.
// Returns "agency", "pro", or "" (rejected/underpaid).
func inferPlanFromPaymentMetadata(hint string, amountMinor int64, currency string) string {
	curr := strings.ToUpper(strings.TrimSpace(currency))
	h := strings.ToLower(strings.TrimSpace(hint))

	var minPro, minAgency int64
	if curr == "NGN" {
		minPro = 1500000    // ₦15,000 in kobo
		minAgency = 4500000 // ₦45,000 in kobo
	} else {
		minPro = 900     // $9.00 in cents
		minAgency = 2900 // $29.00 in cents
	}

	if amountMinor >= minAgency {
		if strings.Contains(h, "pro") && !strings.Contains(h, "agency") {
			return "pro"
		}
		return "agency"
	}
	if amountMinor >= minPro {
		return "pro"
	}
	return ""
}

// POST /api/webhooks/paystack — Signed Paystack webhook supporting both modern `whsec_...` (Paystack-Signature)
// and legacy `sk_live_...` (X-Paystack-Signature), strict exact-amount guards, refund auto-downgrade & retry deduplication.
func (s *Server) handlePaystackWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimit("whpaystack:"+s.clientIP(r), 60, 1*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Rate limit exceeded")
		return
	}
	webhookSecret := strings.TrimSpace(os.Getenv("PAYSTACK_WEBHOOK_SECRET"))
	legacySecret := strings.TrimSpace(os.Getenv("PAYSTACK_SECRET_KEY"))
	if webhookSecret == "" && legacySecret == "" {
		writeError(w, http.StatusServiceUnavailable, "Paystack webhook secret is not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	body, err := io.ReadAll(r.Body)
	if err != nil || len(body) == 0 {
		writeError(w, http.StatusBadRequest, "Empty webhook payload")
		return
	}
	if !verifyPaystackWebhookRequest(
		body,
		webhookSecret,
		legacySecret,
		r.Header.Get("Paystack-Signature"),
		r.Header.Get("X-Paystack-Signature"),
		time.Now().UTC(),
	) {
		writeError(w, http.StatusUnauthorized, "Invalid Paystack webhook signature")
		return
	}

	var payload struct {
		Event string `json:"event"`
		Data  struct {
			Status               string `json:"status"`
			Reference            string `json:"reference"`
			TransactionReference string `json:"transaction_reference"`
			Amount               int64  `json:"amount"`
			Currency             string `json:"currency"`
			Customer             struct {
				Email        string `json:"email"`
				CustomerCode string `json:"customer_code"`
			} `json:"customer"`
			Plan struct {
				Name     string `json:"name"`
				Amount   int64  `json:"amount"`
				Currency string `json:"currency"`
			} `json:"plan"`
			Metadata map[string]any `json:"metadata"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid Paystack JSON")
		return
	}

	ev := strings.ToLower(strings.TrimSpace(payload.Event))
	email := payload.Data.Customer.Email
	if email == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_no_email"})
		return
	}

	hint := payload.Data.Plan.Name
	if payload.Data.Metadata != nil {
		if mp, ok := payload.Data.Metadata["plan"].(string); ok && mp != "" {
			hint = mp
		}
	}

	paidAmount := payload.Data.Amount
	if paidAmount <= 0 {
		paidAmount = payload.Data.Plan.Amount
	}
	currency := strings.ToUpper(strings.TrimSpace(payload.Data.Currency))
	if currency == "" {
		currency = strings.ToUpper(strings.TrimSpace(payload.Data.Plan.Currency))
	}
	if currency == "" {
		currency = "NGN"
	}
	ref := strings.TrimSpace(payload.Data.Reference)
	if ref == "" {
		ref = strings.TrimSpace(payload.Data.TransactionReference)
	}

	var targetPlan string
	switch ev {
	case "charge.success":
		st := strings.ToLower(strings.TrimSpace(payload.Data.Status))
		if st != "" && st != "success" {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_non_success"})
			return
		}
		targetPlan = inferPlanFromPaymentMetadata(hint, paidAmount, currency)
		if targetPlan == "" {
			log.Printf("paystack underpaid/unmatched charge ignored (%s): %s %d minor", email, currency, paidAmount)
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_underpaid"})
			return
		}
	case "subscription.create":
		targetPlan = inferPlanFromPaymentMetadata(hint, paidAmount, currency)
		if targetPlan == "" {
			log.Printf("paystack underpaid/unmatched subscription ignored (%s): %s %d minor", email, currency, paidAmount)
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_underpaid"})
			return
		}
	case "subscription.disable", "subscription.not_renew", "refund.processed":
		targetPlan = "free"
	case "charge.failed", "invoice.payment_failed":
		log.Printf("paystack payment failed event (%s) for %s ref=%s", ev, email, ref)
		writeJSON(w, http.StatusOK, map[string]string{"status": "recorded_payment_failed"})
		return
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_event"})
		return
	}

	amtDisp := fmt.Sprintf("%s %.2f", currency, float64(paidAmount)/100.0)
	if err := s.applyPlanChangeByEmail(r.Context(), email, targetPlan, "paystack", ev, amtDisp, ref, payload.Data.Customer.CustomerCode); err != nil {
		log.Printf("paystack plan update skipped (%s): %v", email, err)
		writeJSON(w, http.StatusOK, map[string]string{"status": "user_not_found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated", "plan": targetPlan})
}

// POST /api/webhooks/lemonsqueezy — Signed Lemon Squeezy HMAC-SHA256 webhook for global USD/EUR/GBP upgrades (AI-9).
func (s *Server) handleLemonSqueezyWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimit("whls:"+s.clientIP(r), 60, 1*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Rate limit exceeded")
		return
	}
	secret := strings.TrimSpace(os.Getenv("LEMONSQUEEZY_WEBHOOK_SECRET"))
	if secret == "" {
		writeError(w, http.StatusServiceUnavailable, "Lemon Squeezy webhook secret is not configured")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 128<<10)
	body, err := io.ReadAll(r.Body)
	if err != nil || len(body) == 0 {
		writeError(w, http.StatusBadRequest, "Empty webhook payload")
		return
	}
	sig := strings.TrimSpace(r.Header.Get("X-Signature"))
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	provided, decErr := hex.DecodeString(sig)
	if decErr != nil || !hmac.Equal(mac.Sum(nil), provided) {
		writeError(w, http.StatusUnauthorized, "Invalid Lemon Squeezy HMAC-SHA256 signature")
		return
	}

	var payload struct {
		Meta struct {
			EventName  string         `json:"event_name"`
			CustomData map[string]any `json:"custom_data"`
		} `json:"meta"`
		Data struct {
			ID         string `json:"id"`
			Attributes struct {
				UserEmail    string `json:"user_email"`
				ProductName  string `json:"product_name"`
				VariantName  string `json:"variant_name"`
				Status       string `json:"status"`
				Total        int64  `json:"total"`
				Currency     string `json:"currency"`
				CustomerID   any    `json:"customer_id"`
			} `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid Lemon Squeezy JSON")
		return
	}

	ev := strings.ToLower(strings.TrimSpace(payload.Meta.EventName))
	email := payload.Data.Attributes.UserEmail
	if email == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_no_email"})
		return
	}

	hint := payload.Data.Attributes.ProductName + " " + payload.Data.Attributes.VariantName
	if payload.Meta.CustomData != nil {
		if cp, ok := payload.Meta.CustomData["plan"].(string); ok && cp != "" {
			hint = cp
		}
	}

	var targetPlan string
	switch ev {
	case "order_created", "subscription_created", "subscription_payment_success":
		targetPlan = inferPlanFromPaymentMetadata(hint, payload.Data.Attributes.Total, payload.Data.Attributes.Currency)
		if targetPlan == "" {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_underpaid"})
			return
		}
	case "subscription_updated":
		st := strings.ToLower(payload.Data.Attributes.Status)
		if st == "active" || st == "on_trial" {
			targetPlan = inferPlanFromPaymentMetadata(hint, payload.Data.Attributes.Total, payload.Data.Attributes.Currency)
			if targetPlan == "" {
				writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_underpaid"})
				return
			}
		} else if st == "expired" || st == "cancelled" || st == "unpaid" {
			targetPlan = "free"
		} else {
			writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_status"})
			return
		}
	case "subscription_cancelled", "subscription_expired":
		targetPlan = "free"
	default:
		writeJSON(w, http.StatusOK, map[string]string{"status": "ignored_event"})
		return
	}

	amtDisp := fmt.Sprintf("%s %.2f", strings.ToUpper(payload.Data.Attributes.Currency), float64(payload.Data.Attributes.Total)/100.0)
	custID := strings.TrimSpace(fmt.Sprint(payload.Data.Attributes.CustomerID))
	if custID == "<nil>" {
		custID = ""
	}
	if err := s.applyPlanChangeByEmail(r.Context(), email, targetPlan, "lemonsqueezy", ev, amtDisp, payload.Data.ID, custID); err != nil {
		log.Printf("lemonsqueezy plan update skipped (%s): %v", email, err)
		writeJSON(w, http.StatusOK, map[string]string{"status": "user_not_found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated", "plan": targetPlan})
}

// POST /api/admin/users/{id}/plan — Owner Admin 1-click plan upgrade/downgrade/comp (AI-9).
func (s *Server) handleAdminSetUserPlan(w http.ResponseWriter, r *http.Request) {
	targetID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(targetID) {
		writeError(w, http.StatusBadRequest, "Invalid user ID")
		return
	}
	var req struct {
		Plan string `json:"plan"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	nextPlan := strings.ToLower(strings.TrimSpace(req.Plan))
	if !isValidPlanName(nextPlan) {
		writeError(w, http.StatusBadRequest, "plan must be free, pro, or agency")
		return
	}

	var email string
	if err := s.db.QueryRowContext(r.Context(), `SELECT email FROM users WHERE id = $1`, targetID).Scan(&email); err != nil {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}

	if err := s.applyPlanChangeByEmail(r.Context(), email, nextPlan, "manual", "admin_plan_set", "Owner grant", "", ""); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update user plan")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated", "plan": nextPlan})
}
