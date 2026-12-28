package server

import (
	"math/big"
	"net/http"
	"strings"
)

type CurrencyInfo struct {
	Code         string `json:"code"`
	Symbol       string `json:"symbol"`
	Name         string `json:"name"`
	ReferenceFX  string `json:"reference_fx"` // Units per 1 USD (used when custom_fx_rate is unset)
}

var supportedCurrencies = []CurrencyInfo{
	{Code: "USD", Symbol: "$", Name: "US Dollar", ReferenceFX: "1.00000000"},
	{Code: "NGN", Symbol: "₦", Name: "Nigerian Naira", ReferenceFX: "1550.00000000"},
	{Code: "GBP", Symbol: "£", Name: "British Pound", ReferenceFX: "0.79000000"},
	{Code: "EUR", Symbol: "€", Name: "Euro", ReferenceFX: "0.92000000"},
	{Code: "CAD", Symbol: "C$", Name: "Canadian Dollar", ReferenceFX: "1.38000000"},
	{Code: "AUD", Symbol: "A$", Name: "Australian Dollar", ReferenceFX: "1.54000000"},
	{Code: "ZAR", Symbol: "R", Name: "South African Rand", ReferenceFX: "18.20000000"},
	{Code: "KES", Symbol: "KSh ", Name: "Kenyan Shilling", ReferenceFX: "129.00000000"},
	{Code: "GHS", Symbol: "GH₵", Name: "Ghanaian Cedi", ReferenceFX: "15.50000000"},
}

var currencyByCode = func() map[string]CurrencyInfo {
	m := make(map[string]CurrencyInfo, len(supportedCurrencies))
	for _, c := range supportedCurrencies {
		m[c.Code] = c
	}
	return m
}()

func normalizeCurrencyCode(raw string) (CurrencyInfo, bool) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return currencyByCode["USD"], true
	}
	info, ok := currencyByCode[code]
	return info, ok
}

func validateCustomFXRate(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", true
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok || r.Sign() <= 0 {
		return "", false
	}
	// Reject absurd rates (> 1,000,000 per USD)
	if r.Cmp(big.NewRat(1000000, 1)) > 0 {
		return "", false
	}
	return r.FloatString(8), true
}

func effectiveFXRate(code string, customFX string) string {
	info, ok := normalizeCurrencyCode(code)
	if !ok || info.Code == "USD" {
		return "1.00000000"
	}
	if clean, valid := validateCustomFXRate(customFX); valid && clean != "" {
		return clean
	}
	return info.ReferenceFX
}

// GET /api/currency/rates — Returns supported display currencies and built-in reference FX rates (AI-7).
func (s *Server) handleCurrencyRates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"base":       "USD",
		"currencies": supportedCurrencies,
	})
}
