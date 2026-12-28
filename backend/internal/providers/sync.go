package providers

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bisoye/mic/backend/internal/awsce"
	"github.com/bisoye/mic/backend/internal/billing"
	"github.com/bisoye/mic/backend/internal/metering"
)

// ProviderConfig holds non-secret provider metadata stored in integrations.config (Rule 7).
type ProviderConfig struct {
	// Shared optional fields
	TagKey    string `json:"tag_key,omitempty"`
	FXRateUSD string `json:"fx_rate_usd,omitempty"`

	// GCP (BigQuery Billing Export)
	ProjectID       string `json:"project_id,omitempty"`
	BigQueryDataset string `json:"bigquery_dataset,omitempty"`
	BillingTable    string `json:"billing_table,omitempty"`

	// Azure (Cost Management Reader)
	SubscriptionID string `json:"subscription_id,omitempty"`
	TenantID       string `json:"tenant_id,omitempty"`
	ClientID       string `json:"client_id,omitempty"`
	BlobContainer  string `json:"blob_container,omitempty"`

	// Cloudflare (Account Billing Read)
	AccountID string `json:"account_id,omitempty"`

	// Vercel (Billing / Enterprise Viewer)
	TeamID string `json:"team_id,omitempty"`

	// cPanel Shared Hosting (UAPI :2083 Disk Space, Bandwidth & Pro-Rated Plan Cost)
	CPanelHost     string `json:"cpanel_host,omitempty"`
	CPanelUsername string `json:"cpanel_username,omitempty"`
	MonthlyPlanUSD string `json:"monthly_plan_usd,omitempty"`
	SiteTagValue   string `json:"site_tag_value,omitempty"`

	// Custom Domain / Any Hosting Provider (Render, DigitalOcean, Hostinger, Namecheap, Railway, Netlify, WordPress, VPS, etc.)
	DomainName      string `json:"domain_name,omitempty"`
	HostName        string `json:"host_name,omitempty"`
	AnnualDomainUSD string `json:"annual_domain_usd,omitempty"`
}

type SyncResult struct {
	IntegrationID string    `json:"integration_id"`
	Provider      string    `json:"provider"`
	LinesUpserted int       `json:"lines_upserted"`
	Snapshots     int64     `json:"snapshots_captured"`
	PeriodStart   string    `json:"period_start"`
	PeriodEnd     string    `json:"period_end"`
	CostAsOf      time.Time `json:"cost_as_of"`
	SyncedAt      time.Time `json:"synced_at"`
	DemoMode      bool      `json:"demo_mode"`
}

type rawCostLine struct {
	Service    string
	TagKey     string
	TagValue   string
	Amount     string // exact decimal string for numeric(20,8)
	Currency   string
	UsageStart time.Time
	UsageEnd   time.Time
	LineKey    string
}

type siteTag struct {
	ID       string
	TagKey   string
	TagValue string
}

var (
	envNameRe   = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,63}$`)
	fxDecimalRe = regexp.MustCompile(`^\d{1,8}(\.\d{1,8})?$`)
	bqIdentRe   = regexp.MustCompile(`^[A-Za-z0-9_.\-:]{1,160}$`)
	gcpTagKeyRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,64}$`)
	httpClient  = &http.Client{Timeout: 30 * time.Second}

	// SEC-1: Explicit allowlist of environment variables that provider integrations or webhooks may resolve.
	// Prevents arbitrary exfiltration of DATABASE_URL, BREVO_API_KEY, AWS_SECRET_ACCESS_KEY, SMTP_PASS, etc.
	allowedSecretEnvVars = map[string]bool{
		"GCP_ACCESS_TOKEN":     true,
		"AZURE_CLIENT_SECRET":  true,
		"CLOUDFLARE_API_TOKEN": true,
		"VERCEL_API_TOKEN":     true,
		"CPANEL_API_TOKEN":     true,
		"MIC_WEBHOOK_SECRET":   true,
	}

	// SEC-1: Hardened HTTP client for user-supplied cPanel hosts — blocks private/loopback/metadata IPs
	// at socket connect time (preventing DNS-rebinding SSRF) and disables automatic HTTP redirects.
	cpanelHTTPClient = &http.Client{
		Timeout: 20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy: nil, // Never route user-supplied host through internal proxies
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 15 * time.Second,
				Control: func(network, address string, c syscall.RawConn) error {
					host, _, err := net.SplitHostPort(address)
					if err != nil {
						return fmt.Errorf("blocked invalid target address")
					}
					ip := net.ParseIP(host)
					if isBlockedSSRFIP(ip) {
						return fmt.Errorf("blocked private or reserved destination IP")
					}
					return nil
				},
			}).DialContext,
		},
	}
)

func isBlockedSSRFIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		// Block RFC 6598 CGNAT (100.64.0.0/10) and 0.0.0.0/8
		if v4[0] == 0 || (v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127) {
			return true
		}
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}

// ValidateCPanelHost validates and normalizes a user-supplied cPanel host URL (SEC-1 SSRF defense).
// Requires HTTPS, public hostname/IP, no path/query/credentials, and port 2083 or 443 only.
func ValidateCPanelHost(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	if s == "" {
		return "", fmt.Errorf("cPanel host is required")
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") {
		return "", fmt.Errorf("cPanel host must use https://")
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}

	u, err := url.Parse(s)
	if err != nil {
		return "", fmt.Errorf("invalid cPanel host URL")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return "", fmt.Errorf("cPanel host must use https://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("cPanel host must be a bare https://hostname:2083 origin without path or credentials")
	}

	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".localhost") ||
		strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") {
		return "", fmt.Errorf("cPanel host must be a public hostname")
	}
	if ip := net.ParseIP(host); ip != nil && isBlockedSSRFIP(ip) {
		return "", fmt.Errorf("cPanel host cannot point to a private or reserved IP address")
	}

	port := u.Port()
	if port == "" {
		port = "2083"
	}
	if port != "2083" && port != "443" {
		return "", fmt.Errorf("cPanel host port must be 2083 or 443")
	}
	return "https://" + net.JoinHostPort(host, port), nil
}

// DefaultSecretRef returns the Rule 7 environment reference name for each provider.
func DefaultSecretRef(provider string) string {
	switch provider {
	case "aws":
		return "env:AWS_STS_ASSUME_ROLE"
	case "gcp":
		return "env:GCP_ACCESS_TOKEN"
	case "azure":
		return "env:AZURE_CLIENT_SECRET"
	case "cloudflare":
		return "env:CLOUDFLARE_API_TOKEN"
	case "vercel":
		return "env:VERCEL_API_TOKEN"
	case "cpanel":
		return "env:CPANEL_API_TOKEN"
	default:
		return ""
	}
}

// ResolveEnvSecret reads an allowlisted credential from process environment via "env:VAR_NAME".
func ResolveEnvSecret(secretRef, fallbackRef string) (string, string, error) {
	ref := strings.TrimSpace(secretRef)
	if ref == "" {
		ref = fallbackRef
	}
	if !strings.HasPrefix(ref, "env:") {
		return "", ref, fmt.Errorf("secret_ref must use env:<VAR_NAME> format")
	}
	varName := strings.TrimPrefix(ref, "env:")
	if !envNameRe.MatchString(varName) || !allowedSecretEnvVars[varName] {
		return "", ref, fmt.Errorf("secret_ref %s is not an allowed provider secret variable", ref)
	}
	val := strings.TrimSpace(os.Getenv(varName))
	if val == "" {
		return "", ref, fmt.Errorf("environment variable %s is not set", varName)
	}
	return val, ref, nil
}

// SyncIntegration synchronizes any active provider integration (aws, gcp, azure, cloudflare, vercel),
// upserts exact numeric(20,8) cloud_costs rows, and captures refresh_snapshots for the account.
func SyncIntegration(ctx context.Context, db *sql.DB, integrationID, userID string) (*SyncResult, error) {
	var provider, authType, secretRef string
	var cfgBytes []byte
	err := db.QueryRowContext(ctx, `
		SELECT provider, auth_type, config, COALESCE(secret_ref, '')
		FROM integrations
		WHERE id = $1 AND user_id = $2 AND status != 'revoked'
	`, integrationID, userID).Scan(&provider, &authType, &cfgBytes, &secretRef)
	if err != nil {
		return nil, fmt.Errorf("load integration: %w", err)
	}

	// AWS uses the dedicated STS AssumeRole + Cost Explorer SDK implementation
	if provider == "aws" {
		awsRes, err := awsce.SyncIntegration(ctx, db, integrationID, userID)
		if err != nil {
			return nil, err
		}
		snap, snapErr := billing.CaptureRefreshSnapshots(ctx, db, userID, awsRes.SyncedAt)
		var snapRows int64
		if snapErr == nil && snap != nil {
			snapRows = snap.RowsInserted
		}
		return &SyncResult{
			IntegrationID: awsRes.IntegrationID,
			Provider:      "aws",
			LinesUpserted: awsRes.LinesUpserted,
			Snapshots:     snapRows,
			PeriodStart:   awsRes.PeriodStart,
			PeriodEnd:     awsRes.PeriodEnd,
			CostAsOf:      awsRes.CostAsOf,
			SyncedAt:      awsRes.SyncedAt,
			DemoMode:      awsRes.DemoMode,
		}, nil
	}

	var cfg ProviderConfig
	if err := json.Unmarshal(cfgBytes, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s integration config: %w", provider, err)
	}

	sites, primaryTagKey, err := loadUserSites(ctx, db, userID)
	if err != nil {
		return nil, err
	}
	tagKey := strings.TrimSpace(cfg.TagKey)
	if tagKey == "" {
		tagKey = primaryTagKey
	}

	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	// TB-3: During the first 4 days of a new UTC month, also re-sync the previous UTC month
	// so lagging 12-48h provider charges (e.g. Vercel 26h lag, GCP/Azure exports) are never dropped.
	syncStart := monthStart
	if nowUTC.Day() <= 4 && provider != "cpanel" && provider != "custom" {
		syncStart = monthStart.AddDate(0, -1, 0)
	}
	endExclusive := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)

	demoMode := isProviderDemo(provider, cfg)

	var lines []rawCostLine
	var latestEnd time.Time

	if demoMode {
		lines, latestEnd = generateProviderDemoLines(provider, cfg, monthStart, nowUTC, tagKey, sites)
		if provider == "cpanel" {
			recordCPanelSpaceEvents(ctx, db, userID, cfg, sites, nowUTC, 4.25, 18.60)
		}
	} else {
		switch provider {
		case "custom":
			lines, latestEnd = buildCustomDomainCostLines(cfg, tagKey, sites, monthStart, nowUTC)
		case "cpanel":
			lines, latestEnd, err = fetchCPanelCostsAndSpace(ctx, db, userID, cfg, secretRef, tagKey, sites, monthStart, endExclusive, nowUTC)
		case "gcp":
			lines, latestEnd, err = fetchGCPBigQueryCosts(ctx, cfg, secretRef, tagKey, syncStart, endExclusive)
		case "azure":
			lines, latestEnd, err = fetchAzureCosts(ctx, cfg, secretRef, tagKey, syncStart, endExclusive)
		case "cloudflare":
			lines, latestEnd, err = fetchCloudflareCosts(ctx, cfg, secretRef, tagKey, syncStart, endExclusive)
		case "vercel":
			lines, latestEnd, err = fetchVercelCosts(ctx, cfg, secretRef, tagKey, syncStart, endExclusive)
		default:
			err = fmt.Errorf("unsupported provider: %s", provider)
		}
		if err != nil {
			_ = recordSyncFailure(ctx, db, integrationID, err)
			return nil, err
		}
	}

	if latestEnd.IsZero() {
		latestEnd = nowUTC
		if provider == "vercel" && !demoMode {
			// v4 spec note: Vercel billing data typically lags 24 to 26 hours
			latestEnd = nowUTC.Add(-24 * time.Hour)
		}
	}

	siteByTag := make(map[string]string, len(sites))
	for _, s := range sites {
		siteByTag[strings.ToLower(s.TagKey)+"="+strings.ToLower(s.TagValue)] = s.ID
	}

	fxDefault := strings.TrimSpace(cfg.FXRateUSD)
	if fxDefault == "" || !fxDecimalRe.MatchString(fxDefault) {
		fxDefault = "1"
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		DELETE FROM cloud_costs c
		WHERE c.integration_id = $1
		  AND c.usage_start >= $2
		  AND c.usage_start < $3
		  AND NOT EXISTS (
		      SELECT 1 FROM billing_totals f
		      WHERE f.site_id = c.site_id
		        AND f.status = 'final'
		        AND f.period_start <= c.usage_start
		        AND f.period_end > c.usage_start
		  )
	`, integrationID, syncStart, endExclusive); err != nil {
		return nil, fmt.Errorf("refresh period slice: %w", err)
	}

	finalized := map[string]bool{}
	fRows, fErr := tx.QueryContext(ctx, `
		SELECT bt.site_id, to_char(bt.period_start AT TIME ZONE 'UTC', 'YYYY-MM')
		FROM billing_totals bt
		JOIN sites s ON s.id = bt.site_id
		WHERE s.user_id = $1 AND bt.status = 'final' AND bt.period_start >= $2 AND bt.period_start < $3
	`, userID, syncStart, endExclusive)
	if fErr == nil {
		for fRows.Next() {
			var sid, ym string
			if fRows.Scan(&sid, &ym) == nil {
				finalized[sid+"|"+ym] = true
			}
		}
		fRows.Close()
	}

	upserted := 0
	for _, ln := range lines {
		var siteID sql.NullString
		if ln.TagKey != "" && ln.TagValue != "" {
			if matched, ok := siteByTag[strings.ToLower(ln.TagKey)+"="+strings.ToLower(ln.TagValue)]; ok {
				siteID = sql.NullString{String: matched, Valid: true}
			}
		}
		if siteID.Valid && finalized[siteID.String+"|"+ln.UsageStart.UTC().Format("2006-01")] {
			continue
		}

		tagsMap := map[string]string{}
		if ln.TagKey != "" && ln.TagValue != "" {
			tagsMap[ln.TagKey] = ln.TagValue
		}
		tagsJSON, _ := json.Marshal(tagsMap)

		curr := strings.ToUpper(strings.TrimSpace(ln.Currency))
		if curr == "" {
			curr = "USD"
		}
		fxRate := "1"
		if curr != "USD" {
			fxRate = fxDefault
		}

		_, err := tx.ExecContext(ctx, `
			INSERT INTO cloud_costs (
				user_id, integration_id, provider, site_id, service,
				cost, currency, cost_usd, fx_rate,
				usage_start, usage_end, tags, line_key
			) VALUES (
				$1, $2, $3, $4, $5,
				$6::numeric(20,8), $7, ($6::numeric(20,8) * $8::numeric(20,8))::numeric(20,8), $8::numeric(20,8),
				$9, $10, $11::jsonb, $12
			)
			ON CONFLICT (integration_id, line_key) DO UPDATE SET
				site_id    = EXCLUDED.site_id,
				service    = EXCLUDED.service,
				cost       = EXCLUDED.cost,
				currency   = EXCLUDED.currency,
				cost_usd   = EXCLUDED.cost_usd,
				fx_rate    = EXCLUDED.fx_rate,
				usage_end  = EXCLUDED.usage_end,
				tags       = EXCLUDED.tags
		`,
			userID, integrationID, provider, siteID, ln.Service,
			ln.Amount, curr, fxRate,
			ln.UsageStart, ln.UsageEnd, string(tagsJSON), ln.LineKey,
		)
		if err != nil {
			return nil, fmt.Errorf("upsert %s line %s: %w", provider, ln.LineKey, err)
		}
		upserted++
	}

	syncedAt := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `
		UPDATE integrations
		SET status = 'active',
		    last_synced_at = $2,
		    cost_as_of = $3,
		    last_error = NULL
		WHERE id = $1
	`, integrationID, syncedAt, latestEnd); err != nil {
		return nil, fmt.Errorf("update integration sync status: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit sync: %w", err)
	}

	snap, snapErr := billing.CaptureRefreshSnapshots(ctx, db, userID, syncedAt)
	var snapRows int64
	if snapErr == nil && snap != nil {
		snapRows = snap.RowsInserted
	}

	return &SyncResult{
		IntegrationID: integrationID,
		Provider:      provider,
		LinesUpserted: upserted,
		Snapshots:     snapRows,
		PeriodStart:   syncStart.Format("2006-01-02"),
		PeriodEnd:     endExclusive.Format("2006-01-02"),
		CostAsOf:      latestEnd,
		SyncedAt:      syncedAt,
		DemoMode:      demoMode,
	}, nil
}

func isProviderDemo(provider string, cfg ProviderConfig) bool {
	if strings.EqualFold(os.Getenv("MIC_DEMO_COST_EXPLORER"), "true") {
		return true
	}
	switch provider {
	case "gcp":
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.ProjectID)), "demo-")
	case "azure":
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.SubscriptionID)), "00000000-0000-0000-0000-")
	case "cloudflare":
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.AccountID)), "demo-")
	case "vercel":
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(cfg.TeamID)), "team_demo")
	case "cpanel":
		h := strings.ToLower(strings.TrimSpace(cfg.CPanelHost))
		return strings.Contains(h, "demo") || strings.Contains(h, "example.com")
	default:
		return false
	}
}

// --- GCP BigQuery Billing Export ---

func fetchGCPBigQueryCosts(
	ctx context.Context,
	cfg ProviderConfig,
	secretRef, tagKey string,
	startUTC, endExclusiveUTC time.Time,
) ([]rawCostLine, time.Time, error) {
	token, _, err := ResolveEnvSecret(secretRef, DefaultSecretRef("gcp"))
	if err != nil {
		return nil, time.Time{}, err
	}
	proj := strings.TrimSpace(cfg.ProjectID)
	dataset := strings.TrimSpace(cfg.BigQueryDataset)
	table := strings.TrimSpace(cfg.BillingTable)
	if !bqIdentRe.MatchString(proj) || !bqIdentRe.MatchString(dataset) || !bqIdentRe.MatchString(table) {
		return nil, time.Time{}, fmt.Errorf("invalid GCP project_id, bigquery_dataset, or billing_table identifier")
	}

	// SEC-5: Strict tagKey validation + parameterized BigQuery @tag_key (zero SQL interpolation).
	labelExpr := "''"
	queryParams := []map[string]any{}
	if tagKey != "" {
		if !gcpTagKeyRe.MatchString(tagKey) {
			return nil, time.Time{}, fmt.Errorf("invalid GCP label tag_key (only letters, digits, _, -, . allowed)")
		}
		labelExpr = "COALESCE((SELECT l.value FROM UNNEST(labels) l WHERE LOWER(l.key) = LOWER(@tag_key) LIMIT 1), '')"
		queryParams = append(queryParams, map[string]any{
			"name":           "tag_key",
			"parameterType":  map[string]string{"type": "STRING"},
			"parameterValue": map[string]string{"value": tagKey},
		})
	}
	query := fmt.Sprintf(`
		SELECT FORMAT_TIMESTAMP('%%Y-%%m-%%d', TIMESTAMP_TRUNC(usage_start_time, DAY, 'UTC')) AS day_utc,
		       COALESCE(service.description, 'GCP Other') AS service_name,
		       %s AS tag_value,
		       COALESCE(currency, 'USD') AS currency,
		       CAST(SUM(cost) AS STRING) AS total_cost
		FROM `+"`%s.%s.%s`"+`
		WHERE usage_start_time >= TIMESTAMP('%s') AND usage_start_time < TIMESTAMP('%s')
		GROUP BY 1, 2, 3, 4
		HAVING SUM(cost) != 0
	`, labelExpr, proj, dataset, table, startUTC.Format(time.RFC3339), endExclusiveUTC.Format(time.RFC3339))

	reqPayload := map[string]any{
		"query":        query,
		"useLegacySql": false,
	}
	if len(queryParams) > 0 {
		reqPayload["parameterMode"] = "NAMED"
		reqPayload["queryParameters"] = queryParams
	}
	body, _ := json.Marshal(reqPayload)
	endpoint := fmt.Sprintf("https://bigquery.googleapis.com/bigquery/v2/projects/%s/queries", url.PathEscape(proj))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("gcp bigquery request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, time.Time{}, fmt.Errorf("gcp bigquery HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var parsed struct {
		Rows []struct {
			F []struct {
				V any `json:"v"`
			} `json:"f"`
		} `json:"rows"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, time.Time{}, fmt.Errorf("decode gcp bigquery response: %w", err)
	}

	var lines []rawCostLine
	var latest time.Time
	for _, r := range parsed.Rows {
		if len(r.F) < 5 {
			continue
		}
		dayStr := fmt.Sprint(r.F[0].V)
		svc := fmt.Sprint(r.F[1].V)
		tagVal := fmt.Sprint(r.F[2].V)
		if r.F[2].V == nil {
			tagVal = ""
		}
		curr := fmt.Sprint(r.F[3].V)
		amt := normalizeDecimal(fmt.Sprint(r.F[4].V))
		if amt == "" {
			continue
		}
		bStart, err := time.Parse("2006-01-02", dayStr)
		if err != nil {
			continue
		}
		bStart = bStart.UTC()
		bEnd := bStart.AddDate(0, 0, 1)
		if bEnd.After(latest) {
			latest = bEnd
		}
		lines = append(lines, rawCostLine{
			Service:    svc,
			TagKey:     tagKey,
			TagValue:   tagVal,
			Amount:     amt,
			Currency:   curr,
			UsageStart: bStart,
			UsageEnd:   bEnd,
			LineKey:    fmt.Sprintf("gcp:%s:%s:%s:%s=%s", dayStr, bEnd.Format("2006-01-02"), svc, tagKey, tagVal),
		})
	}
	return lines, latest, nil
}

// --- Azure Cost Management Reader ---

func fetchAzureCosts(
	ctx context.Context,
	cfg ProviderConfig,
	secretRef, tagKey string,
	startUTC, endExclusiveUTC time.Time,
) ([]rawCostLine, time.Time, error) {
	secret, _, err := ResolveEnvSecret(secretRef, DefaultSecretRef("azure"))
	if err != nil {
		return nil, time.Time{}, err
	}
	tenantID := strings.TrimSpace(cfg.TenantID)
	clientID := strings.TrimSpace(cfg.ClientID)
	subID := strings.TrimSpace(cfg.SubscriptionID)
	if tenantID == "" || clientID == "" || subID == "" {
		return nil, time.Time{}, fmt.Errorf("azure integration requires subscription_id, tenant_id, and client_id")
	}

	// 1. Acquire OAuth2 access token via Client Credentials
	form := url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {clientID},
		"client_secret": {secret},
		"scope":         {"https://management.azure.com/.default"},
	}
	tokURL := fmt.Sprintf("https://login.microsoftonline.com/%s/oauth2/v2.0/token", url.PathEscape(tenantID))
	tokReq, err := http.NewRequestWithContext(ctx, http.MethodPost, tokURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, time.Time{}, err
	}
	tokReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	tokResp, err := httpClient.Do(tokReq)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("azure oauth request: %w", err)
	}
	defer tokResp.Body.Close()
	if tokResp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(tokResp.Body, 512))
		return nil, time.Time{}, fmt.Errorf("azure oauth HTTP %d: %s", tokResp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var tokData struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(tokResp.Body).Decode(&tokData); err != nil || tokData.AccessToken == "" {
		return nil, time.Time{}, fmt.Errorf("azure oauth returned no access_token")
	}

	// 2. Query Azure Cost Management daily MTD costs
	grouping := []map[string]string{
		{"type": "Dimension", "name": "ServiceName"},
	}
	if tagKey != "" {
		grouping = append(grouping, map[string]string{"type": "TagKey", "name": tagKey})
	}
	qPayload, _ := json.Marshal(map[string]any{
		"type":      "ActualCost",
		"timeframe": "Custom",
		"timePeriod": map[string]string{
			"from": startUTC.Format(time.RFC3339),
			"to":   endExclusiveUTC.Add(-time.Second).Format(time.RFC3339),
		},
		"dataset": map[string]any{
			"granularity": "Daily",
			"aggregation": map[string]any{
				"totalCost": map[string]string{"name": "Cost", "function": "Sum"},
			},
			"grouping": grouping,
		},
	})
	qURL := fmt.Sprintf("https://management.azure.com/subscriptions/%s/providers/Microsoft.CostManagement/query?api-version=2023-11-01", url.PathEscape(subID))

	var lines []rawCostLine
	var latest time.Time
	nextURL := qURL

	// BUG-6: Follow Azure nextLink pagination up to 25 pages so large subscriptions never drop rows.
	for page := 0; page < 25 && nextURL != ""; page++ {
		var qReq *http.Request
		var err error
		if page == 0 {
			qReq, err = http.NewRequestWithContext(ctx, http.MethodPost, nextURL, bytes.NewReader(qPayload))
		} else {
			qReq, err = http.NewRequestWithContext(ctx, http.MethodPost, nextURL, bytes.NewReader(qPayload))
		}
		if err != nil {
			return nil, time.Time{}, err
		}
		qReq.Header.Set("Authorization", "Bearer "+tokData.AccessToken)
		qReq.Header.Set("Content-Type", "application/json")

		qResp, err := httpClient.Do(qReq)
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("azure cost query: %w", err)
		}
		if qResp.StatusCode >= 300 {
			msg, _ := io.ReadAll(io.LimitReader(qResp.Body, 512))
			qResp.Body.Close()
			return nil, time.Time{}, fmt.Errorf("azure cost query HTTP %d: %s", qResp.StatusCode, strings.TrimSpace(string(msg)))
		}

		var out struct {
			Properties struct {
				NextLink string `json:"nextLink"`
				Columns  []struct {
					Name string `json:"name"`
				} `json:"columns"`
				Rows [][]any `json:"rows"`
			} `json:"properties"`
		}
		dec := json.NewDecoder(qResp.Body)
		dec.UseNumber()
		decodeErr := dec.Decode(&out)
		qResp.Body.Close()
		if decodeErr != nil {
			return nil, time.Time{}, fmt.Errorf("decode azure cost query: %w", decodeErr)
		}

		colIdx := map[string]int{}
		for i, c := range out.Properties.Columns {
			colIdx[strings.ToLower(c.Name)] = i
		}

		for _, row := range out.Properties.Rows {
			costIdx, okCost := colIdx["cost"]
			if !okCost {
				costIdx = 0
			}
			dateIdx, okDate := colIdx["usagedate"]
			if !okDate {
				dateIdx = 1
			}
			svcIdx, okSvc := colIdx["servicename"]
			if !okSvc {
				svcIdx = 2
			}
			if costIdx >= len(row) || dateIdx >= len(row) || svcIdx >= len(row) {
				continue
			}
			amt := normalizeDecimal(fmt.Sprint(row[costIdx]))
			if amt == "" {
				continue
			}
			rawDate := strings.TrimSuffix(fmt.Sprint(row[dateIdx]), ".0")
			bStart, err := time.Parse("20060102", rawDate)
			if err != nil {
				bStart, err = time.Parse("2006-01-02", rawDate)
				if err != nil {
					continue
				}
			}
			bStart = bStart.UTC()
			bEnd := bStart.AddDate(0, 0, 1)
			if bEnd.After(latest) {
				latest = bEnd
			}
			svc := fmt.Sprint(row[svcIdx])
			curr := "USD"
			if ci, ok := colIdx["currency"]; ok && ci < len(row) && row[ci] != nil {
				curr = fmt.Sprint(row[ci])
			}
			tagVal := ""
			if ti, ok := colIdx["tagvalue"]; ok && ti < len(row) && row[ti] != nil {
				tagVal = strings.TrimSpace(fmt.Sprint(row[ti]))
			}
			lines = append(lines, rawCostLine{
				Service:    svc,
				TagKey:     tagKey,
				TagValue:   tagVal,
				Amount:     amt,
				Currency:   curr,
				UsageStart: bStart,
				UsageEnd:   bEnd,
				LineKey:    fmt.Sprintf("azure:%s:%s:%s:%s=%s", bStart.Format("2006-01-02"), bEnd.Format("2006-01-02"), svc, tagKey, tagVal),
			})
		}

		next := strings.TrimSpace(out.Properties.NextLink)
		if next != "" && strings.HasPrefix(next, "https://management.azure.com/") {
			nextURL = next
		} else {
			nextURL = ""
		}
	}
	return lines, latest, nil
}

// --- Cloudflare Billing History & Subscriptions (Account Billing Read) ---

func fetchCloudflareCosts(
	ctx context.Context,
	cfg ProviderConfig,
	secretRef, tagKey string,
	startUTC, endExclusiveUTC time.Time,
) ([]rawCostLine, time.Time, error) {
	token, _, err := ResolveEnvSecret(secretRef, DefaultSecretRef("cloudflare"))
	if err != nil {
		return nil, time.Time{}, err
	}
	acctID := strings.TrimSpace(cfg.AccountID)
	if acctID == "" {
		return nil, time.Time{}, fmt.Errorf("cloudflare integration requires account_id")
	}

	var lines []rawCostLine
	var latest time.Time
	mappedTagVal := strings.TrimSpace(cfg.SiteTagValue)

	// BUG-6: Paginate Cloudflare billing/history across all pages (up to 20 pages) and honor optional site_tag_value.
	for page := 1; page <= 20; page++ {
		endpoint := fmt.Sprintf(
			"https://api.cloudflare.com/client/v4/accounts/%s/billing/history?per_page=50&page=%d",
			url.PathEscape(acctID), page,
		)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, time.Time{}, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")

		resp, err := httpClient.Do(req)
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("cloudflare billing request: %w", err)
		}
		if resp.StatusCode >= 300 {
			msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			return nil, time.Time{}, fmt.Errorf("cloudflare billing HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
		}

		var out struct {
			Success    bool `json:"success"`
			ResultInfo struct {
				Page       int `json:"page"`
				TotalPages int `json:"total_pages"`
			} `json:"result_info"`
			Result []struct {
				ID          string      `json:"id"`
				Description string      `json:"description"`
				Type        string      `json:"type"`
				Amount      json.Number `json:"amount"`
				Currency    string      `json:"currency"`
				OccurredAt  string      `json:"occurred_at"`
			} `json:"result"`
		}
		dec := json.NewDecoder(resp.Body)
		dec.UseNumber()
		decodeErr := dec.Decode(&out)
		resp.Body.Close()
		if decodeErr != nil {
			return nil, time.Time{}, fmt.Errorf("decode cloudflare billing history: %w", decodeErr)
		}

		for _, item := range out.Result {
			t, err := time.Parse(time.RFC3339, item.OccurredAt)
			if err != nil {
				continue
			}
			t = t.UTC()
			if t.Before(startUTC) || !t.Before(endExclusiveUTC) {
				continue
			}
			amt := normalizeDecimal(item.Amount.String())
			if amt == "" {
				continue
			}
			bStart := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
			bEnd := bStart.AddDate(0, 0, 1)
			if t.After(latest) {
				latest = t
			}
			svc := strings.TrimSpace(item.Description)
			if svc == "" {
				svc = "Cloudflare " + item.Type
			}
			lines = append(lines, rawCostLine{
				Service:    svc,
				TagKey:     tagKey,
				TagValue:   mappedTagVal,
				Amount:     amt,
				Currency:   item.Currency,
				UsageStart: bStart,
				UsageEnd:   bEnd,
				LineKey:    fmt.Sprintf("cloudflare:%s:%s", item.ID, bStart.Format("2006-01-02")),
			})
		}

		if len(out.Result) == 0 || (out.ResultInfo.TotalPages > 0 && page >= out.ResultInfo.TotalPages) || len(out.Result) < 50 {
			break
		}
	}
	return lines, latest, nil
}

// --- Vercel Billing Charges (FOCUS v1.3 NDJSON / JSON) ---

func fetchVercelCosts(
	ctx context.Context,
	cfg ProviderConfig,
	secretRef, tagKey string,
	startUTC, endExclusiveUTC time.Time,
) ([]rawCostLine, time.Time, error) {
	token, _, err := ResolveEnvSecret(secretRef, DefaultSecretRef("vercel"))
	if err != nil {
		return nil, time.Time{}, err
	}
	params := url.Values{
		"from": {startUTC.Format(time.RFC3339)},
		"to":   {endExclusiveUTC.Format(time.RFC3339)},
	}
	if tid := strings.TrimSpace(cfg.TeamID); tid != "" {
		params.Set("teamId", tid)
	}
	endpoint := "https://api.vercel.com/v1/billing/charges?" + params.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("vercel billing request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, time.Time{}, fmt.Errorf("vercel billing HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	// BUG-6: Stream Vercel NDJSON line-by-line instead of silently truncating at 8 MB.
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)

	var lines []rawCostLine
	var latest time.Time
	keyCounts := map[string]int{}
	lineCount := 0
	for scanner.Scan() {
		lineCount++
		if lineCount > 100000 {
			return nil, time.Time{}, fmt.Errorf("vercel billing response exceeded 100000 lines")
		}
		rawLine := strings.TrimSpace(scanner.Text())
		if rawLine == "" || rawLine == "[" || rawLine == "]" {
			continue
		}
		rawLine = strings.TrimSuffix(rawLine, ",")
		var rec struct {
			ServiceName       string            `json:"ServiceName"`
			BilledCost        json.Number       `json:"BilledCost"`
			BillingCurrency   string            `json:"BillingCurrency"`
			ChargePeriodStart string            `json:"ChargePeriodStart"`
			ChargePeriodEnd   string            `json:"ChargePeriodEnd"`
			Tags              map[string]string `json:"Tags"`
			ResourceName      string            `json:"ResourceName"`
		}
		dec := json.NewDecoder(strings.NewReader(rawLine))
		dec.UseNumber()
		if err := dec.Decode(&rec); err != nil {
			continue
		}
		amt := normalizeDecimal(rec.BilledCost.String())
		if amt == "" {
			continue
		}
		bStart, err := time.Parse(time.RFC3339, rec.ChargePeriodStart)
		if err != nil {
			bStart = startUTC
		}
		bStart = bStart.UTC()
		bEnd, err := time.Parse(time.RFC3339, rec.ChargePeriodEnd)
		if err != nil {
			bEnd = bStart.AddDate(0, 0, 1)
		}
		bEnd = bEnd.UTC()
		if bEnd.After(latest) {
			latest = bEnd
		}
		svc := strings.TrimSpace(rec.ServiceName)
		if svc == "" {
			svc = "Vercel Usage"
		}
		tagVal := ""
		if tagKey != "" && rec.Tags != nil {
			tagVal = strings.TrimSpace(rec.Tags[tagKey])
		}
		if tagVal == "" && rec.ResourceName != "" {
			tagVal = strings.TrimSpace(rec.ResourceName)
		}
		baseKey := fmt.Sprintf("vercel:%s:%s:%s:%s:%s", bStart.Format(time.RFC3339), bEnd.Format(time.RFC3339), svc, rec.ResourceName, tagVal)
		occ := keyCounts[baseKey]
		keyCounts[baseKey] = occ + 1
		lines = append(lines, rawCostLine{
			Service:    svc,
			TagKey:     tagKey,
			TagValue:   tagVal,
			Amount:     amt,
			Currency:   rec.BillingCurrency,
			UsageStart: bStart,
			UsageEnd:   bEnd,
			LineKey:    fmt.Sprintf("%s#%d", baseKey, occ),
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, time.Time{}, fmt.Errorf("read vercel billing stream: %w", err)
	}
	return lines, latest, nil
}

// --- cPanel Shared Hosting Space, Bandwidth & Pro-Rated Monthly Plan (UAPI :2083) ---

func fetchCPanelCostsAndSpace(
	ctx context.Context,
	db *sql.DB,
	userID string,
	cfg ProviderConfig,
	secretRef, tagKey string,
	sites []siteTag,
	startUTC, endExclusiveUTC, nowUTC time.Time,
) ([]rawCostLine, time.Time, error) {
	token, _, err := ResolveEnvSecret(DefaultSecretRef("cpanel"), DefaultSecretRef("cpanel"))
	if err != nil {
		return nil, time.Time{}, err
	}
	user := strings.TrimSpace(cfg.CPanelUsername)
	if strings.TrimSpace(cfg.CPanelHost) == "" || user == "" {
		return nil, time.Time{}, fmt.Errorf("cPanel integration requires cpanel_host and cpanel_username")
	}
	host, err := ValidateCPanelHost(cfg.CPanelHost)
	if err != nil {
		return nil, time.Time{}, err
	}

	endpoint := host + "/execute/StatsBar/get_stats?display=diskusage%7Cbandwidthusage"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, time.Time{}, err
	}
	req.Header.Set("Authorization", fmt.Sprintf("cpanel %s:%s", user, token))

	resp, err := cpanelHTTPClient.Do(req)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("cpanel uapi request: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, time.Time{}, fmt.Errorf("cpanel uapi HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var uapiOut struct {
		Status int `json:"status"`
		Data   []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Count any    `json:"_count"`
			Units string `json:"units"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&uapiOut); err != nil {
		return nil, time.Time{}, fmt.Errorf("decode cpanel statsbar response: %w", err)
	}

	var diskGB, bwGB float64
	for _, item := range uapiOut.Data {
		val, _ := strconv.ParseFloat(strings.TrimSpace(fmt.Sprint(item.Count)), 64)
		if val <= 0 {
			continue
		}
		u := strings.ToUpper(strings.TrimSpace(item.Units))
		gb := val / 1024.0 // cPanel StatsBar _count defaults to MB unless units say B/KB/GB
		switch u {
		case "GB":
			gb = val
		case "KB":
			gb = val / (1024.0 * 1024.0)
		case "B", "BYTES":
			gb = val / (1024.0 * 1024.0 * 1024.0)
		}
		idLower := strings.ToLower(item.ID + " " + item.Name)
		if strings.Contains(idLower, "disk") {
			diskGB = gb
		} else if strings.Contains(idLower, "bandwidth") {
			bwGB = gb
		}
	}

	recordCPanelSpaceEvents(ctx, db, userID, cfg, sites, nowUTC, diskGB, bwGB)
	lines, latest := buildCPanelPlanCostLines(cfg, tagKey, sites, startUTC, nowUTC)
	return lines, latest, nil
}

func buildCPanelPlanCostLines(cfg ProviderConfig, tagKey string, sites []siteTag, monthStart, nowUTC time.Time) ([]rawCostLine, time.Time) {
	if tagKey == "" {
		tagKey = "Site"
	}
	// BUG-5: Exact big.Rat pro-ration with zero float64 drift; final day absorbs rounding remainder.
	monthlyRat, ok := new(big.Rat).SetString(strings.TrimSpace(cfg.MonthlyPlanUSD))
	if !ok || monthlyRat.Sign() <= 0 {
		return nil, nowUTC
	}
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysInMonth := int(nextMonth.Sub(monthStart).Hours() / 24)
	if daysInMonth < 28 {
		daysInMonth = 30
	}
	daysElapsed := nowUTC.Day()
	if daysElapsed < 1 {
		daysElapsed = 1
	}
	if daysElapsed > daysInMonth {
		daysElapsed = daysInMonth
	}

	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(8), nil)
	monthlyScaled := new(big.Rat).Mul(monthlyRat, new(big.Rat).SetInt(scale))
	monthlyUnits := new(big.Int).Quo(monthlyScaled.Num(), monthlyScaled.Denom())
	dailyBase := new(big.Int).Quo(monthlyUnits, big.NewInt(int64(daysInMonth)))
	dailyRem := new(big.Int).Rem(monthlyUnits, big.NewInt(int64(daysInMonth)))

	formatScaled := func(units *big.Int) string {
		return new(big.Rat).SetFrac(units, scale).FloatString(8)
	}

	targetTagVal := strings.TrimSpace(cfg.SiteTagValue)
	var lines []rawCostLine
	var latest time.Time

	for d := 0; d < daysElapsed; d++ {
		dayStart := monthStart.AddDate(0, 0, d)
		dayEnd := dayStart.AddDate(0, 0, 1)
		latest = dayEnd

		dayUnits := new(big.Int).Set(dailyBase)
		if d == daysInMonth-1 {
			dayUnits.Add(dayUnits, dailyRem)
		}

		if targetTagVal != "" || len(sites) == 0 {
			lines = append(lines, rawCostLine{
				Service:    "cPanel Shared Hosting Plan",
				TagKey:     tagKey,
				TagValue:   targetTagVal,
				Amount:     formatScaled(dayUnits),
				Currency:   "USD",
				UsageStart: dayStart,
				UsageEnd:   dayEnd,
				LineKey:    fmt.Sprintf("cpanel:%s:%s:plan:%s=%s", dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), tagKey, targetTagVal),
			})
		} else {
			nSites := big.NewInt(int64(len(sites)))
			perSite := new(big.Int).Quo(dayUnits, nSites)
			siteRem := new(big.Int).Rem(dayUnits, nSites)
			for idx, s := range sites {
				shareUnits := new(big.Int).Set(perSite)
				if idx == len(sites)-1 {
					shareUnits.Add(shareUnits, siteRem)
				}
				lines = append(lines, rawCostLine{
					Service:    "cPanel Shared Hosting Plan",
					TagKey:     s.TagKey,
					TagValue:   s.TagValue,
					Amount:     formatScaled(shareUnits),
					Currency:   "USD",
					UsageStart: dayStart,
					UsageEnd:   dayEnd,
					LineKey:    fmt.Sprintf("cpanel:%s:%s:plan:%s=%s", dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), s.TagKey, s.TagValue),
				})
			}
		}
	}
	return lines, latest
}

// NormalizeCustomDomain cleans a user-entered domain (strips scheme, path, query, and whitespace).
func NormalizeCustomDomain(raw string) (string, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	if idx := strings.IndexAny(s, "/?#"); idx >= 0 {
		s = s[:idx]
	}
	s = strings.Trim(s, ". ")
	if s == "" || !strings.Contains(s, ".") || len(s) > 253 {
		return "", fmt.Errorf("enter a valid domain name (e.g. mybusiness.com)")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '.') {
			return "", fmt.Errorf("domain name contains invalid characters")
		}
	}
	return s, nil
}

// buildCustomDomainCostLines pro-rates fixed monthly hosting + annual domain renewal (divided by 12)
// into exact numeric(20,8) daily ledger rows for any custom domain & hosting provider (no API secret required).
func buildCustomDomainCostLines(cfg ProviderConfig, tagKey string, sites []siteTag, monthStart, nowUTC time.Time) ([]rawCostLine, time.Time) {
	if tagKey == "" {
		tagKey = "Site"
	}
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysInMonth := int(nextMonth.Sub(monthStart).Hours() / 24)
	if daysInMonth < 28 {
		daysInMonth = 30
	}
	daysElapsed := nowUTC.Day()
	if daysElapsed < 1 {
		daysElapsed = 1
	}
	if daysElapsed > daysInMonth {
		daysElapsed = daysInMonth
	}

	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(8), nil)
	formatScaled := func(units *big.Int) string {
		return new(big.Rat).SetFrac(units, scale).FloatString(8)
	}

	targetTagVal := strings.TrimSpace(cfg.SiteTagValue)
	hostLabel := strings.TrimSpace(cfg.HostName)
	if hostLabel == "" {
		hostLabel = "Custom Host"
	}
	domainLabel := strings.TrimSpace(cfg.DomainName)
	if domainLabel == "" {
		domainLabel = "Custom Domain"
	}

	var lines []rawCostLine
	latest := nowUTC

	emitMonthlySlice := func(monthlyRat *big.Rat, serviceName, keyPrefix string) {
		if monthlyRat == nil || monthlyRat.Sign() <= 0 {
			return
		}
		monthlyScaled := new(big.Rat).Mul(monthlyRat, new(big.Rat).SetInt(scale))
		monthlyUnits := new(big.Int).Quo(monthlyScaled.Num(), monthlyScaled.Denom())
		dailyBase := new(big.Int).Quo(monthlyUnits, big.NewInt(int64(daysInMonth)))
		dailyRem := new(big.Int).Rem(monthlyUnits, big.NewInt(int64(daysInMonth)))

		for d := 0; d < daysElapsed; d++ {
			dayStart := monthStart.AddDate(0, 0, d)
			dayEnd := dayStart.AddDate(0, 0, 1)
			latest = dayEnd

			dayUnits := new(big.Int).Set(dailyBase)
			if d == daysInMonth-1 {
				dayUnits.Add(dayUnits, dailyRem)
			}

			if targetTagVal != "" || len(sites) == 0 {
				lines = append(lines, rawCostLine{
					Service:    serviceName,
					TagKey:     tagKey,
					TagValue:   targetTagVal,
					Amount:     formatScaled(dayUnits),
					Currency:   "USD",
					UsageStart: dayStart,
					UsageEnd:   dayEnd,
					LineKey:    fmt.Sprintf("custom:%s:%s:%s:%s=%s", keyPrefix, dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), tagKey, targetTagVal),
				})
			} else {
				nSites := big.NewInt(int64(len(sites)))
				perSite := new(big.Int).Quo(dayUnits, nSites)
				siteRem := new(big.Int).Rem(dayUnits, nSites)
				for idx, s := range sites {
					shareUnits := new(big.Int).Set(perSite)
					if idx == len(sites)-1 {
						shareUnits.Add(shareUnits, siteRem)
					}
					lines = append(lines, rawCostLine{
						Service:    serviceName,
						TagKey:     s.TagKey,
						TagValue:   s.TagValue,
						Amount:     formatScaled(shareUnits),
						Currency:   "USD",
						UsageStart: dayStart,
						UsageEnd:   dayEnd,
						LineKey:    fmt.Sprintf("custom:%s:%s:%s:%s=%s", keyPrefix, dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), s.TagKey, s.TagValue),
					})
				}
			}
		}
	}

	if mRat, ok := new(big.Rat).SetString(strings.TrimSpace(cfg.MonthlyPlanUSD)); ok && mRat.Sign() > 0 {
		emitMonthlySlice(mRat, fmt.Sprintf("Hosting Plan (%s)", hostLabel), "host")
	}
	if aRat, ok := new(big.Rat).SetString(strings.TrimSpace(cfg.AnnualDomainUSD)); ok && aRat.Sign() > 0 {
		monthlyDomain := new(big.Rat).Quo(aRat, big.NewRat(12, 1))
		emitMonthlySlice(monthlyDomain, fmt.Sprintf("Domain Renewal (%s)", domainLabel), "domain")
	}

	return lines, latest
}

func recordCPanelSpaceEvents(ctx context.Context, db *sql.DB, userID string, cfg ProviderConfig, sites []siteTag, nowUTC time.Time, diskGB, bwGB float64) {
	if len(sites) == 0 {
		return
	}
	targetSiteID := ""
	wantVal := strings.ToLower(strings.TrimSpace(cfg.SiteTagValue))
	if wantVal != "" {
		for _, s := range sites {
			if strings.ToLower(s.TagValue) == wantVal {
				targetSiteID = s.ID
				break
			}
		}
		// BUG-1: Never silently misattribute to sites[0] if an explicit site_tag_value does not match.
		if targetSiteID == "" {
			return
		}
	} else {
		targetSiteID = sites[0].ID
	}

	if diskGB > 0 {
		ev := metering.Event{
			EventID:   fmt.Sprintf("cpanel-space-%s", nowUTC.Format("2006-01-02-15")),
			EventType: "storage_snapshot",
			Amount:    strconv.FormatFloat(diskGB, 'f', 8, 64),
			Unit:      "GB",
			Timestamp: nowUTC,
		}
		_, _ = metering.Insert(ctx, db, targetSiteID, userID, ev, nowUTC)
	}
	// BUG-1: cPanel StatsBar bandwidthusage is cumulative MTD; emit ONLY the incremental delta
	// above already-recorded cPanel bandwidth in this UTC month so rollups never over-count ~15x.
	if bwGB > 0 {
		monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
		nextMonth := monthStart.AddDate(0, 1, 0)
		var prevRecordedStr string
		_ = db.QueryRowContext(ctx, `
			SELECT COALESCE(SUM(amount), 0)::numeric(20,8)::text
			FROM usage_events
			WHERE site_id = $1
			  AND event_type = 'bandwidth'
			  AND event_id LIKE 'cpanel-bw-%'
			  AND billing_timestamp >= $2
			  AND billing_timestamp < $3
		`, targetSiteID, monthStart, nextMonth).Scan(&prevRecordedStr)
		prevRecorded, _ := strconv.ParseFloat(strings.TrimSpace(prevRecordedStr), 64)
		deltaGB := bwGB - prevRecorded
		if deltaGB > 0.00000001 {
			ev := metering.Event{
				EventID:   fmt.Sprintf("cpanel-bw-%s", nowUTC.Format("2006-01-02-150405")),
				EventType: "bandwidth",
				Amount:    strconv.FormatFloat(deltaGB, 'f', 8, 64),
				Unit:      "GB",
				Timestamp: nowUTC,
			}
			_, _ = metering.Insert(ctx, db, targetSiteID, userID, ev, nowUTC)
		}
	}
	_, _ = metering.RunRollupForUser(ctx, db, userID)
}

// --- Deterministic Sandbox Demo Data per Provider ---

func generateProviderDemoLines(provider string, cfg ProviderConfig, monthStart, nowUTC time.Time, tagKey string, sites []siteTag) ([]rawCostLine, time.Time) {
	if provider == "cpanel" {
		if strings.TrimSpace(cfg.MonthlyPlanUSD) == "" {
			cfg.MonthlyPlanUSD = "12.00"
		}
		return buildCPanelPlanCostLines(cfg, tagKey, sites, monthStart, nowUTC)
	}
	if tagKey == "" {
		tagKey = "Site"
	}
	days := nowUTC.Day()
	if days < 1 {
		days = 1
	}

	type svcSpec struct {
		primary   string
		secondary string
		overhead  string
		baseCents int
	}
	specs := map[string]svcSpec{
		"gcp":        {"Google Cloud Run", "Cloud Storage", "Cloud DNS & Networking", 28},
		"azure":      {"Azure Container Apps", "Azure Blob Storage", "Azure Virtual Network", 31},
		"cloudflare": {"Cloudflare Workers", "Cloudflare R2 Storage", "Cloudflare DNS & WAF", 14},
		"vercel":     {"Vercel Serverless Functions", "Vercel Fast Data Transfer", "Vercel Team Seats & Edge", 19},
	}
	sp, ok := specs[provider]
	if !ok {
		sp = svcSpec{provider + " Compute", provider + " Storage", provider + " Shared", 20}
	}

	var lines []rawCostLine
	var latestEnd time.Time
	for d := 0; d < days; d++ {
		dayStart := monthStart.AddDate(0, 0, d)
		dayEnd := dayStart.AddDate(0, 0, 1)
		latestEnd = dayEnd

		for idx, s := range sites {
			pAmt := fmt.Sprintf("0.%02d000000", sp.baseCents+(idx*9)+(d%4)*3)
			sAmt := fmt.Sprintf("0.%02d000000", 7+(idx*4)+(d%3)*2)
			lines = append(lines,
				rawCostLine{
					Service:    sp.primary,
					TagKey:     s.TagKey,
					TagValue:   s.TagValue,
					Amount:     pAmt,
					Currency:   "USD",
					UsageStart: dayStart,
					UsageEnd:   dayEnd,
					LineKey:    fmt.Sprintf("%s:%s:%s:primary:%s=%s", provider, dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), s.TagKey, s.TagValue),
				},
				rawCostLine{
					Service:    sp.secondary,
					TagKey:     s.TagKey,
					TagValue:   s.TagValue,
					Amount:     sAmt,
					Currency:   "USD",
					UsageStart: dayStart,
					UsageEnd:   dayEnd,
					LineKey:    fmt.Sprintf("%s:%s:%s:secondary:%s=%s", provider, dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), s.TagKey, s.TagValue),
				},
			)
		}

		// Untagged shared overhead -> lands in unallocated (site_id = NULL)
		lines = append(lines, rawCostLine{
			Service:    sp.overhead,
			TagKey:     tagKey,
			TagValue:   "",
			Amount:     "0.09000000",
			Currency:   "USD",
			UsageStart: dayStart,
			UsageEnd:   dayEnd,
			LineKey:    fmt.Sprintf("%s:%s:%s:overhead:%s=", provider, dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), tagKey),
		})
	}
	return lines, latestEnd
}

// normalizeDecimal parses exact decimal/scientific strings with big.Rat (BUG-5: zero float64 drift, rejects NaN/Inf).
func normalizeDecimal(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "<nil>" {
		return ""
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() == 0 {
		return ""
	}
	return r.FloatString(8)
}

func loadUserSites(ctx context.Context, db *sql.DB, userID string) ([]siteTag, string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT id, cloud_tag_key, cloud_tag_value
		FROM sites
		WHERE user_id = $1
		ORDER BY created_at ASC
	`, userID)
	if err != nil {
		return nil, "", fmt.Errorf("query sites: %w", err)
	}
	defer rows.Close()

	var list []siteTag
	primary := ""
	for rows.Next() {
		var s siteTag
		if err := rows.Scan(&s.ID, &s.TagKey, &s.TagValue); err != nil {
			return nil, "", err
		}
		if primary == "" && s.TagKey != "" {
			primary = s.TagKey
		}
		list = append(list, s)
	}
	return list, primary, rows.Err()
}

func recordSyncFailure(ctx context.Context, db *sql.DB, integrationID string, syncErr error) error {
	_, err := db.ExecContext(ctx, `
		UPDATE integrations
		SET status = 'error',
		    last_error = $2,
		    last_synced_at = $3
		WHERE id = $1
	`, integrationID, syncErr.Error(), time.Now().UTC())
	return err
}
