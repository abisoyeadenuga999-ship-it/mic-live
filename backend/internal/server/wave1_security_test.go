package server

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestCORSSameOriginNoWildcardReflection(t *testing.T) {
	// Empty FRONTEND_ORIGIN (self-hosted / single-container Render mode) must NEVER reflect arbitrary origins.
	srv := New(nil, "")
	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	srv.withCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)

	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("expected empty ACAO when FRONTEND_ORIGIN is empty, got %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "" {
		t.Fatalf("expected empty ACAC when origin is untrusted, got %q", got)
	}
}

func TestCORSRejectsLocalhostLookalikeDomain(t *testing.T) {
	srv := New(nil, "http://localhost:5173")

	for _, bad := range []string{
		"http://localhost:80.evil.com",
		"https://evil.com",
		"http://localhost.evil.com:5173",
	} {
		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		req.Header.Set("Origin", bad)
		rec := httptest.NewRecorder()
		srv.withCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rec, req)
		if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Fatalf("expected %q to be rejected, got ACAO=%q", bad, got)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	req.Header.Set("Origin", "http://localhost:5173")
	rec := httptest.NewRecorder()
	srv.withCORS(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(rec, req)
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://localhost:5173" {
		t.Fatalf("expected allowed localhost origin, got %q", got)
	}
}

func TestClientIPBehindProxy(t *testing.T) {
	srv := New(nil, "")
	srv.trustProxy = true

	// Spoofed leftmost X-Forwarded-For must NOT override the real right-side public IP appended by proxy.
	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	req.RemoteAddr = "10.0.0.12:43210"
	req.Header.Set("X-Forwarded-For", "1.2.3.4, 198.51.100.42, 10.0.0.2")
	if got := srv.clientIP(req); got != "198.51.100.42" {
		t.Fatalf("expected rightmost public XFF IP 198.51.100.42, got %q", got)
	}

	// CF-Connecting-IP wins when present and valid.
	req.Header.Set("CF-Connecting-IP", "203.0.113.9")
	if got := srv.clientIP(req); got != "203.0.113.9" {
		t.Fatalf("expected CF-Connecting-IP 203.0.113.9, got %q", got)
	}
}

func TestPerEmailLoginLockout(t *testing.T) {
	srv := New(nil, "")
	email := "victim@example.com"
	for i := 0; i < loginFailMaxAttempts; i++ {
		if srv.isLoginLocked(email) {
			t.Fatalf("should not be locked before %d failures (at %d)", loginFailMaxAttempts, i)
		}
		srv.recordLoginFailure(email)
	}
	if !srv.isLoginLocked(email) {
		t.Fatalf("expected account to be locked after %d failures", loginFailMaxAttempts)
	}
	srv.clearLoginFailures(email)
	if srv.isLoginLocked(email) {
		t.Fatalf("expected lockout to clear after successful login")
	}
}

func TestWebhookTokenIgnoresQueryParam(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/webhooks/budget-alerts?token=mic_whk_leaked", nil)
	if got := extractWebhookToken(req); got != "" {
		t.Fatalf("expected query ?token= to be ignored, got %q", got)
	}
	req.Header.Set("X-MIC-Webhook-Token", "mic_whk_header_token")
	if got := extractWebhookToken(req); got != "mic_whk_header_token" {
		t.Fatalf("expected header token, got %q", got)
	}
}

func TestRateLimiterBoundedMemoryAndEviction(t *testing.T) {
	srv := New(nil, "")
	for i := 0; i < maxRateLimitEntries+500; i++ {
		srv.checkRateLimit(fmt.Sprintf("ip:%d", i), 25, 10*time.Millisecond)
	}
	if len(srv.rlState) > maxRateLimitEntries {
		t.Fatalf("rate limiter map exceeded hard cap: got %d > %d", len(srv.rlState), maxRateLimitEntries)
	}
	time.Sleep(25 * time.Millisecond)
	srv.evictExpiredRateBuckets(time.Now())
	if len(srv.rlState) != 0 {
		t.Fatalf("expected all expired rate buckets to be evicted, got %d remaining", len(srv.rlState))
	}
}

func TestSecurityHeadersCSPAndHSTS(t *testing.T) {
	srv := New(nil, "")

	// Plain HTTP request -> CSP + Permissions-Policy present, no HSTS
	reqHTTP := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	recHTTP := httptest.NewRecorder()
	srv.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recHTTP, reqHTTP)

	if recHTTP.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("expected Content-Security-Policy header to be set")
	}
	if recHTTP.Header().Get("Permissions-Policy") == "" {
		t.Fatalf("expected Permissions-Policy header to be set")
	}
	if recHTTP.Header().Get("Strict-Transport-Security") != "" {
		t.Fatalf("did not expect HSTS header on plain HTTP request")
	}

	// HTTPS via reverse proxy (Render X-Forwarded-Proto: https) -> HSTS must be set
	reqHTTPS := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	reqHTTPS.Header.Set("X-Forwarded-Proto", "https")
	recHTTPS := httptest.NewRecorder()
	srv.withSecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})).ServeHTTP(recHTTPS, reqHTTPS)

	if recHTTPS.Header().Get("Strict-Transport-Security") == "" {
		t.Fatalf("expected Strict-Transport-Security header on HTTPS request")
	}
	if !isHTTPSRequest(reqHTTPS) {
		t.Fatalf("expected isHTTPSRequest to return true for X-Forwarded-Proto: https")
	}
}

func TestCleanAlertAmountExactAndSafe(t *testing.T) {
	if got := cleanAlertAmount("NaN", "1.00000000"); got != "1.00000000" {
		t.Fatalf("expected NaN fallback, got %q", got)
	}
	if got := cleanAlertAmount("Inf", "1.00000000"); got != "1.00000000" {
		t.Fatalf("expected Inf fallback, got %q", got)
	}
	if got := cleanAlertAmount("-10", "1.00000000"); got != "1.00000000" {
		t.Fatalf("expected negative fallback, got %q", got)
	}
	if got := cleanAlertAmount("29.4", "0.00000000"); got != "29.40000000" {
		t.Fatalf("expected exact 29.40000000, got %q", got)
	}
}

func TestFriendlyProviderSyncErrorDistinct(t *testing.T) {
	awsMsg := friendlyProviderSyncError("aws")
	cpMsg := friendlyProviderSyncError("cpanel")
	vcMsg := friendlyProviderSyncError("vercel")
	if awsMsg == cpMsg || cpMsg == vcMsg {
		t.Fatalf("expected provider-specific error messages, got aws=%q cpanel=%q vercel=%q", awsMsg, cpMsg, vcMsg)
	}
}

func TestContainsForbiddenSecretPatterns(t *testing.T) {
	badConfigs := []string{
		`{"account_id":"AKIAIOSFODNN7EXAMPLE"}`,
		`{"external_id":"xkeysib-1234567890abcdef-xyz"}`,
		`{"team_id":"ghp_1234567890abcdefghij123456"}`,
		`{"client_secret":"abc"}`,
		`{"note":"-----BEGIN RSA PRIVATE KEY-----"}`,
	}
	for _, cfg := range badConfigs {
		if !containsForbiddenSecret(cfg) {
			t.Fatalf("expected secret pattern in %q to be rejected", cfg)
		}
	}
	cleanCfg := `{"role_arn":"arn:aws:iam::123456789012:role/mic-billing-readonly","external_id":"mic-bisoye-2026","tag_key":"Site"}`
	if containsForbiddenSecret(cleanCfg) {
		t.Fatalf("expected clean AWS config to pass, got rejected")
	}
}

func TestUUIDValidationHelper(t *testing.T) {
	if !isValidUUID("123e4567-e89b-12d3-a456-426614174000") {
		t.Fatalf("expected valid UUID to pass")
	}
	for _, bad := range []string{"", "not-a-uuid", "1234", "123e4567-e89b-12d3-a456-42661417400Z"} {
		if isValidUUID(bad) {
			t.Fatalf("expected %q to fail UUID validation", bad)
		}
	}
}

func TestGlobalOTPSendCap(t *testing.T) {
	srv := New(nil, "")
	for i := 0; i < 60; i++ {
		if !srv.allowGlobalOTPSend() {
			t.Fatalf("expected OTP send #%d within hourly cap to be allowed", i+1)
		}
	}
	if srv.allowGlobalOTPSend() {
		t.Fatalf("expected 61st OTP send within 1 hour to be rate-limited")
	}
}
