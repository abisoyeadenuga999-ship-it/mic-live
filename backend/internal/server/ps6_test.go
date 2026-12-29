package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAdminEmailDefaultAndEnvOverride(t *testing.T) {
	t.Setenv("MIC_ADMIN_EMAILS", "")
	srv := New(nil, "")
	if !srv.isAdminEmail("abisoyeadenuga999@gmail.com") {
		t.Fatalf("expected default owner email to be admin")
	}
	if !srv.isAdminEmail("  ABISOYEADENUGA999@GMAIL.COM ") {
		t.Fatalf("expected case-insensitive admin match")
	}
	if srv.isAdminEmail("random@example.com") {
		t.Fatalf("expected non-admin email to be rejected")
	}

	t.Setenv("MIC_ADMIN_EMAILS", "owner1@example.com, owner2@example.com")
	srv2 := New(nil, "")
	if !srv2.isAdminEmail("owner2@example.com") {
		t.Fatalf("expected custom MIC_ADMIN_EMAILS override to match")
	}
	if srv2.isAdminEmail("abisoyeadenuga999@gmail.com") {
		t.Fatalf("expected default email not to bypass explicit MIC_ADMIN_EMAILS override")
	}
}

func TestPulseScriptAndPublicCORS(t *testing.T) {
	srv := New(nil, "")

	// 1. /pulse.js returns JavaScript with Cross-Origin-Resource-Policy: cross-origin
	req := httptest.NewRequest(http.MethodGet, "/pulse.js", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /pulse.js status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "javascript") {
		t.Fatalf("unexpected Content-Type for /pulse.js: %q", rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("Cross-Origin-Resource-Policy") != "cross-origin" {
		t.Fatalf("expected Cross-Origin-Resource-Policy: cross-origin")
	}
	if !strings.Contains(rec.Body.String(), "/api/pulse") {
		t.Fatalf("pulse.js missing /api/pulse beacon endpoint")
	}

	// 2. /api/pulse allows cross-origin beacons with Access-Control-Allow-Origin: * and NO credentials
	optReq := httptest.NewRequest(http.MethodOptions, "/api/pulse", nil)
	optReq.Header.Set("Origin", "https://any-customer-site.example")
	optRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /api/pulse status = %d, want 204", optRec.Code)
	}
	if optRec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("expected ACAO=* on /api/pulse, got %q", optRec.Header().Get("Access-Control-Allow-Origin"))
	}
	if optRec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("expected NO Allow-Credentials on public /api/pulse")
	}
}

func TestVisitorHashPrivacyAndPathNormalization(t *testing.T) {
	srv := New(nil, "")
	h1 := srv.computeAnonymousVisitorHash("2026-12-28", "site-1", "203.0.113.5", "Mozilla/5.0")
	h2 := srv.computeAnonymousVisitorHash("2026-12-28", "site-1", "203.0.113.5", "Mozilla/5.0")
	hNextDay := srv.computeAnonymousVisitorHash("2026-12-29", "site-1", "203.0.113.5", "Mozilla/5.0")
	if h1 != h2 {
		t.Fatalf("expected deterministic daily visitor hash")
	}
	if h1 == hNextDay {
		t.Fatalf("expected visitor hash to rotate daily")
	}
	if strings.Contains(h1, "203.0.113.5") {
		t.Fatalf("raw IP must never appear in visitor hash")
	}

	if got := cleanVisitorPath("/pricing?utm_source=x#top"); got != "/pricing" {
		t.Fatalf("cleanVisitorPath stripped query/hash = %q, want /pricing", got)
	}
	if got := cleanVisitorPath(""); got != "/" {
		t.Fatalf("cleanVisitorPath empty = %q, want /", got)
	}
}

func TestSavingsProjectionAndTwoWayRules(t *testing.T) {
	// Project $10.00 across Day 10 of a 30-day month => $30.00/mo exact
	proj := projectMonthlyRat(ratFromStr("10.00"), 10, 30)
	if got := proj.FloatString(2); got != "30.00" {
		t.Fatalf("expected $30.00 projection, got %s", got)
	}

	sites := []savingsSiteInput{
		{
			SiteID:         "site-aws",
			SiteName:       "Marketing AWS",
			Providers:      []string{"aws"},
			MTDCostUSD:     ratFromStr("18.00"),
			ProjectedUSD:   ratFromStr("24.00"),
			BandwidthGB:    ratFromStr("12.00"),
			StorageGB:      ratFromStr("1.50"),
			APICalls:       ratFromStr("5000"),
			MonthlyVisitor: 2000,
		},
		{
			SiteID:         "site-vercel",
			SiteName:       "Media Vercel",
			Providers:      []string{"vercel"},
			MTDCostUSD:     ratFromStr("30.00"),
			ProjectedUSD:   ratFromStr("45.00"),
			BandwidthGB:    ratFromStr("600.00"),
			MonthlyVisitor: 10000,
		},
		{
			SiteID:       "site-zombie",
			SiteName:     "Old Staging",
			Providers:    []string{"aws"},
			MTDCostUSD:   ratFromStr("12.00"),
			ProjectedUSD: ratFromStr("16.00"),
		},
	}

	recs, monthlySav, annualSav := evaluateSavingsRecommendations(
		ratFromStr("20.00"),
		[]string{"Amazon EC2", "Amazon VPC"},
		sites,
	)
	if len(recs) < 4 {
		t.Fatalf("expected at least 4 recommendations (unalloc, aws->edge, vercel->cf, zombie), got %d", len(recs))
	}
	if monthlySav.Sign() <= 0 || annualSav.Cmp(new(big.Rat).Mul(monthlySav, big.NewRat(12, 1))) != 0 {
		t.Fatalf("unexpected savings totals: monthly=%s annual=%s", monthlySav.FloatString(2), annualSav.FloatString(2))
	}

	matrix := buildPlatformMatrix(25, 2, 100000)
	if len(matrix) != 5 {
		t.Fatalf("expected 5 platforms in matrix, got %d", len(matrix))
	}
	cheapestCount := 0
	for _, p := range matrix {
		if p.Cheapest {
			cheapestCount++
		}
	}
	if cheapestCount != 1 {
		t.Fatalf("expected exactly 1 cheapest platform, got %d", cheapestCount)
	}
}

func TestTrendsWindowClampingAndDeltaMath(t *testing.T) {
	if clampTrendDays("7") != 7 || clampTrendDays("90") != 90 || clampTrendDays("abc") != 30 {
		t.Fatalf("unexpected clampTrendDays results")
	}
	if clampTrendDays("2") != 7 || clampTrendDays("365") != 90 {
		t.Fatalf("expected out-of-range days to clamp to [7,90]")
	}

	dir, _, pct := computeTrendDeltaPct(ratFromStr("15.00"), ratFromStr("10.00"))
	if dir != "rising" || pct != "50.0" {
		t.Fatalf("expected rising +50.0%%, got dir=%s pct=%s", dir, pct)
	}
	dir2, _, pct2 := computeTrendDeltaPct(ratFromStr("5.00"), ratFromStr("10.00"))
	if dir2 != "dropping" || pct2 != "-50.0" {
		t.Fatalf("expected dropping -50.0%%, got dir=%s pct=%s", dir2, pct2)
	}
}

func TestAssistantIntentRoutingAndExactNumbers(t *testing.T) {
	snap := assistantSnapshot{
		Period:           "2026-12",
		DaysElapsed:      28,
		DaysInMonth:      31,
		TotalMTD:         ratFromStr("26.74"),
		AllocatedMTD:     ratFromStr("24.87"),
		UnallocatedMTD:   ratFromStr("1.87"),
		ProjectedMonthly: ratFromStr("29.60"),
		TopSiteName:      "Client Portal",
		TopSiteCost:      "19.22",
		TopService:       "Amazon EC2",
		TopServiceCost:   "14.10",
		UnallocServices:  []string{"Amazon VPC", "Tax"},
		TrendDir:         "dropping",
		TrendDeltaPct:    "-12.5",
		PeakDayUSD:       "3.4000",
		PeakDateUTC:      "2026-12-10",
		ActiveNow:        4,
		TodayUnique:      35,
		MonthUnique:      420,
		MonthHits:        1900,
		AvgCostPerVis:    "0.0592",
		UnackedAlerts:    1,
		CrossCheckRules:  2,
		MonthlySavings:   ratFromStr("18.50"),
		AnnualSavings:    ratFromStr("222.00"),
		CheapestPlatform: platformEstimate{Platform: "Cloudflare", TierLabel: "Free Tier", MonthlyUSD: "0.00", Cheapest: true},
		Recs: []savingsRecommendation{
			{
				Title:               "Move Client Portal from AWS to Cloudflare",
				CurrentPlatform:     "AWS",
				RecommendedPlatform: "Cloudflare",
				MonthlySavingsUSD:   "18.50",
				Reason:              "Low bandwidth fits edge free tier.",
			},
		},
	}

	rSav := answerAssistantQuestion("How can I save money with a cheaper platform?", snap)
	if !strings.Contains(rSav.Answer, "$18.50/mo") {
		t.Fatalf("savings reply missing exact savings: %q", rSav.Answer)
	}

	rVis := answerAssistantQuestion("How many visitors are active right now?", snap)
	if !strings.Contains(rVis.Answer, "4 visitor(s) active right now") || !strings.Contains(rVis.Answer, "$0.0592") {
		t.Fatalf("visitors reply missing live counts: %q", rVis.Answer)
	}

	rUnalloc := answerAssistantQuestion("What is in Unallocated?", snap)
	if !strings.Contains(rUnalloc.Answer, "$1.87") || !strings.Contains(rUnalloc.Answer, "Amazon VPC") {
		t.Fatalf("unallocated reply missing untagged details: %q", rUnalloc.Answer)
	}

	rTrend := answerAssistantQuestion("Is my spend rising or dropping?", snap)
	if !strings.Contains(rTrend.Answer, "dropping") || !strings.Contains(rTrend.Answer, "Amazon EC2") {
		t.Fatalf("trend reply missing direction/driver: %q", rTrend.Answer)
	}

	rSum := answerAssistantQuestion("Give me a monthly summary", snap)
	if !strings.Contains(rSum.Answer, "$26.74") {
		t.Fatalf("summary reply missing MTD total: %q", rSum.Answer)
	}
}

func TestCurrencyValidationAndEffectiveFX(t *testing.T) {
	info, ok := normalizeCurrencyCode("ngn")
	if !ok || info.Code != "NGN" || info.Symbol != "₦" {
		t.Fatalf("expected NGN normalization, got %+v ok=%v", info, ok)
	}
	if _, ok := normalizeCurrencyCode("XYZ"); ok {
		t.Fatalf("expected unsupported currency XYZ to fail")
	}

	if fx, ok := validateCustomFXRate("1620.5"); !ok || fx != "1620.50000000" {
		t.Fatalf("expected valid custom FX rate 1620.50000000, got %q ok=%v", fx, ok)
	}
	if _, ok := validateCustomFXRate("-10"); ok {
		t.Fatalf("negative FX rate must be rejected")
	}
	if _, ok := validateCustomFXRate("2000000"); ok {
		t.Fatalf("absurd FX rate must be rejected")
	}

	// USD is always forced to 1.00000000 even if custom FX is provided
	if got := effectiveFXRate("USD", "1600"); got != "1.00000000" {
		t.Fatalf("USD effectiveFXRate = %q, want 1.00000000", got)
	}
	// NGN with custom bank card FX overrides default reference rate
	if got := effectiveFXRate("NGN", "1635.25"); got != "1635.25000000" {
		t.Fatalf("NGN custom effectiveFXRate = %q, want 1635.25000000", got)
	}
	// NGN without custom FX falls back to reference FX
	if got := effectiveFXRate("NGN", ""); got != "1550.00000000" {
		t.Fatalf("NGN fallback effectiveFXRate = %q, want 1550.00000000", got)
	}

	// Public currency rates endpoint
	srv := New(nil, "")
	req := httptest.NewRequest(http.MethodGet, "/api/currency/rates", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"NGN"`) {
		t.Fatalf("GET /api/currency/rates unexpected response: code=%d body=%s", rec.Code, rec.Body.String())
	}
}

func TestFreemiumPlanLimitsAndSignedPaymentWebhooks(t *testing.T) {
	t.Setenv("MIC_ADMIN_EMAILS", "")
	srv := New(nil, "")

	// Free regular user
	stored, eff, lim := srv.resolveEffectivePlan("free", "user@example.com")
	if stored != "free" || eff != "free" || lim.MaxSites != 2 || lim.MaxIntegrations != 1 || lim.MaxTrendDays != 14 || lim.CustomFXEnabled {
		t.Fatalf("unexpected free limits: stored=%s eff=%s lim=%+v", stored, eff, lim)
	}

	// Pro user
	_, effPro, limPro := srv.resolveEffectivePlan("pro", "pro@example.com")
	if effPro != "pro" || limPro.MaxSites != -1 || limPro.MaxTrendDays != 90 || !limPro.CustomFXEnabled || limPro.WhiteLabelReports {
		t.Fatalf("unexpected pro limits: eff=%s lim=%+v", effPro, limPro)
	}

	// Owner admin automatically gets Agency limits even if stored plan is free
	storedAdm, effAdm, limAdm := srv.resolveEffectivePlan("free", "abisoyeadenuga999@gmail.com")
	if storedAdm != "free" || effAdm != "agency" || !limAdm.WhiteLabelReports || !limAdm.AICircuitBreakers {
		t.Fatalf("expected owner admin auto-agency, got stored=%s eff=%s lim=%+v", storedAdm, effAdm, limAdm)
	}

	// Paystack HMAC-SHA512 verification
	body := []byte(`{"event":"charge.success","data":{"amount":1500000,"currency":"NGN"}}`)
	secret := "sk_test_mic_secret_123"
	mac := hmac.New(sha512.New, []byte(secret))
	mac.Write(body)
	goodSig := hex.EncodeToString(mac.Sum(nil))
	if !verifyPaystackHMAC512(body, secret, goodSig) {
		t.Fatalf("expected valid Paystack HMAC-SHA512 signature to pass")
	}
	if verifyPaystackHMAC512(body, secret, "deadbeef") {
		t.Fatalf("expected invalid Paystack signature to fail")
	}

	// Modern Paystack `whsec_...` Paystack-Signature with timestamp + 5m replay guard
	now := time.Date(2026, 12, 28, 17, 0, 0, 0, time.UTC)
	whsec := "whsec_test_signing_secret_abc123"
	ts := fmt.Sprintf("%d", now.Unix())
	mac2 := hmac.New(sha512.New, []byte(whsec))
	mac2.Write([]byte(ts + "."))
	mac2.Write(body)
	modernHdr := fmt.Sprintf("t=%s,v1=whk_live_01:%s", ts, hex.EncodeToString(mac2.Sum(nil)))
	if !verifyPaystackWebhookRequest(body, whsec, "", modernHdr, "", now) {
		t.Fatalf("expected valid modern Paystack-Signature (whsec_) to pass")
	}
	// Replay older than 5 minutes must fail
	if verifyPaystackWebhookRequest(body, whsec, "", modernHdr, "", now.Add(6*time.Minute)) {
		t.Fatalf("expected expired Paystack-Signature (>5m drift) to fail")
	}

	// Strict exact-amount guard: underpaid amounts MUST be rejected (""), and low payment cannot spoof Agency via metadata
	if got := inferPlanFromPaymentMetadata("MIC Agency Monthly", 1000, "USD"); got != "pro" {
		t.Fatalf("$10 with Agency hint must be capped to pro, got %q", got)
	}
	if got := inferPlanFromPaymentMetadata("MIC Pro", 50000, "NGN"); got != "" {
		t.Fatalf("underpaid NGN 500 must be rejected, got %q", got)
	}
	if got := inferPlanFromPaymentMetadata("", 4500000, "NGN"); got != "agency" {
		t.Fatalf("NGN 45,000 kobo got %q, want agency", got)
	}
	if got := inferPlanFromPaymentMetadata("", 1500000, "NGN"); got != "pro" {
		t.Fatalf("NGN 15,000 kobo got %q, want pro", got)
	}
	if got := inferPlanFromPaymentMetadata("", 2900, "USD"); got != "agency" {
		t.Fatalf("USD $29.00 cents got %q, want agency", got)
	}
	if got := inferPlanFromPaymentMetadata("", 500, "USD"); got != "" {
		t.Fatalf("underpaid USD $5.00 must be rejected, got %q", got)
	}
}

func TestProactiveAlertValidationAndSpikeMath(t *testing.T) {
	// SSRF & target validation
	for _, bad := range []string{
		"http://hooks.slack.com/services/a/b/c",
		"https://127.0.0.1/hook",
		"https://169.254.169.254/latest/meta-data",
		"https://localhost/hook",
		"https://10.0.0.5/hook",
	} {
		if _, err := validateAlertChannelTarget("webhook", bad); err == nil {
			t.Fatalf("expected SSRF/insecure webhook %q to be rejected", bad)
		}
	}
	if _, err := validateAlertChannelTarget("email", "temp@mailinator.com"); err == nil {
		t.Fatalf("expected disposable alert email to be rejected")
	}
	if _, err := validateAlertChannelTarget("email", "ops@example.com"); err != nil {
		t.Fatalf("expected valid alert email to pass: %v", err)
	}
	if _, err := validateAlertChannelTarget("slack", "https://hooks.slack.com/services/T00/B00/XXX"); err != nil {
		t.Fatalf("expected valid Slack webhook to pass: %v", err)
	}
	if _, err := validateAlertChannelTarget("telegram", "-1001234567890"); err != nil {
		t.Fatalf("expected valid Telegram chat_id to pass: %v", err)
	}
	if _, err := validateAlertChannelTarget("telegram", "12345:AAH_RAW_BOT_TOKEN"); err == nil {
		t.Fatalf("expected raw bot token in telegram target to be rejected")
	}

	// Spike math: $0.50 today vs $0.10 avg is below $1.00 noise floor -> no false alarm
	hitSmall, _ := evaluateSpendSpike(ratFromStr("0.50"), ratFromStr("0.10"), ratFromStr("5.00"), ratFromStr("2.00"), ratFromStr("25.00"))
	if hitSmall {
		t.Fatalf("expected sub-$1.00 noise floor not to trigger spike")
	}
	// $6.00 today vs $2.00 avg (3x >= 2x) -> triggers spike
	hitSpike, reasons := evaluateSpendSpike(ratFromStr("6.00"), ratFromStr("2.00"), ratFromStr("18.00"), ratFromStr("2.00"), ratFromStr("25.00"))
	if !hitSpike || len(reasons) != 1 {
		t.Fatalf("expected 3x spend spike to trigger, got hit=%v reasons=%v", hitSpike, reasons)
	}
	// Monthly cap breach ($30 MTD >= $25 cap) -> triggers
	hitCap, reasonsCap := evaluateSpendSpike(ratFromStr("1.00"), ratFromStr("1.00"), ratFromStr("30.00"), ratFromStr("2.00"), ratFromStr("25.00"))
	if !hitCap || len(reasonsCap) != 1 {
		t.Fatalf("expected monthly cap breach to trigger, got hit=%v reasons=%v", hitCap, reasonsCap)
	}
}

func TestWasteDetectorAndFreeTeaserPaywall(t *testing.T) {
	lines := []wasteServiceLine{
		{
			SiteID:         "",
			SiteName:       "Unallocated",
			Provider:       "aws",
			Service:        "Amazon VPC NAT Gateway",
			MTDCostUSD:     ratFromStr("16.00"),
			ActiveDays:     15,
			MinDailyUSD:    ratFromStr("1.06"),
			MaxDailyUSD:    ratFromStr("1.08"),
			MonthlyVisitor: 0,
		},
		{
			SiteID:         "site-1",
			SiteName:       "Old Staging",
			Provider:       "aws",
			Service:        "Amazon EC2",
			MTDCostUSD:     ratFromStr("12.00"),
			ActiveDays:     15,
			MinDailyUSD:    ratFromStr("0.80"),
			MaxDailyUSD:    ratFromStr("0.82"),
			MonthlyVisitor: 0,
			UsageEvents:    0,
		},
		{
			SiteID:         "site-2",
			SiteName:       "Main App",
			Provider:       "aws",
			Service:        "Amazon CloudFront",
			MTDCostUSD:     ratFromStr("8.00"),
			ActiveDays:     15,
			MonthlyVisitor: 500,
			BandwidthGB:    ratFromStr("10.00"),
		},
		{
			SiteID:         "site-2",
			SiteName:       "Main App",
			Provider:       "cloudflare",
			Service:        "Cloudflare Pro",
			MTDCostUSD:     ratFromStr("10.00"),
			ActiveDays:     15,
			MonthlyVisitor: 500,
		},
	}

	findings, totalMonthly, totalAnnual := evaluateWasteFindings(lines, 15, 30)
	if len(findings) < 3 {
		t.Fatalf("expected at least 3 waste findings (idle NAT, flatline EC2, duplicate CDN/host), got %d", len(findings))
	}
	if totalMonthly.Sign() <= 0 || totalAnnual.Cmp(new(big.Rat).Mul(totalMonthly, big.NewRat(12, 1))) != 0 {
		t.Fatalf("unexpected waste totals: monthly=%s annual=%s", totalMonthly.FloatString(2), totalAnnual.FloatString(2))
	}

	// Free plan teaser: top 1 unlocked, remaining strictly redacted in LockedPreviews
	freeRep := applyWastePaywall("2026-12", 15, 30, findings, totalMonthly, totalAnnual, false)
	if freeRep.Unlocked || len(freeRep.Findings) != 1 || freeRep.LockedCount != len(findings)-1 || len(freeRep.LockedPreviews) != len(findings)-1 {
		t.Fatalf("unexpected free teaser paywall: unlocked=%v findings=%d locked=%d previews=%d", freeRep.Unlocked, len(freeRep.Findings), freeRep.LockedCount, len(freeRep.LockedPreviews))
	}

	// Pro/Agency unlocked: all findings returned, 0 locked
	proRep := applyWastePaywall("2026-12", 15, 30, findings, totalMonthly, totalAnnual, true)
	if !proRep.Unlocked || len(proRep.Findings) != len(findings) || proRep.LockedCount != 0 || len(proRep.LockedPreviews) != 0 {
		t.Fatalf("unexpected pro unlocked report: unlocked=%v findings=%d locked=%d", proRep.Unlocked, len(proRep.Findings), proRep.LockedCount)
	}

	// Ask MIC waste intent respects teaser paywall
	snap := assistantSnapshot{
		Period:           "2026-12",
		ProjectedMonthly: ratFromStr("92.00"),
		Waste:            freeRep,
	}
	reply := answerAssistantQuestion("What am I paying for that I don't need?", snap)
	if !strings.Contains(reply.Answer, "locked on the Free plan") {
		t.Fatalf("expected Ask MIC waste reply to mention locked Free teaser count, got: %q", reply.Answer)
	}
}

func TestUptimeMonitorValidationAndProbeClassification(t *testing.T) {
	// Public domain without scheme normalizes to https://
	got, err := validateUptimeTargetURL("myshop.example.com/health")
	if err != nil || got != "https://myshop.example.com/health" {
		t.Fatalf("validateUptimeTargetURL normalized = (%q, %v), want https://myshop.example.com/health", got, err)
	}

	// SSRF / local / private targets must be rejected
	for _, bad := range []string{
		"",
		"localhost:8080",
		"http://127.0.0.1/health",
		"https://169.254.169.254/latest/meta-data",
		"https://10.0.0.5",
		"https://192.168.1.1",
		"https://user:pass@example.com",
		"ftp://example.com",
	} {
		if u, err := validateUptimeTargetURL(bad); err == nil {
			t.Fatalf("expected %q to be blocked, got %q", bad, u)
		}
	}

	// HTTP probe status classification
	if r := classifyHTTPProbeResult(200, 120, nil); !r.Up {
		t.Fatalf("expected 200 to be UP")
	}
	if r := classifyHTTPProbeResult(301, 80, nil); !r.Up {
		t.Fatalf("expected 301 redirect to be UP")
	}
	r502 := classifyHTTPProbeResult(502, 410, nil)
	if r502.Up || !strings.Contains(r502.Cause, "502") {
		t.Fatalf("expected 502 to be DOWN with 502 cause, got %+v", r502)
	}

	// SSL days remaining & outage duration formatting
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	exp := now.Add(10 * 24 * time.Hour)
	if d, ok := sslDaysRemaining(&exp, now); !ok || d != 10 {
		t.Fatalf("sslDaysRemaining = (%d, %v), want (10, true)", d, ok)
	}
	if got := formatOutageDuration(255); got != "4m 15s" {
		t.Fatalf("formatOutageDuration(255) = %q, want 4m 15s", got)
	}

	// Plan limits & Ask MIC outage intent
	freeLim := limitsForPlan("free")
	proLim := limitsForPlan("pro")
	if freeLim.MaxUptimeMonitors != 2 || freeLim.MinUptimeIntervalMin != 15 || freeLim.SSLExpiryAlerts {
		t.Fatalf("unexpected free uptime limits: %+v", freeLim)
	}
	if proLim.MaxUptimeMonitors != -1 || proLim.MinUptimeIntervalMin != 3 || !proLim.SSLExpiryAlerts {
		t.Fatalf("unexpected pro uptime limits: %+v", proLim)
	}

	snap := assistantSnapshot{
		UptimeTotal:   2,
		UptimeUp:      1,
		UptimeDown:    1,
		DownSiteNames: []string{"Client Portal"},
	}
	ans := answerAssistantQuestion("Are any of my websites down right now?", snap)
	if !strings.Contains(ans.Answer, "1 of 2") || !strings.Contains(ans.Answer, "Client Portal") {
		t.Fatalf("unexpected Ask MIC uptime reply: %q", ans.Answer)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestPartnerLinksAndHybridGeminiAssistant(t *testing.T) {
	// 1. Default GO54 affiliate links (aff=14129) + unsafe URL guard
	t.Setenv("PARTNER_CPANEL_URL", "")
	t.Setenv("PARTNER_VPS_URL", "javascript:alert(1)")
	matrix := buildPlatformMatrix(30, 5, 50000)
	var vpsRow, cpRow platformEstimate
	for _, row := range matrix {
		if row.Platform == "Cloud VPS" {
			vpsRow = row
		}
		if row.Platform == "cPanel Shared" {
			cpRow = row
		}
	}
	if cpRow.PartnerURL != "https://whogohost.com/hosting/web-hosting?aff=14129" || !cpRow.IsPartner {
		t.Fatalf("unexpected cPanel partner link: %+v", cpRow)
	}
	if vpsRow.PartnerURL != "https://whogohost.com/hosting/vps/?aff=14129" || !vpsRow.IsPartner {
		t.Fatalf("expected unsafe PARTNER_VPS_URL to fall back to GO54 Linux VPS aff=14129, got %+v", vpsRow)
	}

	// 2. Greeting / "can u answer any question" no longer dumps raw monthly summary
	snap := assistantSnapshot{
		Period:           "2026-12",
		DaysElapsed:      29,
		DaysInMonth:      31,
		EffectivePlan:    "free",
		DisplayCurrency:  "NGN",
		TotalMTD:         ratFromStr("90.34"),
		AllocatedMTD:     ratFromStr("0.00"),
		UnallocatedMTD   : ratFromStr("90.34"),
		ProjectedMonthly: ratFromStr("96.57"),
		TopService:       "Amazon Elastic Container Service for Kubernetes",
		TopServiceCost:   "34.57",
		MonthlySavings:   ratFromStr("72.43"),
		AnnualSavings:    ratFromStr("869.16"),
	}
	capReply := answerAssistantQuestion("can u answer any question", snap)
	if !strings.Contains(capReply.Answer, "MIC Support") || strings.Contains(capReply.Answer, "Ask MIC") || strings.Contains(capReply.Answer, "2026-12 Ledger Summary") {
		t.Fatalf("expected MIC Support capability explanation (no 'Ask MIC' or raw summary dump), got %q", capReply.Answer)
	}
	fbReply := answerAssistantQuestion("random offline question xyz", snap)
	if strings.Contains(fbReply.Answer, "Render Environment") || strings.Contains(fbReply.Answer, "Ask MIC") {
		t.Fatalf("fallback must never leak internal Render Environment instructions or 'Ask MIC': %q", fbReply.Answer)
	}

	// 3. Hybrid Layer-2 Gemini AI roundtrip via MIC_API_KEY + Free daily quota fallback (in-memory RoundTripper, zero sockets)
	var capturedHeaderKey, capturedRevision, capturedModel, capturedSys string
	prevTransport := geminiHTTPTransport
	geminiHTTPTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		capturedHeaderKey = r.Header.Get("x-goog-api-key")
		capturedRevision = r.Header.Get("Api-Revision")
		var body geminiInteractionRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			rec := httptest.NewRecorder()
			http.Error(rec, "bad json", http.StatusBadRequest)
			return rec.Result(), nil
		}
		capturedModel = body.Model
		capturedSys = body.SystemInstruction
		rec := httptest.NewRecorder()
		rec.Header().Set("Content-Type", "application/json")
		_, _ = rec.WriteString(`{
			"id": "inter_test_1",
			"status": "completed",
			"steps": [
				{"type": "thought", "summary": [{"type": "text", "text": "Checking EKS spend"}]},
				{"type": "model_output", "content": [{"type": "text", "text": "To cut your $34.57 Amazon EKS control-plane burn without downtime, package your Go + React app in Docker on a $6 Linux VPS behind Cloudflare."}]}
			]
		}`)
		return rec.Result(), nil
	})
	defer func() { geminiHTTPTransport = prevTransport }()

	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("MIC_API_KEY", "AQ.test_auth_key_123")
	t.Setenv("GEMINI_MODEL", "gemini-2.0-flash") // legacy model string must auto-upgrade to gemini-helium

	srv := New(nil, "")
	aiReply := srv.resolveHybridAssistantReply(
		context.Background(),
		"user-free-1",
		"How do I migrate my EKS cluster to Docker on a Linux VPS step by step?",
		snap,
	)
	if aiReply.Mode != "hybrid_ai" || !strings.Contains(aiReply.Answer, "$34.57 Amazon EKS") {
		t.Fatalf("unexpected hybrid AI reply: %+v", aiReply)
	}
	if capturedHeaderKey != "AQ.test_auth_key_123" || capturedRevision != "2026-05-20" {
		t.Fatalf("expected x-goog-api-key & Api-Revision headers, got key=%q rev=%q", capturedHeaderKey, capturedRevision)
	}
	if capturedModel != "gemini-helium" {
		t.Fatalf("expected legacy model to auto-upgrade to gemini-helium, got %q", capturedModel)
	}
	if !strings.Contains(capturedSys, "90.34") || !strings.Contains(capturedSys, "Kubernetes") {
		t.Fatalf("expected live ledger snapshot inside Gemini system_instruction, got %q", capturedSys)
	}

	// Exhaust remaining 7 of 8 Free daily AI calls, then verify call #9 falls back gracefully with Pro upgrade note
	for i := 0; i < freeDailyAIQuota-1; i++ {
		_ = srv.resolveHybridAssistantReply(context.Background(), "user-free-1", "Explain Terraform state locking vs S3 native locking?", snap)
	}
	cappedReply := srv.resolveHybridAssistantReply(context.Background(), "user-free-1", "Explain Terraform state locking vs S3 native locking?", snap)
	if cappedReply.Mode != "local" || !strings.Contains(cappedReply.Answer, "Daily Free AI quota") {
		t.Fatalf("expected graceful Free quota fallback on call #9, got %+v", cappedReply)
	}
}

func TestMigrationChatValidationAndSecretGuard(t *testing.T) {
	// Clean migration chat message passes
	clean, err := validateMigrationChatMessage("  Hi, please help migrate myshop.com from AWS EKS ($96/mo) to a GO54 Linux VPS!  ")
	if err != nil || !strings.Contains(clean, "myshop.com") {
		t.Fatalf("expected clean migration chat message to pass, got (%q, %v)", clean, err)
	}

	// Empty or secret-leaking messages are blocked per Rule 7
	if _, err := validateMigrationChatMessage("   "); err == nil {
		t.Fatalf("expected empty chat message to fail")
	}
	for _, secretMsg := range []string{
		"My AWS key is AKIAIOSFODNN7EXAMPLE please login",
		"Here is my token xkeysib-1234567890abcdef-xyz",
		"-----BEGIN RSA PRIVATE KEY-----",
	} {
		if _, err := validateMigrationChatMessage(secretMsg); err == nil {
			t.Fatalf("expected raw secret in chat %q to be blocked", secretMsg)
		}
	}

	// Status & Paystack payment URL validation
	for _, st := range []string{"open", "QUOTED", "in_progress", "completed", "closed"} {
		if _, ok := validateMigrationStatus(st); !ok {
			t.Fatalf("expected status %q to be valid", st)
		}
	}
	if _, ok := validateMigrationStatus("hacked"); ok {
		t.Fatalf("expected unknown status to be rejected")
	}

	if u, err := validateMigrationPaymentURL("https://paystack.shop/pay/11740jdvfj"); err != nil || u == "" {
		t.Fatalf("expected valid https Paystack link to pass, got (%q, %v)", u, err)
	}
	for _, badURL := range []string{
		"javascript:alert(1)",
		"http://insecure.example.com/pay",
		"https://user:pass@example.com/pay",
	} {
		if _, err := validateMigrationPaymentURL(badURL); err == nil {
			t.Fatalf("expected unsafe payment URL %q to be rejected", badURL)
		}
	}

	// AES-256-GCM Auto-Wiping Temporary Access Vault encryption, nonce randomness & tamper detection
	t.Setenv("JWT_SECRET", "test-vault-secret-key-999")
	sampleVault := "WP Admin: https://myshop.com/wp-admin\nTemp User: mic_migrator\nTemp Pass: Tr9!xQ2#mP"
	c1, err := encryptMigrationVault(sampleVault)
	if err != nil || !strings.HasPrefix(c1, "v1:") || strings.Contains(c1, "Tr9!xQ2#mP") {
		t.Fatalf("unexpected vault ciphertext: c1=%q err=%v", c1, err)
	}
	c2, err := encryptMigrationVault(sampleVault)
	if err != nil || c1 == c2 {
		t.Fatalf("expected unique random GCM nonce per encryption")
	}
	dec, err := decryptMigrationVault(c1)
	if err != nil || dec != sampleVault {
		t.Fatalf("decryptMigrationVault mismatch: got (%q, %v), want %q", dec, err, sampleVault)
	}
	if _, err := decryptMigrationVault(c1 + "tamper"); err == nil {
		t.Fatalf("expected tampered AES-GCM vault ciphertext to fail authentication")
	}
	if normalizeSourceType("CPANEL_WP") != "cpanel_wp" || normalizeDNSProvider("GODADDY") != "godaddy" {
		t.Fatalf("unexpected source/dns normalizer output")
	}
}
