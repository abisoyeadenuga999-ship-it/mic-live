package server

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/bisoye/mic/backend/internal/auth"
)

const (
	defaultMigrationInboxEmail = "myincurredcost@gmail.com"
	migrationVaultTTL          = 72 * time.Hour
)

type migrationThreadItem struct {
	ID                string `json:"id"`
	UserID            string `json:"user_id"`
	UserEmail         string `json:"user_email,omitempty"`
	UserName          string `json:"user_name,omitempty"`
	UserPlan          string `json:"user_plan,omitempty"`
	Subject           string `json:"subject"`
	SiteName          string `json:"site_name"`
	CurrentPlatform   string `json:"current_platform"`
	TargetPlatform    string `json:"target_platform"`
	CurrentSpend      string `json:"current_spend"`
	EstimatedSavings  string `json:"estimated_savings"`
	SourceType        string `json:"source_type"`
	DNSProvider       string `json:"dns_provider"`
	PreserveMX        bool   `json:"preserve_mx"`
	RepoOrBackupURL   string `json:"repo_or_backup_url"`
	HandoffChecklist  string `json:"handoff_checklist"`
	AuthorizedByOwner bool   `json:"authorized_by_owner"`
	HasVault          bool   `json:"has_vault"`
	VaultExpiresAt    string `json:"vault_expires_at,omitempty"`
	VaultPlaintext    string `json:"vault_plaintext,omitempty"` // populated ONLY on Owner Admin view, never returned to client browser
	Status            string `json:"status"`
	QuoteDisplay      string `json:"quote_display"`
	PaymentURL        string `json:"payment_url"`
	UnreadByAdmin     bool   `json:"unread_by_admin"`
	UnreadByUser      bool   `json:"unread_by_user"`
	MessageCount      int    `json:"message_count"`
	LastPreview       string `json:"last_preview"`
	LastMessageAt     string `json:"last_message_at"`
	CreatedAt         string `json:"created_at"`
}

type migrationMessageItem struct {
	ID         string `json:"id"`
	ThreadID   string `json:"thread_id"`
	SenderRole string `json:"sender_role"` // "user" | "admin"
	SenderName string `json:"sender_name"`
	Body       string `json:"body"`
	CreatedAt  string `json:"created_at"`
}

func resolveMigrationSupportEmail() string {
	if v := strings.TrimSpace(os.Getenv("MIC_SUPPORT_EMAIL")); v != "" && strings.Contains(v, "@") {
		return v
	}
	return defaultMigrationInboxEmail
}

func migrationVaultKey() [32]byte {
	sec := strings.TrimSpace(os.Getenv("JWT_SECRET"))
	if sec == "" {
		sec = "mic-dev-local-vault-fallback-key"
	}
	return sha256.Sum256([]byte("mic-migration-vault-aes256:" + sec))
}

func encryptMigrationVault(raw string) (string, error) {
	clean := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if clean == "" {
		return "", nil
	}
	runes := []rune(clean)
	if len(runes) > 2500 {
		clean = strings.TrimSpace(string(runes[:2500]))
	}
	key := migrationVaultKey()
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(clean), nil)
	return "v1:" + base64.StdEncoding.EncodeToString(sealed), nil
}

func decryptMigrationVault(ciphertext string) (string, error) {
	s := strings.TrimSpace(ciphertext)
	if s == "" {
		return "", nil
	}
	s = strings.TrimPrefix(s, "v1:")
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return "", err
	}
	key := migrationVaultKey()
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("invalid vault payload")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

func clampCleanLine(raw string, maxRunes int) string {
	s := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(raw, "\r", " "), "\n", " "))
	runes := []rune(s)
	if len(runes) > maxRunes {
		return strings.TrimSpace(string(runes[:maxRunes]))
	}
	return s
}

func normalizeSourceType(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cpanel_wp", "aws_cloud", "vercel_paas", "vps_docker", "other":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "aws_cloud"
	}
}

func normalizeDNSProvider(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "cloudflare", "namecheap", "godaddy", "go54", "other":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return "cloudflare"
	}
}

func validateOptionalHTTPSURL(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if len(s) > 400 {
		return "", errors.New("URL is too long")
	}
	u, err := url.Parse(s)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return "", errors.New("Link must be a valid https:// URL (without embedded credentials)")
	}
	return s, nil
}

func validateMigrationChatMessage(raw string) (string, error) {
	body := strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n"))
	if body == "" {
		return "", errors.New("Enter a message before sending")
	}
	runes := []rune(body)
	if len(runes) > 2000 {
		body = strings.TrimSpace(string(runes[:2000]))
	}
	if containsForbiddenSecret(body) {
		return "", errors.New("Never paste raw API keys, passwords, or private keys in chat messages — put temporary migration access inside the Encrypted Auto-Wiping Vault instead")
	}
	return body, nil
}

func validateMigrationStatus(raw string) (string, bool) {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "open", "quoted", "in_progress", "completed", "closed":
		return s, true
	default:
		return "", false
	}
}

func validateMigrationPaymentURL(raw string) (string, error) {
	return validateOptionalHTTPSURL(raw)
}

// GET /api/migrations — List authenticated user's private migration chat threads + unread count.
func (s *Server) handleListMigrationThreads(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT
			t.id,
			t.user_id,
			t.subject,
			t.site_name,
			t.current_platform,
			t.target_platform,
			t.current_spend,
			t.estimated_savings,
			t.source_type,
			t.dns_provider,
			t.preserve_mx,
			t.repo_or_backup_url,
			t.handoff_checklist,
			t.authorized_by_owner,
			(t.vault_ciphertext <> ''),
			t.status,
			t.quote_display,
			t.payment_url,
			t.unread_by_admin,
			t.unread_by_user,
			(SELECT COUNT(*) FROM migration_messages m WHERE m.thread_id = t.id)::int,
			COALESCE((SELECT left(m.body, 120) FROM migration_messages m WHERE m.thread_id = t.id ORDER BY m.created_at DESC LIMIT 1), ''),
			t.last_message_at,
			t.created_at
		FROM migration_threads t
		WHERE t.user_id = $1
		ORDER BY t.last_message_at DESC
		LIMIT 50
	`, userID)
	if err != nil {
		log.Printf("list migration threads error: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to load migration chats")
		return
	}
	defer rows.Close()

	threads := make([]migrationThreadItem, 0)
	unreadCount := 0
	for rows.Next() {
		var it migrationThreadItem
		var lastAt, createdAt time.Time
		if err := rows.Scan(
			&it.ID, &it.UserID, &it.Subject, &it.SiteName,
			&it.CurrentPlatform, &it.TargetPlatform, &it.CurrentSpend, &it.EstimatedSavings,
			&it.SourceType, &it.DNSProvider, &it.PreserveMX, &it.RepoOrBackupURL, &it.HandoffChecklist,
			&it.AuthorizedByOwner, &it.HasVault,
			&it.Status, &it.QuoteDisplay, &it.PaymentURL,
			&it.UnreadByAdmin, &it.UnreadByUser,
			&it.MessageCount, &it.LastPreview, &lastAt, &createdAt,
		); err != nil {
			continue
		}
		it.LastMessageAt = lastAt.UTC().Format(time.RFC3339)
		it.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		if it.UnreadByUser {
			unreadCount++
		}
		threads = append(threads, it)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"threads":      threads,
		"unread_count": unreadCount,
	})
}

// POST /api/migrations — Create a 100% async private migration thread with all-at-once handoff & encrypted temporary vault.
func (s *Server) handleCreateMigrationThread(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	if !s.checkRateLimit("mig_new:"+userID, 5, 15*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Please use your active chat thread instead of opening multiple requests at once.")
		return
	}

	var req struct {
		Subject          string `json:"subject"`
		SiteName         string `json:"site_name"`
		CurrentPlatform  string `json:"current_platform"`
		TargetPlatform   string `json:"target_platform"`
		CurrentSpend     string `json:"current_spend"`
		EstimatedSavings string `json:"estimated_savings"`
		SourceType       string `json:"source_type"`
		DNSProvider      string `json:"dns_provider"`
		PreserveMX       *bool  `json:"preserve_mx"`
		RepoOrBackupURL  string `json:"repo_or_backup_url"`
		HandoffChecklist string `json:"handoff_checklist"`
		VaultCredentials string `json:"vault_credentials"`
		Authorized       bool   `json:"authorized"`
		Message          string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	if !req.Authorized {
		writeError(w, http.StatusBadRequest, "Please check the ownership & async DNS cutover authorization box before submitting")
		return
	}

	body, err := validateMigrationChatMessage(req.Message)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	repoURL, err := validateOptionalHTTPSURL(req.RepoOrBackupURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, "Repo or Backup URL must be a valid https:// link")
		return
	}

	vaultCipher, err := encryptMigrationVault(req.VaultCredentials)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to encrypt temporary vault")
		return
	}
	var vaultTS any
	if vaultCipher != "" {
		vaultTS = time.Now().UTC()
	}

	preserveMX := true
	if req.PreserveMX != nil {
		preserveMX = *req.PreserveMX
	}
	srcType := normalizeSourceType(req.SourceType)
	dnsProv := normalizeDNSProvider(req.DNSProvider)
	checklist := clampCleanLine(req.HandoffChecklist, 300)

	siteName := clampCleanLine(req.SiteName, 80)
	currPlat := clampCleanLine(req.CurrentPlatform, 60)
	targPlat := clampCleanLine(req.TargetPlatform, 60)
	currSpend := clampCleanLine(req.CurrentSpend, 40)
	estSavings := clampCleanLine(req.EstimatedSavings, 40)
	subject := clampCleanLine(req.Subject, 120)
	if subject == "" {
		if siteName != "" && targPlat != "" {
			subject = fmt.Sprintf("Migrate %s to %s", siteName, targPlat)
		} else if targPlat != "" {
			subject = fmt.Sprintf("Zero-Downtime Migration to %s", targPlat)
		} else {
			subject = "Zero-Downtime Server & Domain Migration"
		}
	}

	var userEmail, userName string
	_ = s.db.QueryRowContext(r.Context(), `SELECT email, COALESCE(name, '') FROM users WHERE id = $1`, userID).Scan(&userEmail, &userName)
	senderName := strings.TrimSpace(userName)
	if senderName == "" {
		senderName = userEmail
	}

	tx, err := s.db.BeginTx(r.Context(), nil)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to start chat request")
		return
	}
	defer tx.Rollback()

	var threadID string
	var createdAt time.Time
	err = tx.QueryRowContext(r.Context(), `
		INSERT INTO migration_threads (
			user_id, subject, site_name, current_platform, target_platform,
			current_spend, estimated_savings, source_type, dns_provider, preserve_mx,
			repo_or_backup_url, handoff_checklist, vault_ciphertext, vault_updated_at,
			authorized_by_owner, status, unread_by_admin, unread_by_user
		)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, true, 'open', true, false)
		RETURNING id, created_at
	`, userID, subject, siteName, currPlat, targPlat, currSpend, estSavings,
		srcType, dnsProv, preserveMX, repoURL, checklist, vaultCipher, vaultTS,
	).Scan(&threadID, &createdAt)
	if err != nil {
		log.Printf("insert migration thread error: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to save migration chat")
		return
	}

	_, err = tx.ExecContext(r.Context(), `
		INSERT INTO migration_messages (thread_id, sender_role, sender_name, body)
		VALUES ($1, 'user', $2, $3)
	`, threadID, senderName, body)
	if err != nil {
		log.Printf("insert opening migration message error: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to save opening message")
		return
	}

	welcomeNote := "Request received! MIC Support & Cloud Engineering have your async handoff details and will post your one-time quote and cutover updates right here in this private thread — 100% asynchronous, no calls or screen-sharing required. Any temporary credentials in the Encrypted Vault automatically self-destruct after 72 hours or the moment your migration is marked Completed."
	_, _ = tx.ExecContext(r.Context(), `
		INSERT INTO migration_messages (thread_id, sender_role, sender_name, body, created_at)
		VALUES ($1, 'admin', 'MIC Support', $2, now() + interval '1 millisecond')
	`, threadID, welcomeNote)

	if err := tx.Commit(); err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to commit migration request")
		return
	}

	// Notify owner inbox (myincurredcost@gmail.com) asynchronously — never include raw vault secrets in email!
	hasVault := vaultCipher != ""
	go func(uEmail, uName, subj, sName, cPlat, tPlat, cSpend, eSav, dProv, chk string, pMX, vAttached bool, msg string) {
		to := resolveMigrationSupportEmail()
		vaultLine := "No (collaborator invites only)"
		if vAttached {
			vaultLine = "Yes — AES-256 Encrypted Vault attached (view & wipe inside Owner Admin)"
		}
		lines := []string{
			fmt.Sprintf("Client: %s (%s)", uName, uEmail),
			fmt.Sprintf("Topic: %s", subj),
			fmt.Sprintf("Stack: %s | %s -> %s", sName, cPlat, tPlat),
			fmt.Sprintf("DNS Registrar: %s | Preserve MX Email: %v", strings.ToUpper(dProv), pMX),
			fmt.Sprintf("Handoff Steps Completed: %s", chk),
			fmt.Sprintf("Encrypted Vault: %s", vaultLine),
		}
		if cSpend != "" || eSav != "" {
			lines = append(lines, fmt.Sprintf("Spend: %s | Est. Savings: %s", cSpend, eSav))
		}
		lines = append(lines, "", "Message:", msg, "", "Open in Owner Admin: https://mic-live.onrender.com/app/admin")
		_, _ = auth.SendAlertEmail(to, "[MIC Async Migration] "+subj, "New All-At-Once Migration Request", lines)
	}(userEmail, senderName, subject, siteName, currPlat, targPlat, currSpend, estSavings, dnsProv, checklist, preserveMX, hasVault, body)

	writeJSON(w, http.StatusCreated, map[string]any{
		"thread_id":  threadID,
		"created_at": createdAt.UTC().Format(time.RFC3339),
	})
}

func (s *Server) loadMigrationThreadWithMessages(r *http.Request, threadID, scopeUserID string, isAdminView bool) (migrationThreadItem, []migrationMessageItem, error) {
	var it migrationThreadItem
	var vaultCipher string
	var vaultUpdated sql.NullTime
	var lastAt, createdAt time.Time

	query := `
		SELECT
			t.id, t.user_id, u.email, COALESCE(u.name, ''), COALESCE(u.plan, 'free'),
			t.subject, t.site_name, t.current_platform, t.target_platform,
			t.current_spend, t.estimated_savings,
			t.source_type, t.dns_provider, t.preserve_mx, t.repo_or_backup_url,
			t.handoff_checklist, t.authorized_by_owner, t.vault_ciphertext, t.vault_updated_at,
			t.status, t.quote_display, t.payment_url,
			t.unread_by_admin, t.unread_by_user, t.last_message_at, t.created_at
		FROM migration_threads t
		JOIN users u ON u.id = t.user_id
		WHERE t.id = $1`
	args := []any{threadID}
	if !isAdminView {
		query += ` AND t.user_id = $2`
		args = append(args, scopeUserID)
	}

	err := s.db.QueryRowContext(r.Context(), query, args...).Scan(
		&it.ID, &it.UserID, &it.UserEmail, &it.UserName, &it.UserPlan,
		&it.Subject, &it.SiteName, &it.CurrentPlatform, &it.TargetPlatform,
		&it.CurrentSpend, &it.EstimatedSavings,
		&it.SourceType, &it.DNSProvider, &it.PreserveMX, &it.RepoOrBackupURL,
		&it.HandoffChecklist, &it.AuthorizedByOwner, &vaultCipher, &vaultUpdated,
		&it.Status, &it.QuoteDisplay, &it.PaymentURL,
		&it.UnreadByAdmin, &it.UnreadByUser, &lastAt, &createdAt,
	)
	if err != nil {
		return it, nil, err
	}
	it.LastMessageAt = lastAt.UTC().Format(time.RFC3339)
	it.CreatedAt = createdAt.UTC().Format(time.RFC3339)
	if !isAdminView {
		it.UserEmail = ""
		it.UserPlan = ""
	}

	// Enforce 72-hour automatic self-destruct on encrypted temporary credentials
	if vaultCipher != "" {
		expired := vaultUpdated.Valid && time.Since(vaultUpdated.Time) > migrationVaultTTL
		if expired || it.Status == "completed" || it.Status == "closed" {
			_, _ = s.db.ExecContext(r.Context(), `UPDATE migration_threads SET vault_ciphertext = '', vault_updated_at = NULL WHERE id = $1`, threadID)
			vaultCipher = ""
		} else {
			it.HasVault = true
			if vaultUpdated.Valid {
				it.VaultExpiresAt = vaultUpdated.Time.Add(migrationVaultTTL).UTC().Format(time.RFC3339)
			}
			if isAdminView {
				if plain, decErr := decryptMigrationVault(vaultCipher); decErr == nil {
					it.VaultPlaintext = plain
				}
			}
		}
	}

	// Neon-friendly read receipt: only issue an UPDATE when the unread flag is actually true!
	if isAdminView && it.UnreadByAdmin {
		_, _ = s.db.ExecContext(r.Context(), `UPDATE migration_threads SET unread_by_admin = false WHERE id = $1 AND unread_by_admin = true`, threadID)
		it.UnreadByAdmin = false
	} else if !isAdminView && it.UnreadByUser {
		_, _ = s.db.ExecContext(r.Context(), `UPDATE migration_threads SET unread_by_user = false WHERE id = $1 AND user_id = $2 AND unread_by_user = true`, threadID, scopeUserID)
		it.UnreadByUser = false
	}

	mRows, err := s.db.QueryContext(r.Context(), `
		SELECT id, thread_id, sender_role, sender_name, body, created_at
		FROM migration_messages
		WHERE thread_id = $1
		ORDER BY created_at ASC
		LIMIT 300
	`, threadID)
	if err != nil {
		return it, nil, err
	}
	defer mRows.Close()

	msgs := make([]migrationMessageItem, 0)
	for mRows.Next() {
		var m migrationMessageItem
		var ts time.Time
		if mRows.Scan(&m.ID, &m.ThreadID, &m.SenderRole, &m.SenderName, &m.Body, &ts) == nil {
			m.CreatedAt = ts.UTC().Format(time.RFC3339)
			msgs = append(msgs, m)
		}
	}
	it.MessageCount = len(msgs)
	return it, msgs, nil
}

// GET /api/migrations/{id} — Load user's private migration chat thread + messages.
func (s *Server) handleGetMigrationThread(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	threadID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(threadID) {
		writeError(w, http.StatusBadRequest, "Invalid chat thread ID")
		return
	}
	th, msgs, err := s.loadMigrationThreadWithMessages(r, threadID, userID, false)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Migration chat not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to load chat messages")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread":   th,
		"messages": msgs,
	})
}

// PUT /api/migrations/{id}/vault — User updates or adds encrypted auto-wiping temporary credentials on an existing thread.
func (s *Server) handlePutMigrationUserVault(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	threadID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(threadID) {
		writeError(w, http.StatusBadRequest, "Invalid chat thread ID")
		return
	}
	var req struct {
		VaultCredentials string `json:"vault_credentials"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	cipherText, err := encryptMigrationVault(req.VaultCredentials)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to encrypt vault")
		return
	}
	var vaultTS any
	if cipherText != "" {
		vaultTS = time.Now().UTC()
	}
	res, err := s.db.ExecContext(r.Context(), `
		UPDATE migration_threads
		SET vault_ciphertext = $3,
		    vault_updated_at = $4,
		    unread_by_admin = true,
		    last_message_at = now()
		WHERE id = $1 AND user_id = $2
	`, threadID, userID, cipherText, vaultTS)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to update vault")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "Migration chat not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"has_vault": cipherText != ""})
}

// DELETE /api/migrations/{id}/vault — User permanently wipes temporary vault credentials immediately.
func (s *Server) handleWipeMigrationUserVault(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	threadID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(threadID) {
		writeError(w, http.StatusBadRequest, "Invalid chat thread ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `
		UPDATE migration_threads
		SET vault_ciphertext = '', vault_updated_at = NULL
		WHERE id = $1 AND user_id = $2
	`, threadID, userID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to wipe vault")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "Migration chat not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"wiped": true})
}

// DELETE /api/admin/migrations/{id}/vault — Owner Admin permanently wipes temporary vault credentials immediately.
func (s *Server) handleAdminWipeMigrationVault(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(threadID) {
		writeError(w, http.StatusBadRequest, "Invalid chat thread ID")
		return
	}
	res, err := s.db.ExecContext(r.Context(), `
		UPDATE migration_threads
		SET vault_ciphertext = '', vault_updated_at = NULL
		WHERE id = $1
	`, threadID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to wipe vault")
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		writeError(w, http.StatusNotFound, "Migration chat not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"wiped": true})
}

// POST /api/migrations/{id}/messages — Send a user reply inside their private migration thread.
func (s *Server) handlePostMigrationUserMessage(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	threadID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(threadID) {
		writeError(w, http.StatusBadRequest, "Invalid chat thread ID")
		return
	}
	if !s.checkRateLimit("mig_msg:"+userID, 25, 5*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Sending messages too quickly. Please wait a moment.")
		return
	}

	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	body, err := validateMigrationChatMessage(req.Message)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var subject, userEmail, userName string
	err = s.db.QueryRowContext(r.Context(), `
		SELECT t.subject, u.email, COALESCE(u.name, '')
		FROM migration_threads t
		JOIN users u ON u.id = t.user_id
		WHERE t.id = $1 AND t.user_id = $2
	`, threadID, userID).Scan(&subject, &userEmail, &userName)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Migration chat not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to verify chat thread")
		return
	}

	senderName := strings.TrimSpace(userName)
	if senderName == "" {
		senderName = userEmail
	}

	var msgID string
	var ts time.Time
	err = s.db.QueryRowContext(r.Context(), `
		INSERT INTO migration_messages (thread_id, sender_role, sender_name, body)
		VALUES ($1, 'user', $2, $3)
		RETURNING id, created_at
	`, threadID, senderName, body).Scan(&msgID, &ts)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to send message")
		return
	}

	_, _ = s.db.ExecContext(r.Context(), `
		UPDATE migration_threads
		SET unread_by_admin = true,
		    last_message_at = now(),
		    status = CASE WHEN status = 'closed' THEN 'open' ELSE status END
		WHERE id = $1
	`, threadID)

	if s.checkRateLimit("mig_notify_adm:"+threadID, 1, 10*time.Minute) {
		go func(uEmail, uName, subj, msg string) {
			lines := []string{
				fmt.Sprintf("From: %s (%s)", uName, uEmail),
				fmt.Sprintf("Thread: %s", subj),
				"",
				msg,
				"",
				"Reply in Owner Admin: https://mic-live.onrender.com/app/admin",
			}
			_, _ = auth.SendAlertEmail(resolveMigrationSupportEmail(), "[MIC Chat Reply] "+subj, "New Client Message in Migration Chat", lines)
		}(userEmail, senderName, subject, body)
	}

	writeJSON(w, http.StatusCreated, migrationMessageItem{
		ID:         msgID,
		ThreadID:   threadID,
		SenderRole: "user",
		SenderName: senderName,
		Body:       body,
		CreatedAt:  ts.UTC().Format(time.RFC3339),
	})
}

// GET /api/admin/migrations — Owner Admin inbox of all private migration chat threads.
func (s *Server) handleAdminListMigrationThreads(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.QueryContext(r.Context(), `
		SELECT
			t.id,
			t.user_id,
			u.email,
			COALESCE(u.name, ''),
			COALESCE(u.plan, 'free'),
			t.subject,
			t.site_name,
			t.current_platform,
			t.target_platform,
			t.current_spend,
			t.estimated_savings,
			t.source_type,
			t.dns_provider,
			t.preserve_mx,
			t.repo_or_backup_url,
			t.handoff_checklist,
			t.authorized_by_owner,
			(t.vault_ciphertext <> ''),
			t.status,
			t.quote_display,
			t.payment_url,
			t.unread_by_admin,
			t.unread_by_user,
			(SELECT COUNT(*) FROM migration_messages m WHERE m.thread_id = t.id)::int,
			COALESCE((SELECT left(m.body, 120) FROM migration_messages m WHERE m.thread_id = t.id ORDER BY m.created_at DESC LIMIT 1), ''),
			t.last_message_at,
			t.created_at
		FROM migration_threads t
		JOIN users u ON u.id = t.user_id
		ORDER BY t.unread_by_admin DESC, t.last_message_at DESC
		LIMIT 100
	`)
	if err != nil {
		log.Printf("admin list migration threads error: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to load admin migration inbox")
		return
	}
	defer rows.Close()

	threads := make([]migrationThreadItem, 0)
	unreadTotal := 0
	for rows.Next() {
		var it migrationThreadItem
		var lastAt, createdAt time.Time
		if err := rows.Scan(
			&it.ID, &it.UserID, &it.UserEmail, &it.UserName, &it.UserPlan,
			&it.Subject, &it.SiteName, &it.CurrentPlatform, &it.TargetPlatform,
			&it.CurrentSpend, &it.EstimatedSavings,
			&it.SourceType, &it.DNSProvider, &it.PreserveMX, &it.RepoOrBackupURL,
			&it.HandoffChecklist, &it.AuthorizedByOwner, &it.HasVault,
			&it.Status, &it.QuoteDisplay, &it.PaymentURL,
			&it.UnreadByAdmin, &it.UnreadByUser,
			&it.MessageCount, &it.LastPreview, &lastAt, &createdAt,
		); err != nil {
			continue
		}
		it.LastMessageAt = lastAt.UTC().Format(time.RFC3339)
		it.CreatedAt = createdAt.UTC().Format(time.RFC3339)
		if it.UnreadByAdmin {
			unreadTotal++
		}
		threads = append(threads, it)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"threads":      threads,
		"unread_total": unreadTotal,
	})
}

// GET /api/admin/migrations/{id} — Load full thread + decrypted vault + messages in Owner Admin.
func (s *Server) handleAdminGetMigrationThread(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(threadID) {
		writeError(w, http.StatusBadRequest, "Invalid chat thread ID")
		return
	}
	th, msgs, err := s.loadMigrationThreadWithMessages(r, threadID, "", true)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Migration chat not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to load thread details")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"thread":   th,
		"messages": msgs,
	})
}

// POST /api/admin/migrations/{id}/messages — Owner Admin sends a reply to the user's private migration chat.
func (s *Server) handleAdminPostMigrationMessage(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(threadID) {
		writeError(w, http.StatusBadRequest, "Invalid chat thread ID")
		return
	}

	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	body, err := validateMigrationChatMessage(req.Message)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	var userEmail, subject string
	err = s.db.QueryRowContext(r.Context(), `
		SELECT u.email, t.subject
		FROM migration_threads t
		JOIN users u ON u.id = t.user_id
		WHERE t.id = $1
	`, threadID).Scan(&userEmail, &subject)
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "Migration chat not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to load thread")
		return
	}

	var msgID string
	var ts time.Time
	err = s.db.QueryRowContext(r.Context(), `
		INSERT INTO migration_messages (thread_id, sender_role, sender_name, body)
		VALUES ($1, 'admin', 'MIC Support', $2)
		RETURNING id, created_at
	`, threadID, body).Scan(&msgID, &ts)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to send admin reply")
		return
	}

	_, _ = s.db.ExecContext(r.Context(), `
		UPDATE migration_threads
		SET unread_by_user = true,
		    unread_by_admin = false,
		    last_message_at = now()
		WHERE id = $1
	`, threadID)

	if s.checkRateLimit("mig_notify_usr:"+threadID, 1, 10*time.Minute) {
		go func(uEmail, subj, msg string) {
			lines := []string{
				fmt.Sprintf("Topic: %s", subj),
				"",
				"MIC Support replied in your private migration chat:",
				msg,
				"",
				"Open your private chat: https://mic-live.onrender.com/app/migrations",
			}
			_, _ = auth.SendAlertEmail(uEmail, "New reply from MIC Support", "MIC Support Replied", lines)
		}(userEmail, subject, body)
	}

	writeJSON(w, http.StatusCreated, migrationMessageItem{
		ID:         msgID,
		ThreadID:   threadID,
		SenderRole: "admin",
		SenderName: "MIC Support",
		Body:       body,
		CreatedAt:  ts.UTC().Format(time.RFC3339),
	})
}

// PATCH /api/admin/migrations/{id} — Update thread status, official quote display, and Paystack payment URL.
// Automatically wipes any AES-256 temporary credentials vault when status becomes 'completed' or 'closed'.
func (s *Server) handleAdminUpdateMigrationThread(w http.ResponseWriter, r *http.Request) {
	threadID := strings.TrimSpace(r.PathValue("id"))
	if !isValidUUID(threadID) {
		writeError(w, http.StatusBadRequest, "Invalid chat thread ID")
		return
	}

	var req struct {
		Status       string `json:"status"`
		QuoteDisplay string `json:"quote_display"`
		PaymentURL   string `json:"payment_url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}

	status, ok := validateMigrationStatus(req.Status)
	if !ok {
		writeError(w, http.StatusBadRequest, "Invalid status (expected open, quoted, in_progress, completed, or closed)")
		return
	}
	payURL, err := validateMigrationPaymentURL(req.PaymentURL)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	quoteText := clampCleanLine(req.QuoteDisplay, 80)
	autoWipe := status == "completed" || status == "closed"

	res, err := s.db.ExecContext(r.Context(), `
		UPDATE migration_threads
		SET status = $2,
		    quote_display = $3,
		    payment_url = $4,
		    vault_ciphertext = CASE WHEN $5 THEN '' ELSE vault_ciphertext END,
		    vault_updated_at = CASE WHEN $5 THEN NULL ELSE vault_updated_at END,
		    unread_by_user = CASE WHEN $3 <> '' THEN true ELSE unread_by_user END
		WHERE id = $1
	`, threadID, status, quoteText, payURL, autoWipe)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "Unable to update migration thread")
		return
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		writeError(w, http.StatusNotFound, "Migration chat not found")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"status":        status,
		"quote_display": quoteText,
		"payment_url":   payURL,
		"vault_wiped":   autoWipe,
	})
}
