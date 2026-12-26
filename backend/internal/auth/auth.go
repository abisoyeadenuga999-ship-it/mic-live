package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	"golang.org/x/crypto/bcrypt"
)

var disposableDomains = map[string]struct{}{
	"10min.example":      {},
	"10minutemail.com":   {},
	"10minutemail.net":   {},
	"20minutemail.com":   {},
	"burnermail.io":      {},
	"dispostable.com":    {},
	"discard.email":      {},
	"emailondeck.com":    {},
	"fakeinbox.com":      {},
	"getairmail.com":     {},
	"getnada.com":        {},
	"guerrillamail.biz":  {},
	"guerrillamail.com":  {},
	"guerrillamail.de":   {},
	"guerrillamail.info": {},
	"guerrillamail.net":  {},
	"guerrillamail.org":  {},
	"harakirimail.com":   {},
	"inboxbear.com":      {},
	"jetable.org":        {},
	"mailcatch.com":      {},
	"maildrop.cc":        {},
	"mailinator.com":     {},
	"mailnesia.com":      {},
	"mailnull.com":       {},
	"mintemail.com":      {},
	"mohmal.com":         {},
	"mytemp.email":       {},
	"nada.email":         {},
	"sharklasers.com":    {},
	"spam4.me":           {},
	"spamgourmet.com":    {},
	"temp-mail.io":       {},
	"temp-mail.org":      {},
	"tempail.com":        {},
	"tempmail.com":       {},
	"tempmail.dev":       {},
	"tempmail.net":       {},
	"tempmailo.com":      {},
	"throwawaymail.com":  {},
	"trashmail.com":      {},
	"trashmail.net":      {},
	"yopmail.com":        {},
	"yopmail.fr":         {},
	"yopmail.net":        {},
}

// IsDisposableEmail blocks throwaway email services while allowing real providers and Apple Private Relay.
func IsDisposableEmail(email string) bool {
	at := strings.LastIndex(email, "@")
	if at < 0 || at == len(email)-1 {
		return false
	}
	domain := strings.ToLower(strings.TrimSpace(email[at+1:]))
	if domain == "privaterelay.appleid.com" {
		return false
	}
	if _, blocked := disposableDomains[domain]; blocked {
		return true
	}
	for d := range disposableDomains {
		if strings.HasSuffix(domain, "."+d) {
			return true
		}
	}
	return strings.HasPrefix(domain, "10min") || strings.Contains(domain, "tempmail") || strings.Contains(domain, "throwaway")
}

func HashPassword(plain string) (string, error) {
	b, err := bcrypt.GenerateFromPassword([]byte(plain), bcrypt.DefaultCost)
	if err != nil {
		return "", fmt.Errorf("bcrypt hash: %w", err)
	}
	return string(b), nil
}

func CheckPassword(hash, plain string) bool {
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(plain)) == nil
}

// NewSessionToken returns (rawTokenForClient, sha256HashForDB).
func NewSessionToken() (string, string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", "", fmt.Errorf("generate token: %w", err)
	}
	raw := hex.EncodeToString(buf)
	return raw, HashToken(raw), nil
}

// NewSiteAPIKey generates a per-site ingestion key ("mic_live_<48-hex>"), its display prefix, and SHA-256 hash.
// Rule 3: Only prefix and key_hash are ever persisted in PostgreSQL; rawKey is shown once.
func NewSiteAPIKey() (rawKey, prefix, keyHash string, err error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate site key: %w", err)
	}
	rawKey = "mic_live_" + hex.EncodeToString(buf)
	prefix = rawKey[:17]
	keyHash = HashToken(rawKey)
	return rawKey, prefix, keyHash, nil
}

// NewWebhookToken generates a per-endpoint inbound budget-alert webhook token ("mic_whk_<48-hex>"),
// its display prefix, and SHA-256 hash. Rule 7: Only prefix and token_hash are persisted in PostgreSQL.
func NewWebhookToken() (rawToken, prefix, tokenHash string, err error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", "", "", fmt.Errorf("generate webhook token: %w", err)
	}
	rawToken = "mic_whk_" + hex.EncodeToString(buf)
	prefix = rawToken[:16]
	tokenHash = HashToken(rawToken)
	return rawToken, prefix, tokenHash, nil
}

func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}
