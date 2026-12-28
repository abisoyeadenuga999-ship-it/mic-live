package auth

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/smtp"
	"os"
	"strings"
	"time"
)

const (
	OTPTTL               = 3 * time.Minute
	OTPRequestWindow     = 15 * time.Minute
	OTPMaxRequests       = 3
	OTPResendCooldown    = 30 * time.Second
	OTPMaxVerifyAttempts = 5
)

var (
	ErrSMTPNotConfigured = errors.New("smtp not configured")
	otpHTTPClient        = &http.Client{Timeout: 12 * time.Second}
)

// NewOTPCode returns a cryptographically uniform 6-digit code ("000000"-"999999") and its SHA-256 hash.
func NewOTPCode() (code, codeHash string, err error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return "", "", fmt.Errorf("generate otp: %w", err)
	}
	code = fmt.Sprintf("%06d", n.Int64())
	return code, HashToken(code), nil
}

// SendVerificationEmail delivers the 6-digit signup OTP using:
//  1. Brevo Transactional HTTPS API (port 443) when BREVO_API_KEY + OTP_FROM_EMAIL are set (works on Render Free & any ISP)
//  2. Resend HTTPS API (port 443) when RESEND_API_KEY + OTP_FROM_EMAIL are set
//  3. Standard TLS/STARTTLS SMTP when SMTP_HOST + SMTP_USER + SMTP_PASS are set
//  4. Server-side container log fallback on airgapped/local unconfigured installs
func SendVerificationEmail(toEmail, toName, code string) (bool, error) {
	return sendOTPEmail(
		toEmail,
		toName,
		code,
		fmt.Sprintf("MIC verification code: %s", code),
		"Your My Incurred Cost (MIC) signup verification code is:",
		"Use this 6-digit verification code to confirm your <strong>My Incurred Cost</strong> account:",
		"If you did not request an account, you can safely ignore this email.",
		"Verification",
	)
}

// SendPasswordResetEmail delivers a 6-digit password recovery OTP via the same Brevo/Resend/SMTP pipeline (UI-4).
func SendPasswordResetEmail(toEmail, toName, code string) (bool, error) {
	return sendOTPEmail(
		toEmail,
		toName,
		code,
		fmt.Sprintf("MIC password reset code: %s", code),
		"Your My Incurred Cost (MIC) password reset code is:",
		"Use this 6-digit code to reset your <strong>My Incurred Cost</strong> password:",
		"If you did not request a password reset, you can safely ignore this email — your password has not changed.",
		"Password reset",
	)
}

// SendAlertEmail sends a proactive spend-spike or weekly digest email via Brevo HTTPS / Resend / SMTP (AI-8).
func SendAlertEmail(toEmail, subject, headline string, lines []string) (bool, error) {
	cleanSubj := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(subject, "\r", ""), "\n", ""))
	if cleanSubj == "" {
		cleanSubj = "MIC Cost Alert"
	}
	textParts := append([]string{headline, ""}, lines...)
	textParts = append(textParts, "", "View your live ledger: https://mic-live.onrender.com/app", "MIC — My Incurred Cost")
	textBody := strings.Join(textParts, "\r\n")

	var htmlItems strings.Builder
	for _, ln := range lines {
		htmlItems.WriteString(`<p style="margin:0 0 8px;color:#111315;font-size:14px;line-height:1.5;">` + html.EscapeString(ln) + `</p>`)
	}
	htmlBody := fmt.Sprintf(`<!doctype html>
<html><body style="margin:0;padding:24px;background:#f6f7f8;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;color:#111315;">
  <div style="max-width:520px;margin:0 auto;background:#ffffff;border:1px solid #dfe3e8;border-radius:8px;padding:26px;">
    <div style="font-family:ui-monospace,Menlo,monospace;font-weight:700;font-size:18px;letter-spacing:0.06em;margin-bottom:14px;">MI<span style="color:#dc2626;">C</span></div>
    <h2 style="margin:0 0 12px;font-size:16px;color:#111315;">%s</h2>
    %s
    <div style="margin-top:18px;padding-top:14px;border-top:1px solid #dfe3e8;font-size:12px;color:#6e7781;">
      Open dashboard: <a href="https://mic-live.onrender.com/app/ranking" style="color:#111315;">https://mic-live.onrender.com/app/ranking</a>
    </div>
  </div>
</body></html>`, html.EscapeString(headline), htmlItems.String())

	fromName := strings.TrimSpace(os.Getenv("OTP_FROM_NAME"))
	if fromName == "" {
		fromName = "Myincurredcost"
	}
	fromEmail := strings.TrimSpace(os.Getenv("OTP_FROM_EMAIL"))
	if fromEmail == "" {
		fromEmail = strings.TrimSpace(os.Getenv("SMTP_FROM"))
	}

	if brevoKey := strings.TrimSpace(os.Getenv("BREVO_API_KEY")); brevoKey != "" && fromEmail != "" {
		if err := sendViaBrevoHTTPS(brevoKey, fromName, fromEmail, toEmail, "", cleanSubj, textBody, htmlBody); err != nil {
			return false, err
		}
		return true, nil
	}
	if resendKey := strings.TrimSpace(os.Getenv("RESEND_API_KEY")); resendKey != "" && fromEmail != "" {
		if err := sendViaResendHTTPS(resendKey, fromName, fromEmail, toEmail, cleanSubj, textBody, htmlBody); err != nil {
			return false, err
		}
		return true, nil
	}
	host := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	port := strings.TrimSpace(os.Getenv("SMTP_PORT"))
	user := strings.TrimSpace(os.Getenv("SMTP_USER"))
	pass := os.Getenv("SMTP_PASS")
	from := strings.TrimSpace(os.Getenv("SMTP_FROM"))
	if port == "" {
		port = "465"
	}
	if from == "" {
		from = user
	}
	if host == "" || user == "" || pass == "" {
		log.Printf("[MIC-ALERT] %s -> %s: %s", cleanSubj, toEmail, headline)
		return false, nil
	}
	return sendViaSMTP(host, port, user, pass, from, fromName, toEmail, cleanSubj, textBody)
}

func sendOTPEmail(toEmail, toName, code, subject, plainLead, htmlLead, footerNote, logKind string) (bool, error) {
	cleanName := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(toName, "\r", ""), "\n", ""))
	greeting := "Hello,"
	if cleanName != "" {
		greeting = fmt.Sprintf("Hello %s,", cleanName)
	}

	textBody := strings.Join([]string{
		greeting,
		"",
		plainLead,
		"",
		"    " + code,
		"",
		"This code expires in 3 minutes.",
		footerNote,
		"",
		"MIC — My Incurred Cost",
	}, "\r\n")

	htmlBody := buildOTPHTML(cleanName, code, htmlLead, footerNote)

	fromName := strings.TrimSpace(os.Getenv("OTP_FROM_NAME"))
	if fromName == "" {
		fromName = "Myincurredcost"
	}
	fromEmail := strings.TrimSpace(os.Getenv("OTP_FROM_EMAIL"))
	if fromEmail == "" {
		fromEmail = strings.TrimSpace(os.Getenv("SMTP_FROM"))
	}

	// 1. Brevo HTTPS API (Port 443 — never blocked by Render Free or ISP firewalls)
	if brevoKey := strings.TrimSpace(os.Getenv("BREVO_API_KEY")); brevoKey != "" && fromEmail != "" {
		if err := sendViaBrevoHTTPS(brevoKey, fromName, fromEmail, toEmail, cleanName, subject, textBody, htmlBody); err != nil {
			return false, err
		}
		return true, nil
	}

	// 2. Resend HTTPS API (Port 443 — custom domain sender)
	if resendKey := strings.TrimSpace(os.Getenv("RESEND_API_KEY")); resendKey != "" && fromEmail != "" {
		if err := sendViaResendHTTPS(resendKey, fromName, fromEmail, toEmail, subject, textBody, htmlBody); err != nil {
			return false, err
		}
		return true, nil
	}

	// 3. Standard TLS / STARTTLS SMTP
	host := strings.TrimSpace(os.Getenv("SMTP_HOST"))
	port := strings.TrimSpace(os.Getenv("SMTP_PORT"))
	user := strings.TrimSpace(os.Getenv("SMTP_USER"))
	pass := os.Getenv("SMTP_PASS")
	from := strings.TrimSpace(os.Getenv("SMTP_FROM"))
	if port == "" {
		port = "465"
	}
	if from == "" {
		from = user
	}

	if host == "" || user == "" || pass == "" {
		log.Printf("[MIC-OTP] %s code for %s: %s (valid for 3m; set BREVO_API_KEY or SMTP_* in .env for live email delivery)", logKind, toEmail, code)
		return false, nil
	}

	return sendViaSMTP(host, port, user, pass, from, fromName, toEmail, subject, textBody)
}

func sendViaBrevoHTTPS(apiKey, fromName, fromEmail, toEmail, toName, subject, textBody, htmlBody string) error {
	toEntry := map[string]string{"email": toEmail}
	if toName != "" {
		toEntry["name"] = toName
	}
	payload, _ := json.Marshal(map[string]any{
		"sender": map[string]string{
			"name":  fromName,
			"email": fromEmail,
		},
		"to":          []map[string]string{toEntry},
		"subject":     subject,
		"textContent": textBody,
		"htmlContent": htmlBody,
	})

	req, err := http.NewRequest(http.MethodPost, "https://api.brevo.com/v3/smtp/email", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("brevo request build: %w", err)
	}
	req.Header.Set("api-key", apiKey)
	req.Header.Set("accept", "application/json")
	req.Header.Set("content-type", "application/json")

	resp, err := otpHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("brevo https send: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("brevo HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func sendViaResendHTTPS(apiKey, fromName, fromEmail, toEmail, subject, textBody, htmlBody string) error {
	payload, _ := json.Marshal(map[string]any{
		"from":    fmt.Sprintf("%s <%s>", sanitizeHeader(fromName), sanitizeHeader(fromEmail)),
		"to":      []string{toEmail},
		"subject": subject,
		"text":    textBody,
		"html":    htmlBody,
	})

	req, err := http.NewRequest(http.MethodPost, "https://api.resend.com/emails", bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("resend request build: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := otpHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("resend https send: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("resend HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	return nil
}

func sendViaSMTP(host, port, user, pass, from, fromName, toEmail, subject, body string) (bool, error) {
	msg := strings.Join([]string{
		fmt.Sprintf("From: %s <%s>", sanitizeHeader(fromName), sanitizeHeader(from)),
		fmt.Sprintf("To: %s", sanitizeHeader(toEmail)),
		fmt.Sprintf("Subject: %s", sanitizeHeader(subject)),
		"MIME-Version: 1.0",
		"Content-Type: text/plain; charset=\"UTF-8\"",
		"",
		body,
	}, "\r\n")

	addr := net.JoinHostPort(host, port)
	tlsCfg := &tls.Config{
		ServerName: host,
		MinVersion: tls.VersionTLS12,
	}

	var client *smtp.Client
	if port == "465" {
		dialer := &net.Dialer{Timeout: 10 * time.Second}
		tlsConn, err := tls.DialWithDialer(dialer, "tcp", addr, tlsCfg)
		if err != nil {
			return false, fmt.Errorf("smtp tls dial: %w", err)
		}
		defer tlsConn.Close()
		c, err := smtp.NewClient(tlsConn, host)
		if err != nil {
			return false, fmt.Errorf("smtp client: %w", err)
		}
		client = c
	} else {
		conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
		if err != nil {
			return false, fmt.Errorf("smtp dial: %w", err)
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
		c, err := smtp.NewClient(conn, host)
		if err != nil {
			return false, fmt.Errorf("smtp client: %w", err)
		}
		if ok, _ := c.Extension("STARTTLS"); ok {
			if err := c.StartTLS(tlsCfg); err != nil {
				_ = c.Close()
				return false, fmt.Errorf("smtp starttls: %w", err)
			}
		}
		client = c
	}
	defer client.Close()

	if ok, _ := client.Extension("AUTH"); ok {
		if err := client.Auth(smtp.PlainAuth("", user, pass, host)); err != nil {
			return false, fmt.Errorf("smtp auth: %w", err)
		}
	}
	if err := client.Mail(from); err != nil {
		return false, fmt.Errorf("smtp mail from: %w", err)
	}
	if err := client.Rcpt(toEmail); err != nil {
		return false, fmt.Errorf("smtp rcpt to: %w", err)
	}
	wc, err := client.Data()
	if err != nil {
		return false, fmt.Errorf("smtp data: %w", err)
	}
	if _, err := wc.Write([]byte(msg)); err != nil {
		_ = wc.Close()
		return false, fmt.Errorf("smtp write: %w", err)
	}
	if err := wc.Close(); err != nil {
		return false, fmt.Errorf("smtp close data: %w", err)
	}
	_ = client.Quit()
	return true, nil
}

func buildOTPHTML(cleanName, code, htmlLead, footerNote string) string {
	greet := "Hello,"
	if cleanName != "" {
		greet = "Hello " + html.EscapeString(cleanName) + ","
	}
	return fmt.Sprintf(`<!doctype html>
<html>
<body style="margin:0;padding:24px;background:#f6f7f8;font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Roboto,sans-serif;color:#111315;">
  <div style="max-width:460px;margin:0 auto;background:#ffffff;border:1px solid #dfe3e8;border-radius:8px;padding:28px;">
    <div style="font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-weight:700;font-size:18px;letter-spacing:0.06em;margin-bottom:18px;">
      MI<span style="color:#dc2626;">C</span>
    </div>
    <p style="margin:0 0 12px;font-size:14px;color:#454c54;">%s</p>
    <p style="margin:0 0 16px;font-size:14px;color:#111315;">%s</p>
    <div style="background:#eff1f3;border:1px solid #c2c8d0;border-radius:6px;padding:14px 18px;text-align:center;font-family:ui-monospace,SFMono-Regular,Menlo,monospace;font-size:26px;font-weight:700;letter-spacing:0.28em;color:#111315;margin-bottom:16px;">
      %s
    </div>
    <p style="margin:0;font-size:12.5px;color:#6e7781;">Valid for <strong>3 minutes</strong>. %s</p>
  </div>
</body>
</html>`, greet, htmlLead, html.EscapeString(code), html.EscapeString(footerNote))
}

func sanitizeHeader(s string) string {
	s = strings.ReplaceAll(s, "\r", "")
	return strings.ReplaceAll(s, "\n", "")
}
