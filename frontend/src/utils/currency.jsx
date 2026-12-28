import React, { createContext, useContext, useMemo } from 'react';

export const SUPPORTED_CURRENCIES = [
  { code: 'USD', symbol: '$', name: 'US Dollar', reference_fx: 1 },
  { code: 'NGN', symbol: '₦', name: 'Nigerian Naira', reference_fx: 1550 },
  { code: 'GBP', symbol: '£', name: 'British Pound', reference_fx: 0.79 },
  { code: 'EUR', symbol: '€', name: 'Euro', reference_fx: 0.92 },
  { code: 'CAD', symbol: 'C$', name: 'Canadian Dollar', reference_fx: 1.38 },
  { code: 'AUD', symbol: 'A$', name: 'Australian Dollar', reference_fx: 1.54 },
  { code: 'ZAR', symbol: 'R', name: 'South African Rand', reference_fx: 18.2 },
  { code: 'KES', symbol: 'KSh ', name: 'Kenyan Shilling', reference_fx: 129 },
  { code: 'GHS', symbol: 'GH₵', name: 'Ghanaian Cedi', reference_fx: 15.5 }
];

const CURRENCY_MAP = Object.fromEntries(SUPPORTED_CURRENCIES.map((c) => [c.code, c]));

const defaultValue = {
  code: 'USD',
  symbol: '$',
  name: 'US Dollar',
  fxRate: 1,
  isCustomFX: false,
  isNonUSD: false,
  convert: (v) => Number(v || 0),
  fmt: (v, decimals = 2) => `$${Number(v || 0).toFixed(decimals)}`,
  fmtSigned: (v, decimals = 2) => {
    const n = Number(v || 0);
    if (Math.abs(n) < 1e-10) return `$${(0).toFixed(decimals)}`;
    return `${n > 0 ? '+' : '-'}$${Math.abs(n).toFixed(decimals)}`;
  }
};

const CurrencyContext = createContext(defaultValue);

function formatLocalizedNumber(val, decimals, useCommas) {
  if (!useCommas) {
    return val.toFixed(decimals);
  }
  return val.toLocaleString(undefined, {
    minimumFractionDigits: decimals,
    maximumFractionDigits: decimals
  });
}

export function CurrencyProvider({ user, children }) {
  const value = useMemo(() => {
    const code = String(user?.display_currency || 'USD').toUpperCase();
    const meta = CURRENCY_MAP[code] || CURRENCY_MAP.USD;
    const rawFX = Number(user?.effective_fx_rate || meta.reference_fx || 1);
    const fxRate = code === 'USD' || !Number.isFinite(rawFX) || rawFX <= 0 ? 1 : rawFX;
    const isNonUSD = code !== 'USD';
    const isCustomFX = isNonUSD && Boolean(String(user?.custom_fx_rate || '').trim());
    const useCommas = isNonUSD || fxRate >= 10;

    const convert = (usdVal) => Number(usdVal || 0) * fxRate;

    const fmt = (usdVal, decimals = 2) => {
      const converted = convert(usdVal);
      const abs = Math.abs(converted);
      const sign = converted < 0 && abs >= Math.pow(10, -decimals) / 2 ? '-' : '';
      return `${sign}${meta.symbol}${formatLocalizedNumber(abs, decimals, useCommas || abs >= 1000)}`;
    };

    const fmtSigned = (usdVal, decimals = 2) => {
      const converted = convert(usdVal);
      if (Math.abs(converted) < 1e-10) {
        return `${meta.symbol}${formatLocalizedNumber(0, decimals, false)}`;
      }
      const abs = Math.abs(converted);
      return `${converted > 0 ? '+' : '-'}${meta.symbol}${formatLocalizedNumber(abs, decimals, useCommas || abs >= 1000)}`;
    };

    return {
      code: meta.code,
      symbol: meta.symbol,
      name: meta.name,
      fxRate,
      isCustomFX,
      isNonUSD,
      convert,
      fmt,
      fmtSigned
    };
  }, [user?.display_currency, user?.effective_fx_rate, user?.custom_fx_rate]);

  return <CurrencyContext.Provider value={value}>{children}</CurrencyContext.Provider>;
}

export function useCurrency() {
  return useContext(CurrencyContext);
}
