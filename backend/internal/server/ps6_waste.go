package server

import (
	"context"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"sort"
	"strings"
	"time"
)

type wasteServiceLine struct {
	SiteID         string // "" if Unallocated
	SiteName       string // "Unallocated" if SiteID == ""
	Provider       string
	Service        string
	MTDCostUSD     *big.Rat
	ActiveDays     int
	MinDailyUSD    *big.Rat
	MaxDailyUSD    *big.Rat
	MonthlyVisitor int64
	BandwidthGB    *big.Rat
	UsageEvents    int64
}

type wasteFinding struct {
	ID                  string   `json:"id"`
	Category            string   `json:"category"` // "hidden_idle_service" | "flatline_burn" | "duplicate_stack" | "bloated_storage_logs" | "orphaned_line"
	Impact              string   `json:"impact"`   // "high" | "medium" | "low"
	Provider            string   `json:"provider"`
	Service             string   `json:"service"`
	SiteName            string   `json:"site_name"`
	ActiveDays          int      `json:"active_days"`
	MTDUSD              string   `json:"mtd_usd"`
	ProjectedMonthlyUSD string   `json:"projected_monthly_usd"`
	WastedMonthlyUSD    string   `json:"wasted_monthly_usd"`
	WastedAnnualUSD     string   `json:"wasted_annual_usd"`
	Title               string   `json:"title"`
	Reason              string   `json:"reason"`
	CleanupSteps        []string `json:"cleanup_steps"`
	wasteVal            *big.Rat
}

// wasteLockedPreview redacts sensitive service/site/steps server-side for Free users so DevTools cannot bypass Pro gating.
type wasteLockedPreview struct {
	ID               string `json:"id"`
	Category         string `json:"category"`
	CategoryLabel    string `json:"category_label"`
	Impact           string `json:"impact"`
	WastedMonthlyUSD string `json:"wasted_monthly_usd"`
	WastedAnnualUSD  string `json:"wasted_annual_usd"`
	Hint             string `json:"hint"`
}

type wasteReport struct {
	Period           string               `json:"period"`
	DaysElapsed      int                  `json:"days_elapsed"`
	DaysInMonth      int                  `json:"days_in_month"`
	Unlocked         bool                 `json:"unlocked"`
	TotalFindings    int                  `json:"total_findings"`
	LockedCount      int                  `json:"locked_count"`
	WastedMonthlyUSD string               `json:"wasted_monthly_usd"`
	WastedAnnualUSD  string               `json:"wasted_annual_usd"`
	Findings         []wasteFinding       `json:"findings"`
	LockedPreviews   []wasteLockedPreview `json:"locked_previews"`
}

func wasteCategoryLabel(cat string) string {
	switch cat {
	case "hidden_idle_service":
		return "Idle Infrastructure"
	case "flatline_burn":
		return "Flat-Line Zero-Traffic Charge"
	case "duplicate_stack":
		return "Duplicate / Overlapping Service"
	case "bloated_storage_logs":
		return "Old Logs / Snapshots Bloat"
	case "orphaned_line":
		return "Untagged / Orphaned Service"
	default:
		return "Unneeded Charge"
	}
}

func classifyHiddenIdleService(service string) (matched bool, label string, steps []string) {
	s := strings.ToLower(strings.TrimSpace(service))
	switch {
	case strings.Contains(s, "nat gateway") || strings.Contains(s, "vpc") || strings.Contains(s, "public ipv4") || strings.Contains(s, "elastic ip"):
		return true, "Idle Networking / NAT / Public IPv4", []string{
			"Check AWS VPC -> NAT Gateways & Elastic IPs for unattached IPv4 addresses or unused NAT gateways (~$32/mo each).",
			"Release any Elastic IP not attached to a running instance and switch single-AZ dev subnets to public IPv6 or NAT instances.",
		}
	case strings.Contains(s, "load balancing") || strings.Contains(s, "load balancer") || strings.Contains(s, "elb") || strings.Contains(s, "alb") || strings.Contains(s, "nlb"):
		return true, "Idle Load Balancer", []string{
			"Check EC2 -> Load Balancers for targets with 0 healthy instances or low-traffic staging environments.",
			"Replace unused ALBs (~$16–$22/mo base) with Cloudflare Tunnel/Proxy or share one ingress across services.",
		}
	case strings.Contains(s, "rds") || strings.Contains(s, "elasticache") || strings.Contains(s, "redshift") || strings.Contains(s, "ecs") || strings.Contains(s, "eks"):
		return true, "Always-On Managed Compute / DB", []string{
			"Confirm whether this database or cluster is serving active production traffic.",
			"Stop non-production RDS/ECS/EKS nodes overnight or migrate quiet databases to scale-to-zero Postgres (e.g., Neon).",
		}
	case strings.Contains(s, "ebs") || strings.Contains(s, "disk") || strings.Contains(s, "volume"):
		return true, "Unattached Disk / Volume", []string{
			"Open EC2 -> Volumes and filter by State = available (unattached volumes still bill 24/7).",
			"Snapshot any volume you want to archive, then delete the unattached EBS volume.",
		}
	default:
		return false, "", nil
	}
}

func isStorageOrLogService(service string) bool {
	s := strings.ToLower(strings.TrimSpace(service))
	for _, kw := range []string{"cloudwatch", "cloudtrail", "logging", "logs", "backup", "snapshot", "glacier", "s3", "archive"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// evaluateWasteFindings runs pure-math line-item detection for unneeded/unused cloud charges (Ps-7).
func evaluateWasteFindings(lines []wasteServiceLine, daysElapsed, daysInMonth int) ([]wasteFinding, *big.Rat, *big.Rat) {
	findings := make([]wasteFinding, 0)
	twelve := big.NewRat(12, 1)

	addFinding := func(f wasteFinding, mtd, proj, waste *big.Rat) {
		if waste == nil || waste.Sign() <= 0 {
			return
		}
		ann := new(big.Rat).Mul(waste, twelve)
		f.MTDUSD = mtd.FloatString(2)
		f.ProjectedMonthlyUSD = proj.FloatString(2)
		f.WastedMonthlyUSD = waste.FloatString(2)
		f.WastedAnnualUSD = ann.FloatString(2)
		f.wasteVal = waste
		findings = append(findings, f)
	}

	// Track providers and CDNs across lines for Rule W3 (Duplicate / Overlapping Services)
	hasCloudflare := false
	hasCloudFront := false
	cfFrontLine := (*wasteServiceLine)(nil)
	siteProvSpend := make(map[string]map[string]*big.Rat) // siteID -> provider -> projected
	siteNames := make(map[string]string)

	for i := range lines {
		ln := lines[i]
		if ln.MTDCostUSD == nil || ln.MTDCostUSD.Sign() <= 0 {
			continue
		}
		proj := projectMonthlyRat(ln.MTDCostUSD, daysElapsed, daysInMonth)
		projF := ratToFloat(proj)
		provUpper := strings.ToUpper(ln.Provider)
		if ln.Provider == "cpanel" {
			provUpper = "cPanel"
		}
		isUnalloc := ln.SiteID == ""
		siteLabel := ln.SiteName
		if siteLabel == "" {
			siteLabel = "Unallocated"
		}

		if strings.EqualFold(ln.Provider, "cloudflare") {
			hasCloudflare = true
		}
		if strings.Contains(strings.ToLower(ln.Service), "cloudfront") && projF >= 2.0 {
			hasCloudFront = true
			cp := ln
			cfFrontLine = &cp
		}
		if !isUnalloc {
			siteNames[ln.SiteID] = siteLabel
			if siteProvSpend[ln.SiteID] == nil {
				siteProvSpend[ln.SiteID] = make(map[string]*big.Rat)
			}
			if siteProvSpend[ln.SiteID][ln.Provider] == nil {
				siteProvSpend[ln.SiteID][ln.Provider] = new(big.Rat)
			}
			siteProvSpend[ln.SiteID][ln.Provider].Add(siteProvSpend[ln.SiteID][ln.Provider], proj)
		}

		matchedSpecific := false

		// Rule W1: Hidden Idle Infrastructure (NAT Gateway, ALB/ELB, Elastic IP, EBS, idle RDS/EKS)
		if ok, label, steps := classifyHiddenIdleService(ln.Service); ok && projF >= 1.50 && (isUnalloc || ln.MonthlyVisitor < 25) {
			impact := "medium"
			if projF >= 12.0 {
				impact = "high"
			}
			waste := new(big.Rat).Mul(proj, big.NewRat(85, 100))
			if isUnalloc || ln.MonthlyVisitor == 0 {
				waste = new(big.Rat).Set(proj)
			}
			reason := fmt.Sprintf("%s on %s (%s) is projecting $%s/mo across %d active billing day(s) while serving %d monthly visitor(s). This is a classic silent fixed-cost leak.", ln.Service, siteLabel, provUpper, proj.FloatString(2), ln.ActiveDays, ln.MonthlyVisitor)
			if isUnalloc {
				reason = fmt.Sprintf("%s is untagged in Unallocated (%s) and projecting $%s/mo across %d day(s). Untagged %s lines are frequently orphaned resources left behind after old deployments.", ln.Service, provUpper, proj.FloatString(2), ln.ActiveDays, strings.ToLower(label))
			}
			addFinding(wasteFinding{
				ID:           fmt.Sprintf("idle-%s-%s-%s", ln.SiteID, ln.Provider, strings.ToLower(strings.ReplaceAll(ln.Service, " ", "-"))),
				Category:     "hidden_idle_service",
				Impact:       impact,
				Provider:     provUpper,
				Service:      ln.Service,
				SiteName:     siteLabel,
				ActiveDays:   ln.ActiveDays,
				Title:        fmt.Sprintf("Unneeded %s: %s", label, ln.Service),
				Reason:       reason,
				CleanupSteps: steps,
			}, ln.MTDCostUSD, proj, waste)
			matchedSpecific = true
		}

		// Rule W2: Flat-Line Recurring Charge on Zero-Traffic / Quiet Site
		if !matchedSpecific && projF >= 3.0 && ln.ActiveDays >= 5 && (ln.MonthlyVisitor <= 5 && ln.UsageEvents == 0) && ln.MinDailyUSD != nil && ln.MaxDailyUSD != nil && ln.MinDailyUSD.Sign() > 0 {
			minF := ratToFloat(ln.MinDailyUSD)
			maxF := ratToFloat(ln.MaxDailyUSD)
			if maxF <= minF*1.15 {
				impact := "medium"
				if projF >= 15.0 {
					impact = "high"
				}
				addFinding(wasteFinding{
					ID:         fmt.Sprintf("flat-%s-%s-%s", ln.SiteID, ln.Provider, strings.ToLower(strings.ReplaceAll(ln.Service, " ", "-"))),
					Category:   "flatline_burn",
					Impact:     impact,
					Provider:   provUpper,
					Service:    ln.Service,
					SiteName:   siteLabel,
					ActiveDays: ln.ActiveDays,
					Title:      fmt.Sprintf("Flat-line charge with 0 activity: %s", ln.Service),
					Reason:     fmt.Sprintf("%s billed almost the exact same amount every day ($%s–$%s/day across %d days, projecting $%s/mo) on %s despite %d visitors and 0 metered events.", ln.Service, ln.MinDailyUSD.FloatString(2), ln.MaxDailyUSD.FloatString(2), ln.ActiveDays, proj.FloatString(2), siteLabel, ln.MonthlyVisitor),
					CleanupSteps: []string{
						fmt.Sprintf("Open %s console and inspect active resources under %s.", provUpper, ln.Service),
						"Pause, downsize, or terminate always-on instances/add-ons that bill flatly even when nobody uses the site.",
						"Verify the daily line drops to $0.00 in MIC Daily Ledger after the next provider sync.",
					},
				}, ln.MTDCostUSD, proj, proj)
				matchedSpecific = true
			}
		}

		// Rule W4: Bloated Logs / Snapshots / Backups while traffic is quiet
		if !matchedSpecific && isStorageOrLogService(ln.Service) && projF >= 3.0 && (isUnalloc || ratToFloat(ln.BandwidthGB) < 5.0) {
			waste := new(big.Rat).Mul(proj, big.NewRat(70, 100))
			addFinding(wasteFinding{
				ID:         fmt.Sprintf("logs-%s-%s-%s", ln.SiteID, ln.Provider, strings.ToLower(strings.ReplaceAll(ln.Service, " ", "-"))),
				Category:   "bloated_storage_logs",
				Impact:     "medium",
				Provider:   provUpper,
				Service:    ln.Service,
				SiteName:   siteLabel,
				ActiveDays: ln.ActiveDays,
				Title:      fmt.Sprintf("Set retention cap on %s (%s)", ln.Service, siteLabel),
				Reason:     fmt.Sprintf("%s is projecting $%s/mo while bandwidth is low (%.2f GB). Unexpired log groups, debug traces, and old snapshots silently grow forever unless a lifecycle policy is set.", ln.Service, proj.FloatString(2), ratToFloat(ln.BandwidthGB)),
				CleanupSteps: []string{
					fmt.Sprintf("Open %s -> set a 14-day or 30-day retention policy on log groups / snapshots.", ln.Service),
					"Delete obsolete backups older than 90 days or move cold archives to zero-egress storage (Cloudflare R2 / S3 Glacier).",
				},
			}, ln.MTDCostUSD, proj, waste)
			matchedSpecific = true
		}

		// Rule W5: Individual Orphaned Unallocated Line Item (>= $2/mo)
		if !matchedSpecific && isUnalloc && projF >= 2.0 {
			waste := new(big.Rat).Mul(proj, big.NewRat(75, 100))
			impact := "medium"
			if projF >= 15.0 {
				impact = "high"
			}
			addFinding(wasteFinding{
				ID:         fmt.Sprintf("orphan-%s-%s", ln.Provider, strings.ToLower(strings.ReplaceAll(ln.Service, " ", "-"))),
				Category:   "orphaned_line",
				Impact:     impact,
				Provider:   provUpper,
				Service:    ln.Service,
				SiteName:   "Unallocated",
				ActiveDays: ln.ActiveDays,
				Title:      fmt.Sprintf("Untagged %s spend: %s", provUpper, ln.Service),
				Reason:     fmt.Sprintf("%s (%s) is projecting $%s/mo across %d day(s) with no matching site tag. Either it belongs to a deleted experiment or needs a Site allocation tag.", ln.Service, provUpper, proj.FloatString(2), ln.ActiveDays),
				CleanupSteps: []string{
					fmt.Sprintf("Inspect %s in your %s console and check if any live site still depends on it.", ln.Service, provUpper),
					"If unused, delete it immediately; if needed, attach your Site cost-allocation tag so MIC tracks it properly.",
				},
			}, ln.MTDCostUSD, proj, waste)
		}
	}

	// Rule W3a: Duplicate CDN (Paying AWS CloudFront while already using Cloudflare)
	if hasCloudflare && hasCloudFront && cfFrontLine != nil {
		proj := projectMonthlyRat(cfFrontLine.MTDCostUSD, daysElapsed, daysInMonth)
		addFinding(wasteFinding{
			ID:         "dup-cdn-cloudfront-cloudflare",
			Category:   "duplicate_stack",
			Impact:     "high",
			Provider:   "AWS + Cloudflare",
			Service:    cfFrontLine.Service,
			SiteName:   cfFrontLine.SiteName,
			ActiveDays: cfFrontLine.ActiveDays,
			Title:      "Duplicate CDN detected: AWS CloudFront + Cloudflare",
			Reason:     fmt.Sprintf("You already have Cloudflare connected while still paying ~$%s/mo for %s. Serving static assets through Cloudflare ($0 egress) eliminates duplicate CDN and AWS egress charges.", proj.FloatString(2), cfFrontLine.Service),
			CleanupSteps: []string{
				"Route static assets through Cloudflare proxy or Cloudflare R2 ($0 egress).",
				"Disable and delete the redundant AWS CloudFront distribution once DNS traffic shifts.",
			},
		}, cfFrontLine.MTDCostUSD, proj, proj)
	}

	// Rule W3b: Overlapping Hosting Providers on the Same Site (>= $3/mo on 2+ providers)
	for siteID, provMap := range siteProvSpend {
		if len(provMap) < 2 {
			continue
		}
		type ps struct {
			prov string
			amt  *big.Rat
		}
		active := make([]ps, 0, len(provMap))
		for p, amt := range provMap {
			if ratToFloat(amt) >= 3.0 {
				active = append(active, ps{prov: p, amt: amt})
			}
		}
		if len(active) < 2 {
			continue
		}
		sort.Slice(active, func(i, j int) bool {
			return active[i].amt.Cmp(active[j].amt) > 0
		})
		// Smallest overlapping provider is often a leftover old host after migration
		smaller := active[len(active)-1]
		larger := active[0]
		addFinding(wasteFinding{
			ID:         fmt.Sprintf("dup-host-%s-%s", siteID, smaller.prov),
			Category:   "duplicate_stack",
			Impact:     "medium",
			Provider:   strings.ToUpper(larger.prov) + " + " + strings.ToUpper(smaller.prov),
			Service:    "Dual Hosting Overlap",
			SiteName:   siteNames[siteID],
			ActiveDays: daysElapsed,
			Title:      fmt.Sprintf("Overlapping hosting bills on %s (%s + %s)", siteNames[siteID], strings.ToUpper(larger.prov), strings.ToUpper(smaller.prov)),
			Reason:     fmt.Sprintf("%s is incurring monthly charges on both %s (~$%s/mo) and %s (~$%s/mo). If you already migrated this site, cancel the older host to stop double-paying.", siteNames[siteID], strings.ToUpper(larger.prov), larger.amt.FloatString(2), strings.ToUpper(smaller.prov), smaller.amt.FloatString(2)),
			CleanupSteps: []string{
				fmt.Sprintf("Verify where DNS for %s currently points (A/CNAME record).", siteNames[siteID]),
				fmt.Sprintf("Cancel or archive the inactive hosting plan on %s if traffic is already served by %s.", strings.ToUpper(smaller.prov), strings.ToUpper(larger.prov)),
			},
		}, smaller.amt, smaller.amt, smaller.amt)
	}

	sort.SliceStable(findings, func(i, j int) bool {
		return findings[i].wasteVal.Cmp(findings[j].wasteVal) > 0
	})

	totalMonthly := new(big.Rat)
	for _, f := range findings {
		totalMonthly.Add(totalMonthly, f.wasteVal)
	}
	totalAnnual := new(big.Rat).Mul(totalMonthly, twelve)
	return findings, totalMonthly, totalAnnual
}

// applyWastePaywall keeps top 1 finding as a Free teaser and redacts items #2+ server-side unless unlocked (Pro/Agency/Owner/Self-Host).
func applyWastePaywall(
	period string,
	daysElapsed, daysInMonth int,
	allFindings []wasteFinding,
	totalMonthly, totalAnnual *big.Rat,
	unlocked bool,
) wasteReport {
	rep := wasteReport{
		Period:           period,
		DaysElapsed:      daysElapsed,
		DaysInMonth:      daysInMonth,
		Unlocked:         unlocked,
		TotalFindings:    len(allFindings),
		WastedMonthlyUSD: totalMonthly.FloatString(2),
		WastedAnnualUSD:  totalAnnual.FloatString(2),
		Findings:         make([]wasteFinding, 0),
		LockedPreviews:   make([]wasteLockedPreview, 0),
	}

	if unlocked || len(allFindings) <= 1 {
		rep.Findings = append(rep.Findings, allFindings...)
		return rep
	}

	// Free plan teaser: top 1 leak unlocked in full; remaining leaks returned as redacted previews
	rep.Findings = append(rep.Findings, allFindings[0])
	rep.LockedCount = len(allFindings) - 1
	for i := 1; i < len(allFindings); i++ {
		f := allFindings[i]
		rep.LockedPreviews = append(rep.LockedPreviews, wasteLockedPreview{
			ID:               fmt.Sprintf("locked-%d", i),
			Category:         f.Category,
			CategoryLabel:    wasteCategoryLabel(f.Category),
			Impact:           f.Impact,
			WastedMonthlyUSD: f.WastedMonthlyUSD,
			WastedAnnualUSD:  f.WastedAnnualUSD,
			Hint:             fmt.Sprintf("Upgrade to Pro to reveal the exact %s service name & teardown steps.", strings.ToLower(wasteCategoryLabel(f.Category))),
		})
	}
	return rep
}

func (s *Server) computeWasteReport(ctx context.Context, userID string, unlocked bool) (wasteReport, error) {
	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysElapsed := nowUTC.Day()
	if daysElapsed < 1 {
		daysElapsed = 1
	}
	daysInMonth := int(nextMonth.Sub(monthStart).Hours() / 24)

	rows, err := s.db.QueryContext(ctx, `
		WITH daily_lines AS (
			SELECT c.site_id,
			       c.provider,
			       c.service,
			       (c.usage_start AT TIME ZONE 'UTC')::date AS day_utc,
			       COALESCE(SUM(c.cost_usd), 0)::numeric(20,8) AS day_usd
			FROM cloud_costs c
			WHERE c.user_id = $1 AND c.usage_start >= $2 AND c.usage_start < $3
			GROUP BY c.site_id, c.provider, c.service, 4
			HAVING COALESCE(SUM(c.cost_usd), 0) > 0
		),
		svc_agg AS (
			SELECT site_id,
			       provider,
			       service,
			       COALESCE(SUM(day_usd), 0)::numeric(20,8) AS mtd_usd,
			       COUNT(*)::int AS active_days,
			       COALESCE(MIN(day_usd), 0)::numeric(20,8) AS min_day_usd,
			       COALESCE(MAX(day_usd), 0)::numeric(20,8) AS max_day_usd
			FROM daily_lines
			GROUP BY site_id, provider, service
		),
		vis AS (
			SELECT v.site_id, COUNT(DISTINCT v.visitor_hash)::bigint AS mau
			FROM site_visitors v
			JOIN sites s ON s.id = v.site_id
			WHERE s.user_id = $1 AND v.day_utc >= $4::date AND v.day_utc < $5::date
			GROUP BY v.site_id
		),
		usg AS (
			SELECT ur.site_id,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'bandwidth'), 0)::numeric(20,8) AS bw_gb,
			       COALESCE(SUM(ur.event_count), 0)::bigint AS ev_cnt
			FROM usage_rollups ur
			JOIN sites s ON s.id = ur.site_id
			WHERE s.user_id = $1 AND ur.granularity = 'month' AND ur.bucket_start = $2
			GROUP BY ur.site_id
		)
		SELECT COALESCE(sa.site_id::text, ''),
		       COALESCE(s.name, 'Unallocated'),
		       sa.provider,
		       sa.service,
		       sa.mtd_usd::text,
		       sa.active_days,
		       sa.min_day_usd::text,
		       sa.max_day_usd::text,
		       COALESCE(v.mau, 0),
		       COALESCE(u.bw_gb, 0)::text,
		       COALESCE(u.ev_cnt, 0)
		FROM svc_agg sa
		LEFT JOIN sites s ON s.id = sa.site_id
		LEFT JOIN vis v ON v.site_id = sa.site_id
		LEFT JOIN usg u ON u.site_id = sa.site_id
		ORDER BY sa.mtd_usd DESC
	`, userID, monthStart, nextMonth, monthStart.Format("2006-01-02"), nextMonth.Format("2006-01-02"))
	if err != nil {
		return wasteReport{}, err
	}
	defer rows.Close()

	lines := make([]wasteServiceLine, 0)
	for rows.Next() {
		var siteID, siteName, provider, service, mtdStr, minStr, maxStr, bwStr string
		var activeDays int
		var mau, evCnt int64
		if err := rows.Scan(&siteID, &siteName, &provider, &service, &mtdStr, &activeDays, &minStr, &maxStr, &mau, &bwStr, &evCnt); err != nil {
			return wasteReport{}, err
		}
		lines = append(lines, wasteServiceLine{
			SiteID:         siteID,
			SiteName:       siteName,
			Provider:       provider,
			Service:        service,
			MTDCostUSD:     ratFromStr(mtdStr),
			ActiveDays:     activeDays,
			MinDailyUSD:    ratFromStr(minStr),
			MaxDailyUSD:    ratFromStr(maxStr),
			MonthlyVisitor: mau,
			BandwidthGB:    ratFromStr(bwStr),
			UsageEvents:    evCnt,
		})
	}

	allFindings, totalMonthly, totalAnnual := evaluateWasteFindings(lines, daysElapsed, daysInMonth)
	return applyWastePaywall(monthStart.Format("2006-01"), daysElapsed, daysInMonth, allFindings, totalMonthly, totalAnnual, unlocked), nil
}

// GET /api/waste — Unused / Unneeded Cost Detector (Ps-7: Free teaser + Pro/Agency full line-item teardown).
func (s *Server) handleGetWaste(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	_, _, limits := s.getUserPlanLimits(r.Context(), userID)

	rep, err := s.computeWasteReport(r.Context(), userID, limits.WasteDetectorFull)
	if err != nil {
		log.Printf("waste detector query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to scan for unneeded cloud charges")
		return
	}
	writeJSON(w, http.StatusOK, rep)
}
