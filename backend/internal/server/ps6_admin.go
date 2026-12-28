package server

import (
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

const defaultAdminEmail = "abisoyeadenuga999@gmail.com"

func parseAdminEmails() map[string]bool {
	raw := strings.TrimSpace(os.Getenv("MIC_ADMIN_EMAILS"))
	if raw == "" {
		raw = defaultAdminEmail
	}
	set := make(map[string]bool)
	for _, part := range strings.Split(raw, ",") {
		e := strings.ToLower(strings.TrimSpace(part))
		if e != "" {
			set[e] = true
		}
	}
	return set
}

func (s *Server) isAdminEmail(email string) bool {
	return s.adminEmails[strings.ToLower(strings.TrimSpace(email))]
}

func (s *Server) requireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireUser(func(w http.ResponseWriter, r *http.Request) {
		userID := currentUserID(r)
		var email string
		if err := s.db.QueryRowContext(r.Context(), `SELECT email FROM users WHERE id = $1`, userID).Scan(&email); err != nil {
			writeError(w, http.StatusForbidden, "Admin access required")
			return
		}
		if !s.isAdminEmail(email) {
			writeError(w, http.StatusForbidden, "Admin access required")
			return
		}
		next(w, r)
	})
}

// GET /api/admin/overview — Privacy-safe platform totals, user directory, and pending/locked OTPs (Ps6 #1).
// Never exposes password hashes, session tokens, OTP hashes, or cloud credentials.
func (s *Server) handleAdminOverview(w http.ResponseWriter, r *http.Request) {
	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)

	var totalUsers, suspendedUsers, activeSessions, totalSites, activeIntegrations, pendingOTPs, activeVisitors5m int64
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT
			(SELECT COUNT(*) FROM users),
			(SELECT COUNT(*) FROM users WHERE suspended_at IS NOT NULL),
			(SELECT COUNT(*) FROM sessions WHERE expires_at > now()),
			(SELECT COUNT(*) FROM sites),
			(SELECT COUNT(*) FROM integrations WHERE status = 'active'),
			(SELECT COUNT(*) FROM signup_verifications) + (SELECT COUNT(*) FROM password_resets),
			(SELECT COUNT(*) FROM site_visitors WHERE last_seen_at >= now() - interval '5 minutes')
	`).Scan(&totalUsers, &suspendedUsers, &activeSessions, &totalSites, &activeIntegrations, &pendingOTPs, &activeVisitors5m)

	userRows, err := s.db.QueryContext(r.Context(), `
		WITH site_counts AS (
			SELECT user_id, COUNT(*)::int AS cnt FROM sites GROUP BY user_id
		),
		intg_counts AS (
			SELECT user_id, COUNT(*)::int AS cnt FROM integrations WHERE status != 'revoked' GROUP BY user_id
		),
		sess_stats AS (
			SELECT user_id,
			       COUNT(*) FILTER (WHERE expires_at > now())::int AS active_cnt,
			       MAX(created_at) AS last_login_at
			FROM sessions
			GROUP BY user_id
		),
		cost_mtd AS (
			SELECT user_id, COALESCE(SUM(cost_usd), 0)::numeric(20,8) AS mtd_usd
			FROM cloud_costs
			WHERE usage_start >= $1 AND usage_start < $2
			GROUP BY user_id
		)
		SELECT u.id,
		       u.email,
		       u.name,
		       COALESCE(u.plan, 'free'),
		       u.created_at,
		       u.suspended_at,
		       COALESCE(sc.cnt, 0),
		       COALESCE(ic.cnt, 0),
		       COALESCE(ss.active_cnt, 0),
		       ss.last_login_at,
		       COALESCE(cm.mtd_usd, 0)::numeric(20,8)::text
		FROM users u
		LEFT JOIN site_counts sc ON sc.user_id = u.id
		LEFT JOIN intg_counts ic ON ic.user_id = u.id
		LEFT JOIN sess_stats ss ON ss.user_id = u.id
		LEFT JOIN cost_mtd cm ON cm.user_id = u.id
		ORDER BY u.created_at DESC
		LIMIT 500
	`, monthStart, nextMonth)
	if err != nil {
		log.Printf("admin user directory query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to load user directory")
		return
	}
	defer userRows.Close()

	users := make([]map[string]any, 0)
	for userRows.Next() {
		var id, email, name, plan, mtdUSD string
		var createdAt time.Time
		var suspendedAt, lastLoginAt sql.NullTime
		var siteCnt, intgCnt, sessCnt int
		if err := userRows.Scan(
			&id, &email, &name, &plan, &createdAt, &suspendedAt,
			&siteCnt, &intgCnt, &sessCnt, &lastLoginAt, &mtdUSD,
		); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to read user row")
			return
		}
		storedPlan, effPlan, _ := s.resolveEffectivePlan(plan, email)
		users = append(users, map[string]any{
			"id":                id,
			"email":             email,
			"name":              name,
			"plan":              storedPlan,
			"effective_plan":    effPlan,
			"is_admin":          s.isAdminEmail(email),
			"suspended":         suspendedAt.Valid,
			"suspended_at":      nullableTime(suspendedAt),
			"site_count":        siteCnt,
			"integration_count": intgCnt,
			"active_sessions":   sessCnt,
			"last_login_at":     nullableTime(lastLoginAt),
			"mtd_cloud_cost":    mtdUSD,
			"created_at":        createdAt.UTC().Format(time.RFC3339),
		})
	}

	otpRows, err := s.db.QueryContext(r.Context(), `
		SELECT email, 'signup'::text AS kind, request_count, verify_attempts, expires_at, last_sent_at
		FROM signup_verifications
		UNION ALL
		SELECT email, 'password_reset'::text AS kind, request_count, verify_attempts, expires_at, last_sent_at
		FROM password_resets
		ORDER BY last_sent_at DESC
		LIMIT 100
	`)
	otps := make([]map[string]any, 0)
	if err == nil {
		defer otpRows.Close()
		for otpRows.Next() {
			var email, kind string
			var reqCnt, attempts int
			var expiresAt, lastSentAt time.Time
			if otpRows.Scan(&email, &kind, &reqCnt, &attempts, &expiresAt, &lastSentAt) == nil {
				otps = append(otps, map[string]any{
					"email":           email,
					"kind":            kind,
					"request_count":   reqCnt,
					"verify_attempts": attempts,
					"expired":         nowUTC.After(expiresAt),
					"expires_at":      expiresAt.UTC().Format(time.RFC3339),
					"last_sent_at":    lastSentAt.UTC().Format(time.RFC3339),
				})
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"summary": map[string]any{
			"total_users":         totalUsers,
			"suspended_users":     suspendedUsers,
			"active_sessions":     activeSessions,
			"total_sites":         totalSites,
			"active_integrations": activeIntegrations,
			"pending_otps":        pendingOTPs,
			"active_visitors_5m":  activeVisitors5m,
		},
		"users":        users,
		"pending_otps": otps,
		"checked_at":   nowUTC.Format(time.RFC3339),
	})
}

func (s *Server) handleAdminSuspendUser(w http.ResponseWriter, r *http.Request) {
	adminID := currentUserID(r)
	targetID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(targetID) {
		writeError(w, http.StatusBadRequest, "Invalid user ID")
		return
	}
	if targetID == adminID {
		writeError(w, http.StatusBadRequest, "You cannot suspend your own owner account")
		return
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to start suspension")
		return
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(r.Context(), `UPDATE users SET suspended_at = now() WHERE id = $1`, targetID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to suspend user")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}
	if _, err := tx.ExecContext(r.Context(), `DELETE FROM sessions WHERE user_id = $1`, targetID); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to revoke user sessions")
		return
	}
	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to finalize suspension")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "suspended"})
}

func (s *Server) handleAdminUnsuspendUser(w http.ResponseWriter, r *http.Request) {
	targetID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(targetID) {
		writeError(w, http.StatusBadRequest, "Invalid user ID")
		return
	}

	var email string
	err := s.db.QueryRowContext(r.Context(), `
		UPDATE users SET suspended_at = NULL WHERE id = $1 RETURNING email
	`, targetID).Scan(&email)
	if err != nil {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}
	s.clearLoginFailures(strings.ToLower(strings.TrimSpace(email)))
	writeJSON(w, http.StatusOK, map[string]string{"status": "active"})
}

func (s *Server) handleAdminDeleteUser(w http.ResponseWriter, r *http.Request) {
	adminID := currentUserID(r)
	targetID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(targetID) {
		writeError(w, http.StatusBadRequest, "Invalid user ID")
		return
	}
	if targetID == adminID {
		writeError(w, http.StatusBadRequest, "You cannot delete your own owner account from Admin Console")
		return
	}

	res, err := s.db.ExecContext(r.Context(), `DELETE FROM users WHERE id = $1`, targetID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Failed to delete user")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func (s *Server) handleAdminUnlockOTP(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email string `json:"email"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" || !strings.Contains(email, "@") {
		writeError(w, http.StatusBadRequest, "Enter a valid email address to unlock")
		return
	}

	r1, _ := s.db.ExecContext(r.Context(), `DELETE FROM signup_verifications WHERE email = $1`, email)
	r2, _ := s.db.ExecContext(r.Context(), `DELETE FROM password_resets WHERE email = $1`, email)
	s.clearLoginFailures(email)

	var cleared int64
	if r1 != nil {
		n, _ := r1.RowsAffected()
		cleared += n
	}
	if r2 != nil {
		n, _ := r2.RowsAffected()
		cleared += n
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":  "unlocked",
		"email":   email,
		"cleared": cleared,
	})
}
