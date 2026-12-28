package server

import (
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
