package providers

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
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
	httpClient  = &http.Client{Timeout: 30 * time.Second}
)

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

// ResolveEnvSecret reads a credential from process environment via a validated "env:VAR_NAME" reference.
func ResolveEnvSecret(secretRef, fallbackRef string) (string, string, error) {
	ref := strings.TrimSpace(secretRef)
	if ref == "" {
		ref = fallbackRef
	}
	if !strings.HasPrefix(ref, "env:") {
		return "", ref, fmt.Errorf("secret_ref must use env:<VAR_NAME> format")
	}
	varName := strings.TrimPrefix(ref, "env:")
	if !envNameRe.MatchString(varName) {
		return "", ref, fmt.Errorf("invalid secret_ref environment variable name")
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
		case "cpanel":
			lines, latestEnd, err = fetchCPanelCostsAndSpace(ctx, db, userID, cfg, secretRef, tagKey, sites, monthStart, endExclusive, nowUTC)
		case "gcp":
			lines, latestEnd, err = fetchGCPBigQueryCosts(ctx, cfg, secretRef, tagKey, monthStart, endExclusive)
		case "azure":
			lines, latestEnd, err = fetchAzureCosts(ctx, cfg, secretRef, tagKey, monthStart, endExclusive)
		case "cloudflare":
			lines, latestEnd, err = fetchCloudflareCosts(ctx, cfg, secretRef, tagKey, monthStart, endExclusive)
		case "vercel":
			lines, latestEnd, err = fetchVercelCosts(ctx, cfg, secretRef, tagKey, monthStart, endExclusive)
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
		DELETE FROM cloud_costs
		WHERE integration_id = $1 AND usage_start >= $2 AND usage_start < $3
	`, integrationID, monthStart, endExclusive); err != nil {
		return nil, fmt.Errorf("refresh period slice: %w", err)
	}

	upserted := 0
	for _, ln := range lines {
		var siteID sql.NullString
		if ln.TagKey != "" && ln.TagValue != "" {
			if matched, ok := siteByTag[strings.ToLower(ln.TagKey)+"="+strings.ToLower(ln.TagValue)]; ok {
				siteID = sql.NullString{String: matched, Valid: true}
			}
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
		PeriodStart:   monthStart.Format("2006-01-02"),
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

	labelExpr := "''"
	if tagKey != "" {
		safeTag := strings.ReplaceAll(tagKey, "'", "")
		labelExpr = fmt.Sprintf("COALESCE((SELECT l.value FROM UNNEST(labels) l WHERE LOWER(l.key) = LOWER('%s') LIMIT 1), '')", safeTag)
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

	body, _ := json.Marshal(map[string]any{
		"query":        query,
		"useLegacySql": false,
	})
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
	qReq, err := http.NewRequestWithContext(ctx, http.MethodPost, qURL, bytes.NewReader(qPayload))
	if err != nil {
		return nil, time.Time{}, err
	}
	qReq.Header.Set("Authorization", "Bearer "+tokData.AccessToken)
	qReq.Header.Set("Content-Type", "application/json")

	qResp, err := httpClient.Do(qReq)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("azure cost query: %w", err)
	}
	defer qResp.Body.Close()
	if qResp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(qResp.Body, 512))
		return nil, time.Time{}, fmt.Errorf("azure cost query HTTP %d: %s", qResp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var out struct {
		Properties struct {
			Columns []struct {
				Name string `json:"name"`
			} `json:"columns"`
			Rows [][]any `json:"rows"`
		} `json:"properties"`
	}
	if err := json.NewDecoder(qResp.Body).Decode(&out); err != nil {
		return nil, time.Time{}, fmt.Errorf("decode azure cost query: %w", err)
	}

	colIdx := map[string]int{}
	for i, c := range out.Properties.Columns {
		colIdx[strings.ToLower(c.Name)] = i
	}

	var lines []rawCostLine
	var latest time.Time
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

	endpoint := fmt.Sprintf("https://api.cloudflare.com/client/v4/accounts/%s/billing/history?per_page=50", url.PathEscape(acctID))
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
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, time.Time{}, fmt.Errorf("cloudflare billing HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}

	var out struct {
		Success bool `json:"success"`
		Result  []struct {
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
	if err := dec.Decode(&out); err != nil {
		return nil, time.Time{}, fmt.Errorf("decode cloudflare billing history: %w", err)
	}

	var lines []rawCostLine
	var latest time.Time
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
			TagValue:   "",
			Amount:     amt,
			Currency:   item.Currency,
			UsageStart: bStart,
			UsageEnd:   bEnd,
			LineKey:    fmt.Sprintf("cloudflare:%s:%s", item.ID, bStart.Format("2006-01-02")),
		})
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

	rawBody, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, time.Time{}, err
	}

	var lines []rawCostLine
	var latest time.Time
	for idx, rawLine := range strings.Split(strings.TrimSpace(string(rawBody)), "\n") {
		rawLine = strings.TrimSpace(rawLine)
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
		lines = append(lines, rawCostLine{
			Service:    svc,
			TagKey:     tagKey,
			TagValue:   tagVal,
			Amount:     amt,
			Currency:   rec.BillingCurrency,
			UsageStart: bStart,
			UsageEnd:   bEnd,
			LineKey:    fmt.Sprintf("vercel:%s:%s:%s:%s:%d", bStart.Format("2006-01-02"), bEnd.Format("2006-01-02"), svc, tagVal, idx),
		})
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
	token, _, err := ResolveEnvSecret(secretRef, DefaultSecretRef("cpanel"))
	if err != nil {
		return nil, time.Time{}, err
	}
	host := strings.TrimRight(strings.TrimSpace(cfg.CPanelHost), "/")
	user := strings.TrimSpace(cfg.CPanelUsername)
	if host == "" || user == "" {
		return nil, time.Time{}, fmt.Errorf("cPanel integration requires cpanel_host and cpanel_username")
	}
	if !strings.HasPrefix(host, "https://") && !strings.HasPrefix(host, "http://") {
		host = "https://" + host
	}
	if !strings.Contains(host[8:], ":") {
		host += ":2083"
	}

	endpoint := host + "/execute/StatsBar/get_stats?display=diskusage%7Cbandwidthusage"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, time.Time{}, err
	}
	req.Header.Set("Authorization", fmt.Sprintf("cpanel %s:%s", user, token))

	resp, err := httpClient.Do(req)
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
	monthly, _ := strconv.ParseFloat(strings.TrimSpace(cfg.MonthlyPlanUSD), 64)
	if monthly <= 0 {
		return nil, nowUTC
	}
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysInMonth := nextMonth.Sub(monthStart).Hours() / 24.0
	if daysInMonth < 28 {
		daysInMonth = 30
	}
	dailyUSD := monthly / daysInMonth
	daysElapsed := nowUTC.Day()
	if daysElapsed < 1 {
		daysElapsed = 1
	}

	targetTagVal := strings.TrimSpace(cfg.SiteTagValue)
	var lines []rawCostLine
	var latest time.Time

	for d := 0; d < daysElapsed; d++ {
		dayStart := monthStart.AddDate(0, 0, d)
		dayEnd := dayStart.AddDate(0, 0, 1)
		latest = dayEnd

		if targetTagVal != "" || len(sites) == 0 {
			amt := strconv.FormatFloat(dailyUSD, 'f', 8, 64)
			lines = append(lines, rawCostLine{
				Service:    "cPanel Shared Hosting Plan",
				TagKey:     tagKey,
				TagValue:   targetTagVal,
				Amount:     amt,
				Currency:   "USD",
				UsageStart: dayStart,
				UsageEnd:   dayEnd,
				LineKey:    fmt.Sprintf("cpanel:%s:%s:plan:%s=%s", dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), tagKey, targetTagVal),
			})
		} else {
			share := strconv.FormatFloat(dailyUSD/float64(len(sites)), 'f', 8, 64)
			for _, s := range sites {
				lines = append(lines, rawCostLine{
					Service:    "cPanel Shared Hosting Plan",
					TagKey:     s.TagKey,
					TagValue:   s.TagValue,
					Amount:     share,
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

func recordCPanelSpaceEvents(ctx context.Context, db *sql.DB, userID string, cfg ProviderConfig, sites []siteTag, nowUTC time.Time, diskGB, bwGB float64) {
	if len(sites) == 0 {
		return
	}
	targetSiteID := sites[0].ID
	wantVal := strings.ToLower(strings.TrimSpace(cfg.SiteTagValue))
	if wantVal != "" {
		for _, s := range sites {
			if strings.ToLower(s.TagValue) == wantVal {
				targetSiteID = s.ID
				break
			}
		}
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
	if bwGB > 0 {
		ev := metering.Event{
			EventID:   fmt.Sprintf("cpanel-bw-%s", nowUTC.Format("2006-01-02")),
			EventType: "bandwidth",
			Amount:    strconv.FormatFloat(bwGB, 'f', 8, 64),
			Unit:      "GB",
			Timestamp: nowUTC,
		}
		_, _ = metering.Insert(ctx, db, targetSiteID, userID, ev, nowUTC)
	}
	_, _ = metering.RunRollup(ctx, db)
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

func normalizeDecimal(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || s == "<nil>" {
		return ""
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f == 0 {
		return ""
	}
	return strconv.FormatFloat(f, 'f', 8, 64)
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
