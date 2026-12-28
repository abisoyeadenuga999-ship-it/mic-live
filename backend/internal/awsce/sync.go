package awsce

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

type AWSIntegrationConfig struct {
	RoleARN    string `json:"role_arn"`
	ExternalID string `json:"external_id"`
	TagKey     string `json:"tag_key,omitempty"`
	Region     string `json:"region,omitempty"`
	FXRateUSD  string `json:"fx_rate_usd,omitempty"` // Optional fixed FX rate if provider bills in non-USD
}

type SyncResult struct {
	IntegrationID string    `json:"integration_id"`
	LinesUpserted int       `json:"lines_upserted"`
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
	Amount     string // Exact decimal string for Postgres numeric(20,8) — never float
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

// SyncIntegration pulls month-to-date daily costs from AWS Cost Explorer (via read-only STS AssumeRole)
// and atomically upserts cloud_costs rows mapped to sites (or site_id = NULL for unallocated).
func SyncIntegration(ctx context.Context, db *sql.DB, integrationID, userID string) (*SyncResult, error) {
	var provider, authType string
	var cfgBytes []byte
	err := db.QueryRowContext(ctx, `
		SELECT provider, auth_type, config
		FROM integrations
		WHERE id = $1 AND user_id = $2 AND status != 'revoked'
	`, integrationID, userID).Scan(&provider, &authType, &cfgBytes)
	if err != nil {
		return nil, fmt.Errorf("load integration: %w", err)
	}
	if provider != "aws" {
		return nil, fmt.Errorf("phase 1 supports aws integrations only (got %s)", provider)
	}

	var cfg AWSIntegrationConfig
	if err := json.Unmarshal(cfgBytes, &cfg); err != nil {
		return nil, fmt.Errorf("parse integration config: %w", err)
	}

	sites, primarySiteTagKey, err := loadUserSites(ctx, db, userID)
	if err != nil {
		return nil, err
	}

	tagKey := strings.TrimSpace(cfg.TagKey)
	if tagKey == "" {
		tagKey = primarySiteTagKey
	}

	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	// TB-3: During the first 4 days of a new UTC month, also re-sync the previous UTC month
	// so lagging 12-48h AWS Cost Explorer charges from the final 1-2 days of last month are never lost.
	syncStart := monthStart
	if nowUTC.Day() <= 4 {
		syncStart = monthStart.AddDate(0, -1, 0)
	}
	// AWS Cost Explorer End date is exclusive; tomorrow UTC includes all of today's MTD charges.
	endExclusive := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)

	demoMode := strings.EqualFold(os.Getenv("MIC_DEMO_COST_EXPLORER"), "true") ||
		strings.HasPrefix(cfg.RoleARN, "arn:aws:iam::000000000000:role/demo")

	var lines []rawCostLine
	var latestDataEnd time.Time

	if demoMode {
		lines, latestDataEnd = generateDemoLines(monthStart, nowUTC, tagKey, sites)
	} else {
		lines, latestDataEnd, err = fetchAWSCostExplorer(ctx, cfg, tagKey, syncStart, endExclusive)
		if err != nil {
			_ = recordSyncFailure(ctx, db, integrationID, err)
			return nil, err
		}
	}

	if latestDataEnd.IsZero() {
		latestDataEnd = nowUTC
	}

	// BUG-6: Case-insensitive tag lookup matching GCP/Azure/Vercel/cPanel behavior
	siteByTag := make(map[string]string, len(sites))
	for _, s := range sites {
		siteByTag[strings.ToLower(s.TagKey)+"="+strings.ToLower(s.TagValue)] = s.ID
	}

	fxRateDefault := strings.TrimSpace(cfg.FXRateUSD)
	if fxRateDefault == "" {
		fxRateDefault = "1"
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Clean non-finalized rows for this sync slice before upserting fresh Cost Explorer lines (Rule 10 safe).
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

	// Load finalized (site_id, YYYY-MM) pairs in this window so finalized periods are never altered (Rule 10).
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
			if matchedID, ok := siteByTag[strings.ToLower(ln.TagKey)+"="+strings.ToLower(ln.TagValue)]; ok {
				siteID = sql.NullString{String: matchedID, Valid: true}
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

		fxRate := "1"
		if !strings.EqualFold(ln.Currency, "USD") {
			fxRate = fxRateDefault
		}

		_, err := tx.ExecContext(ctx, `
			INSERT INTO cloud_costs (
				user_id, integration_id, provider, site_id, service,
				cost, currency, cost_usd, fx_rate,
				usage_start, usage_end, tags, line_key
			) VALUES (
				$1, $2, 'aws', $3, $4,
				$5::numeric(20,8), $6, ($5::numeric(20,8) * $7::numeric(20,8))::numeric(20,8), $7::numeric(20,8),
				$8, $9, $10::jsonb, $11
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
			userID, integrationID, siteID, ln.Service,
			ln.Amount, ln.Currency, fxRate,
			ln.UsageStart, ln.UsageEnd, string(tagsJSON), ln.LineKey,
		)
		if err != nil {
			return nil, fmt.Errorf("upsert cloud_costs line %s: %w", ln.LineKey, err)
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
	`, integrationID, syncedAt, latestDataEnd); err != nil {
		return nil, fmt.Errorf("update integration sync status: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit sync: %w", err)
	}

	return &SyncResult{
		IntegrationID: integrationID,
		LinesUpserted: upserted,
		PeriodStart:   syncStart.Format("2006-01-02"),
		PeriodEnd:     endExclusive.Format("2006-01-02"),
		CostAsOf:      latestDataEnd,
		SyncedAt:      syncedAt,
		DemoMode:      demoMode,
	}, nil
}

func fetchAWSCostExplorer(
	ctx context.Context,
	cfg AWSIntegrationConfig,
	tagKey string,
	startUTC, endExclusiveUTC time.Time,
) ([]rawCostLine, time.Time, error) {
	if strings.TrimSpace(cfg.RoleARN) == "" {
		return nil, time.Time{}, fmt.Errorf("missing role_arn in AWS integration config")
	}

	// Cost Explorer is a global billing endpoint hosted in us-east-1.
	region := strings.TrimSpace(cfg.Region)
	if region == "" {
		region = "us-east-1"
	}

	baseCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("load AWS base config: %w", err)
	}

	stsClient := sts.NewFromConfig(baseCfg)
	assumedCreds := stscreds.NewAssumeRoleProvider(stsClient, cfg.RoleARN, func(o *stscreds.AssumeRoleOptions) {
		o.RoleSessionName = "mic-readonly-cost-sync"
		if strings.TrimSpace(cfg.ExternalID) != "" {
			o.ExternalID = aws.String(strings.TrimSpace(cfg.ExternalID))
		}
	})

	ceCfg := baseCfg.Copy()
	ceCfg.Region = "us-east-1"
	ceCfg.Credentials = aws.NewCredentialsCache(assumedCreds)
	ceClient := costexplorer.NewFromConfig(ceCfg)

	groupBy := []cetypes.GroupDefinition{
		{
			Type: cetypes.GroupDefinitionTypeDimension,
			Key:  aws.String("SERVICE"),
		},
	}
	if tagKey != "" {
		groupBy = append(groupBy, cetypes.GroupDefinition{
			Type: cetypes.GroupDefinitionTypeTag,
			Key:  aws.String(tagKey),
		})
	}

	startStr := startUTC.Format("2006-01-02")
	endStr := endExclusiveUTC.Format("2006-01-02")

	var lines []rawCostLine
	var latestEnd time.Time
	var nextToken *string

	for {
		out, err := ceClient.GetCostAndUsage(ctx, &costexplorer.GetCostAndUsageInput{
			TimePeriod: &cetypes.DateInterval{
				Start: aws.String(startStr),
				End:   aws.String(endStr),
			},
			Granularity:   cetypes.GranularityDaily,
			Metrics:       []string{"UnblendedCost"},
			GroupBy:       groupBy,
			NextPageToken: nextToken,
		})
		if err != nil && tagKey != "" && len(groupBy) > 1 && nextToken == nil {
			// If the Cost Allocation Tag isn't active in AWS Billing yet (48h activation window),
			// fall back cleanly to SERVICE-only grouping so total & unallocated spend still syncs on Day 1.
			tagKey = ""
			groupBy = groupBy[:1]
			out, err = ceClient.GetCostAndUsage(ctx, &costexplorer.GetCostAndUsageInput{
				TimePeriod: &cetypes.DateInterval{
					Start: aws.String(startStr),
					End:   aws.String(endStr),
				},
				Granularity: cetypes.GranularityDaily,
				Metrics:     []string{"UnblendedCost"},
				GroupBy:     groupBy,
			})
		}
		if err != nil {
			return nil, time.Time{}, fmt.Errorf("AWS Cost Explorer GetCostAndUsage failed: %w", err)
		}

		for _, bucket := range out.ResultsByTime {
			if bucket.TimePeriod == nil || bucket.TimePeriod.Start == nil || bucket.TimePeriod.End == nil {
				continue
			}
			bStart, err1 := time.Parse("2006-01-02", *bucket.TimePeriod.Start)
			bEnd, err2 := time.Parse("2006-01-02", *bucket.TimePeriod.End)
			if err1 != nil || err2 != nil {
				continue
			}
			bStart = bStart.UTC()
			bEnd = bEnd.UTC()
			if bEnd.After(latestEnd) {
				latestEnd = bEnd
			}

			for _, grp := range bucket.Groups {
				metric, ok := grp.Metrics["UnblendedCost"]
				if !ok || metric.Amount == nil {
					continue
				}
				amt := strings.TrimSpace(*metric.Amount)
				if amt == "" || amt == "0" || amt == "0.0" || amt == "0.00" {
					continue
				}
				curr := "USD"
				if metric.Unit != nil && strings.TrimSpace(*metric.Unit) != "" {
					curr = strings.TrimSpace(*metric.Unit)
				}

				service := "AWS Other"
				tagVal := ""
				if len(grp.Keys) >= 1 {
					service = grp.Keys[0]
				}
				if len(grp.Keys) >= 2 && tagKey != "" {
					// AWS formats tag group keys as "<tagKey>$<tagValue>"
					rawTag := grp.Keys[1]
					prefix := tagKey + "$"
					tagVal = strings.TrimPrefix(rawTag, prefix)
				}

				lineKey := fmt.Sprintf("aws:%s:%s:%s:%s=%s",
					bStart.Format("2006-01-02"),
					bEnd.Format("2006-01-02"),
					service,
					tagKey,
					tagVal,
				)

				lines = append(lines, rawCostLine{
					Service:    service,
					TagKey:     tagKey,
					TagValue:   tagVal,
					Amount:     amt,
					Currency:   curr,
					UsageStart: bStart,
					UsageEnd:   bEnd,
					LineKey:    lineKey,
				})
			}
		}

		if out.NextPageToken == nil || *out.NextPageToken == "" {
			break
		}
		nextToken = out.NextPageToken
	}

	return lines, latestEnd, nil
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
	primaryKey := ""
	for rows.Next() {
		var s siteTag
		if err := rows.Scan(&s.ID, &s.TagKey, &s.TagValue); err != nil {
			return nil, "", err
		}
		if primaryKey == "" && s.TagKey != "" {
			primaryKey = s.TagKey
		}
		list = append(list, s)
	}
	return list, primaryKey, rows.Err()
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

// generateDemoLines produces deterministic daily sample AWS Cost Explorer lines for local verification
// when MIC_DEMO_COST_EXPLORER=true or role_arn uses arn:aws:iam::000000000000:role/demo.
func generateDemoLines(monthStart, nowUTC time.Time, tagKey string, sites []siteTag) ([]rawCostLine, time.Time) {
	if tagKey == "" {
		tagKey = "Site"
	}
	days := nowUTC.Day()
	if days < 1 {
		days = 1
	}

	var lines []rawCostLine
	var latestEnd time.Time

	for d := 0; d < days; d++ {
		dayStart := monthStart.AddDate(0, 0, d)
		dayEnd := dayStart.AddDate(0, 0, 1)
		latestEnd = dayEnd

		for idx, s := range sites {
			ec2Amt := fmt.Sprintf("0.%02d000000", 42+(idx*17)+(d%5)*3)
			s3Amt := fmt.Sprintf("0.%02d000000", 11+(idx*5)+(d%3)*2)

			lines = append(lines,
				rawCostLine{
					Service:    "Amazon Elastic Compute Cloud - Compute",
					TagKey:     s.TagKey,
					TagValue:   s.TagValue,
					Amount:     ec2Amt,
					Currency:   "USD",
					UsageStart: dayStart,
					UsageEnd:   dayEnd,
					LineKey:    fmt.Sprintf("aws:%s:%s:EC2:%s=%s", dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), s.TagKey, s.TagValue),
				},
				rawCostLine{
					Service:    "Amazon Simple Storage Service",
					TagKey:     s.TagKey,
					TagValue:   s.TagValue,
					Amount:     s3Amt,
					Currency:   "USD",
					UsageStart: dayStart,
					UsageEnd:   dayEnd,
					LineKey:    fmt.Sprintf("aws:%s:%s:S3:%s=%s", dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), s.TagKey, s.TagValue),
				},
			)
		}

		// Untagged shared overhead -> lands in unallocated (site_id = NULL)
		lines = append(lines,
			rawCostLine{
				Service:    "Amazon Route 53",
				TagKey:     tagKey,
				TagValue:   "",
				Amount:     "0.05000000",
				Currency:   "USD",
				UsageStart: dayStart,
				UsageEnd:   dayEnd,
				LineKey:    fmt.Sprintf("aws:%s:%s:Route53:%s=", dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), tagKey),
			},
			rawCostLine{
				Service:    "Amazon Virtual Private Cloud",
				TagKey:     tagKey,
				TagValue:   "",
				Amount:     "0.12000000",
				Currency:   "USD",
				UsageStart: dayStart,
				UsageEnd:   dayEnd,
				LineKey:    fmt.Sprintf("aws:%s:%s:VPC:%s=", dayStart.Format("2006-01-02"), dayEnd.Format("2006-01-02"), tagKey),
			},
		)
	}

	return lines, latestEnd
}
