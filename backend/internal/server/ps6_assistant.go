package server

import (
	"encoding/json"
	"fmt"
	"log"
	"math/big"
	"net/http"
	"strings"
	"time"
)

type assistantHighlight struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type assistantLink struct {
	Label string `json:"label"`
	To    string `json:"to"`
}

type assistantReply struct {
	Answer     string               `json:"answer"`
	Highlights []assistantHighlight `json:"highlights"`
	QuickLinks []assistantLink      `json:"quick_links"`
	FollowUps  []string             `json:"follow_ups"`
}

type assistantSnapshot struct {
	Period           string
	DaysElapsed      int
	DaysInMonth      int
	TotalMTD         *big.Rat
	AllocatedMTD     *big.Rat
	UnallocatedMTD   *big.Rat
	ProjectedMonthly *big.Rat
	TopSiteName      string
	TopSiteCost      string
	TopService       string
	TopServiceCost   string
	UnallocServices  []string
	SiteCount        int
	IntegrationCount int
	ActiveProviders  []string
	TrendDir         string
	TrendDeltaPct    string
	PeakDayUSD       string
	PeakDateUTC      string
	ActiveNow        int64
	TodayUnique      int64
	MonthUnique      int64
	MonthHits        int64
	AvgCostPerVis    string
	UnackedAlerts    int64
	CrossCheckRules  int64
	Recs             []savingsRecommendation
	MonthlySavings   *big.Rat
	AnnualSavings    *big.Rat
	CheapestPlatform platformEstimate
	Waste            wasteReport
	UptimeTotal      int
	UptimeUp         int
	UptimeDown       int
	DownSiteNames    []string
}

func answerAssistantQuestion(question string, snap assistantSnapshot) assistantReply {
	q := strings.ToLower(strings.TrimSpace(question))

	hasAny := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(q, w) {
				return true
			}
		}
		return false
	}

	// 0a. Ps-8 Website Uptime / Outage / SSL intent
	if hasAny("down", "uptime", "outage", "offline", "502", "unreachable", "ssl", "certificate") && !hasAny("downsize", "downgrade", "dropping", "drop") {
		if snap.UptimeTotal == 0 {
			return assistantReply{
				Answer: "You have 0 website uptime monitors configured right now. Add your domain under Uptime & SSL to get instant DOWN & RECOVERED alerts (with 2-check confirmation) plus SSL certificate expiry warnings.",
				Highlights: []assistantHighlight{
					{Label: "Monitors", Value: "0 configured"},
				},
				QuickLinks: []assistantLink{
					{Label: "Add Website Monitor", To: "/app/uptime"},
				},
				FollowUps: []string{
					"What am I paying for that I don't need?",
					"Give me a monthly summary",
				},
			}
		}
		ans := fmt.Sprintf("All %d monitored website(s) are currently UP and responding normally.", snap.UptimeUp)
		if snap.UptimeDown > 0 {
			ans = fmt.Sprintf("Alert: %d of %d monitored website(s) are currently DOWN (%s).", snap.UptimeDown, snap.UptimeTotal, strings.Join(snap.DownSiteNames, ", "))
		}
		return assistantReply{
			Answer: ans,
			Highlights: []assistantHighlight{
				{Label: "Sites UP", Value: fmt.Sprintf("%d", snap.UptimeUp)},
				{Label: "Sites DOWN", Value: fmt.Sprintf("%d", snap.UptimeDown)},
			},
			QuickLinks: []assistantLink{
				{Label: "Open Uptime & SSL", To: "/app/uptime"},
				{Label: "Proactive Alert Channels", To: "/app/ranking"},
			},
			FollowUps: []string{
				"Give me a monthly summary",
				"How many visitors are active right now?",
			},
		}
	}

	// 0. Ps-7 Unused / Unneeded Cost Detector intent
	if hasAny("not needed", "unneeded", "unused", "leaking", "leak", "wasting", "waste", "idle", "don't need", "dont need", "paying for nothing") {
		if snap.Waste.TotalFindings == 0 {
			return assistantReply{
				Answer: fmt.Sprintf(
					"Good news — the Unused Cost Detector scanned your %s cloud lines and found 0 unneeded idle services, flat-line zero-traffic charges, or duplicate stacks right now.",
					snap.Period,
				),
				Highlights: []assistantHighlight{
					{Label: "Unneeded Charges", Value: "0 found"},
					{Label: "Projected / mo", Value: "$" + snap.ProjectedMonthly.FloatString(2)},
				},
				QuickLinks: []assistantLink{
					{Label: "Open Savings & Waste Scan", To: "/app/savings"},
				},
				FollowUps: []string{
					"How can I save money?",
					"What is in Unallocated?",
					"Give me a monthly summary",
				},
			}
		}

		lines := []string{
			fmt.Sprintf(
				"I detected %d unneeded/idle charge(s) leaking roughly $%s/mo ($%s/yr).",
				snap.Waste.TotalFindings, snap.Waste.WastedMonthlyUSD, snap.Waste.WastedAnnualUSD,
			),
		}
		if len(snap.Waste.Findings) > 0 {
			top := snap.Waste.Findings[0]
			lines = append(lines, fmt.Sprintf("Top leak: %s on %s (%s) — ~$%s/mo. %s", top.Title, top.SiteName, top.Provider, top.WastedMonthlyUSD, top.Reason))
		}
		if snap.Waste.LockedCount > 0 {
			lines = append(lines, fmt.Sprintf("Plus %d additional unneeded charge(s) are locked on the Free plan — upgrade to Pro ($9/mo) to reveal every service name and teardown checklist.", snap.Waste.LockedCount))
		} else if len(snap.Waste.Findings) > 1 {
			next := snap.Waste.Findings[1]
			lines = append(lines, fmt.Sprintf("Next leak: %s (~$%s/mo).", next.Title, next.WastedMonthlyUSD))
		}

		links := []assistantLink{{Label: "Inspect Unneeded Charges", To: "/app/savings"}}
		if snap.Waste.LockedCount > 0 {
			links = append(links, assistantLink{Label: "Unlock All on Pro", To: "/app/billing"})
		}

		return assistantReply{
			Answer: strings.Join(lines, "\n\n"),
			Highlights: []assistantHighlight{
				{Label: "Leaks Found", Value: fmt.Sprintf("%d", snap.Waste.TotalFindings)},
				{Label: "Est. Monthly Waste", Value: "$" + snap.Waste.WastedMonthlyUSD + "/mo"},
				{Label: "Est. Annual Waste", Value: "$" + snap.Waste.WastedAnnualUSD + "/yr"},
			},
			QuickLinks: links,
			FollowUps: []string{
				"How can I save money?",
				"What is in Unallocated?",
				"Is my spend rising or dropping?",
			},
		}
	}

	// 1. Cheaper platform / Cost-saving intent
	if hasAny("save", "saving", "cheaper", "cheap", "reduce", "cut", "switch", "vercel", "cloudflare", "vps", "cpanel", "optimize") && !hasAny("connect", "link", "setup", "how to add") {
		if len(snap.Recs) == 0 {
			return assistantReply{
				Answer: fmt.Sprintf(
					"Your current %s ledger looks lean — projected spend is $%s/mo with no high-waste flags triggered right now. Based on your workload, %s (%s at ~$%s/mo) currently benchmarks as the lowest-cost hosting tier.",
					snap.Period, snap.ProjectedMonthly.FloatString(2), snap.CheapestPlatform.Platform, snap.CheapestPlatform.TierLabel, snap.CheapestPlatform.MonthlyUSD,
				),
				Highlights: []assistantHighlight{
					{Label: "Projected / mo", Value: "$" + snap.ProjectedMonthly.FloatString(2)},
					{Label: "Cheapest Tier", Value: snap.CheapestPlatform.Platform + " ($" + snap.CheapestPlatform.MonthlyUSD + "/mo)"},
				},
				QuickLinks: []assistantLink{
					{Label: "Open 5-Platform Calculator", To: "/app/savings"},
				},
				FollowUps: []string{
					"What is in Unallocated?",
					"Is my spend rising or dropping?",
					"Give me a monthly summary",
				},
			}
		}

		top := snap.Recs[0]
		lines := []string{
			fmt.Sprintf("I found %d cost-saving opportunity(s) worth roughly $%s/mo ($%s/yr).", len(snap.Recs), snap.MonthlySavings.FloatString(2), snap.AnnualSavings.FloatString(2)),
			fmt.Sprintf("Top move: %s (%s -> %s), saving ~$%s/mo. %s", top.Title, top.CurrentPlatform, top.RecommendedPlatform, top.MonthlySavingsUSD, top.Reason),
		}
		if len(snap.Recs) > 1 {
			lines = append(lines, fmt.Sprintf("Next: %s (~$%s/mo savings).", snap.Recs[1].Title, snap.Recs[1].MonthlySavingsUSD))
		}
		return assistantReply{
			Answer: strings.Join(lines, "\n\n"),
			Highlights: []assistantHighlight{
				{Label: "Est. Monthly Savings", Value: "$" + snap.MonthlySavings.FloatString(2) + "/mo"},
				{Label: "Est. Annual Savings", Value: "$" + snap.AnnualSavings.FloatString(2) + "/yr"},
				{Label: "Cheapest Benchmark", Value: snap.CheapestPlatform.Platform + " ($" + snap.CheapestPlatform.MonthlyUSD + ")"},
			},
			QuickLinks: []assistantLink{
				{Label: "Review Savings Tips", To: "/app/savings"},
				{Label: "Inspect Cost Trends", To: "/app/trends"},
			},
			FollowUps: []string{
				"What is in Unallocated?",
				"Which service costs the most?",
				"How many visitors are active right now?",
			},
		}
	}

	// 2. Live Visitors / Cost-per-Visitor intent
	if hasAny("visitor", "active now", "traffic", "people", "users on my site", "pulse", "dau", "mau", "cost per visitor") {
		var ans string
		if snap.MonthUnique == 0 {
			ans = fmt.Sprintf(
				"You currently have 0 active visitors recorded in %s. Copy your 1-line pulse.js script from Live Visitors (or click Send Test Visit) to start tracking real-time active users and Cost per Visitor.",
				snap.Period,
			)
		} else {
			ans = fmt.Sprintf(
				"You have %d visitor(s) active right now (last 5 min), %d unique visitor(s) today, and %d unique visitor(s) this month (%d total hits). Across your allocated cloud spend, your average Cost per Visitor is $%s.",
				snap.ActiveNow, snap.TodayUnique, snap.MonthUnique, snap.MonthHits, snap.AvgCostPerVis,
			)
		}
		return assistantReply{
			Answer: ans,
			Highlights: []assistantHighlight{
				{Label: "Active Now (5m)", Value: fmt.Sprintf("%d", snap.ActiveNow)},
				{Label: "Month Unique (MAU)", Value: fmt.Sprintf("%d", snap.MonthUnique)},
				{Label: "Avg Cost / Visitor", Value: "$" + snap.AvgCostPerVis},
			},
			QuickLinks: []assistantLink{
				{Label: "Open Live Visitors", To: "/app/visitors"},
				{Label: "View Visitor Trends", To: "/app/trends"},
			},
			FollowUps: []string{
				"How can I save money?",
				"Give me a monthly summary",
				"Is my spend rising or dropping?",
			},
		}
	}

	// 3. Unallocated / Untagged Spend intent
	if hasAny("unallocated", "untagged", "orphan", "missing tag", "unknown spend") {
		svcText := "none recorded"
		if len(snap.UnallocServices) > 0 {
			n := len(snap.UnallocServices)
			if n > 4 {
				n = 4
			}
			svcText = strings.Join(snap.UnallocServices[:n], ", ")
		}
		ans := fmt.Sprintf(
			"Unallocated (untagged) spend for %s is $%s USD out of $%s total. Services currently landing in Unallocated: %s. Map your cloud allocation tag under Sites & Tags or terminate idle untagged resources to drive this toward $0.00.",
			snap.Period, snap.UnallocatedMTD.FloatString(2), snap.TotalMTD.FloatString(2), svcText,
		)
		return assistantReply{
			Answer: ans,
			Highlights: []assistantHighlight{
				{Label: "Unallocated MTD", Value: "$" + snap.UnallocatedMTD.FloatString(2)},
				{Label: "Allocated MTD", Value: "$" + snap.AllocatedMTD.FloatString(2)},
			},
			QuickLinks: []assistantLink{
				{Label: "Inspect Overview", To: "/app"},
				{Label: "Manage Sites & Tags", To: "/app/sites"},
			},
			FollowUps: []string{
				"How can I save money?",
				"Which service costs the most?",
				"Any alerts or mismatches?",
			},
		}
	}

	// 4. Rising / Dropping Trend / Spike / Top Driver intent
	if hasAny("spike", "rising", "dropping", "trend", "graph", "chart", "highest", "most expensive", "top service", "driver", "why") {
		topSvcLine := "No service charges have been imported in the last 30 days yet."
		if snap.TopService != "" {
			topSvcLine = fmt.Sprintf("Your #1 cost driver is %s ($%s MTD).", snap.TopService, snap.TopServiceCost)
		}
		peakLine := ""
		if snap.PeakDateUTC != "" && snap.PeakDayUSD != "0.0000" {
			peakLine = fmt.Sprintf(" Your highest single billing day in the last 30 days was %s at $%s.", snap.PeakDateUTC, snap.PeakDayUSD)
		}
		return assistantReply{
			Answer: fmt.Sprintf(
				"Over the last 30 days your daily spend trend is %s (%s%% vs. the prior half-window). %s%s",
				snap.TrendDir, snap.TrendDeltaPct, topSvcLine, peakLine,
			),
			Highlights: []assistantHighlight{
				{Label: "30d Trend", Value: strings.ToUpper(snap.TrendDir) + " (" + snap.TrendDeltaPct + "%)"},
				{Label: "Peak Day", Value: "$" + snap.PeakDayUSD + " (" + snap.PeakDateUTC + ")"},
				{Label: "Top Service", Value: snap.TopService},
			},
			QuickLinks: []assistantLink{
				{Label: "Open Trends & Graphs", To: "/app/trends"},
				{Label: "Open Daily Ledger", To: "/app/ledger"},
			},
			FollowUps: []string{
				"How can I cut costs?",
				"What is in Unallocated?",
				"Give me a monthly summary",
			},
		}
	}

	// 5. Cross-Check / Mismatches / Budget Alerts intent
	if hasAny("mismatch", "cross-check", "crosscheck", "drift", "alert", "budget", "webhook", "warning") {
		return assistantReply{
			Answer: fmt.Sprintf(
				"You currently have %d unacknowledged budget alert(s) and %d custom Cross-Check rule(s) configured. Open Cross-Check to compare provider billing lines against your metered app events, or Ranking & Alerts to review and acknowledge provider webhooks.",
				snap.UnackedAlerts, snap.CrossCheckRules,
			),
			Highlights: []assistantHighlight{
				{Label: "Open Budget Alerts", Value: fmt.Sprintf("%d", snap.UnackedAlerts)},
				{Label: "Cross-Check Rules", Value: fmt.Sprintf("%d", snap.CrossCheckRules)},
			},
			QuickLinks: []assistantLink{
				{Label: "Open Cross-Check", To: "/app/crosscheck"},
				{Label: "Open Ranking & Alerts", To: "/app/ranking"},
			},
			FollowUps: []string{
				"Give me a monthly summary",
				"How can I save money?",
				"Is my spend rising or dropping?",
			},
		}
	}

	// 6. Setup / Connect Provider intent
	if hasAny("connect", "link", "setup", "how to", "integrate", "api key", "token") {
		provList := "none connected yet"
		if len(snap.ActiveProviders) > 0 {
			provList = strings.Join(snap.ActiveProviders, ", ")
		}
		return assistantReply{
			Answer: fmt.Sprintf(
				"You currently have %d active cloud/hosting connection(s) (%s) and %d registered site(s). Open Cloud Connections for step-by-step read-only linking instructions for AWS, cPanel, Vercel, Cloudflare, GCP, and Azure (raw tokens stay strictly in .env per Rule 7).",
				snap.IntegrationCount, provList, snap.SiteCount,
			),
			Highlights: []assistantHighlight{
				{Label: "Connected Clouds", Value: fmt.Sprintf("%d", snap.IntegrationCount)},
				{Label: "Registered Sites", Value: fmt.Sprintf("%d", snap.SiteCount)},
			},
			QuickLinks: []assistantLink{
				{Label: "Open Cloud Connections", To: "/app/integrations"},
				{Label: "Manage Site API Keys", To: "/app/keys"},
			},
			FollowUps: []string{
				"Give me a monthly summary",
				"How many visitors are active right now?",
			},
		}
	}

	// 7. Default: Full Executive Monthly Summary
	topSitePart := "No site-allocated spend yet."
	if snap.TopSiteName != "" {
		topSitePart = fmt.Sprintf("Top site: %s ($%s MTD).", snap.TopSiteName, snap.TopSiteCost)
	}
	topSvcPart := ""
	if snap.TopService != "" {
		topSvcPart = fmt.Sprintf(" Top service: %s ($%s).", snap.TopService, snap.TopServiceCost)
	}
	savPart := ""
	if len(snap.Recs) > 0 {
		savPart = fmt.Sprintf(" You also have %d cost-saving suggestion(s) worth ~$%s/mo.", len(snap.Recs), snap.MonthlySavings.FloatString(2))
	}
	return assistantReply{
		Answer: fmt.Sprintf(
			"%s Ledger Summary (Day %d of %d): Total cloud spend is $%s USD ($%s allocated, $%s unallocated), projecting ~$%s/mo with a %s (%s%%) 30-day trend. %s%s Live visitors: %d active now, %d unique this month.%s",
			snap.Period, snap.DaysElapsed, snap.DaysInMonth,
			snap.TotalMTD.FloatString(2), snap.AllocatedMTD.FloatString(2), snap.UnallocatedMTD.FloatString(2),
			snap.ProjectedMonthly.FloatString(2), snap.TrendDir, snap.TrendDeltaPct,
			topSitePart, topSvcPart, snap.ActiveNow, snap.MonthUnique, savPart,
		),
		Highlights: []assistantHighlight{
			{Label: "MTD Total", Value: "$" + snap.TotalMTD.FloatString(2)},
			{Label: "Projected / mo", Value: "$" + snap.ProjectedMonthly.FloatString(2)},
			{Label: "Est. Savings", Value: "$" + snap.MonthlySavings.FloatString(2) + "/mo"},
			{Label: "Active Visitors", Value: fmt.Sprintf("%d now", snap.ActiveNow)},
		},
		QuickLinks: []assistantLink{
			{Label: "View Trends", To: "/app/trends"},
			{Label: "Savings Tips", To: "/app/savings"},
			{Label: "Live Visitors", To: "/app/visitors"},
		},
		FollowUps: []string{
			"How can I save money?",
			"Why is my spend rising or dropping?",
			"What is in Unallocated?",
			"How many visitors are active right now?",
		},
	}
}

// POST /api/assistant/ask — Answers natural-language cost, visitor, trend, and savings questions
// directly from the authenticated user's real PostgreSQL ledger (Ps6 #5: $0 local engine, zero external phone-home).
func (s *Server) handleAssistantAsk(w http.ResponseWriter, r *http.Request) {
	userID := currentUserID(r)
	if !s.checkRateLimit("asst:"+userID, 30, 1*time.Minute) {
		writeError(w, http.StatusTooManyRequests, "Assistant rate limit reached. Please wait a minute and try again.")
		return
	}

	var req struct {
		Question string `json:"question"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid JSON payload")
		return
	}
	q := strings.TrimSpace(req.Question)
	if q == "" {
		writeError(w, http.StatusBadRequest, "Enter a question about your costs, sites, trends, or visitors")
		return
	}
	if len([]rune(q)) > 400 {
		q = string([]rune(q)[:400])
	}

	nowUTC := time.Now().UTC()
	monthStart := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC)
	nextMonth := monthStart.AddDate(0, 1, 0)
	daysElapsed := nowUTC.Day()
	if daysElapsed < 1 {
		daysElapsed = 1
	}
	daysInMonth := int(nextMonth.Sub(monthStart).Hours() / 24)

	snap := assistantSnapshot{
		Period:      monthStart.Format("2006-01"),
		DaysElapsed: daysElapsed,
		DaysInMonth: daysInMonth,
	}

	// 1. Core MTD totals, counts, and alerts
	var totalStr, allocStr, unallocStr, unallocSvcCSV, provCSV string
	err := s.db.QueryRowContext(r.Context(), `
		SELECT
			COALESCE((SELECT SUM(cost_usd) FROM cloud_costs WHERE user_id = $1 AND usage_start >= $2 AND usage_start < $3), 0)::numeric(20,8)::text,
			COALESCE((SELECT SUM(cost_usd) FROM cloud_costs WHERE user_id = $1 AND site_id IS NOT NULL AND usage_start >= $2 AND usage_start < $3), 0)::numeric(20,8)::text,
			COALESCE((SELECT SUM(cost_usd) FROM cloud_costs WHERE user_id = $1 AND site_id IS NULL AND usage_start >= $2 AND usage_start < $3), 0)::numeric(20,8)::text,
			COALESCE((SELECT string_agg(DISTINCT service, '|') FROM cloud_costs WHERE user_id = $1 AND site_id IS NULL AND usage_start >= $2 AND usage_start < $3), ''),
			(SELECT COUNT(*) FROM sites WHERE user_id = $1),
			(SELECT COUNT(*) FROM integrations WHERE user_id = $1 AND status = 'active'),
			COALESCE((SELECT string_agg(DISTINCT provider, ',') FROM integrations WHERE user_id = $1 AND status = 'active'), ''),
			(SELECT COUNT(*) FROM budget_alerts WHERE user_id = $1 AND acknowledged_at IS NULL),
			(SELECT COUNT(*) FROM crosscheck_rules WHERE user_id = $1)
	`, userID, monthStart, nextMonth).Scan(
		&totalStr, &allocStr, &unallocStr, &unallocSvcCSV,
		&snap.SiteCount, &snap.IntegrationCount, &provCSV,
		&snap.UnackedAlerts, &snap.CrossCheckRules,
	)
	if err != nil {
		log.Printf("assistant snapshot query error: %v", err)
		writeError(w, http.StatusInternalServerError, "Unable to read ledger right now")
		return
	}

	snap.TotalMTD = ratFromStr(totalStr)
	snap.AllocatedMTD = ratFromStr(allocStr)
	snap.UnallocatedMTD = ratFromStr(unallocStr)
	snap.ProjectedMonthly = projectMonthlyRat(snap.TotalMTD, daysElapsed, daysInMonth)
	if strings.TrimSpace(unallocSvcCSV) != "" {
		snap.UnallocServices = strings.Split(unallocSvcCSV, "|")
	}
	if strings.TrimSpace(provCSV) != "" {
		snap.ActiveProviders = strings.Split(provCSV, ",")
	}

	// 2. Top site & top service MTD
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT s.name, COALESCE(SUM(c.cost_usd), 0)::numeric(20,2)::text
		FROM sites s
		JOIN cloud_costs c ON c.site_id = s.id
		WHERE s.user_id = $1 AND c.usage_start >= $2 AND c.usage_start < $3
		GROUP BY s.id, s.name
		ORDER BY SUM(c.cost_usd) DESC
		LIMIT 1
	`, userID, monthStart, nextMonth).Scan(&snap.TopSiteName, &snap.TopSiteCost)

	_ = s.db.QueryRowContext(r.Context(), `
		SELECT service, COALESCE(SUM(cost_usd), 0)::numeric(20,2)::text
		FROM cloud_costs
		WHERE user_id = $1 AND usage_start >= $2 AND usage_start < $3
		GROUP BY service
		ORDER BY SUM(cost_usd) DESC
		LIMIT 1
	`, userID, monthStart, nextMonth).Scan(&snap.TopService, &snap.TopServiceCost)

	// 3. 30-day trend direction & peak day
	endDay := time.Date(nowUTC.Year(), nowUTC.Month(), nowUTC.Day(), 0, 0, 0, 0, time.UTC)
	start30 := endDay.AddDate(0, 0, -29)
	mid15 := endDay.AddDate(0, 0, -14)
	var first15Str, last15Str string
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT
			COALESCE(SUM(cost_usd) FILTER (WHERE usage_start >= $2 AND usage_start < $3), 0)::numeric(20,8)::text,
			COALESCE(SUM(cost_usd) FILTER (WHERE usage_start >= $3 AND usage_start < $4), 0)::numeric(20,8)::text
		FROM cloud_costs
		WHERE user_id = $1 AND usage_start >= $2 AND usage_start < $4
	`, userID, start30, mid15, endDay.AddDate(0, 0, 1)).Scan(&first15Str, &last15Str)
	snap.TrendDir, _, snap.TrendDeltaPct = computeTrendDeltaPct(ratFromStr(last15Str), ratFromStr(first15Str))

	_ = s.db.QueryRowContext(r.Context(), `
		SELECT to_char((usage_start AT TIME ZONE 'UTC')::date, 'YYYY-MM-DD'),
		       COALESCE(SUM(cost_usd), 0)::numeric(20,4)::text
		FROM cloud_costs
		WHERE user_id = $1 AND usage_start >= $2 AND usage_start < $3
		GROUP BY 1
		ORDER BY SUM(cost_usd) DESC
		LIMIT 1
	`, userID, start30, endDay.AddDate(0, 0, 1)).Scan(&snap.PeakDateUTC, &snap.PeakDayUSD)
	if snap.PeakDayUSD == "" {
		snap.PeakDayUSD = "0.0000"
	}

	// 4. Live visitor totals (pulse.js)
	_ = s.db.QueryRowContext(r.Context(), `
		SELECT
			COUNT(*) FILTER (WHERE v.last_seen_at >= now() - interval '5 minutes')::bigint,
			COUNT(*) FILTER (WHERE v.day_utc = $2::date)::bigint,
			COUNT(DISTINCT v.visitor_hash) FILTER (WHERE v.day_utc >= $3::date AND v.day_utc < $4::date)::bigint,
			COALESCE(SUM(v.hits) FILTER (WHERE v.day_utc >= $3::date AND v.day_utc < $4::date), 0)::bigint
		FROM site_visitors v
		JOIN sites s ON s.id = v.site_id
		WHERE s.user_id = $1 AND v.day_utc >= $3::date - 1
	`, userID, nowUTC.Format("2006-01-02"), monthStart.Format("2006-01-02"), nextMonth.Format("2006-01-02")).Scan(
		&snap.ActiveNow, &snap.TodayUnique, &snap.MonthUnique, &snap.MonthHits,
	)
	if snap.MonthUnique > 0 {
		snap.AvgCostPerVis = new(big.Rat).Quo(snap.AllocatedMTD, big.NewRat(snap.MonthUnique, 1)).FloatString(4)
	} else {
		snap.AvgCostPerVis = "0.0000"
	}

	// 5. Evaluate live savings recommendations + cheapest platform
	siteInputs := make([]savingsSiteInput, 0)
	var totalBW, totalSt, totalReqs float64
	sRows, err := s.db.QueryContext(r.Context(), `
		WITH us AS (SELECT id, name FROM sites WHERE user_id = $1),
		cs AS (
			SELECT site_id, COALESCE(SUM(cost_usd), 0)::numeric(20,8) AS mtd,
			       COALESCE(string_agg(DISTINCT provider, ','), '') AS provs
			FROM cloud_costs
			WHERE user_id = $1 AND site_id IS NOT NULL AND usage_start >= $2 AND usage_start < $3
			GROUP BY site_id
		),
		ub AS (
			SELECT ur.site_id,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'bandwidth'), 0)::numeric(20,8) AS bw,
			       COALESCE(AVG(ur.amount) FILTER (WHERE ur.event_type = 'storage_snapshot'), 0)::numeric(20,8) AS st,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'api_call'), 0)::numeric(20,8) AS api,
			       COALESCE(SUM(ur.amount) FILTER (WHERE ur.event_type = 'page_view'), 0)::numeric(20,8) AS pv
			FROM usage_rollups ur JOIN us ON us.id = ur.site_id
			WHERE ur.granularity = 'month' AND ur.bucket_start = $2
			GROUP BY ur.site_id
		),
		vb AS (
			SELECT v.site_id, COUNT(DISTINCT v.visitor_hash)::bigint AS mau, COALESCE(SUM(v.hits), 0)::bigint AS hits
			FROM site_visitors v JOIN us ON us.id = v.site_id
			WHERE v.day_utc >= $4::date AND v.day_utc < $5::date
			GROUP BY v.site_id
		)
		SELECT us.id, us.name, COALESCE(cs.provs, ''), COALESCE(cs.mtd, 0)::numeric(20,8)::text,
		       COALESCE(ub.bw, 0)::numeric(20,8)::text, COALESCE(ub.st, 0)::numeric(20,8)::text,
		       COALESCE(ub.api, 0)::numeric(20,8)::text, COALESCE(ub.pv, 0)::numeric(20,8)::text,
		       COALESCE(vb.mau, 0), COALESCE(vb.hits, 0)
		FROM us
		LEFT JOIN cs ON cs.site_id = us.id
		LEFT JOIN ub ON ub.site_id = us.id
		LEFT JOIN vb ON vb.site_id = us.id
	`, userID, monthStart, nextMonth, monthStart.Format("2006-01-02"), nextMonth.Format("2006-01-02"))
	if err == nil {
		defer sRows.Close()
		for sRows.Next() {
			var id, name, provs, mtdStr, bwStr, stStr, apiStr, pvStr string
			var mau, hits int64
			if sRows.Scan(&id, &name, &provs, &mtdStr, &bwStr, &stStr, &apiStr, &pvStr, &mau, &hits) == nil {
				mtdR := ratFromStr(mtdStr)
				bwR := ratFromStr(bwStr)
				stR := ratFromStr(stStr)
				apiR := ratFromStr(apiStr)
				pvR := ratFromStr(pvStr)
				totalBW += ratToFloat(bwR)
				totalSt += ratToFloat(stR)
				totalReqs += ratToFloat(apiR) + ratToFloat(pvR) + float64(hits)
				pList := []string{}
				if strings.TrimSpace(provs) != "" {
					pList = strings.Split(provs, ",")
				}
				siteInputs = append(siteInputs, savingsSiteInput{
					SiteID:         id,
					SiteName:       name,
					Providers:      pList,
					MTDCostUSD:     mtdR,
					ProjectedUSD:   projectMonthlyRat(mtdR, daysElapsed, daysInMonth),
					BandwidthGB:    bwR,
					StorageGB:      stR,
					APICalls:       apiR,
					PageViews:      pvR,
					MonthlyVisitor: mau,
					MonthlyHits:    hits,
				})
			}
		}
	}

	unallocProj := projectMonthlyRat(snap.UnallocatedMTD, daysElapsed, daysInMonth)
	snap.Recs, snap.MonthlySavings, snap.AnnualSavings = evaluateSavingsRecommendations(unallocProj, snap.UnallocServices, siteInputs)
	matrix := buildPlatformMatrix(totalBW, totalSt, totalReqs)
	for _, m := range matrix {
		if m.Cheapest {
			snap.CheapestPlatform = m
			break
		}
	}

	_, _, planLim := s.getUserPlanLimits(r.Context(), userID)
	if wRep, wErr := s.computeWasteReport(r.Context(), userID, planLim.WasteDetectorFull); wErr == nil {
		snap.Waste = wRep
	}

	s.ensureUptimeCacheLoaded(r.Context())
	s.uptimeMu.Lock()
	for _, m := range s.uptimeCache {
		if m.UserID == userID && m.Enabled {
			snap.UptimeTotal++
			if m.Status == "down" {
				snap.UptimeDown++
				snap.DownSiteNames = append(snap.DownSiteNames, m.Name)
			} else if m.Status == "up" {
				snap.UptimeUp++
			}
		}
	}
	s.uptimeMu.Unlock()

	reply := answerAssistantQuestion(q, snap)
	writeJSON(w, http.StatusOK, reply)
}
