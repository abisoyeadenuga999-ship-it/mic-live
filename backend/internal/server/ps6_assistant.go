package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"os"
	"strings"
	"time"
)

const (
	defaultGeminiInteractionsURL = "https://generativelanguage.googleapis.com/v1beta/interactions"
	defaultGeminiModel           = "gemini-helium"
	freeDailyAIQuota             = 8
	paidDailyAIQuota             = 100
)

// geminiHTTPTransport allows deterministic in-memory unit testing in sandboxes without opening TCP sockets.
var geminiHTTPTransport http.RoundTripper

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
	Mode       string               `json:"mode,omitempty"` // "local" | "hybrid_ai"
	Highlights []assistantHighlight `json:"highlights"`
	QuickLinks []assistantLink      `json:"quick_links"`
	FollowUps  []string             `json:"follow_ups"`
}

type assistantSnapshot struct {
	Period           string
	DaysElapsed      int
	DaysInMonth      int
	EffectivePlan    string
	DisplayCurrency  string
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

func resolveGeminiAPIKey() string {
	for _, envName := range []string{"GEMINI_API_KEY", "MIC_API_KEY", "GOOGLE_API_KEY"} {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v
		}
	}
	return ""
}

func resolveGeminiModel() string {
	m := strings.TrimSpace(os.Getenv("GEMINI_MODEL"))
	if m == "" {
		return defaultGeminiModel
	}
	low := strings.ToLower(m)
	if strings.HasPrefix(low, "gemini-1.5") || strings.HasPrefix(low, "gemini-2.0") || strings.HasPrefix(low, "gemini-2.5") {
		return defaultGeminiModel
	}
	return m
}

func defaultHighlightsForSnapshot(snap assistantSnapshot) []assistantHighlight {
	out := make([]assistantHighlight, 0, 3)
	if snap.TotalMTD != nil {
		out = append(out, assistantHighlight{Label: "MTD Total", Value: "$" + snap.TotalMTD.FloatString(2)})
	}
	if snap.ProjectedMonthly != nil {
		out = append(out, assistantHighlight{Label: "Projected / mo", Value: "$" + snap.ProjectedMonthly.FloatString(2)})
	}
	if snap.MonthlySavings != nil && snap.MonthlySavings.Sign() > 0 {
		out = append(out, assistantHighlight{Label: "Est. Savings", Value: "$" + snap.MonthlySavings.FloatString(2) + "/mo"})
	} else if snap.TopService != "" {
		out = append(out, assistantHighlight{Label: "Top Service", Value: snap.TopService})
	}
	return out
}

func contextualLinksForQuestion(question string) []assistantLink {
	q := strings.ToLower(question)
	links := make([]assistantLink, 0, 2)
	switch {
	case strings.Contains(q, "migrat") || strings.Contains(q, "move my"):
		links = append(links,
			assistantLink{Label: "Private Migration Chat", To: "/app/migrations"},
			assistantLink{Label: "Savings & Calculator", To: "/app/savings"},
		)
	case strings.Contains(q, "save") || strings.Contains(q, "cheap") || strings.Contains(q, "vps") || strings.Contains(q, "cpanel") || strings.Contains(q, "eks") || strings.Contains(q, "waste"):
		links = append(links,
			assistantLink{Label: "Open Savings & Calculator", To: "/app/savings"},
			assistantLink{Label: "Private Migration Chat", To: "/app/migrations"},
		)
	case strings.Contains(q, "uptime") || strings.Contains(q, "ssl") || strings.Contains(q, "down"):
		links = append(links, assistantLink{Label: "Open Uptime & SSL", To: "/app/uptime"})
	case strings.Contains(q, "plan") || strings.Contains(q, "pro") || strings.Contains(q, "agency") || strings.Contains(q, "paystack") || strings.Contains(q, "upgrade"):
		links = append(links, assistantLink{Label: "Open Billing & Plans", To: "/app/billing"})
	case strings.Contains(q, "domain") || strings.Contains(q, "connect") || strings.Contains(q, "aws") || strings.Contains(q, "cloudflare") || strings.Contains(q, "vercel"):
		links = append(links, assistantLink{Label: "Open Cloud Connections", To: "/app/integrations"})
	default:
		links = append(links,
			assistantLink{Label: "Savings Tips", To: "/app/savings"},
			assistantLink{Label: "Trends & Graphs", To: "/app/trends"},
		)
	}
	return links
}

func buildExecutiveSummaryReply(snap assistantSnapshot) assistantReply {
	topSitePart := "No site-allocated spend yet."
	if snap.TopSiteName != "" {
		topSitePart = fmt.Sprintf("Top site: %s ($%s MTD).", snap.TopSiteName, snap.TopSiteCost)
	}
	topSvcPart := ""
	if snap.TopService != "" {
		topSvcPart = fmt.Sprintf(" Top service: %s ($%s).", snap.TopService, snap.TopServiceCost)
	}
	savPart := ""
	if len(snap.Recs) > 0 && snap.MonthlySavings != nil {
		savPart = fmt.Sprintf(" You also have %d cost-saving suggestion(s) worth ~$%s/mo.", len(snap.Recs), snap.MonthlySavings.FloatString(2))
	}
	totalStr := "0.00"
	if snap.TotalMTD != nil {
		totalStr = snap.TotalMTD.FloatString(2)
	}
	allocStr := "0.00"
	if snap.AllocatedMTD != nil {
		allocStr = snap.AllocatedMTD.FloatString(2)
	}
	unallocStr := "0.00"
	if snap.UnallocatedMTD != nil {
		unallocStr = snap.UnallocatedMTD.FloatString(2)
	}
	projStr := "0.00"
	if snap.ProjectedMonthly != nil {
		projStr = snap.ProjectedMonthly.FloatString(2)
	}
	savStr := "0.00"
	if snap.MonthlySavings != nil {
		savStr = snap.MonthlySavings.FloatString(2)
	}
	return assistantReply{
		Mode: "local",
		Answer: fmt.Sprintf(
			"%s Ledger Summary (Day %d of %d): Total cloud spend is $%s USD ($%s allocated, $%s unallocated), projecting ~$%s/mo with a %s (%s%%) 30-day trend. %s%s Live visitors: %d active now, %d unique this month.%s",
			snap.Period, snap.DaysElapsed, snap.DaysInMonth,
			totalStr, allocStr, unallocStr,
			projStr, snap.TrendDir, snap.TrendDeltaPct,
			topSitePart, topSvcPart, snap.ActiveNow, snap.MonthUnique, savPart,
		),
		Highlights: []assistantHighlight{
			{Label: "MTD Total", Value: "$" + totalStr},
			{Label: "Projected / mo", Value: "$" + projStr},
			{Label: "Est. Savings", Value: "$" + savStr + "/mo"},
			{Label: "Active Visitors", Value: fmt.Sprintf("%d now", snap.ActiveNow)},
		},
		QuickLinks: []assistantLink{
			{Label: "View Trends", To: "/app/trends"},
			{Label: "Savings Tips", To: "/app/savings"},
			{Label: "Live Visitors", To: "/app/visitors"},
		},
		FollowUps: []string{
			"How can I save money?",
			"What am I paying for that I don't need?",
			"Why is my spend rising or dropping?",
			"How many visitors are active right now?",
		},
	}
}

// answerAssistantLocal evaluates Layer-1 instant deterministic intents.
// It returns (reply, true) when a structured ledger intent clearly matches,
// or (fallbackReply, false) when the question is open-ended so Layer-2 Gemini AI can answer it if configured.
func answerAssistantLocal(question string, snap assistantSnapshot, aiEnabled bool) (assistantReply, bool) {
	q := strings.ToLower(strings.TrimSpace(question))

	hasAny := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(q, w) {
				return true
			}
		}
		return false
	}

	isExactGreeting := q == "hi" || q == "hello" || q == "hey" || q == "yo" ||
		strings.HasPrefix(q, "hi ") || strings.HasPrefix(q, "hello ") || strings.HasPrefix(q, "hey ") ||
		strings.HasPrefix(q, "good morning") || strings.HasPrefix(q, "good afternoon") || strings.HasPrefix(q, "good evening")

	// 00. Greeting / Capability / "Can you answer any question?" intent
	if isExactGreeting || hasAny("can u answer", "can you answer", "any question", "random question", "what can you do", "what can u do", "who are you", "help me", "how do you work") {
		modeBadge := "local"
		brainLine := "I combine instant ledger math with built-in Cloud & FinOps playbooks."
		if aiEnabled {
			modeBadge = "hybrid_ai"
			brainLine = "Hybrid AI is active — I combine instant exact ledger math with Gemini AI so you can ask both live account questions and open-ended Cloud, AWS/EKS, VPS, Domain, DevOps, or FinOps questions."
		}
		return assistantReply{
			Mode: modeBadge,
			Answer: fmt.Sprintf(
				"Hi! I'm MIC Support — your Cloud, Hosting & Cost assistant. %s\n\nYou can ask me:\n• Exact live workspace questions (MTD spend, rising/dropping trends, unused cost leaks, live visitors, uptime & SSL)\n• Step-by-step cloud teardown & migration advice (e.g., cutting AWS EKS/NAT/ALB bills, moving to a $6 Cloud VPS, cPanel, or Cloudflare)\n• MIC setup, custom domains, multi-currency FX, or Pro/Agency plans.",
				brainLine,
			),
			Highlights: defaultHighlightsForSnapshot(snap),
			QuickLinks: []assistantLink{
				{Label: "Savings & Calculator", To: "/app/savings"},
				{Label: "Cloud Connections", To: "/app/integrations"},
			},
			FollowUps: []string{
				"Give me a monthly summary",
				"What am I paying for that I don't need?",
				"How do I reduce AWS EKS and NAT Gateway costs?",
				"How can I save money?",
			},
		}, true
	}

	// If the user asks a specific cloud engineering "how/why/what is" teardown question (like EKS, Kubernetes, Terraform, Docker, NAT, DNS)
	// and Gemini AI is active, let Layer-2 Gemini AI give a tailored technical answer grounded in their snapshot!
	isDeepEngineeringQ := hasAny("eks", "kubernetes", "k8s", "terraform", "docker", "dockerfile", "nginx", "postgres", "rds", "nat gateway", "ec2", "lightsail", "s3", "cloudfront", "route53", "dns", "migrate", "migration", "serverless") &&
		hasAny("how", "why", "explain", "difference", "best way", "step", "replace", "move", "alternative", "what is", "vs")
	if isDeepEngineeringQ && aiEnabled {
		return assistantReply{}, false
	}

	// 0a. Plans / Pricing / Billing / Currency intent
	if hasAny("pricing", "pro plan", "agency plan", "how much is mic", "subscription", "paystack", "refund", "currency", "naira", "ngn", "fx rate", "custom fx") {
		planLabel := strings.ToUpper(strings.TrimSpace(snap.EffectivePlan))
		if planLabel == "" {
			planLabel = "FREE"
		}
		currLabel := strings.TrimSpace(snap.DisplayCurrency)
		if currLabel == "" {
			currLabel = "USD"
		}
		return assistantReply{
			Mode: "local",
			Answer: fmt.Sprintf(
				"You are currently on the %s plan displaying in %s.\n\n• Free ($0): 2 sites, 1 cloud/domain connection, 14-day trends, top unused-cost leak teaser.\n• MIC Pro ($9/mo · ₦15,000/mo): Unlimited sites & cloud connections, 90-day trends, full Unused Cost Detector & teardown checklists, custom bank/card FX rate, and 100/day AI answers.\n• MIC Agency ($29/mo · ₦45,000/mo): Everything in Pro + multi-client operations & priority alerts.",
				planLabel, currLabel,
			),
			Highlights: []assistantHighlight{
				{Label: "Current Plan", Value: planLabel},
				{Label: "Display Currency", Value: currLabel},
			},
			QuickLinks: []assistantLink{
				{Label: "Billing & Plans", To: "/app/billing"},
				{Label: "Currency & FX Settings", To: "/app/settings"},
			},
			FollowUps: []string{
				"What am I paying for that I don't need?",
				"How can I save money?",
				"Give me a monthly summary",
			},
		}, true
	}

	// 0b. Ps-8 Website Uptime / Outage / SSL intent
	if hasAny("down", "uptime", "outage", "offline", "502", "unreachable", "ssl", "certificate") && !hasAny("downsize", "downgrade", "dropping", "drop") {
		if snap.UptimeTotal == 0 {
			return assistantReply{
				Mode:   "local",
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
			}, true
		}
		ans := fmt.Sprintf("All %d monitored website(s) are currently UP and responding normally.", snap.UptimeUp)
		if snap.UptimeDown > 0 {
			ans = fmt.Sprintf("Alert: %d of %d monitored website(s) are currently DOWN (%s).", snap.UptimeDown, snap.UptimeTotal, strings.Join(snap.DownSiteNames, ", "))
		}
		return assistantReply{
			Mode:   "local",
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
		}, true
	}

	// 0c. Ps-7 Unused / Unneeded Cost Detector intent
	if hasAny("not needed", "unneeded", "unused", "leaking", "leak", "wasting", "waste", "idle", "don't need", "dont need", "paying for nothing") {
		if snap.Waste.TotalFindings == 0 {
			return assistantReply{
				Mode: "local",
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
			}, true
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
			lines = append(lines, fmt.Sprintf("Plus %d additional unneeded charge(s) are locked on the Free plan — upgrade to Pro ($9/mo · ₦15,000/mo) to reveal every service name and teardown checklist.", snap.Waste.LockedCount))
		} else if len(snap.Waste.Findings) > 1 {
			next := snap.Waste.Findings[1]
			lines = append(lines, fmt.Sprintf("Next leak: %s (~$%s/mo).", next.Title, next.WastedMonthlyUSD))
		}

		links := []assistantLink{{Label: "Inspect Unneeded Charges", To: "/app/savings"}}
		if snap.Waste.LockedCount > 0 {
			links = append(links, assistantLink{Label: "Unlock All on Pro", To: "/app/billing"})
		}

		return assistantReply{
			Mode:   "local",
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
		}, true
	}

	// 1. Cheaper platform / Cost-saving intent
	if hasAny("save", "saving", "cheaper", "cheap", "reduce", "cut", "switch", "vercel", "cloudflare", "vps", "cpanel", "optimize") && !hasAny("connect", "link", "setup", "how to add") {
		cheapPlat := snap.CheapestPlatform.Platform
		cheapTier := snap.CheapestPlatform.TierLabel
		cheapUSD := snap.CheapestPlatform.MonthlyUSD
		if cheapPlat == "" {
			cheapPlat = "Cloudflare"
			cheapTier = "Free Tier (Workers + R2)"
			cheapUSD = "0.00"
		}
		if len(snap.Recs) == 0 {
			return assistantReply{
				Mode: "local",
				Answer: fmt.Sprintf(
					"Your current %s ledger looks lean — projected spend is $%s/mo with no high-waste flags triggered right now. Based on your workload, %s (%s at ~$%s/mo) currently benchmarks as the lowest-cost hosting tier.",
					snap.Period, snap.ProjectedMonthly.FloatString(2), cheapPlat, cheapTier, cheapUSD,
				),
				Highlights: []assistantHighlight{
					{Label: "Projected / mo", Value: "$" + snap.ProjectedMonthly.FloatString(2)},
					{Label: "Cheapest Tier", Value: cheapPlat + " ($" + cheapUSD + "/mo)"},
				},
				QuickLinks: []assistantLink{
					{Label: "Open 5-Platform Calculator", To: "/app/savings"},
				},
				FollowUps: []string{
					"What is in Unallocated?",
					"Is my spend rising or dropping?",
					"Give me a monthly summary",
				},
			}, true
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
			Mode:   "local",
			Answer: strings.Join(lines, "\n\n"),
			Highlights: []assistantHighlight{
				{Label: "Est. Monthly Savings", Value: "$" + snap.MonthlySavings.FloatString(2) + "/mo"},
				{Label: "Est. Annual Savings", Value: "$" + snap.AnnualSavings.FloatString(2) + "/yr"},
				{Label: "Cheapest Benchmark", Value: cheapPlat + " ($" + cheapUSD + ")"},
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
		}, true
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
			Mode:   "local",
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
		}, true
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
			Mode:   "local",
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
		}, true
	}

	// 4. Rising / Dropping Trend / Spike / Top Driver intent
	if hasAny("spike", "rising", "dropping", "trend", "graph", "chart", "highest", "most expensive", "top service", "driver") ||
		(hasAny("why") && hasAny("spend", "cost", "bill", "high", "up", "increase")) {
		topSvcLine := "No service charges have been imported in the last 30 days yet."
		if snap.TopService != "" {
			topSvcLine = fmt.Sprintf("Your #1 cost driver is %s ($%s MTD).", snap.TopService, snap.TopServiceCost)
		}
		peakLine := ""
		if snap.PeakDateUTC != "" && snap.PeakDayUSD != "0.0000" {
			peakLine = fmt.Sprintf(" Your highest single billing day in the last 30 days was %s at $%s.", snap.PeakDateUTC, snap.PeakDayUSD)
		}
		return assistantReply{
			Mode: "local",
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
		}, true
	}

	// 5. Cross-Check / Mismatches / Budget Alerts intent
	if hasAny("mismatch", "cross-check", "crosscheck", "drift", "alert", "budget", "webhook", "warning") {
		return assistantReply{
			Mode: "local",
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
		}, true
	}

	// 6. Setup / Connect Provider / Any Custom Domain intent
	if hasAny("connect", "link", "setup", "integrate", "api key", "token", "own domain", "custom domain") ||
		(hasAny("how to") && hasAny("add", "site", "domain", "aws", "cpanel", "cloudflare", "vercel")) {
		provList := "none connected yet"
		if len(snap.ActiveProviders) > 0 {
			provList = strings.Join(snap.ActiveProviders, ", ")
		}
		return assistantReply{
			Mode: "local",
			Answer: fmt.Sprintf(
				"You currently have %d active cloud/hosting connection(s) (%s) and %d registered site(s). Open Cloud Connections to link Any Custom Domain (Namecheap, GoDaddy, Whogohost/GO54, Hostinger — zero DNS changes) or read-only AWS, cPanel, Vercel, Cloudflare, GCP, and Azure.",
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
		}, true
	}

	// 7. Built-in Cloud Engineering Teardown Responder (when AI is offline/unset)
	if hasAny("eks", "kubernetes", "k8s", "nat gateway", "load balancer", "alb", "elb", "ec2", "rds") {
		return assistantReply{
			Mode: "local",
			Answer: "AWS control-plane & networking baselines burn 24/7 even with zero traffic:\n• Amazon EKS charges ~$0.10/hr (~$73/mo) per cluster before worker nodes — delete unused test clusters (`eksctl delete cluster` or `terraform destroy`) or run small Docker apps on a single $6/mo Linux VPS.\n• NAT Gateways charge ~$32/mo + data processing — use VPC Gateway Endpoints for S3/DynamoDB or public subnets with strict Security Groups for non-prod.\n• Application Load Balancers (~$16+/mo) — consolidate multiple domains behind one ingress/Caddy/Nginx proxy.",
			Highlights: defaultHighlightsForSnapshot(snap),
			QuickLinks: []assistantLink{
				{Label: "Compare on 5-Platform Calculator", To: "/app/savings"},
			},
			FollowUps: []string{
				"What am I paying for that I don't need?",
				"How can I save money?",
				"Give me a monthly summary",
			},
		}, !aiEnabled
	}

	// 8. Explicit Monthly Summary / Total Spend intent
	if hasAny("summary", "overview", "monthly", "total", "how much", "my spend", "my bill", "my cost", "ledger", "status", "report") {
		return buildExecutiveSummaryReply(snap), true
	}

	// 9. Unmatched / Open-Ended Question:
	// If Gemini AI is active, return matched=false so Layer 2 answers naturally!
	// If Gemini AI is NOT active, return a friendly conversational fallback (instead of dumping a raw summary unprompted).
	totalStr := "0.00"
	if snap.TotalMTD != nil {
		totalStr = snap.TotalMTD.FloatString(2)
	}
	topLine := ""
	if snap.TopService != "" {
		topLine = fmt.Sprintf(" (top driver: %s at $%s)", snap.TopService, snap.TopServiceCost)
	}
	fallback := assistantReply{
		Mode: "local",
		Answer: fmt.Sprintf(
			"MIC Support here — your %s cloud spend is currently $%s MTD%s. Ask me for your monthly summary, unused cost leaks, cheaper hosting switches, rising/dropping trends, live visitors, uptime & SSL, or AWS/EKS teardown steps, or open a Private Migration Chat if you want our engineers to handle a server switch for you.",
			snap.Period, totalStr, topLine,
		),
		Highlights: defaultHighlightsForSnapshot(snap),
		QuickLinks: contextualLinksForQuestion(question),
		FollowUps: []string{
			"Give me a monthly summary",
			"What am I paying for that I don't need?",
			"How can I save money?",
			"Is my spend rising or dropping?",
		},
	}
	return fallback, false
}

// answerAssistantQuestion preserves deterministic unit-test entry point for Layer-1 routing.
func answerAssistantQuestion(question string, snap assistantSnapshot) assistantReply {
	rep, _ := answerAssistantLocal(question, snap, false)
	return rep
}

func buildGeminiSystemInstruction(snap assistantSnapshot) string {
	totalStr := "0.00"
	if snap.TotalMTD != nil {
		totalStr = snap.TotalMTD.FloatString(2)
	}
	allocStr := "0.00"
	if snap.AllocatedMTD != nil {
		allocStr = snap.AllocatedMTD.FloatString(2)
	}
	unallocStr := "0.00"
	if snap.UnallocatedMTD != nil {
		unallocStr = snap.UnallocatedMTD.FloatString(2)
	}
	projStr := "0.00"
	if snap.ProjectedMonthly != nil {
		projStr = snap.ProjectedMonthly.FloatString(2)
	}
	savStr := "0.00"
	if snap.MonthlySavings != nil {
		savStr = snap.MonthlySavings.FloatString(2)
	}
	planLabel := strings.ToUpper(strings.TrimSpace(snap.EffectivePlan))
	if planLabel == "" {
		planLabel = "FREE"
	}
	curr := strings.TrimSpace(snap.DisplayCurrency)
	if curr == "" {
		curr = "USD"
	}
	unallocSvcs := "none"
	if len(snap.UnallocServices) > 0 {
		n := len(snap.UnallocServices)
		if n > 5 {
			n = 5
		}
		unallocSvcs = strings.Join(snap.UnallocServices[:n], ", ")
	}
	provs := "none"
	if len(snap.ActiveProviders) > 0 {
		provs = strings.Join(snap.ActiveProviders, ", ")
	}

	return fmt.Sprintf(
		`You are MIC Support, the built-in Cloud, Hosting & FinOps support assistant inside My Incurred Cost (MIC — https://mic-live.onrender.com).
Always introduce yourself as MIC Support (never "Ask MIC").
Keep replies concise, practical, and friendly (under 140 words, using short bullet points where helpful; no markdown tables).
You help users understand their live cloud/hosting costs, cut AWS/EKS/EC2/NAT/Vercel/cPanel/VPS bills, troubleshoot domains/DNS/SSL/uptime/Docker/Terraform, and use MIC features (including the 100%% async Private Migration Chat at /app/migrations).
If a question is completely unrelated to technology, cloud, hosting, websites, software engineering, business finance, or MIC (for example homework essays or celebrity gossip), politely state in one sentence that MIC Support focuses on Cloud, Hosting, DevOps & Cost Optimization and offer to help review their stack.

Live authenticated workspace snapshot (Period %s, Day %d of %d, Plan %s, Display Currency %s):
- MTD Cloud Spend: $%s USD ($%s allocated, $%s unallocated); Projected Monthly: ~$%s/mo
- 30-Day Trend: %s (%s%%); Peak Day: $%s on %s
- Top Site: %s ($%s); Top Cloud Service: %s ($%s)
- Unallocated Services: %s; Connected Providers: %s (%d sites)
- Savings Engine: %d recommendation(s) saving ~$%s/mo; Cheapest 5-Platform Benchmark: %s (%s at $%s/mo)
- Unused Cost Detector: %d finding(s), ~$%s/mo potential leak
- Live Visitors (pulse.js): %d active now, %d monthly unique (Avg Cost/Visitor $%s)
- Uptime Monitors: %d total (%d UP, %d DOWN)`,
		snap.Period, snap.DaysElapsed, snap.DaysInMonth, planLabel, curr,
		totalStr, allocStr, unallocStr, projStr,
		snap.TrendDir, snap.TrendDeltaPct, snap.PeakDayUSD, snap.PeakDateUTC,
		snap.TopSiteName, snap.TopSiteCost, snap.TopService, snap.TopServiceCost,
		unallocSvcs, provs, snap.SiteCount,
		len(snap.Recs), savStr, snap.CheapestPlatform.Platform, snap.CheapestPlatform.TierLabel, snap.CheapestPlatform.MonthlyUSD,
		snap.Waste.TotalFindings, snap.Waste.WastedMonthlyUSD,
		snap.ActiveNow, snap.MonthUnique, snap.AvgCostPerVis,
		snap.UptimeTotal, snap.UptimeUp, snap.UptimeDown,
	)
}

type geminiInteractionRequest struct {
	Model             string                  `json:"model"`
	SystemInstruction string                  `json:"system_instruction,omitempty"`
	Input             string                  `json:"input"`
	Store             bool                    `json:"store"`
	GenerationConfig  *geminiGenerationConfig `json:"generation_config,omitempty"`
}

type geminiGenerationConfig struct {
	MaxOutputTokens int `json:"max_output_tokens,omitempty"`
}

type geminiInteractionResponse struct {
	OutputText string `json:"output_text"`
	Steps      []struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"steps"`
}

func extractGeminiInteractionText(resp geminiInteractionResponse) string {
	if t := strings.TrimSpace(resp.OutputText); t != "" {
		return t
	}
	// Mirrors Google GenAI SDK interaction.output_text: collect text blocks from trailing model_output steps.
	var parts []string
	for i := len(resp.Steps) - 1; i >= 0; i-- {
		st := resp.Steps[i]
		if st.Type != "model_output" {
			if len(parts) > 0 {
				break
			}
			continue
		}
		var stepParts []string
		for _, c := range st.Content {
			if (c.Type == "text" || c.Type == "") && strings.TrimSpace(c.Text) != "" {
				stepParts = append(stepParts, strings.TrimSpace(c.Text))
			}
		}
		if len(stepParts) > 0 {
			parts = append([][]string{stepParts}[0], parts...)
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n"))
}

func callGeminiAssistant(ctx context.Context, apiKey, question string, snap assistantSnapshot) (string, error) {
	payload := geminiInteractionRequest{
		Model:             resolveGeminiModel(),
		SystemInstruction: buildGeminiSystemInstruction(snap),
		Input:             question,
		Store:             false,
		GenerationConfig: &geminiGenerationConfig{
			MaxOutputTokens: 550,
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}

	reqCtx, cancel := context.WithTimeout(ctx, 18*time.Second)
	defer cancel()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, defaultGeminiInteractionsURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("x-goog-api-key", apiKey)
	httpReq.Header.Set("Api-Revision", "2026-05-20")

	client := &http.Client{
		Timeout:   18 * time.Second,
		Transport: geminiHTTPTransport,
	}
	res, err := client.Do(httpReq)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(res.Body, 256*1024))
	if err != nil {
		return "", err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("gemini interactions status %d", res.StatusCode)
	}

	var parsed geminiInteractionResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", err
	}
	text := extractGeminiInteractionText(parsed)
	if text == "" {
		return "", fmt.Errorf("empty gemini output")
	}
	return text, nil
}

// POST /api/assistant/ask — Hybrid Ask MIC engine:
// Layer 1 answers structured ledger questions instantaneously at $0 cost;
// Layer 2 answers open-ended Cloud, DevOps, Hosting & FinOps questions via Gemini AI grounded in the user's live snapshot.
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
		writeError(w, http.StatusBadRequest, "Enter a question about your costs, sites, trends, or cloud setup")
		return
	}
	if len([]rune(q)) > 500 {
		q = string([]rune(q)[:500])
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

	// 1. Core MTD totals, counts, alerts, and display currency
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
			(SELECT COUNT(*) FROM crosscheck_rules WHERE user_id = $1),
			COALESCE((SELECT display_currency FROM users WHERE id = $1), 'USD')
	`, userID, monthStart, nextMonth).Scan(
		&totalStr, &allocStr, &unallocStr, &unallocSvcCSV,
		&snap.SiteCount, &snap.IntegrationCount, &provCSV,
		&snap.UnackedAlerts, &snap.CrossCheckRules,
		&snap.DisplayCurrency,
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

	_, effPlan, planLim := s.getUserPlanLimits(r.Context(), userID)
	snap.EffectivePlan = effPlan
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

	reply := s.resolveHybridAssistantReply(r.Context(), userID, q, snap)
	writeJSON(w, http.StatusOK, reply)
}

func (s *Server) resolveHybridAssistantReply(ctx context.Context, userID, question string, snap assistantSnapshot) assistantReply {
	apiKey := resolveGeminiAPIKey()
	aiEnabled := apiKey != ""

	localReply, matched := answerAssistantLocal(question, snap, aiEnabled)
	if matched || !aiEnabled {
		return localReply
	}

	dailyCap := freeDailyAIQuota
	if snap.EffectivePlan == "pro" || snap.EffectivePlan == "agency" {
		dailyCap = paidDailyAIQuota
	}
	if !s.checkRateLimit("asst_ai_day:"+userID, dailyCap, 24*time.Hour) {
		fallback, _ := answerAssistantLocal(question, snap, false)
		if snap.EffectivePlan == "free" {
			fallback.Answer += fmt.Sprintf("\n\n(Daily Free AI quota of %d open-ended AI answers reached — upgrade to MIC Pro for %d/day deep AI answers, while instant ledger checks remain unlimited.)", freeDailyAIQuota, paidDailyAIQuota)
			fallback.QuickLinks = append(fallback.QuickLinks, assistantLink{Label: "Upgrade to MIC Pro", To: "/app/billing"})
		}
		return fallback
	}

	aiText, err := callGeminiAssistant(ctx, apiKey, question, snap)
	if err != nil {
		log.Printf("assistant gemini fallback (err=%v)", err)
		fallback, _ := answerAssistantLocal(question, snap, false)
		return fallback
	}

	return assistantReply{
		Answer:     aiText,
		Mode:       "hybrid_ai",
		Highlights: defaultHighlightsForSnapshot(snap),
		QuickLinks: contextualLinksForQuestion(question),
		FollowUps: []string{
			"What am I paying for that I don't need?",
			"How can I save money?",
			"Give me a monthly summary",
		},
	}
}
