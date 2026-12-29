package server

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/bisoye/mic/backend/internal/auth"
	"github.com/bisoye/mic/backend/internal/awsce"
	"github.com/bisoye/mic/backend/internal/billing"
	"github.com/bisoye/mic/backend/internal/providers"
)

type ctxKey string

const (
	userIDKey             ctxKey = "user_id"
	maxRateLimitEntries          = 10000
	loginFailMaxAttempts         = 5
	loginFailWindow              = 15 * time.Minute
)

type rateBucket struct {
	count   int
	resetAt time.Time
}

type Server struct {
	db                *sql.DB
	frontendOrigin    string
	allowedOrigins    map[string]bool
	allowLocalDevCORS bool
	trustProxy        bool
	adminEmails       map[string]bool
	pulseSalt         string
	mux               *http.ServeMux

	rlMu       sync.Mutex
	rlState    map[string]rateBucket
	loginFails map[string]rateBucket

	uptimeMu           sync.Mutex
	uptimeCache        map[string]*uptimeLiveEntry
	uptimeBootstrapped bool
}

func New(db *sql.DB, frontendOrigin string) *Server {
	allowedOrigins, allowLocal := parseAllowedOrigins(frontendOrigin)
	trustProxy := strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_PROXY")), "true") ||
		strings.TrimSpace(os.Getenv("RENDER")) != ""

	s := &Server{
		db:                db,
		frontendOrigin:    frontendOrigin,
		allowedOrigins:    allowedOrigins,
		allowLocalDevCORS: allowLocal,
		trustProxy:        trustProxy,
		adminEmails:       parseAdminEmails(),
		pulseSalt:         initPulseSalt(),
		mux:               http.NewServeMux(),
		rlState:           make(map[string]rateBucket),
		loginFails:        make(map[string]rateBucket),
		uptimeCache:       make(map[string]*uptimeLiveEntry),
	}
	s.registerRoutes()
	s.registerStaticSPA()
	return s
}

// StartMaintenance periodically evicts expired rate-limit entries (TB-1) and runs Neon-friendly website uptime checks (Ps-8).
func (s *Server) StartMaintenance(ctx context.Context) {
	go s.runUptimeTicker(ctx)

	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.evictExpiredRateBuckets(time.Now())
		}
	}
}

func (s *Server) evictExpiredRateBuckets(now time.Time) {
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	for k, b := range s.rlState {
		if now.After(b.resetAt) {
			delete(s.rlState, k)
		}
	}
	for k, b := range s.loginFails {
		if now.After(b.resetAt) {
			delete(s.loginFails, k)
		}
	}
}

func (s *Server) checkRateLimit(key string, limit int, window time.Duration) bool {
	now := time.Now()
	s.rlMu.Lock()
	defer s.rlMu.Unlock()

	b, ok := s.rlState[key]
	if !ok && len(s.rlState) >= maxRateLimitEntries {
		for k, existing := range s.rlState {
			if now.After(existing.resetAt) {
				delete(s.rlState, k)
			}
		}
		// Hard cap even under distributed flood so RAM stays bounded on 512 MB instances.
		if len(s.rlState) >= maxRateLimitEntries {
			for k := range s.rlState {
				delete(s.rlState, k)
				if len(s.rlState) < maxRateLimitEntries {
					break
				}
			}
		}
	}
	if !ok || now.After(b.resetAt) {
		b = rateBucket{count: 0, resetAt: now.Add(window)}
	}
	b.count++
	s.rlState[key] = b
	return b.count <= limit
}

func parseAllowedOrigins(raw string) (map[string]bool, bool) {
	origins := make(map[string]bool)
	allowLocal := false
	for _, part := range strings.Split(raw, ",") {
		norm, host, ok := normalizeOrigin(part)
		if !ok {
			continue
		}
		origins[norm] = true
		if host == "localhost" || host == "127.0.0.1" {
			allowLocal = true
		}
	}
	return origins, allowLocal
}

func normalizeOrigin(raw string) (normalized, hostname string, ok bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", false
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", "", false
	}
	return scheme + "://" + strings.ToLower(u.Host), host, true
}

func isPrivateOrLoopbackIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// clientIP resolves the real visitor IP behind trusted reverse proxies like Render or Cloudflare (SEC-3).
func (s *Server) clientIP(r *http.Request) string {
	remoteHost, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		remoteHost = strings.TrimSpace(r.RemoteAddr)
	}
	remoteIP := net.ParseIP(remoteHost)

	if s.trustProxy || isPrivateOrLoopbackIP(remoteIP) {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			if ip := net.ParseIP(cf); ip != nil {
				return ip.String()
			}
		}
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			var fallbackValid string
			// Scan right-to-left so client-spoofed leftmost entries cannot bypass rate limiting.
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				ip := net.ParseIP(cand)
				if ip == nil {
					continue
				}
				fallbackValid = ip.String()
				if !isPrivateOrLoopbackIP(ip) {
					return ip.String()
				}
			}
			if fallbackValid != "" {
				return fallbackValid
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if ip := net.ParseIP(xri); ip != nil {
				return ip.String()
			}
		}
	}

	if remoteIP != nil {
		return remoteIP.String()
	}
	if remoteHost == "" {
		return "unknown"
	}
	return remoteHost
}

func (s *Server) isLoginLocked(email string) bool {
	now := time.Now()
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	b, ok := s.loginFails[email]
	if !ok {
		return false
	}
	if now.After(b.resetAt) {
		delete(s.loginFails, email)
		return false
	}
	return b.count >= loginFailMaxAttempts
}

func (s *Server) recordLoginFailure(email string) {
	now := time.Now()
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	if _, exists := s.loginFails[email]; !exists && len(s.loginFails) >= maxRateLimitEntries {
		for k, existing := range s.loginFails {
			if now.After(existing.resetAt) {
				delete(s.loginFails, k)
			}
		}
		if len(s.loginFails) >= maxRateLimitEntries {
			for k := range s.loginFails {
				delete(s.loginFails, k)
				if len(s.loginFails) < maxRateLimitEntries {
					break
				}
			}
		}
	}
	b, ok := s.loginFails[email]
	if !ok || now.After(b.resetAt) {
		b = rateBucket{count: 0, resetAt: now.Add(loginFailWindow)}
	}
	b.count++
	s.loginFails[email] = b
}

func (s *Server) clearLoginFailures(email string) {
	s.rlMu.Lock()
	delete(s.loginFails, email)
	s.rlMu.Unlock()
}

func (s *Server) Handler() http.Handler {
	return s.withRecover(s.withSecurityHeaders(s.withCORS(s.withBodyLimit(s.mux))))
}

func (s *Server) withRecover(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("recovered panic on %s %s: %v", r.Method, r.URL.Path, rec)
				writeError(w, http.StatusInternalServerError, "Something went wrong. Please try again.")
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) registerRoutes() {
	s.mux.HandleFunc("GET /api/health", s.handleHealth)

	// Auth & Account lifecycle
	s.mux.HandleFunc("POST /api/auth/register", s.rateLimitAuth(s.handleRegister))
	s.mux.HandleFunc("POST /api/auth/register/verify", s.rateLimitAuth(s.handleVerifySignup))
	s.mux.HandleFunc("POST /api/auth/register/resend", s.rateLimitAuth(s.handleResendSignupCode))
	s.mux.HandleFunc("POST /api/auth/password/reset-request", s.rateLimitAuth(s.handleRequestPasswordReset))
	s.mux.HandleFunc("POST /api/auth/password/reset-confirm", s.rateLimitAuth(s.handleConfirmPasswordReset))
	s.mux.HandleFunc("POST /api/auth/login", s.rateLimitAuth(s.handleLogin))
	s.mux.HandleFunc("POST /api/auth/logout", s.requireUser(s.handleLogout))
	s.mux.HandleFunc("GET /api/auth/me", s.requireUser(s.handleMe))
	s.mux.HandleFunc("PATCH /api/auth/account", s.requireUser(s.handleUpdateAccount))
	s.mux.HandleFunc("POST /api/auth/password", s.requireUser(s.handleChangePassword))
	s.mux.HandleFunc("DELETE /api/auth/account", s.requireUser(s.handleDeleteAccount))

	// Phase 1: Sites + cloud tag mapping
	s.mux.HandleFunc("GET /api/sites", s.requireUser(s.handleListSites))
	s.mux.HandleFunc("POST /api/sites", s.requireUser(s.handleCreateSite))
	s.mux.HandleFunc("DELETE /api/sites/{id}", s.requireUser(s.handleDeleteSite))

	// Phase 1: Read-only cloud integrations + Cost Explorer sync
	s.mux.HandleFunc("GET /api/integrations", s.requireUser(s.handleListIntegrations))
	s.mux.HandleFunc("POST /api/integrations/{provider}", s.requireUser(s.handleCreateIntegration))
	s.mux.HandleFunc("POST /api/integrations/{id}/sync", s.requireUser(s.handleSyncIntegration))
	s.mux.HandleFunc("DELETE /api/integrations/{id}", s.requireUser(s.handleDeleteIntegration))

	// Phase 1: Current totals + Daily cost ledger
	s.mux.HandleFunc("GET /api/costs/current", s.requireUser(s.handleCurrentCosts))
	s.mux.HandleFunc("GET /api/costs/daily", s.requireUser(s.handleDailyCosts))

	// Phase 2: Per-site API keys, idempotent event metering, and hourly/daily/monthly rollups
	s.mux.HandleFunc("GET /api/keys", s.requireUser(s.handleListAPIKeys))
	s.mux.HandleFunc("POST /api/sites/{id}/keys", s.requireUser(s.handleCreateAPIKey))
	s.mux.HandleFunc("DELETE /api/keys/{id}", s.requireUser(s.handleRevokeAPIKey))
	s.mux.HandleFunc("POST /api/events", s.requireSiteKey(s.handleIngestEvent))
	s.mux.HandleFunc("POST /api/events/batch", s.requireSiteKey(s.handleIngestBatch))
	s.mux.HandleFunc("GET /api/usage", s.requireUser(s.handleGetUsage))
	s.mux.HandleFunc("POST /api/usage/rollup", s.requireUser(s.handleTriggerRollup))

	// Phase 3: Optional rates, customers, proportional cost split, period totals, and 90-day retention
	s.mux.HandleFunc("GET /api/rates", s.requireUser(s.handleListRates))
	s.mux.HandleFunc("POST /api/rates", s.requireUser(s.handleCreateRate))
	s.mux.HandleFunc("GET /api/customers", s.requireUser(s.handleListCustomers))
	s.mux.HandleFunc("POST /api/customers", s.requireUser(s.handleCreateCustomer))
	s.mux.HandleFunc("DELETE /api/customers/{id}", s.requireUser(s.handleDeleteCustomer))
	s.mux.HandleFunc("GET /api/costs/history", s.requireUser(s.handleCostHistory))
	s.mux.HandleFunc("POST /api/costs/recompute", s.requireUser(s.handleRecomputeTotals))
	s.mux.HandleFunc("POST /api/costs/finalize", s.requireUser(s.handleFinalizePeriod))
	s.mux.HandleFunc("POST /api/retention/run", s.requireUser(s.handleRunRetention))

	// Phase 4: Cross-Check (provider billed cloud_costs vs. app metered usage_rollups)
	s.mux.HandleFunc("GET /api/crosscheck", s.requireUser(s.handleGetCrossCheck))
	s.mux.HandleFunc("GET /api/crosscheck/rules", s.requireUser(s.handleListCrossCheckRules))
	s.mux.HandleFunc("POST /api/crosscheck/rules", s.requireUser(s.handleCreateCrossCheckRule))
	s.mux.HandleFunc("DELETE /api/crosscheck/rules/{id}", s.requireUser(s.handleDeleteCrossCheckRule))

	// Phase 5: Multi-provider snapshots, ranking, and signed provider budget-alert webhooks
	s.mux.HandleFunc("GET /api/costs/ranking", s.requireUser(s.handleCostRanking))
	s.mux.HandleFunc("POST /api/costs/snapshots", s.requireUser(s.handleCaptureSnapshots))
	s.mux.HandleFunc("GET /api/alerts", s.requireUser(s.handleListBudgetAlerts))
	s.mux.HandleFunc("POST /api/alerts/{id}/ack", s.requireUser(s.handleAckBudgetAlert))
	s.mux.HandleFunc("GET /api/alerts/webhooks", s.requireUser(s.handleListWebhookEndpoints))
	s.mux.HandleFunc("POST /api/alerts/webhooks", s.requireUser(s.handleCreateWebhookEndpoint))
	s.mux.HandleFunc("DELETE /api/alerts/webhooks/{id}", s.requireUser(s.handleRevokeWebhookEndpoint))
	s.mux.HandleFunc("POST /api/alerts/test", s.requireUser(s.handleSendTestAlert))
	s.mux.HandleFunc("POST /api/webhooks/budget-alerts", s.handleInboundBudgetAlertWebhook)

	// Ps6 #1: Owner Admin Console (guarded by MIC_ADMIN_EMAILS)
	s.mux.HandleFunc("GET /api/admin/overview", s.requireAdmin(s.handleAdminOverview))
	s.mux.HandleFunc("POST /api/admin/users/{id}/suspend", s.requireAdmin(s.handleAdminSuspendUser))
	s.mux.HandleFunc("POST /api/admin/users/{id}/unsuspend", s.requireAdmin(s.handleAdminUnsuspendUser))
	s.mux.HandleFunc("POST /api/admin/users/{id}/plan", s.requireAdmin(s.handleAdminSetUserPlan))
	s.mux.HandleFunc("DELETE /api/admin/users/{id}", s.requireAdmin(s.handleAdminDeleteUser))
	s.mux.HandleFunc("POST /api/admin/otp/unlock", s.requireAdmin(s.handleAdminUnlockOTP))
	s.mux.HandleFunc("GET /api/admin/migrations", s.requireAdmin(s.handleAdminListMigrationThreads))
	s.mux.HandleFunc("GET /api/admin/migrations/{id}", s.requireAdmin(s.handleAdminGetMigrationThread))
	s.mux.HandleFunc("POST /api/admin/migrations/{id}/messages", s.requireAdmin(s.handleAdminPostMigrationMessage))
	s.mux.HandleFunc("PATCH /api/admin/migrations/{id}", s.requireAdmin(s.handleAdminUpdateMigrationThread))
	s.mux.HandleFunc("DELETE /api/admin/migrations/{id}/vault", s.requireAdmin(s.handleAdminWipeMigrationVault))

	// Ps6 #2: Live Active Visitors & Cost-per-Visitor (pulse.js)
	s.mux.HandleFunc("GET /pulse.js", s.handlePulseScript)
	s.mux.HandleFunc("POST /api/pulse", s.handlePulseBeacon)
	s.mux.HandleFunc("GET /api/visitors", s.requireUser(s.handleGetVisitors))
	s.mux.HandleFunc("POST /api/visitors/test", s.requireUser(s.handleTestVisitorPing))

	// Ps6 #3, #4, #5, #7 & #8: Savings, Waste Detector, Trend Graphs, Ledger Assistant & Website Uptime/SSL Monitor
	s.mux.HandleFunc("GET /api/savings", s.requireUser(s.handleGetSavings))
	s.mux.HandleFunc("GET /api/waste", s.requireUser(s.handleGetWaste))
	s.mux.HandleFunc("GET /api/trends", s.requireUser(s.handleGetTrends))
	s.mux.HandleFunc("POST /api/assistant/ask", s.requireUser(s.handleAssistantAsk))
	s.mux.HandleFunc("GET /api/uptime", s.requireUser(s.handleGetUptime))
	s.mux.HandleFunc("POST /api/uptime", s.requireUser(s.handleCreateUptimeMonitor))
	s.mux.HandleFunc("POST /api/uptime/{id}/check", s.requireUser(s.handleCheckUptimeMonitorNow))
	s.mux.HandleFunc("PATCH /api/uptime/{id}", s.requireUser(s.handleUpdateUptimeMonitor))
	s.mux.HandleFunc("DELETE /api/uptime/{id}", s.requireUser(s.handleDeleteUptimeMonitor))

	// Ps6 #9 (Ps-9): Private 1-on-1 Zero-Downtime Migration & Server Help Chat
	s.mux.HandleFunc("GET /api/migrations", s.requireUser(s.handleListMigrationThreads))
	s.mux.HandleFunc("POST /api/migrations", s.requireUser(s.handleCreateMigrationThread))
	s.mux.HandleFunc("GET /api/migrations/{id}", s.requireUser(s.handleGetMigrationThread))
	s.mux.HandleFunc("POST /api/migrations/{id}/messages", s.requireUser(s.handlePostMigrationUserMessage))
	s.mux.HandleFunc("PUT /api/migrations/{id}/vault", s.requireUser(s.handlePutMigrationUserVault))
	s.mux.HandleFunc("DELETE /api/migrations/{id}/vault", s.requireUser(s.handleWipeMigrationUserVault))

	// AI-7, AI-8 & AI-9: Multi-Currency FX, Proactive Spike/Digest Alerts & Freemium Plan Engine + Signed Payment Webhooks
	s.mux.HandleFunc("GET /api/currency/rates", s.handleCurrencyRates)
	s.mux.HandleFunc("GET /api/billing/plan", s.requireUser(s.handleGetBillingPlan))
	s.mux.HandleFunc("POST /api/webhooks/paystack", s.handlePaystackWebhook)
	s.mux.HandleFunc("POST /api/webhooks/lemonsqueezy", s.handleLemonSqueezyWebhook)
	s.mux.HandleFunc("GET /api/alerts/channels", s.requireUser(s.handleListAlertChannels))
	s.mux.HandleFunc("POST /api/alerts/channels", s.requireUser(s.handleCreateAlertChannel))
	s.mux.HandleFunc("PATCH /api/alerts/channels/{id}", s.requireUser(s.handleUpdateAlertChannel))
	s.mux.HandleFunc("DELETE /api/alerts/channels/{id}", s.requireUser(s.handleDeleteAlertChannel))
	s.mux.HandleFunc("POST /api/alerts/channels/{id}/test", s.requireUser(s.handleTestAlertChannel))
	s.mux.HandleFunc("POST /api/alerts/channels/evaluate", s.requireUser(s.handleEvaluateAlertChannels))
}

func (s *Server) withBodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MB max body
		next.ServeHTTP(w, r)
	})
}

func (s *Server) rateLimitAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := s.clientIP(r)
		if !s.checkRateLimit("auth:"+ip, 25, 1*time.Minute) {
			writeError(w, http.StatusTooManyRequests, "Too many attempts. Please wait a minute and try again.")
			return
		}
		next(w, r)
	}
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Ps6 #2: Public anonymous visitor beacon must accept cross-origin POSTs from embedded sites (never credentials).
		if r.URL.Path == "/api/pulse" {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin != "" {
			if norm, host, ok := normalizeOrigin(origin); ok {
				allowed := s.allowedOrigins[norm] ||
					(s.allowLocalDevCORS && strings.HasPrefix(norm, "http://") && (host == "localhost" || host == "127.0.0.1"))
				if allowed {
					w.Header().Set("Access-Control-Allow-Origin", norm)
					w.Header().Set("Access-Control-Allow-Credentials", "true")
					w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key, X-MIC-Webhook-Token, X-MIC-Signature")
					w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
				}
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) requireUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rawToken := extractBearerOrCookie(r)
		if rawToken == "" {
			writeError(w, http.StatusUnauthorized, "authentication required")
			return
		}
		tokenHash := auth.HashToken(rawToken)
		var userID string
		err := s.db.QueryRowContext(r.Context(), `
			SELECT sess.user_id
			FROM sessions sess
			JOIN users u ON u.id = sess.user_id
			WHERE sess.token_hash = $1
			  AND sess.expires_at > now()
			  AND u.suspended_at IS NULL
		`, tokenHash).Scan(&userID)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid or expired session")
			return
		}
		ctx := context.WithValue(r.Context(), userIDKey, userID)
		next(w, r.WithContext(ctx))
	}
}

func currentUserID(r *http.Request) string {
	v, _ := r.Context().Value(userIDKey).(string)
	return v
}

func extractBearerOrCookie(r *http.Request) string {
	hdr := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(hdr), "bearer ") {
		return strings.TrimSpace(hdr[7:])
	}
	if c, err := r.Cookie("mic_session"); err == nil {
		return strings.TrimSpace(c.Value)
	}
	return ""
}

func isValidUUID(s string) bool {
	return phase5UUIDRe.MatchString(strings.TrimSpace(s))
}

func (s *Server) allowGlobalOTPSend() bool {
	return s.checkRateLimit("otp:global:hour", 60, 1*time.Hour) &&
		s.checkRateLimit("otp:global:day", 250, 24*time.Hour)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if err := s.db.PingContext(r.Context()); err != nil {
		writeError(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status":      "ok",
		"service":     "mic-api",
		"version":     "v4-phase6",
		"telemetry":   false,
		"self_hosted": true,
	})
}

// --- Auth & Account Lifecycle ---

type authRequest struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	Name     string `json:"name"`
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req authRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	name := strings.TrimSpace(req.Name)
	if len(name) > 120 {
		name = name[:120]
	}

	parts := strings.Split(email, "@")
	if len(parts) != 2 || parts[0] == "" || !strings.Contains(parts[1], ".") {
		writeError(w, http.StatusBadRequest, "Enter a valid email address")
		return
	}
	if auth.IsDisposableEmail(email) {
		writeError(w, http.StatusBadRequest, "Disposable emails aren't allowed")
		return
	}
	if len(req.Password) < 8 {
		writeError(w, http.StatusBadRequest, "Password must be at least 8 characters")
		return
	}

	var exists bool
	if err := s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM users WHERE email = $1)`, email).Scan(&exists); err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to process registration right now")
		return
	}
	if exists {
		writeError(w, http.StatusConflict, "An account with this email already exists")
		return
	}

	pwHash, err := auth.HashPassword(req.Password)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to hash password")
		return
	}

	s.issueSignupOTP(w, r, email, name, pwHash, false)
}

func (s *Server) handleResendSignupCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" {
		writeError(w, http.StatusBadRequest, "Email address is required")
		return
	}

	var exists bool
	if err := s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM users WHERE email = $1)`, email).Scan(&exists); err == nil && exists {
		writeError(w, http.StatusConflict, "An account with this email already exists")
		return
	}

	s.issueSignupOTP(w, r, email, "", "", true)
}

func (s *Server) issueSignupOTP(w http.ResponseWriter, r *http.Request, email, name, pwHash string, isResend bool) {
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to start verification")
		return
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	var prevName, prevPwHash string
	var reqCount int
	var windowStart, lastSentAt time.Time

	err = tx.QueryRowContext(r.Context(), `
		SELECT name, password_hash, request_count, window_start, last_sent_at
		FROM signup_verifications
		WHERE email = $1
		FOR UPDATE
	`, email).Scan(&prevName, &prevPwHash, &reqCount, &windowStart, &lastSentAt)

	if errors.Is(err, sql.ErrNoRows) {
		if isResend {
			writeError(w, http.StatusBadRequest, "No pending signup found for this email. Please sign up again.")
			return
		}
		windowStart = now
		reqCount = 1
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to check verification status")
		return
	} else {
		if isResend {
			name = prevName
			pwHash = prevPwHash
		}
		if now.Sub(windowStart) < auth.OTPRequestWindow {
			if reqCount >= auth.OTPMaxRequests {
				waitMin := int((auth.OTPRequestWindow - now.Sub(windowStart)).Minutes()) + 1
				if waitMin < 1 {
					waitMin = 1
				}
				writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Verification code limit reached (%d requests). Try again in %d minute(s).", auth.OTPMaxRequests, waitMin))
				return
			}
			if now.Sub(lastSentAt) < auth.OTPResendCooldown {
				waitSec := int((auth.OTPResendCooldown - now.Sub(lastSentAt)).Seconds()) + 1
				if waitSec < 1 {
					waitSec = 1
				}
				writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Please wait %ds before requesting another code.", waitSec))
				return
			}
			reqCount++
		} else {
			windowStart = now
			reqCount = 1
		}
	}

	code, codeHash, err := auth.NewOTPCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to generate verification code")
		return
	}
	expiresAt := now.Add(auth.OTPTTL)

	_, err = tx.ExecContext(r.Context(), `
		INSERT INTO signup_verifications
			(email, name, password_hash, code_hash, expires_at, request_count, window_start, verify_attempts, last_sent_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 0, $8)
		ON CONFLICT (email) DO UPDATE SET
			name            = EXCLUDED.name,
			password_hash   = EXCLUDED.password_hash,
			code_hash       = EXCLUDED.code_hash,
			expires_at      = EXCLUDED.expires_at,
			request_count   = EXCLUDED.request_count,
			window_start    = EXCLUDED.window_start,
			verify_attempts = 0,
			last_sent_at    = EXCLUDED.last_sent_at
	`, email, name, pwHash, codeHash, expiresAt, reqCount, windowStart, now)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to save verification code")
		return
	}

	if !s.allowGlobalOTPSend() {
		writeError(w, http.StatusTooManyRequests, "Verification email service is temporarily busy. Please try again shortly.")
		return
	}

	delivered, err := auth.SendVerificationEmail(email, name, code)
	if err != nil {
		log.Printf("SMTP send verification email error for %s: %v", email, err)
		writeError(w, http.StatusBadGateway, "Unable to send verification email right now. Please check mail settings or try again.")
		return
	}

	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to finalize verification request")
		return
	}

	deliveryMode := "local_log"
	if delivered {
		deliveryMode = "smtp"
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"verification_required": true,
		"email":                 email,
		"expires_in_seconds":    int(auth.OTPTTL.Seconds()),
		"cooldown_seconds":      int(auth.OTPResendCooldown.Seconds()),
		"requests_used":         reqCount,
		"requests_remaining":    auth.OTPMaxRequests - reqCount,
		"max_requests":          auth.OTPMaxRequests,
		"delivery":              deliveryMode,
	})
}

func (s *Server) handleVerifySignup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
		Code  string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	code := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(req.Code, " ", ""), "-", ""))
	if email == "" || len(code) != 6 {
		writeError(w, http.StatusBadRequest, "Enter the 6-digit verification code")
		return
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			writeError(w, http.StatusBadRequest, "Verification code must contain 6 digits")
			return
		}
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to verify code right now")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var name, pwHash, codeHash string
	var expiresAt time.Time
	var attempts int
	err = tx.QueryRowContext(r.Context(), `
		SELECT name, password_hash, code_hash, expires_at, verify_attempts
		FROM signup_verifications
		WHERE email = $1
		FOR UPDATE
	`, email).Scan(&name, &pwHash, &codeHash, &expiresAt, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusBadRequest, "No pending verification found for this email. Please sign up again.")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to read verification record")
		return
	}

	now := time.Now().UTC()
	if now.After(expiresAt) {
		writeError(w, http.StatusGone, "Verification code expired (3-minute limit). Request a new code.")
		return
	}
	if attempts >= auth.OTPMaxVerifyAttempts {
		writeError(w, http.StatusTooManyRequests, "Too many incorrect attempts. Request a new verification code.")
		return
	}

	if subtle.ConstantTimeCompare([]byte(auth.HashToken(code)), []byte(codeHash)) != 1 {
		attempts++
		_, _ = tx.ExecContext(r.Context(), `UPDATE signup_verifications SET verify_attempts = $2 WHERE email = $1`, email, attempts)
		_ = tx.Commit()
		left := auth.OTPMaxVerifyAttempts - attempts
		if left <= 0 {
			writeError(w, http.StatusTooManyRequests, "Too many incorrect attempts. Request a new verification code.")
			return
		}
		writeError(w, http.StatusBadRequest, fmt.Sprintf("Incorrect verification code (%d attempt(s) remaining).", left))
		return
	}

	var userID string
	var createdAt time.Time
	err = tx.QueryRowContext(r.Context(), `
		INSERT INTO users (email, password_hash, name)
		VALUES ($1, $2, $3)
		RETURNING id, created_at
	`, email, pwHash, name).Scan(&userID, &createdAt)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			_, _ = tx.ExecContext(r.Context(), `DELETE FROM signup_verifications WHERE email = $1`, email)
			_ = tx.Commit()
			writeError(w, http.StatusConflict, "An account with this email already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to create account")
		return
	}

	if _, err := tx.ExecContext(r.Context(), `DELETE FROM signup_verifications WHERE email = $1`, email); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to finalize account verification")
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to commit account creation")
		return
	}

	s.issueSessionResponse(w, r, userID, email, name, 90, createdAt, http.StatusCreated)
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req authRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email != "" && s.isLoginLocked(email) {
		writeError(w, http.StatusTooManyRequests, "Too many failed login attempts for this account. Please wait 15 minutes and try again.")
		return
	}

	var userID, pwHash, name string
	var retentionDays int
	var createdAt time.Time
	var suspendedAt sql.NullTime
	err := s.db.QueryRowContext(r.Context(), `
		SELECT id, password_hash, name, raw_retention_days, created_at, suspended_at
		FROM users
		WHERE email = $1
	`, email).Scan(&userID, &pwHash, &name, &retentionDays, &createdAt, &suspendedAt)
	if errors.Is(err, sql.ErrNoRows) || err != nil || !auth.CheckPassword(pwHash, req.Password) {
		if email != "" {
			s.recordLoginFailure(email)
		}
		writeError(w, http.StatusUnauthorized, "Invalid email or password")
		return
	}
	if suspendedAt.Valid {
		writeError(w, http.StatusForbidden, "This account has been suspended. Contact the administrator for assistance.")
		return
	}
	if email != "" {
		s.clearLoginFailures(email)
	}

	s.issueSessionResponse(w, r, userID, email, name, retentionDays, createdAt, http.StatusOK)
}

func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

// POST /api/auth/password/reset-request — Sends a 3-minute 6-digit reset OTP via Brevo/Resend/SMTP (UI-4).
// Always returns 202 Accepted for valid email syntax so account existence cannot be enumerated.
func (s *Server) handleRequestPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	parts := strings.Split(email, "@")
	if len(parts) != 2 || parts[0] == "" || !strings.Contains(parts[1], ".") {
		writeError(w, http.StatusBadRequest, "Enter a valid email address")
		return
	}

	var name string
	err := s.db.QueryRowContext(r.Context(), `SELECT name FROM users WHERE email = $1`, email).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, http.StatusAccepted, map[string]any{
			"reset_sent":         true,
			"email":              email,
			"expires_in_seconds": int(auth.OTPTTL.Seconds()),
			"cooldown_seconds":   int(auth.OTPResendCooldown.Seconds()),
		})
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to start password recovery right now")
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to start password recovery")
		return
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	var reqCount int
	var windowStart, lastSentAt time.Time
	err = tx.QueryRowContext(r.Context(), `
		SELECT request_count, window_start, last_sent_at
		FROM password_resets
		WHERE email = $1
		FOR UPDATE
	`, email).Scan(&reqCount, &windowStart, &lastSentAt)

	if errors.Is(err, sql.ErrNoRows) {
		windowStart = now
		reqCount = 1
	} else if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to check reset status")
		return
	} else if now.Sub(windowStart) < auth.OTPRequestWindow {
		if reqCount >= auth.OTPMaxRequests {
			waitMin := int((auth.OTPRequestWindow - now.Sub(windowStart)).Minutes()) + 1
			if waitMin < 1 {
				waitMin = 1
			}
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Reset code limit reached (%d requests). Try again in %d minute(s).", auth.OTPMaxRequests, waitMin))
			return
		}
		if now.Sub(lastSentAt) < auth.OTPResendCooldown {
			waitSec := int((auth.OTPResendCooldown - now.Sub(lastSentAt)).Seconds()) + 1
			if waitSec < 1 {
				waitSec = 1
			}
			writeError(w, http.StatusTooManyRequests, fmt.Sprintf("Please wait %ds before requesting another reset code.", waitSec))
			return
		}
		reqCount++
	} else {
		windowStart = now
		reqCount = 1
	}

	code, codeHash, err := auth.NewOTPCode()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to generate reset code")
		return
	}
	expiresAt := now.Add(auth.OTPTTL)

	_, err = tx.ExecContext(r.Context(), `
		INSERT INTO password_resets
			(email, code_hash, expires_at, request_count, window_start, verify_attempts, last_sent_at)
		VALUES ($1, $2, $3, $4, $5, 0, $6)
		ON CONFLICT (email) DO UPDATE SET
			code_hash       = EXCLUDED.code_hash,
			expires_at      = EXCLUDED.expires_at,
			request_count   = EXCLUDED.request_count,
			window_start    = EXCLUDED.window_start,
			verify_attempts = 0,
			last_sent_at    = EXCLUDED.last_sent_at
	`, email, codeHash, expiresAt, reqCount, windowStart, now)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to save reset code")
		return
	}

	if !s.allowGlobalOTPSend() {
		writeError(w, http.StatusTooManyRequests, "Password reset email service is temporarily busy. Please try again shortly.")
		return
	}

	delivered, err := auth.SendPasswordResetEmail(email, name, code)
	if err != nil {
		log.Printf("password reset email error for %s: %v", email, err)
		writeError(w, http.StatusBadGateway, "Unable to send password reset email right now. Please try again.")
		return
	}

	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to finalize password reset request")
		return
	}

	deliveryMode := "local_log"
	if delivered {
		deliveryMode = "smtp"
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"reset_sent":         true,
		"email":              email,
		"expires_in_seconds": int(auth.OTPTTL.Seconds()),
		"cooldown_seconds":   int(auth.OTPResendCooldown.Seconds()),
		"requests_remaining": auth.OTPMaxRequests - reqCount,
		"max_requests":       auth.OTPMaxRequests,
		"delivery":           deliveryMode,
	})
}

// POST /api/auth/password/reset-confirm — Verifies the 6-digit OTP, updates the password, and revokes all active sessions.
func (s *Server) handleConfirmPasswordReset(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email       string `json:"email"`
		Code        string `json:"code"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	code := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(req.Code, " ", ""), "-", ""))
	if email == "" || len(code) != 6 {
		writeError(w, http.StatusBadRequest, "Enter the 6-digit reset code")
		return
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			writeError(w, http.StatusBadRequest, "Reset code must contain 6 digits")
			return
		}
	}
	if len(req.NewPassword) < 8 {
		writeError(w, http.StatusBadRequest, "New password must be at least 8 characters")
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to verify reset code right now")
		return
	}
	defer func() { _ = tx.Rollback() }()

	var codeHash string
	var expiresAt time.Time
	var attempts int
	err = tx.QueryRowContext(r.Context(), `
		SELECT code_hash, expires_at, verify_attempts
		FROM password_resets
		WHERE email = $1
		FOR UPDATE
	`, email).Scan(&codeHash, &expiresAt, &attempts)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusBadRequest, "No active reset code found for this email. Request a new code.")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to verify reset code")
		return
	}

	if time.Now().UTC().After(expiresAt) {
		writeError(w, http.StatusGone, "Reset code expired (3-minute limit). Request a new code.")
		return
	}
	if attempts >= auth.OTPMaxVerifyAttempts {
		writeError(w, http.StatusTooManyRequests, "Too many incorrect attempts. Request a new reset code.")
		return
	}

	if subtle.ConstantTimeCompare([]byte(auth.HashToken(code)), []byte(codeHash)) != 1 {
		attempts++
		_, _ = tx.ExecContext(r.Context(), `UPDATE password_resets SET verify_attempts = $2 WHERE email = $1`, email, attempts)
		_ = tx.Commit()
		left := auth.OTPMaxVerifyAttempts - attempts
		if left <= 0 {
			writeError(w, http.StatusTooManyRequests, "Too many incorrect attempts. Request a new reset code.")
			return
		}
		writeError(w, http.StatusBadRequest, fmt.Sprintf("Incorrect reset code (%d attempt(s) remaining).", left))
		return
	}

	newHash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to hash new password")
		return
	}

	var userID string
	if err := tx.QueryRowContext(r.Context(), `
		UPDATE users SET password_hash = $2 WHERE email = $1 RETURNING id
	`, email, newHash).Scan(&userID); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update password")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM sessions WHERE user_id = $1`, userID); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to revoke existing sessions")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM password_resets WHERE email = $1`, email); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to finalize password reset")
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to commit password reset")
		return
	}

	s.clearLoginFailures(email)
	writeJSON(w, http.StatusOK, map[string]string{"status": "password_reset"})
}

func (s *Server) issueSessionResponse(
	w http.ResponseWriter,
	r *http.Request,
	userID, email, name string,
	retentionDays int,
	createdAt time.Time,
	statusCode int,
) {
	rawToken, tokenHash, err := auth.NewSessionToken()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to create session")
		return
	}
	expiresAt := time.Now().UTC().Add(30 * 24 * time.Hour)
	if _, err := s.db.ExecContext(r.Context(), `
		INSERT INTO sessions (token_hash, user_id, expires_at)
		VALUES ($1, $2, $3)
	`, tokenHash, userID, expiresAt); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to persist session")
		return
	}

	http.SetCookie(w, &http.Cookie{
		Name:     "mic_session",
		Value:    rawToken,
		Path:     "/",
		Expires:  expiresAt,
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
	})

	var plan, displayCurr string
	var customFX sql.NullString
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT COALESCE(plan, 'free'), COALESCE(display_currency, 'USD'), custom_fx_rate::text
		FROM users WHERE id = $1
	`, userID).Scan(&plan, &displayCurr, &customFX)
	storedPlan, effPlan, limits := s.resolveEffectivePlan(plan, email)
	if displayCurr == "" {
		displayCurr = "USD"
	}

	writeJSON(w, statusCode, map[string]any{
		"user": map[string]any{
			"id":                 userID,
			"email":              email,
			"name":               name,
			"raw_retention_days": retentionDays,
			"is_admin":           s.isAdminEmail(email),
			"plan":               storedPlan,
			"effective_plan":     effPlan,
			"plan_limits":        limits,
			"display_currency":   displayCurr,
			"custom_fx_rate":     customFX.String,
			"effective_fx_rate":  effectiveFXRate(displayCurr, customFX.String),
			"created_at":         createdAt,
		},
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	rawToken := extractBearerOrCookie(r)
	if rawToken != "" {
		_, _ = s.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE token_hash = $1`, auth.HashToken(rawToken))
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "mic_session",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var email, name, plan, displayCurr string
	var customFX sql.NullString
	var retentionDays int
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		SELECT email, name, raw_retention_days, COALESCE(plan, 'free'),
		       COALESCE(display_currency, 'USD'), custom_fx_rate::text, created_at
		FROM users
		WHERE id = $1
	`, userID).Scan(&email, &name, &retentionDays, &plan, &displayCurr, &customFX, &createdAt)
	if err != nil {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}
	storedPlan, effPlan, limits := s.resolveEffectivePlan(plan, email)
	writeJSON(w, http.StatusOK, map[string]any{
		"id":                 userID,
		"email":              email,
		"name":               name,
		"raw_retention_days": retentionDays,
		"is_admin":           s.isAdminEmail(email),
		"plan":               storedPlan,
		"effective_plan":     effPlan,
		"plan_limits":        limits,
		"display_currency":   displayCurr,
		"custom_fx_rate":     customFX.String,
		"effective_fx_rate":  effectiveFXRate(displayCurr, customFX.String),
		"created_at":         createdAt,
	})
}

func (s *Server) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req struct {
		Name             *string `json:"name"`
		RawRetentionDays *int    `json:"raw_retention_days"`
		DisplayCurrency  *string `json:"display_currency"`
		CustomFXRate     *string `json:"custom_fx_rate"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	var curEmail, curName, curPlan, curCurr string
	var curFX sql.NullString
	var curDays int
	var createdAt time.Time
	if err := s.db.QueryRowContext(r.Context(), `
		SELECT email, name, raw_retention_days, COALESCE(plan, 'free'),
		       COALESCE(display_currency, 'USD'), custom_fx_rate::text, created_at
		FROM users WHERE id = $1
	`, userID).Scan(&curEmail, &curName, &curDays, &curPlan, &curCurr, &curFX, &createdAt); err != nil {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}

	storedPlan, effPlan, limits := s.resolveEffectivePlan(curPlan, curEmail)

	name := curName
	if req.Name != nil {
		name = strings.TrimSpace(*req.Name)
		if len(name) > 120 {
			name = name[:120]
		}
	}
	days := curDays
	if req.RawRetentionDays != nil {
		days = *req.RawRetentionDays
		if days <= 0 {
			days = 90
		}
		if days < 7 || days > 3650 {
			writeError(w, http.StatusBadRequest, "Raw retention days must be between 7 and 3650")
			return
		}
	}

	displayCurr := curCurr
	if req.DisplayCurrency != nil {
		info, ok := normalizeCurrencyCode(*req.DisplayCurrency)
		if !ok {
			writeError(w, http.StatusBadRequest, "Unsupported display currency")
			return
		}
		displayCurr = info.Code
	}

	var nextFX sql.NullString = curFX
	if req.CustomFXRate != nil {
		rawFX := strings.TrimSpace(*req.CustomFXRate)
		if rawFX == "" {
			nextFX = sql.NullString{Valid: false}
		} else {
			if !limits.CustomFXEnabled {
				writeError(w, http.StatusPaymentRequired, "Custom bank/card FX rates are available on the Pro plan. Switch to reference FX or upgrade on Billing & Plans.")
				return
			}
			cleanFX, ok := validateCustomFXRate(rawFX)
			if !ok {
				writeError(w, http.StatusBadRequest, "Custom FX rate must be a positive number (up to 1,000,000)")
				return
			}
			nextFX = sql.NullString{String: cleanFX, Valid: true}
		}
	}
	if displayCurr == "USD" {
		nextFX = sql.NullString{Valid: false}
	}

	var dbFX any
	if nextFX.Valid {
		dbFX = nextFX.String
	}

	_, err := s.db.ExecContext(r.Context(), `
		UPDATE users
		SET name = $2,
		    raw_retention_days = $3,
		    display_currency = $4,
		    custom_fx_rate = $5::numeric(20,8)
		WHERE id = $1
	`, userID, name, days, displayCurr, dbFX)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update account settings")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":                 userID,
		"email":              curEmail,
		"name":               name,
		"raw_retention_days": days,
		"is_admin":           s.isAdminEmail(curEmail),
		"plan":               storedPlan,
		"effective_plan":     effPlan,
		"plan_limits":        limits,
		"display_currency":   displayCurr,
		"custom_fx_rate":     nextFX.String,
		"effective_fx_rate":  effectiveFXRate(displayCurr, nextFX.String),
		"created_at":         createdAt,
	})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if len(req.NewPassword) < 8 {
		writeError(w, http.StatusBadRequest, "New password must be at least 8 characters")
		return
	}

	var currentHash string
	if err := s.db.QueryRowContext(r.Context(), `SELECT password_hash FROM users WHERE id = $1`, userID).Scan(&currentHash); err != nil {
		writeError(w, http.StatusNotFound, "Account not found")
		return
	}
	if !auth.CheckPassword(currentHash, req.CurrentPassword) {
		writeError(w, http.StatusUnauthorized, "Current password is incorrect")
		return
	}

	newHash, err := auth.HashPassword(req.NewPassword)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to hash password")
		return
	}

	// Update password and revoke all other sessions atomically (SEC-6)
	rawToken := extractBearerOrCookie(r)
	keepHash := auth.HashToken(rawToken)
	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update password")
		return
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(r.Context(), `UPDATE users SET password_hash = $2 WHERE id = $1`, userID, newHash); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save new password")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM sessions WHERE user_id = $1 AND token_hash != $2`, userID, keepHash); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to revoke other sessions")
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to commit password update")
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"status": "password_updated"})
}

func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	if _, err := s.db.ExecContext(r.Context(), `DELETE FROM users WHERE id = $1`, userID); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete account")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     "mic_session",
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "account_deleted"})
}

// --- Sites Handlers (Rule 6: Per-site cloud cost maps via cloud_tag_key + cloud_tag_value) ---

type sitePayload struct {
	Name          string `json:"name"`
	CloudTagKey   string `json:"cloud_tag_key"`
	CloudTagValue string `json:"cloud_tag_value"`
}

func (s *Server) handleListSites(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, name, cloud_tag_key, cloud_tag_value, pulse_token, created_at
		FROM sites
		WHERE user_id = $1
		ORDER BY created_at ASC
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load sites")
		return
	}
	defer rows.Close()

	sites := make([]map[string]any, 0)
	for rows.Next() {
		var id, name, tagKey, tagVal, pulseToken string
		var createdAt time.Time
		if err := rows.Scan(&id, &name, &tagKey, &tagVal, &pulseToken, &createdAt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read site row")
			return
		}
		sites = append(sites, map[string]any{
			"id":              id,
			"name":            name,
			"cloud_tag_key":   tagKey,
			"cloud_tag_value": tagVal,
			"pulse_token":     pulseToken,
			"created_at":      createdAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"sites": sites})
}

func (s *Server) handleCreateSite(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req sitePayload
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name := strings.TrimSpace(req.Name)
	tagKey := strings.TrimSpace(req.CloudTagKey)
	tagVal := strings.TrimSpace(req.CloudTagValue)
	if name == "" || tagKey == "" || tagVal == "" {
		writeError(w, http.StatusBadRequest, "Site name, tag key, and tag value are required")
		return
	}

	// AI-9: Enforce plan site quota cleanly (self-host unlimited & owner admin bypass automatically)
	_, _, limits := s.getUserPlanLimits(r.Context(), userID)
	if limits.MaxSites > 0 {
		var curCount int
		_ = s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM sites WHERE user_id = $1`, userID).Scan(&curCount)
		if curCount >= limits.MaxSites {
			writeError(w, http.StatusPaymentRequired, fmt.Sprintf("Free plan supports up to %d sites. Upgrade to Pro on Billing & Plans for unlimited sites.", limits.MaxSites))
			return
		}
	}

	var id, pulseToken string
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		INSERT INTO sites (user_id, name, cloud_tag_key, cloud_tag_value)
		VALUES ($1, $2, $3, $4)
		RETURNING id, pulse_token, created_at
	`, userID, name, tagKey, tagVal).Scan(&id, &pulseToken, &createdAt)
	if err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			writeError(w, http.StatusConflict, "A site with that tag key and value already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, "Failed to create site")
		return
	}

	_, _ = s.db.ExecContext(r.Context(), `
		UPDATE cloud_costs
		SET site_id = $1
		WHERE user_id = $2
		  AND site_id IS NULL
		  AND LOWER(tags ->> $3) = LOWER($4)
	`, id, userID, tagKey, tagVal)

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":              id,
		"name":            name,
		"cloud_tag_key":   tagKey,
		"cloud_tag_value": tagVal,
		"pulse_token":     pulseToken,
		"created_at":      createdAt,
	})
}

func (s *Server) handleDeleteSite(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	siteID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(siteID) {
		writeError(w, http.StatusBadRequest, "Invalid site ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `
		DELETE FROM sites WHERE id = $1 AND user_id = $2
	`, siteID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete site")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeError(w, http.StatusNotFound, "Site not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// --- Integrations Handlers (Rule 7: No raw secrets in database) ---

type createIntegrationRequest struct {
	AuthType          string          `json:"auth_type"`
	Config            json.RawMessage `json:"config"`
	SecretRef         string          `json:"secret_ref"`
	SyncIntervalHours int             `json:"sync_interval_hours"`
}

var forbiddenSecretKeys = []string{
	"secret_access_key", "aws_secret", "private_key", "password", "access_token", "api_secret", "client_secret", "api_key",
}

// SEC-9: Detect common raw API keys/secrets accidentally pasted into metadata fields.
var rawSecretValueRe = regexp.MustCompile(`(?i)(AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|xkeysib-[A-Za-z0-9\-]+|ghp_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|re_[A-Za-z0-9_]{20,}|sk-[A-Za-z0-9]{20,}|-----BEGIN\s+[A-Z ]*PRIVATE KEY-----)`)

func containsForbiddenSecret(rawCfg string) bool {
	lowerCfg := strings.ToLower(rawCfg)
	for _, bad := range forbiddenSecretKeys {
		if strings.Contains(lowerCfg, bad) {
			return true
		}
	}
	return rawSecretValueRe.MatchString(rawCfg)
}

func (s *Server) handleCreateIntegration(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	provider := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	switch provider {
	case "aws", "cpanel", "gcp", "azure", "cloudflare", "vercel", "custom":
	default:
		writeError(w, http.StatusBadRequest, "Provider must be aws, cpanel, gcp, azure, cloudflare, vercel, or custom")
		return
	}

	var req createIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	if containsForbiddenSecret(string(req.Config)) {
		writeError(w, http.StatusBadRequest, "Secret keys cannot be saved in PostgreSQL. Provide only non-secret provider metadata and store tokens in .env (Rule 7).")
		return
	}

	// AI-9: Enforce plan cloud-connection quota cleanly
	_, _, limits := s.getUserPlanLimits(r.Context(), userID)
	if limits.MaxIntegrations > 0 {
		var curIntg int
		_ = s.db.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM integrations WHERE user_id = $1 AND status != 'revoked'`, userID).Scan(&curIntg)
		if curIntg >= limits.MaxIntegrations {
			writeError(w, http.StatusPaymentRequired, fmt.Sprintf("Free plan supports %d cloud connection. Upgrade to Pro on Billing & Plans for unlimited multi-cloud & cPanel connections.", limits.MaxIntegrations))
			return
		}
	}

	var cleanCfgObj any
	var defaultAuth string

	if provider == "aws" {
		var awsCfg awsce.AWSIntegrationConfig
		if err := json.Unmarshal(req.Config, &awsCfg); err != nil {
			writeError(w, http.StatusBadRequest, "Invalid AWS config object")
			return
		}
		awsCfg.RoleARN = strings.TrimSpace(awsCfg.RoleARN)
		awsCfg.ExternalID = strings.TrimSpace(awsCfg.ExternalID)
		awsCfg.TagKey = strings.TrimSpace(awsCfg.TagKey)
		if awsCfg.RoleARN == "" || !strings.HasPrefix(awsCfg.RoleARN, "arn:aws:iam::") {
			writeError(w, http.StatusBadRequest, "Valid read-only IAM Role ARN (arn:aws:iam::<account-id>:role/<name>) is required")
			return
		}
		if awsCfg.ExternalID == "" {
			writeError(w, http.StatusBadRequest, "External ID is required to protect cross-account AssumeRole")
			return
		}
		cleanCfgObj = awsCfg
		defaultAuth = "iam_role"
	} else {
		var pCfg providers.ProviderConfig
		if err := json.Unmarshal(req.Config, &pCfg); err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("Invalid %s config object", strings.ToUpper(provider)))
			return
		}
		pCfg.TagKey = strings.TrimSpace(pCfg.TagKey)
		pCfg.FXRateUSD = strings.TrimSpace(pCfg.FXRateUSD)
		pCfg.ProjectID = strings.TrimSpace(pCfg.ProjectID)
		pCfg.BigQueryDataset = strings.TrimSpace(pCfg.BigQueryDataset)
		pCfg.BillingTable = strings.TrimSpace(pCfg.BillingTable)
		pCfg.SubscriptionID = strings.TrimSpace(pCfg.SubscriptionID)
		pCfg.TenantID = strings.TrimSpace(pCfg.TenantID)
		pCfg.ClientID = strings.TrimSpace(pCfg.ClientID)
		pCfg.BlobContainer = strings.TrimSpace(pCfg.BlobContainer)
		pCfg.AccountID = strings.TrimSpace(pCfg.AccountID)
		pCfg.TeamID = strings.TrimSpace(pCfg.TeamID)
		pCfg.CPanelHost = strings.TrimSpace(pCfg.CPanelHost)
		pCfg.CPanelUsername = strings.TrimSpace(pCfg.CPanelUsername)
		pCfg.MonthlyPlanUSD = strings.TrimSpace(pCfg.MonthlyPlanUSD)
		pCfg.SiteTagValue = strings.TrimSpace(pCfg.SiteTagValue)
		pCfg.DomainName = strings.TrimSpace(pCfg.DomainName)
		pCfg.HostName = strings.TrimSpace(pCfg.HostName)
		pCfg.AnnualDomainUSD = strings.TrimSpace(pCfg.AnnualDomainUSD)

		switch provider {
		case "custom":
			cleanDomain, domErr := providers.NormalizeCustomDomain(pCfg.DomainName)
			if domErr != nil {
				writeError(w, http.StatusBadRequest, domErr.Error())
				return
			}
			pCfg.DomainName = cleanDomain
			if pCfg.HostName == "" {
				pCfg.HostName = "Custom Host"
			}
			if len([]rune(pCfg.HostName)) > 80 {
				pCfg.HostName = string([]rune(pCfg.HostName)[:80])
			}
			hasValidPlan := false
			if pCfg.MonthlyPlanUSD != "" {
				r, ok := new(big.Rat).SetString(pCfg.MonthlyPlanUSD)
				if !ok || r.Sign() < 0 {
					writeError(w, http.StatusBadRequest, "Monthly hosting cost must be a valid non-negative USD number")
					return
				}
				if r.Sign() > 0 {
					hasValidPlan = true
				}
			}
			if pCfg.AnnualDomainUSD != "" {
				r, ok := new(big.Rat).SetString(pCfg.AnnualDomainUSD)
				if !ok || r.Sign() < 0 {
					writeError(w, http.StatusBadRequest, "Annual domain renewal must be a valid non-negative USD number")
					return
				}
				if r.Sign() > 0 {
					hasValidPlan = true
				}
			}
			if !hasValidPlan {
				pCfg.MonthlyPlanUSD = "0"
			}
			defaultAuth = "manual"
		case "cpanel":
			if pCfg.CPanelHost == "" || pCfg.CPanelUsername == "" {
				writeError(w, http.StatusBadRequest, "cPanel requires cpanel_host and cpanel_username")
				return
			}
			cleanHost, hostErr := providers.ValidateCPanelHost(pCfg.CPanelHost)
			if hostErr != nil {
				writeError(w, http.StatusBadRequest, hostErr.Error())
				return
			}
			pCfg.CPanelHost = cleanHost
			defaultAuth = "token"
		case "gcp":
			if pCfg.ProjectID == "" || pCfg.BigQueryDataset == "" || pCfg.BillingTable == "" {
				writeError(w, http.StatusBadRequest, "GCP requires project_id, bigquery_dataset, and billing_table")
				return
			}
			defaultAuth = "export"
		case "azure":
			if pCfg.SubscriptionID == "" {
				writeError(w, http.StatusBadRequest, "Azure requires subscription_id")
				return
			}
			isDemoSub := strings.HasPrefix(strings.ToLower(pCfg.SubscriptionID), "00000000-0000-0000-0000-")
			if !isDemoSub && (pCfg.TenantID == "" || pCfg.ClientID == "") {
				writeError(w, http.StatusBadRequest, "Azure requires subscription_id, tenant_id, and client_id")
				return
			}
			defaultAuth = "oauth"
		case "cloudflare":
			if pCfg.AccountID == "" {
				writeError(w, http.StatusBadRequest, "Cloudflare requires account_id")
				return
			}
			defaultAuth = "token"
		case "vercel":
			if pCfg.TeamID == "" {
				writeError(w, http.StatusBadRequest, "Vercel requires team_id")
				return
			}
			defaultAuth = "token"
		}
		cleanCfgObj = pCfg
	}

	authType := strings.ToLower(strings.TrimSpace(req.AuthType))
	if authType == "" {
		authType = defaultAuth
	}
	if authType != "iam_role" && authType != "export" && authType != "token" && authType != "oauth" && authType != "manual" {
		writeError(w, http.StatusBadRequest, "auth_type must be iam_role, export, token, oauth, or manual")
		return
	}
	interval := req.SyncIntervalHours
	if interval <= 0 {
		if provider == "aws" {
			interval = 12
		} else {
			interval = 6
		}
	}
	if interval > 168 {
		interval = 168
	}
	expectedRef := providers.DefaultSecretRef(provider)
	secretRef := strings.TrimSpace(req.SecretRef)
	if secretRef != "" && secretRef != expectedRef {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("secret_ref for %s must be %s (Rule 7)", provider, expectedRef))
		return
	}
	secretRef = expectedRef

	cleanCfg, _ := json.Marshal(cleanCfgObj)

	var id string
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		INSERT INTO integrations (user_id, provider, auth_type, config, secret_ref, sync_interval_hours, status)
		VALUES ($1, $2, $3, $4::jsonb, $5, $6, 'active')
		RETURNING id, created_at
	`, userID, provider, authType, string(cleanCfg), secretRef, interval).Scan(&id, &createdAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to save integration")
		return
	}

	if provider == "custom" {
		_, _ = providers.SyncIntegration(r.Context(), s.db, id, userID)
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":                  id,
		"provider":            provider,
		"auth_type":           authType,
		"config":              cleanCfgObj,
		"secret_ref":          secretRef,
		"sync_interval_hours": interval,
		"status":              "active",
		"created_at":          createdAt,
	})
}

func (s *Server) handleListIntegrations(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT id, provider, auth_type, config, COALESCE(secret_ref, ''), sync_interval_hours,
		       status, last_synced_at, cost_as_of, COALESCE(last_error, ''), created_at
		FROM integrations
		WHERE user_id = $1
		ORDER BY created_at DESC
	`, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to list integrations")
		return
	}
	defer rows.Close()

	list := make([]map[string]any, 0)
	for rows.Next() {
		var id, provider, authType, secretRef, status, lastErr string
		var cfgBytes []byte
		var interval int
		var lastSynced, costAsOf sql.NullTime
		var createdAt time.Time
		if err := rows.Scan(&id, &provider, &authType, &cfgBytes, &secretRef, &interval, &status, &lastSynced, &costAsOf, &lastErr, &createdAt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to scan integration")
			return
		}
		var parsedCfg any
		_ = json.Unmarshal(cfgBytes, &parsedCfg)

		friendlyErr := ""
		if strings.TrimSpace(lastErr) != "" {
			friendlyErr = friendlyProviderSyncError(provider)
		}

		list = append(list, map[string]any{
			"id":                  id,
			"provider":            provider,
			"auth_type":           authType,
			"config":              parsedCfg,
			"secret_ref":          secretRef,
			"sync_interval_hours": interval,
			"status":              status,
			"last_error":          friendlyErr,
			"created_at":          createdAt,
			"last_synced_at":      nullableTime(lastSynced),
			"cost_as_of":          nullableTime(costAsOf),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"integrations": list})
}

func (s *Server) handleSyncIntegration(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	integrationID := strings.TrimSpace(r.PathValue("id"))
	if !phase5UUIDRe.MatchString(integrationID) {
		writeError(w, http.StatusBadRequest, "Invalid integration ID")
		return
	}

	res, err := providers.SyncIntegration(r.Context(), s.db, integrationID, userID)
	if err != nil {
		log.Printf("cloud sync failed for integration %s: %v", integrationID, err)
		writeError(w, http.StatusBadGateway, "Unable to sync cloud billing right now. Verify your read-only provider credentials and try again.")
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDeleteIntegration(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	integrationID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(integrationID) {
		writeError(w, http.StatusBadRequest, "Invalid integration ID")
		return
	}

	res, err := s.db.ExecContext(r.Context(), `
		DELETE FROM integrations WHERE id = $1 AND user_id = $2
	`, integrationID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete integration")
		return
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		writeError(w, http.StatusNotFound, "Integration not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// --- Costs Handlers (Current Summary + Day-by-Day Ledger) ---

type serviceCost struct {
	Service string `json:"service"`
	CostUSD string `json:"cost_usd"`
}

func (s *Server) handleCurrentCosts(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	siteFilter := strings.TrimSpace(r.URL.Query().Get("site_id"))

	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonthStart := monthStart.AddDate(0, 1, 0)

	var costAsOf, lastSyncedAt, usageAsOf sql.NullTime
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT MAX(cost_as_of), MAX(last_synced_at)
		FROM integrations
		WHERE user_id = $1 AND status != 'revoked'
	`, userID).Scan(&costAsOf, &lastSyncedAt)
	_ = s.db.QueryRowContext(r.Context(), `SELECT last_run_at FROM rollup_state WHERE id = true`).Scan(&usageAsOf)

	if siteFilter != "" {
		if !strings.EqualFold(siteFilter, "unallocated") && !isValidUUID(siteFilter) {
			writeError(w, http.StatusBadRequest, "Invalid site_id")
			return
		}
		s.handleSingleSiteCurrentCost(w, r, userID, siteFilter, monthStart, nextMonthStart, costAsOf, lastSyncedAt, usageAsOf)
		return
	}

	// BUG-8: Run all three ledger aggregation queries inside one REPEATABLE READ snapshot
	// so allocated + unallocated always reconciles to total_cloud_cost even during a live sync.
	tx, err := s.db.BeginTx(r.Context(), &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to read cost ledger")
		return
	}
	defer func() { _ = tx.Rollback() }()

	siteRows, err := tx.QueryContext(r.Context(), `
		SELECT s.id,
		       s.name,
		       s.cloud_tag_key,
		       s.cloud_tag_value,
		       COALESCE(SUM(c.cost_usd), 0)::numeric(20,8)::text AS total_usd
		FROM sites s
		LEFT JOIN cloud_costs c
		       ON c.site_id = s.id
		      AND c.user_id = $1
		      AND c.usage_start >= $2
		      AND c.usage_start < $3
		WHERE s.user_id = $1
		GROUP BY s.id, s.name, s.cloud_tag_key, s.cloud_tag_value, s.created_at
		ORDER BY COALESCE(SUM(c.cost_usd), 0) DESC, s.created_at ASC
	`, userID, monthStart, nextMonthStart)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to aggregate per-site costs")
		return
	}
	defer siteRows.Close()

	type siteSummary struct {
		SiteID        string        `json:"site_id"`
		Name          string        `json:"name"`
		CloudTagKey   string        `json:"cloud_tag_key"`
		CloudTagValue string        `json:"cloud_tag_value"`
		CloudCost     string        `json:"cloud_cost"`
		Services      []serviceCost `json:"services"`
	}

	sitesOut := make([]siteSummary, 0)
	siteIndex := map[string]int{}
	for siteRows.Next() {
		var item siteSummary
		if err := siteRows.Scan(&item.SiteID, &item.Name, &item.CloudTagKey, &item.CloudTagValue, &item.CloudCost); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to scan site summary")
			return
		}
		item.Services = []serviceCost{}
		siteIndex[item.SiteID] = len(sitesOut)
		sitesOut = append(sitesOut, item)
	}
	siteRows.Close()

	svcRows, err := tx.QueryContext(r.Context(), `
		SELECT site_id, service, COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text
		FROM cloud_costs
		WHERE user_id = $1 AND usage_start >= $2 AND usage_start < $3
		GROUP BY site_id, service
		ORDER BY SUM(cost_usd) DESC, service ASC
	`, userID, monthStart, nextMonthStart)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to query service breakdown")
		return
	}
	defer svcRows.Close()

	unallocatedServices := []serviceCost{}
	for svcRows.Next() {
		var sID sql.NullString
		var svc, amt string
		if err := svcRows.Scan(&sID, &svc, &amt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to scan service breakdown")
			return
		}
		if sID.Valid {
			if idx, ok := siteIndex[sID.String]; ok {
				sitesOut[idx].Services = append(sitesOut[idx].Services, serviceCost{Service: svc, CostUSD: amt})
			}
		} else {
			unallocatedServices = append(unallocatedServices, serviceCost{Service: svc, CostUSD: amt})
		}
	}
	svcRows.Close()

	var totalUSD, allocatedUSD, unallocatedUSD string
	err = tx.QueryRowContext(r.Context(), `
		SELECT
			COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text,
			COALESCE(SUM(cost_usd) FILTER (WHERE site_id IS NOT NULL), 0)::numeric(20,8)::text,
			COALESCE(SUM(cost_usd) FILTER (WHERE site_id IS NULL), 0)::numeric(20,8)::text
		FROM cloud_costs
		WHERE user_id = $1 AND usage_start >= $2 AND usage_start < $3
	`, userID, monthStart, nextMonthStart).Scan(&totalUSD, &allocatedUSD, &unallocatedUSD)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to compute exact totals")
		return
	}
	_ = tx.Commit()

	writeJSON(w, http.StatusOK, map[string]any{
		"currency":               "USD",
		"period_start":           monthStart.Format(time.RFC3339),
		"period_end":             nextMonthStart.Format(time.RFC3339),
		"total_cloud_cost":       totalUSD,
		"allocated_cloud_cost":   allocatedUSD,
		"unallocated_cloud_cost": unallocatedUSD,
		"sites":                  sitesOut,
		"unallocated": map[string]any{
			"cloud_cost": unallocatedUSD,
			"services":   unallocatedServices,
		},
		"cost_as_of":     nullableTime(costAsOf),
		"usage_as_of":    nullableTime(usageAsOf),
		"last_synced_at": nullableTime(lastSyncedAt),
	})
}

func (s *Server) handleDailyCosts(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	siteFilter := strings.TrimSpace(r.URL.Query().Get("site_id"))

	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonthStart := monthStart.AddDate(0, 1, 0)

	whereClause := "user_id = $1 AND usage_start >= $2 AND usage_start < $3"
	args := []any{userID, monthStart, nextMonthStart}
	if strings.EqualFold(siteFilter, "unallocated") {
		whereClause += " AND site_id IS NULL"
	} else if siteFilter != "" {
		if !isValidUUID(siteFilter) {
			writeError(w, http.StatusBadRequest, "Invalid site_id")
			return
		}
		whereClause += " AND site_id = $4"
		args = append(args, siteFilter)
	}

	rows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT to_char(usage_start AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day_utc,
		       service,
		       COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text AS service_usd
		FROM cloud_costs
		WHERE %s
		GROUP BY 1, 2
		ORDER BY 1 DESC, SUM(cost_usd) DESC, service ASC
	`, whereClause), args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load daily cost ledger")
		return
	}
	defer rows.Close()

	type dayEntry struct {
		DateUTC  string        `json:"date_utc"`
		TotalUSD string        `json:"total_usd"`
		Services []serviceCost `json:"services"`
	}

	dayTotalsRows, err := s.db.QueryContext(r.Context(), fmt.Sprintf(`
		SELECT to_char(usage_start AT TIME ZONE 'UTC', 'YYYY-MM-DD') AS day_utc,
		       COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text AS total_usd
		FROM cloud_costs
		WHERE %s
		GROUP BY 1
		ORDER BY 1 DESC
	`, whereClause), args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to compute daily totals")
		return
	}
	defer dayTotalsRows.Close()

	days := make([]dayEntry, 0)
	dayIdx := map[string]int{}
	for dayTotalsRows.Next() {
		var d, tot string
		if err := dayTotalsRows.Scan(&d, &tot); err == nil {
			dayIdx[d] = len(days)
			days = append(days, dayEntry{DateUTC: d, TotalUSD: tot, Services: []serviceCost{}})
		}
	}

	for rows.Next() {
		var d, svc, amt string
		if err := rows.Scan(&d, &svc, &amt); err == nil {
			if idx, ok := dayIdx[d]; ok {
				days[idx].Services = append(days[idx].Services, serviceCost{Service: svc, CostUSD: amt})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"currency":     "USD",
		"period_start": monthStart.Format("2006-01-02"),
		"period_end":   nextMonthStart.Format("2006-01-02"),
		"days":         days,
	})
}

func (s *Server) handleSingleSiteCurrentCost(
	w http.ResponseWriter,
	r *http.Request,
	userID, siteFilter string,
	monthStart, nextMonthStart time.Time,
	costAsOf, lastSyncedAt, usageAsOf sql.NullTime,
) {
	isUnallocated := strings.EqualFold(siteFilter, "unallocated")
	if !isUnallocated {
		var exists bool
		_ = s.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM sites WHERE id = $1 AND user_id = $2)`, siteFilter, userID).Scan(&exists)
		if !exists {
			writeError(w, http.StatusNotFound, "Site not found")
			return
		}
	}

	var query string
	var args []any
	if isUnallocated {
		query = `
			SELECT service, COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text
			FROM cloud_costs
			WHERE user_id = $1 AND site_id IS NULL AND usage_start >= $2 AND usage_start < $3
			GROUP BY service
			ORDER BY SUM(cost_usd) DESC
		`
		args = []any{userID, monthStart, nextMonthStart}
	} else {
		query = `
			SELECT service, COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text
			FROM cloud_costs
			WHERE user_id = $1 AND site_id = $2 AND usage_start >= $3 AND usage_start < $4
			GROUP BY service
			ORDER BY SUM(cost_usd) DESC
		`
		args = []any{userID, siteFilter, monthStart, nextMonthStart}
	}

	rows, err := s.db.QueryContext(r.Context(), query, args...)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to load breakdown")
		return
	}
	defer rows.Close()

	breakdown := map[string]string{}
	for rows.Next() {
		var svc, amt string
		if err := rows.Scan(&svc, &amt); err == nil {
			breakdown[svc] = amt
		}
	}

	var cloudCost string
	if isUnallocated {
		_ = s.db.QueryRowContext(r.Context(), `
			SELECT COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text
			FROM cloud_costs
			WHERE user_id = $1 AND site_id IS NULL AND usage_start >= $2 AND usage_start < $3
		`, userID, monthStart, nextMonthStart).Scan(&cloudCost)
	} else {
		_ = s.db.QueryRowContext(r.Context(), `
			SELECT COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text
			FROM cloud_costs
			WHERE user_id = $1 AND site_id = $2 AND usage_start >= $3 AND usage_start < $4
		`, userID, siteFilter, monthStart, nextMonthStart).Scan(&cloudCost)
	}
	if cloudCost == "" {
		cloudCost = "0.00000000"
	}

	usageCharges := "0.00000000"
	margin := "0.00000000"
	if !isUnallocated {
		_, _ = billing.RecomputeOpenTotals(r.Context(), s.db, userID)
		_ = s.db.QueryRowContext(r.Context(), `
			SELECT COALESCE(SUM(usage_charges), 0)::numeric(20,8)::text,
			       (COALESCE(SUM(usage_charges), 0) - $3::numeric(20,8))::numeric(20,8)::text
			FROM billing_totals
			WHERE site_id = $1 AND period_start = $2
		`, siteFilter, monthStart, cloudCost).Scan(&usageCharges, &margin)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"site_id":        siteFilter,
		"currency":       "USD",
		"period_start":   monthStart.Format(time.RFC3339),
		"period_end":     nextMonthStart.Format(time.RFC3339),
		"cloud_cost":     cloudCost,
		"usage_charges":  usageCharges,
		"margin":         margin,
		"breakdown":      breakdown,
		"cost_as_of":     nullableTime(costAsOf),
		"usage_as_of":    nullableTime(usageAsOf),
		"last_synced_at": nullableTime(lastSyncedAt),
	})
}

func friendlyProviderSyncError(provider string) string {
	switch provider {
	case "aws":
		return "AWS sync could not verify billing access. Check your read-only Role ARN, External ID, and Cost Explorer permissions."
	case "cpanel":
		return "cPanel sync could not reach UAPI (:2083). Check your HTTPS host, username, and CPANEL_API_TOKEN."
	case "vercel":
		return "Vercel sync could not read billing charges. Check your Team ID and VERCEL_API_TOKEN permissions."
	case "cloudflare":
		return "Cloudflare sync could not read account billing history. Check your Account ID and CLOUDFLARE_API_TOKEN (Account Billing Read)."
	case "gcp":
		return "GCP sync could not query BigQuery billing export. Check your Project ID, dataset/table names, and GCP_ACCESS_TOKEN."
	case "azure":
		return "Azure sync could not query Cost Management. Check Subscription ID, Tenant ID, Client ID, and AZURE_CLIENT_SECRET."
	case "custom":
		return "Custom domain cost pro-ration could not complete. Check your monthly hosting or annual domain renewal amounts and try again."
	default:
		return "Cloud sync could not verify provider billing access. Check your read-only credentials and try again."
	}
}

func nullableTime(nt sql.NullTime) any {
	if !nt.Valid {
		return nil
	}
	return nt.Time.UTC().Format(time.RFC3339)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
