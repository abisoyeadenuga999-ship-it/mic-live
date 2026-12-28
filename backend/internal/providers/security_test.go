package providers

import (
	"math/big"
	"net"
	"testing"
	"time"
)

func TestResolveEnvSecretAllowlist(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://secret")
	t.Setenv("BREVO_API_KEY", "xkeysib-secret")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret")
	t.Setenv("CPANEL_API_TOKEN", "valid-cpanel-token")

	blocked := []string{
		"env:DATABASE_URL",
		"env:BREVO_API_KEY",
		"env:AWS_SECRET_ACCESS_KEY",
		"env:SMTP_PASS",
		"env:PATH",
		"raw-secret",
	}
	for _, ref := range blocked {
		if val, _, err := ResolveEnvSecret(ref, ""); err == nil || val != "" {
			t.Fatalf("expected %q to be rejected, got val=%q err=%v", ref, val, err)
		}
	}

	val, _, err := ResolveEnvSecret("env:CPANEL_API_TOKEN", "")
	if err != nil || val != "valid-cpanel-token" {
		t.Fatalf("expected allowlisted CPANEL_API_TOKEN to resolve, got val=%q err=%v", val, err)
	}
}

func TestValidateCPanelHostSSRF(t *testing.T) {
	invalid := []string{
		"",
		"http://example.com:2083",
		"https://127.0.0.1:2083",
		"https://localhost:2083",
		"https://sub.localhost:2083",
		"https://169.254.169.254:443",
		"https://10.0.0.5:2083",
		"https://192.168.1.1:2083",
		"https://172.16.0.10:2083",
		"https://100.64.0.1:2083",
		"https://[::1]:2083",
		"https://example.com:8080",
		"https://user:pass@example.com:2083",
		"https://example.com:2083/evil",
		"https://example.com:2083?x=1",
	}
	for _, host := range invalid {
		if out, err := ValidateCPanelHost(host); err == nil {
			t.Fatalf("expected %q to be blocked, got %q", host, out)
		}
	}

	valid := map[string]string{
		"cpanel.myhost.com":               "https://cpanel.myhost.com:2083",
		"https://demo-shared.example.com": "https://demo-shared.example.com:2083",
		"https://panel.myhost.com:2083/":  "https://panel.myhost.com:2083",
		"https://panel.myhost.com:443":    "https://panel.myhost.com:443",
	}
	for in, want := range valid {
		got, err := ValidateCPanelHost(in)
		if err != nil || got != want {
			t.Fatalf("ValidateCPanelHost(%q) = (%q, %v), want (%q, nil)", in, got, err, want)
		}
	}

	// Verify IP blocker covers link-local metadata and RFC1918
	for _, ipStr := range []string{"127.0.0.1", "10.1.2.3", "169.254.169.254", "172.16.5.1", "192.168.0.1", "100.64.1.1", "::1"} {
		if !isBlockedSSRFIP(net.ParseIP(ipStr)) {
			t.Fatalf("expected %s to be blocked", ipStr)
		}
	}
	if isBlockedSSRFIP(net.ParseIP("93.184.216.34")) {
		t.Fatalf("expected public IP 93.184.216.34 to be allowed")
	}
}

func TestNormalizeDecimalExactNoNaNInf(t *testing.T) {
	for _, bad := range []string{"", "0", "0.00000000", "NaN", "Inf", "+Inf", "-Infinity", "abc", "<nil>"} {
		if got := normalizeDecimal(bad); got != "" {
			t.Fatalf("normalizeDecimal(%q) = %q, want empty", bad, got)
		}
	}
	cases := map[string]string{
		"26.7428357":  "26.74283570",
		"-0.5":        "-0.50000000",
		"1.25e-5":     "0.00001250",
		"100000.1234": "100000.12340000",
	}
	for in, want := range cases {
		if got := normalizeDecimal(in); got != want {
			t.Fatalf("normalizeDecimal(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCPanelPlanProRationExactMonthlySum(t *testing.T) {
	// $12.00 across 31 days in December split across 3 sites must sum to EXACTLY $12.00000000.
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	nowUTC := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	sites := []siteTag{
		{ID: "s1", TagKey: "Site", TagValue: "a"},
		{ID: "s2", TagKey: "Site", TagValue: "b"},
		{ID: "s3", TagKey: "Site", TagValue: "c"},
	}
	lines, _ := buildCPanelPlanCostLines(ProviderConfig{MonthlyPlanUSD: "12.00"}, "Site", sites, monthStart, nowUTC)
	if len(lines) != 31*3 {
		t.Fatalf("expected 93 lines, got %d", len(lines))
	}
	total := new(big.Rat)
	for _, ln := range lines {
		r, ok := new(big.Rat).SetString(ln.Amount)
		if !ok {
			t.Fatalf("invalid decimal line amount %q", ln.Amount)
		}
		total.Add(total, r)
	}
	if got := total.FloatString(8); got != "12.00000000" {
		t.Fatalf("exact monthly sum drifted: got %s, want 12.00000000", got)
	}
}

func TestGCPTagKeyRegexBlocksBackslashSQLi(t *testing.T) {
	for _, bad := range []string{`site\`, `site' OR 1=1--`, `site;DROP`, `a b`, ""} {
		if gcpTagKeyRe.MatchString(bad) {
			t.Fatalf("expected invalid GCP tagKey %q to be rejected", bad)
		}
	}
	for _, ok := range []string{"Site", "env_prod", "app-name.v1"} {
		if !gcpTagKeyRe.MatchString(ok) {
			t.Fatalf("expected valid GCP tagKey %q to pass", ok)
		}
	}
}

func TestCustomDomainNormalizationAndExactProRation(t *testing.T) {
	dom, err := NormalizeCustomDomain(" https://MyShop.Example.COM/pricing?ref=1 ")
	if err != nil || dom != "myshop.example.com" {
		t.Fatalf("NormalizeCustomDomain got (%q, %v), want (myshop.example.com, nil)", dom, err)
	}
	if _, err := NormalizeCustomDomain("not a domain"); err == nil {
		t.Fatalf("expected invalid domain to fail")
	}

	// $10.00/mo hosting + $12.00/yr domain renewal ($1.00/mo) across 31 days must sum to EXACTLY $11.00000000
	monthStart := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	nowUTC := time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)
	lines, _ := buildCustomDomainCostLines(ProviderConfig{
		DomainName:      "myshop.com",
		HostName:        "Hostinger",
		MonthlyPlanUSD:  "10.00",
		AnnualDomainUSD: "12.00",
		SiteTagValue:    "myshop",
	}, "Site", nil, monthStart, nowUTC)
	if len(lines) != 62 {
		t.Fatalf("expected 62 daily lines (31 host + 31 domain), got %d", len(lines))
	}
	total := new(big.Rat)
	for _, ln := range lines {
		r, ok := new(big.Rat).SetString(ln.Amount)
		if !ok {
			t.Fatalf("invalid amount %q", ln.Amount)
		}
		total.Add(total, r)
	}
	if got := total.FloatString(8); got != "11.00000000" {
		t.Fatalf("custom domain exact monthly sum = %s, want 11.00000000", got)
	}
}
