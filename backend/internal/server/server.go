package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/bisoye/mic/backend/internal/auth"
	"github.com/bisoye/mic/backend/internal/awsce"
	"github.com/bisoye/mic/backend/internal/billing"
	"github.com/bisoye/mic/backend/internal/providers"
)

type ctxKey string

const userIDKey ctxKey = "user_id"

type rateBucket struct {
	count   int
	resetAt time.Time
}

type Server struct {
	db             *sql.DB
	frontendOrigin string
	mux            *http.ServeMux

	rlMu    sync.Mutex
	rlState map[string]rateBucket
}

func New(db *sql.DB, frontendOrigin string) *Server {
	s := &Server{
		db:             db,
		frontendOrigin: frontendOrigin,
		mux:            http.NewServeMux(),
		rlState:        make(map[string]rateBucket),
	}
	s.registerRoutes()
	s.registerStaticSPA()
	return s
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
}

func (s *Server) withBodyLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20) // 1 MB max body
		next.ServeHTTP(w, r)
	})
}

func (s *Server) rateLimitAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			ip = r.RemoteAddr
		}
		now := time.Now()
		s.rlMu.Lock()
		b, ok := s.rlState[ip]
		if !ok || now.After(b.resetAt) {
			b = rateBucket{count: 0, resetAt: now.Add(1 * time.Minute)}
		}
		b.count++
		s.rlState[ip] = b
		s.rlMu.Unlock()

		if b.count > 25 {
			writeError(w, http.StatusTooManyRequests, "Too many attempts. Please wait a minute and try again.")
			return
		}
		next(w, r)
	}
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		allowed := s.frontendOrigin
		if origin != "" && (allowed == "" || origin == allowed || strings.HasPrefix(origin, "http://localhost:")) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-API-Key, X-MIC-Webhook-Token, X-MIC-Signature")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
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
			SELECT user_id
			FROM sessions
			WHERE token_hash = $1 AND expires_at > now()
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

	if auth.HashToken(code) != codeHash {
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

	var userID, pwHash, name string
	var retentionDays int
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		SELECT id, password_hash, name, raw_retention_days, created_at
		FROM users
		WHERE email = $1
	`, email).Scan(&userID, &pwHash, &name, &retentionDays, &createdAt)
	if errors.Is(err, sql.ErrNoRows) || err != nil || !auth.CheckPassword(pwHash, req.Password) {
		writeError(w, http.StatusUnauthorized, "Invalid email or password")
		return
	}

	s.issueSessionResponse(w, r, userID, email, name, retentionDays, createdAt, http.StatusOK)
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
		SameSite: http.SameSiteLaxMode,
	})

	writeJSON(w, statusCode, map[string]any{
		"token": rawToken,
		"user": map[string]any{
			"id":                 userID,
			"email":              email,
			"name":               name,
			"raw_retention_days": retentionDays,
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
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "logged_out"})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var email, name string
	var retentionDays int
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		SELECT email, name, raw_retention_days, created_at
		FROM users
		WHERE id = $1
	`, userID).Scan(&email, &name, &retentionDays, &createdAt)
	if err != nil {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":                 userID,
		"email":              email,
		"name":               name,
		"raw_retention_days": retentionDays,
		"created_at":         createdAt,
	})
}

func (s *Server) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	var req struct {
		Name             string `json:"name"`
		RawRetentionDays int    `json:"raw_retention_days"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	name := strings.TrimSpace(req.Name)
	if len(name) > 120 {
		name = name[:120]
	}
	days := req.RawRetentionDays
	if days <= 0 {
		days = 90
	}
	if days < 7 || days > 3650 {
		writeError(w, http.StatusBadRequest, "Raw retention days must be between 7 and 3650")
		return
	}

	var email string
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		UPDATE users
		SET name = $2, raw_retention_days = $3
		WHERE id = $1
		RETURNING email, created_at
	`, userID, name, days).Scan(&email, &createdAt)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to update account settings")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"id":                 userID,
		"email":              email,
		"name":               name,
		"raw_retention_days": days,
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

	// Update password and revoke all other sessions
	rawToken := extractBearerOrCookie(r)
	keepHash := auth.HashToken(rawToken)
	_, _ = s.db.ExecContext(r.Context(), `UPDATE users SET password_hash = $2 WHERE id = $1`, userID, newHash)
	_, _ = s.db.ExecContext(r.Context(), `DELETE FROM sessions WHERE user_id = $1 AND token_hash != $2`, userID, keepHash)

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
		SELECT id, name, cloud_tag_key, cloud_tag_value, created_at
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
		var id, name, tagKey, tagVal string
		var createdAt time.Time
		if err := rows.Scan(&id, &name, &tagKey, &tagVal, &createdAt); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read site row")
			return
		}
		sites = append(sites, map[string]any{
			"id":              id,
			"name":            name,
			"cloud_tag_key":   tagKey,
			"cloud_tag_value": tagVal,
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

	var id string
	var createdAt time.Time
	err := s.db.QueryRowContext(r.Context(), `
		INSERT INTO sites (user_id, name, cloud_tag_key, cloud_tag_value)
		VALUES ($1, $2, $3, $4)
		RETURNING id, created_at
	`, userID, name, tagKey, tagVal).Scan(&id, &createdAt)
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
		  AND tags ->> $3 = $4
	`, id, userID, tagKey, tagVal)

	writeJSON(w, http.StatusCreated, map[string]any{
		"id":              id,
		"name":            name,
		"cloud_tag_key":   tagKey,
		"cloud_tag_value": tagVal,
		"created_at":      createdAt,
	})
}

func (s *Server) handleDeleteSite(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	siteID := r.PathValue("id")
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
	"secret_access_key", "aws_secret", "private_key", "password", "access_token", "api_secret",
}

func (s *Server) handleCreateIntegration(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	provider := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
	switch provider {
	case "aws", "cpanel", "gcp", "azure", "cloudflare", "vercel":
	default:
		writeError(w, http.StatusBadRequest, "Provider must be aws, cpanel, gcp, azure, cloudflare, or vercel")
		return
	}

	var req createIntegrationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	lowerCfg := strings.ToLower(string(req.Config))
	for _, bad := range forbiddenSecretKeys {
		if strings.Contains(lowerCfg, bad) {
			writeError(w, http.StatusBadRequest, "Secret keys cannot be saved in PostgreSQL. Provide only non-secret provider metadata and a secret_ref (env:VAR_NAME).")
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

		switch provider {
		case "cpanel":
			if pCfg.CPanelHost == "" || pCfg.CPanelUsername == "" {
				writeError(w, http.StatusBadRequest, "cPanel requires cpanel_host and cpanel_username")
				return
			}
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
	if authType != "iam_role" && authType != "export" && authType != "token" && authType != "oauth" {
		writeError(w, http.StatusBadRequest, "auth_type must be iam_role, export, token, or oauth")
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
	secretRef := strings.TrimSpace(req.SecretRef)
	if secretRef == "" {
		secretRef = providers.DefaultSecretRef(provider)
	}
	if !strings.HasPrefix(secretRef, "env:") {
		writeError(w, http.StatusBadRequest, "secret_ref must use env:<VAR_NAME> format (Rule 7)")
		return
	}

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
			friendlyErr = "Cloud sync could not verify billing access. Check your read-only Role ARN and External ID."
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
	integrationID := r.PathValue("id")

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
		s.handleSingleSiteCurrentCost(w, r, userID, siteFilter, monthStart, nextMonthStart, costAsOf, lastSyncedAt, usageAsOf)
		return
	}

	siteRows, err := s.db.QueryContext(r.Context(), `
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

	svcRows, err := s.db.QueryContext(r.Context(), `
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

	var totalUSD, allocatedUSD, unallocatedUSD string
	err = s.db.QueryRowContext(r.Context(), `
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
