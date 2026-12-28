package server

import (
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
