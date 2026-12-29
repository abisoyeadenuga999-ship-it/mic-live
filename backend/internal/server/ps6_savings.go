package server

import (
	"fmt"
	"log"
	"math/big"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

const (
	defaultPartnerCPanelURL     = "https://whogohost.com/hosting/web-hosting?aff=14129"
	defaultPartnerVPSURL        = "https://whogohost.com/hosting/vps/?aff=14129"
	defaultPartnerCloudflareURL = "https://workers.cloudflare.com/"
	defaultPartnerVercelURL     = "https://vercel.com/pricing"
	defaultPartnerAWSURL        = "https://aws.amazon.com/pricing/"
)

func resolveSafePartnerURL(envKey, fallback string) (string, bool) {
	raw := strings.TrimSpace(os.Getenv(envKey))
	if raw != "" && (strings.HasPrefix(raw, "https://") || strings.HasPrefix(raw, "http://")) {
		return raw, true
	}
	isAffiliateDefault := strings.Contains(fallback, "aff=")
	return fallback, isAffiliateDefault
}

type savingsSiteInput struct {
	SiteID         string
	SiteName       string
	Providers      []string
	Services       []string
	MTDCostUSD     *big.Rat
	ProjectedUSD   *big.Rat
	BandwidthGB    *big.Rat
	StorageGB      *big.Rat
	APICalls       *big.Rat
	PageViews      *big.Rat
	MonthlyVisitor int64
	MonthlyHits    int64
}

type savingsRecommendation struct {
	ID                  string   `json:"id"`
	Scope               string   `json:"scope"` // "unallocated" | "site"
	SiteID              string   `json:"site_id,omitempty"`
	SiteName            string   `json:"site_name"`
	Category            string   `json:"category"` // "platform_switch" | "idle_cleanup" | "zombie_site" | "unit_economics"
	Impact              string   `json:"impact"`   // "high" | "medium" | "low"
	CurrentPlatform     string   `json:"current_platform"`
	RecommendedPlatform string   `json:"recommended_platform"`
	Title               string   `json:"title"`
	Reason              string   `json:"reason"`
	Steps               []string `json:"steps"`
	CurrentMonthlyUSD   string   `json:"current_monthly_usd"`
	EstimatedTargetUSD  string   `json:"estimated_target_usd"`
	MonthlySavingsUSD   string   `json:"monthly_savings_usd"`
	AnnualSavingsUSD    string   `json:"annual_savings_usd"`
	PartnerURL          string   `json:"partner_url,omitempty"`
	ActionLabel         string   `json:"action_label,omitempty"`
	savingsVal          *big.Rat
}

type platformEstimate struct {
	Platform     string `json:"platform"`
	TierLabel    string `json:"tier_label"`
	MonthlyUSD   string `json:"monthly_usd"`
	BestFor      string `json:"best_for"`
	Cheapest     bool   `json:"cheapest"`
	PartnerURL   string `json:"partner_url"`
	ActionLabel  string `json:"action_label"`
	IsPartner    bool   `json:"is_partner"`
	estimatedVal *big.Rat
}

func ratFromStr(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return new(big.Rat)
	}
	return r
}

func ratFromFloat(v float64) *big.Rat {
	return new(big.Rat).SetFloat64(v)
}

func projectMonthlyRat(mtd *big.Rat, daysElapsed, daysInMonth int) *big.Rat {
	if mtd == nil || mtd.Sign() <= 0 {
		return new(big.Rat)
	}
	if daysElapsed < 1 {
		daysElapsed = 1
	}
	if daysInMonth < 28 {
		daysInMonth = 30
	}
	scale := new(big.Rat).SetFrac(big.NewInt(int64(daysInMonth)), big.NewInt(int64(daysElapsed)))
	return new(big.Rat).Mul(mtd, scale)
}

func ratToFloat(r *big.Rat) float64 {
	if r == nil {
		return 0
	}
	f, _ := r.Float64()
	return f
}

func ratSubFloorZero(a, b *big.Rat) *big.Rat {
	d := new(big.Rat).Sub(a, b)
	if d.Sign() < 0 {
		return new(big.Rat)
	}
	return d
}

func hasProvider(list []string, target string) bool {
	for _, p := range list {
		if strings.EqualFold(p, target) {
			return true
		}
	}
	return false
}

func joinProviderUpper(list []string) string {
	if len(list) == 0 {
		return "CLOUD"
	}
	out := make([]string, 0, len(list))
	for _, p := range list {
		if p == "cpanel" {
			out = append(out, "cPanel")
		} else {
			out = append(out, strings.ToUpper(p))
		}
	}
	return strings.Join(out, " + ")
}

func evaluateSavingsRecommendations(
	unallocProjected *big.Rat,
	unallocServices []string,
	sites []savingsSiteInput,
) ([]savingsRecommendation, *big.Rat, *big.Rat) {
	recs := make([]savingsRecommendation, 0)
	twelve := big.NewRat(12, 1)
	vpsURL, _ := resolveSafePartnerURL("PARTNER_VPS_URL", defaultPartnerVPSURL)
	cpanelURL, _ := resolveSafePartnerURL("PARTNER_CPANEL_URL", defaultPartnerCPanelURL)
	cfURL, _ := resolveSafePartnerURL("PARTNER_CLOUDFLARE_URL", defaultPartnerCloudflareURL)

	addRec := func(r savingsRecommendation, current, target *big.Rat) {
		sav := ratSubFloorZero(current, target)
		ann := new(big.Rat).Mul(sav, twelve)
		r.CurrentMonthlyUSD = current.FloatString(2)
		r.EstimatedTargetUSD = target.FloatString(2)
		r.MonthlySavingsUSD = sav.FloatString(2)
		r.AnnualSavingsUSD = ann.FloatString(2)
		r.savingsVal = sav
		recs = append(recs, r)
	}

	// 1. Unallocated / Orphaned Cloud Spend Cleanup
	if unallocProjected != nil && ratToFloat(unallocProjected) >= 2.0 {
		svcPreview := "untagged resources"
		if len(unallocServices) > 0 {
			n := len(unallocServices)
			if n > 3 {
				n = 3
			}
			svcPreview = strings.Join(unallocServices[:n], ", ")
		}
		target := new(big.Rat).Mul(unallocProjected, big.NewRat(25, 100)) // Assume ~75% recoverable by tagging/terminating idle resources
		impact := "medium"
		if ratToFloat(unallocProjected) >= 15 {
			impact = "high"
		}
		addRec(savingsRecommendation{
			ID:                  "unallocated-cleanup",
			Scope:               "unallocated",
			SiteName:            "Unallocated Cloud Resources",
			Category:            "idle_cleanup",
			Impact:              impact,
			CurrentPlatform:     "Untagged Cloud",
			RecommendedPlatform: "Tagged + Idle Cleanup",
			Title:               "Eliminate unallocated & orphaned cloud burn",
			Reason:              fmt.Sprintf("Projected $%s/mo is landing in Unallocated (%s). Untagged EBS disks, Elastic IPs, NAT gateways, and forgotten servers commonly account for ~29%% of cloud waste.", unallocProjected.FloatString(2), svcPreview),
			Steps: []string{
				"Open Overview -> expand Unallocated to see which exact services are billing daily.",
				"Delete orphaned disks, idle load balancers, or unused Elastic IPs in your cloud console.",
				"Tag active shared infrastructure with your Site tag key so every dollar maps cleanly.",
			},
		}, unallocProjected, target)
	}

	// 2. Per-Site Two-Way Platform & Unit-Economics Checks
	for _, s := range sites {
		proj := ratToFloat(s.ProjectedUSD)
		bw := ratToFloat(s.BandwidthGB)
		storage := ratToFloat(s.StorageGB)
		apiCalls := ratToFloat(s.APICalls)
		visitors := s.MonthlyVisitor
		provLabel := joinProviderUpper(s.Providers)

		if proj <= 0 {
			continue
		}

		// 2a. Zombie / Zero-Traffic Site Alert
		if proj >= 5.0 && visitors == 0 && bw == 0 && apiCalls == 0 && ratToFloat(s.PageViews) == 0 {
			addRec(savingsRecommendation{
				ID:                  "zombie-" + s.SiteID,
				Scope:               "site",
				SiteID:              s.SiteID,
				SiteName:            s.SiteName,
				Category:            "zombie_site",
				Impact:              "high",
				CurrentPlatform:     provLabel,
				RecommendedPlatform: "Pause / Scale to Zero",
				Title:               fmt.Sprintf("Review zero-traffic spend on %s", s.SiteName),
				Reason:              fmt.Sprintf("%s is projected to cost $%s/mo on %s with 0 recorded visitors and 0 metered events this month — likely an idle staging server or unmonitored resource.", s.SiteName, s.ProjectedUSD.FloatString(2), provLabel),
				Steps: []string{
					"Confirm whether this site is still live; embed pulse.js on /app/visitors to verify active users.",
					"If it's a staging or paused app, stop always-on EC2/EKS/RDS nodes or move to a scale-to-zero tier (Render Free, Cloudflare Pages, or Neon scale-to-zero).",
				},
			}, s.ProjectedUSD, new(big.Rat))
			continue
		}

		// 2b. AWS -> Cloudflare Pages/Workers or Vercel/cPanel/VPS (Two-way: hyperscaler overkill for small/medium site)
		if hasProvider(s.Providers, "aws") && proj >= 10.0 {
			if bw <= 100 && visitors <= 50000 && proj <= 40.0 {
				target := ratFromFloat(0)
				recPlat := "Cloudflare Pages / Vercel Free"
				if storage > 5 || apiCalls > 100000 {
					target = ratFromFloat(5.0)
					recPlat = "Cloudflare Workers Paid ($5/mo)"
				}
				if ratToFloat(ratSubFloorZero(s.ProjectedUSD, target)) >= 5.0 {
					addRec(savingsRecommendation{
						ID:                  "aws-to-edge-" + s.SiteID,
						Scope:               "site",
						SiteID:              s.SiteID,
						SiteName:            s.SiteName,
						Category:            "platform_switch",
						Impact:              "high",
						CurrentPlatform:     "AWS",
						RecommendedPlatform: recPlat,
						Title:               fmt.Sprintf("Move %s from AWS to %s", s.SiteName, recPlat),
						Reason:              fmt.Sprintf("%s is projected at $%s/mo on AWS with modest usage (%.2f GB bandwidth, %d monthly visitors). Edge platforms eliminate fixed EC2/ELB/NAT baseline fees.", s.SiteName, s.ProjectedUSD.FloatString(2), bw, visitors),
						Steps: []string{
							"Deploy frontend/API edge routes on Cloudflare Pages/Workers (zero bandwidth egress fees) or Vercel.",
							"Keep PostgreSQL on a scale-to-zero tier (e.g., Neon) instead of an always-on AWS RDS instance.",
							"Tear down the replaced AWS EC2/ELB resources and verify the drop in MIC Daily Ledger.",
						},
						PartnerURL:  cfURL,
						ActionLabel: "Explore Edge Tier",
					}, s.ProjectedUSD, target)
				}
			} else if proj > 40.0 {
				target := ratFromFloat(12.0)
				if bw > 500 {
					target = ratFromFloat(20.0)
				}
				addRec(savingsRecommendation{
					ID:                  "aws-to-vps-" + s.SiteID,
					Scope:               "site",
					SiteID:              s.SiteID,
					SiteName:            s.SiteName,
					Category:            "platform_switch",
					Impact:              "high",
					CurrentPlatform:     "AWS",
					RecommendedPlatform: "Flat-Rate Cloud VPS + Cloudflare",
					Title:               fmt.Sprintf("Consolidate %s onto a flat-rate VPS + Cloudflare", s.SiteName),
					Reason:              fmt.Sprintf("%s is projected at $%s/mo on AWS. A single 4 GB Cloud VPS (Hetzner/DigitalOcean ~$6-$12/mo) behind Cloudflare CDN provides predictable flat billing with included TB-scale transfer.", s.SiteName, s.ProjectedUSD.FloatString(2)),
					Steps: []string{
						"Package the workload in Docker (similar to MIC's single-container build).",
						"Front the VPS with Cloudflare Free proxy to offload static assets and bandwidth.",
						"Decommission AWS load balancers and NAT gateways once DNS cutover completes.",
					},
					PartnerURL:  vpsURL,
					ActionLabel: "View Linux VPS Plans",
				}, s.ProjectedUSD, target)
			}
		}

		// 2c. Vercel -> Cloudflare / VPS (Two-way: protect against Vercel Pro + Fast Data Transfer overages)
		if hasProvider(s.Providers, "vercel") && proj >= 25.0 {
			target := ratFromFloat(5.0)
			recPlat := "Cloudflare Workers + R2"
			recURL := cfURL
			recLabel := "Explore Cloudflare Workers"
			if proj >= 60.0 {
				target = ratFromFloat(12.0)
				recPlat = "Cloud VPS + Cloudflare CDN"
				recURL = vpsURL
				recLabel = "View Linux VPS Plans"
			}
			addRec(savingsRecommendation{
				ID:                  "vercel-to-cf-" + s.SiteID,
				Scope:               "site",
				SiteID:              s.SiteID,
				SiteName:            s.SiteName,
				Category:            "platform_switch",
				Impact:              "high",
				CurrentPlatform:     "Vercel",
				RecommendedPlatform: recPlat,
				Title:               fmt.Sprintf("Cut Vercel bandwidth/seat overages on %s", s.SiteName),
				Reason:              fmt.Sprintf("%s is projected at $%s/mo on Vercel. Moving high-egress assets to Cloudflare R2 ($0 egress) or running on %s avoids per-seat and Fast Data Transfer overages.", s.SiteName, s.ProjectedUSD.FloatString(2), recPlat),
				Steps: []string{
					"Offload images, videos, and large downloads to Cloudflare R2 (zero egress charges).",
					"Evaluate Cloudflare Pages/Workers ($5/mo base) or a flat-rate Docker VPS if serverless function invocations exceed Pro quotas.",
				},
				PartnerURL:  recURL,
				ActionLabel: recLabel,
			}, s.ProjectedUSD, target)
		}

		// 2d. cPanel Shared Hosting Optimization
		if hasProvider(s.Providers, "cpanel") && proj >= 15.0 && storage <= 2.0 && bw <= 25.0 {
			target := ratFromFloat(5.0)
			addRec(savingsRecommendation{
				ID:                  "cpanel-rightsize-" + s.SiteID,
				Scope:               "site",
				SiteID:              s.SiteID,
				SiteName:            s.SiteName,
				Category:            "platform_switch",
				Impact:              "medium",
				CurrentPlatform:     "cPanel Shared Hosting",
				RecommendedPlatform: "Cloudflare Pages / $5 Tier",
				Title:               fmt.Sprintf("Downsize under-utilized cPanel plan on %s", s.SiteName),
				Reason:              fmt.Sprintf("%s pays ~$%s/mo on cPanel while using only %.2f GB disk and %.2f GB bandwidth. A starter hosting tier or Cloudflare Pages ($0/mo for static sites) saves over 65%%.", s.SiteName, s.ProjectedUSD.FloatString(2), storage, bw),
				Steps: []string{
					"If the site is static HTML/React, move hosting to Cloudflare Pages ($0/mo) and keep only email/DNS.",
					"If PHP/WordPress is required, downgrade to an entry shared plan ($4-$6/mo) or a compact VPS.",
				},
				PartnerURL:  cpanelURL,
				ActionLabel: "View Starter cPanel Plans",
			}, s.ProjectedUSD, target)
		}

		// 2e. High Cost-per-Visitor Unit-Economics Alert
		if visitors > 0 && proj >= 5.0 {
			cpv := proj / float64(visitors)
			if cpv > 0.10 {
				target := ratFromFloat(float64(visitors) * 0.02)
				if ratToFloat(target) < 5.0 {
					target = ratFromFloat(5.0)
				}
				if ratToFloat(target) < proj {
					addRec(savingsRecommendation{
						ID:                  "high-cpv-" + s.SiteID,
						Scope:               "site",
						SiteID:              s.SiteID,
						SiteName:            s.SiteName,
						Category:            "unit_economics",
						Impact:              "medium",
						CurrentPlatform:     provLabel,
						RecommendedPlatform: "Right-Sized / Scale-to-Zero",
						Title:               fmt.Sprintf("High cost per visitor ($%.2f/visitor) on %s", cpv, s.SiteName),
						Reason:              fmt.Sprintf("%s spends ~$%s/mo for %d monthly visitor(s) ($%.4f each). Healthy web apps typically stay under $0.02-$0.05/visitor.", s.SiteName, s.ProjectedUSD.FloatString(2), visitors, cpv),
						Steps: []string{
							"Check /app/trends to identify which single service (compute, DB, or load balancer) dominates baseline spend.",
							"Switch fixed-cost infrastructure to usage-based or smaller instance tiers until traffic grows.",
						},
					}, s.ProjectedUSD, target)
				}
			}
		}
	}

	sort.SliceStable(recs, func(i, j int) bool {
		return recs[i].savingsVal.Cmp(recs[j].savingsVal) > 0
	})

	totalMonthlySavings := new(big.Rat)
	for _, r := range recs {
		totalMonthlySavings.Add(totalMonthlySavings, r.savingsVal)
	}
	totalAnnualSavings := new(big.Rat).Mul(totalMonthlySavings, twelve)
	return recs, totalMonthlySavings, totalAnnualSavings
}

// buildPlatformMatrix compares estimated monthly cost across 5 hosting platforms for a given workload.
func buildPlatformMatrix(bwGB, storageGB, monthlyRequests float64) []platformEstimate {
	if bwGB < 0 {
		bwGB = 0
	}
	if storageGB < 0 {
		storageGB = 0
	}
	if monthlyRequests < 0 {
		monthlyRequests = 0
	}

	// Transparent, conservative baseline estimates (USD/month):
	// 1. Cloudflare Pages/Workers + R2: $0 free up to 100k req/day & 10GB R2; $5/mo paid plan + $0.015/GB R2 ($0 egress!)
	cf := 0.0
	cfTier := "Free Tier (Workers + R2)"
	if storageGB > 10 || monthlyRequests > 2000000 || bwGB > 100 {
		cf = 5.0
		cfTier = "Workers Paid ($5) + R2 ($0 egress)"
		if storageGB > 10 {
			cf += (storageGB - 10) * 0.015
		}
		if monthlyRequests > 10000000 {
			cf += ((monthlyRequests - 10000000) / 1000000.0) * 0.30
		}
	}

	// 2. Cloud VPS (Hetzner / DigitalOcean / Linode) + Cloudflare Proxy: $6/mo up to 20GB disk / 1TB bw, $12/mo mid, $24/mo heavy
	vps := 6.0
	vpsTier := "2 vCPU / 4 GB VPS ($6/mo)"
	if storageGB > 40 || bwGB > 1000 || monthlyRequests > 5000000 {
		vps = 12.0
		vpsTier = "4 vCPU / 8 GB VPS ($12/mo)"
	}
	if storageGB > 120 || bwGB > 5000 {
		vps = 24.0
		vpsTier = "8 vCPU / 16 GB VPS ($24/mo)"
	}

	// 3. cPanel Shared Hosting: $6/mo starter (<=10GB/100GB), $12/mo standard, $24/mo business
	cp := 6.0
	cpTier := "Starter Shared cPanel ($6/mo)"
	if storageGB > 10 || bwGB > 100 {
		cp = 12.0
		cpTier = "Standard Shared cPanel ($12/mo)"
	}
	if storageGB > 50 || bwGB > 500 {
		cp = 24.0
		cpTier = "Business Shared cPanel ($24/mo)"
	}

	// 4. Vercel: $0 Hobby (non-commercial, <=100GB), $20/mo Pro (1TB included + $0.15/GB overage)
	vc := 20.0
	vcTier := "Vercel Pro ($20/mo, 1 TB transfer)"
	if bwGB <= 50 && storageGB <= 1 && monthlyRequests <= 500000 {
		vc = 0.0
		vcTier = "Vercel Hobby ($0, personal/small)"
	} else if bwGB > 1000 {
		vc += (bwGB - 1000) * 0.15
	}

	// 5. AWS (EC2/Lightsail/ALB + S3 + Egress $0.09/GB after 100GB free):
	aws := 18.0 // typical small t3.small + EBS + IPv4
	awsTier := "EC2/EBS + Public IPv4 + Egress"
	if storageGB > 20 {
		aws += (storageGB - 20) * 0.08
	}
	if bwGB > 100 {
		aws += (bwGB - 100) * 0.09
	}
	if monthlyRequests > 3000000 {
		aws += 16.0 // ALB / NAT overhead at scale
		awsTier = "EC2 + ALB + EBS + Egress"
	}

	cfURL, cfPartner := resolveSafePartnerURL("PARTNER_CLOUDFLARE_URL", defaultPartnerCloudflareURL)
	vpsURL, vpsPartner := resolveSafePartnerURL("PARTNER_VPS_URL", defaultPartnerVPSURL)
	cpURL, cpPartner := resolveSafePartnerURL("PARTNER_CPANEL_URL", defaultPartnerCPanelURL)
	vcURL, vcPartner := resolveSafePartnerURL("PARTNER_VERCEL_URL", defaultPartnerVercelURL)
	awsURL, awsPartner := resolveSafePartnerURL("PARTNER_AWS_URL", defaultPartnerAWSURL)

	list := []platformEstimate{
		{Platform: "Cloudflare", TierLabel: cfTier, BestFor: "Zero egress fees, static sites, edge APIs & R2 storage", PartnerURL: cfURL, ActionLabel: "Compare Tier", IsPartner: cfPartner, estimatedVal: ratFromFloat(cf)},
		{Platform: "Cloud VPS", TierLabel: vpsTier, BestFor: "Full-stack Docker apps, predictable flat billing & high transfer", PartnerURL: vpsURL, ActionLabel: "View Linux VPS", IsPartner: vpsPartner, estimatedVal: ratFromFloat(vps)},
		{Platform: "cPanel Shared", TierLabel: cpTier, BestFor: "WordPress, PHP & bundled email + domains on a fixed plan", PartnerURL: cpURL, ActionLabel: "View cPanel Plans", IsPartner: cpPartner, estimatedVal: ratFromFloat(cp)},
		{Platform: "Vercel", TierLabel: vcTier, BestFor: "Next.js / React teams wanting zero-config git previews", PartnerURL: vcURL, ActionLabel: "Compare Tier", IsPartner: vcPartner, estimatedVal: ratFromFloat(vc)},
		{Platform: "AWS", TierLabel: awsTier, BestFor: "Enterprise compliance, private VPCs & specialized cloud services", PartnerURL: awsURL, ActionLabel: "Compare Tier", IsPartner: awsPartner, estimatedVal: ratFromFloat(aws)},
	}

	minIdx := 0
	for i := range list {
		list[i].MonthlyUSD = list[i].estimatedVal.FloatString(2)
		if list[i].estimatedVal.Cmp(list[minIdx].estimatedVal) < 0 {
			minIdx = i
		}
	}
	list[minIdx].Cheapest = true
	return list
}

// GET /api/savings — Auto cost-saving & cheaper-platform recommendations + 5-platform matrix (Ps6 #3).
func (s *Server) handleGetSavings(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysElapsed := nowUTC.Day()
	if daysElapsed < 1 {
		daysElapsed = 1
	}
	daysInMonth := int(nextMonth.Sub(monthStart).Hours() / 24)

	// 1. Load unallocated MTD spend + top services
	var unallocMTDStr string
	var unallocSvcCSV string
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT COALESCE(SUM(cost_usd), 0)::numeric(20,8)::text,
		       COALESCE(string_agg(DISTINCT service, '|'), '')
		FROM cloud_costs
		WHERE user_id = $1 AND site_id IS NULL AND usage_start >= $2 AND usage_start < $3
	`, userID, monthStart, nextMonth).Scan(&unallocMTDStr, &unallocSvcCSV)

	unallocMTD := ratFromStr(unallocMTDStr)
	unallocProj := projectMonthlyRat(unallocMTD, daysElapsed, daysInMonth)
	unallocServices := []string{}
	if strings.TrimSpace(unallocSvcCSV) != "" {
		unallocServices = strings.Split(unallocSvcCSV, "|")
	}

	// 2. Load per-site MTD spend, providers, usage rollups, and live visitors in one set-based SQL query
	rows, err := s.db.QueryContext(r.Context(), `
		WITH user_sites AS (
			SELECT id, name FROM sites WHERE user_id = $1
		),
		cloud_by_site AS (
			SELECT site_id,
			       COALESCE(SUM(cost_usd), 0)::numeric(20,8) AS mtd_usd,
			       COALESCE(string_agg(DISTINCT provider, ','), '') AS providers_csv,
			       COALESCE(string_agg(DISTINCT service, '|'), '') AS services_csv
			FROM cloud_costs
			WHERE user_id = $1 AND site_id IS NOT NULL AND usage_start >= $2 AND usage_start < $3
			GROUP BY site_id
		),
		usage_by_site AS (
			SELECT ur.site_id,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'bandwidth'), 0)::numeric(20,8) AS bw_gb,
			       COALESCE(AVG(ur.amount) FILTER (WHERE ur.event_type = 'storage_snapshot'), 0)::numeric(20,8) AS st_gb,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'api_call'), 0)::numeric(20,8) AS api_calls,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'page_view'), 0)::numeric(20,8) AS page_views
			FROM usage_rollups ur
			JOIN user_sites us ON us.id = ur.site_id
			WHERE ur.granularity = 'month' AND ur.bucket_start = $2
			GROUP BY ur.site_id
		),
		vis_by_site AS (
			SELECT v.site_id,
			       COUNT(DISTINCT v.visitor_hash)::bigint AS mau,
			       COALESCE(SUM(v.hits), 0)::bigint AS hits
			FROM site_visitors v
			JOIN user_sites us ON us.id = v.site_id
			WHERE v.day_utc >= $4::date AND v.day_utc < $5::date
			GROUP BY v.site_id
		)
		SELECT us.id,
		       us.name,
		       COALESCE(cs.providers_csv, ''),
		       COALESCE(cs.services_csv, ''),
		       COALESCE(cs.mtd_usd, 0)::numeric(20,8)::text,
		       COALESCE(ub.bw_gb, 0)::numeric(20,8)::text,
		       COALESCE(ub.st_gb, 0)::numeric(20,8)::text,
		       COALESCE(ub.api_calls, 0)::numeric(20,8)::text,
		       COALESCE(ub.page_views, 0)::numeric(20,8)::text,
		       COALESCE(vb.mau, 0),
		       COALESCE(vb.hits, 0)
		FROM user_sites us
		LEFT JOIN cloud_by_site cs ON cs.site_id = us.id
		LEFT JOIN usage_by_site ub ON ub.site_id = us.id
		LEFT JOIN vis_by_site vb ON vb.site_id = us.id
		ORDER BY COALESCE(cs.mtd_usd, 0) DESC, us.name ASC
	`, userID, monthStart, nextMonth, monthStart.Format("2006-01-02"), nextMonth.Format("2006-01-02"))
	if err != nil {
		log.Printf("savings query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Failed to compute savings recommendations")
		return
	}
	defer rows.Close()

	siteInputs := make([]savingsSiteInput, 0)
	totalMTD := new(big.Rat).Set(unallocMTD)
	totalProj := new(big.Rat).Set(unallocProj)
	var totalBW, totalStorage, totalReqs float64

	for rows.Next() {
		var id, name, provCSV, svcCSV, mtdStr, bwStr, stStr, apiStr, pvStr string
		var mau, hits int64
		if err := rows.Scan(&id, &name, &provCSV, &svcCSV, &mtdStr, &bwStr, &stStr, &apiStr, &pvStr, &mau, &hits); err != nil {
			writeError(w, http.StatusInternalServerError, "Failed to scan savings row")
			return
		}
		mtdRat := ratFromStr(mtdStr)
		projRat := projectMonthlyRat(mtdRat, daysElapsed, daysInMonth)
		totalMTD.Add(totalMTD, mtdRat)
		totalProj.Add(totalProj, projRat)

		bwRat := ratFromStr(bwStr)
		stRat := ratFromStr(stStr)
		apiRat := ratFromStr(apiStr)
		pvRat := ratFromStr(pvStr)
		totalBW += ratToFloat(bwRat)
		totalStorage += ratToFloat(stRat)
		totalReqs += ratToFloat(apiRat) + ratToFloat(pvRat) + float64(hits)

		provs := []string{}
		if strings.TrimSpace(provCSV) != "" {
			provs = strings.Split(provCSV, ",")
		}
		svcs := []string{}
		if strings.TrimSpace(svcCSV) != "" {
			svcs = strings.Split(svcCSV, "|")
		}
		siteInputs = append(siteInputs, savingsSiteInput{
			SiteID:         id,
			SiteName:       name,
			Providers:      provs,
			Services:       svcs,
			MTDCostUSD:     mtdRat,
			ProjectedUSD:   projRat,
			BandwidthGB:    bwRat,
			StorageGB:      stRat,
			APICalls:       apiRat,
			PageViews:      pvRat,
			MonthlyVisitor: mau,
			MonthlyHits:    hits,
		})
	}

	recs, totalMonthlySav, totalAnnualSav := evaluateSavingsRecommendations(unallocProj, unallocServices, siteInputs)
	matrix := buildPlatformMatrix(totalBW, totalStorage, totalReqs)

	writeJSON(w, http.StatusOK, map[string]any{
		"period":       monthStart.Format("2006-01"),
		"days_elapsed": daysElapsed,
		"days_in_month": daysInMonth,
		"summary": map[string]any{
			"mtd_cloud_cost_usd":        totalMTD.FloatString(2),
			"projected_monthly_usd":     totalProj.FloatString(2),
			"estimated_monthly_savings": totalMonthlySav.FloatString(2),
			"estimated_annual_savings":  totalAnnualSav.FloatString(2),
			"recommendation_count":      len(recs),
		},
		"workload_inputs": map[string]any{
			"bandwidth_gb":     fmt.Sprintf("%.2f", totalBW),
			"storage_gb":       fmt.Sprintf("%.2f", totalStorage),
			"monthly_requests": int64(totalReqs),
		},
		"recommendations": recs,
		"platform_matrix": matrix,
	})
}
