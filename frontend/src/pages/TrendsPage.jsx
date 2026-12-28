import React, { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import { CountUp, ShimmerRows, SlidingTabs } from '../components/MicroUI';
import { AreaLineChart, DriverBarList } from '../components/TrendCharts';
import { useCurrency } from '../utils/currency';

const USAGE_METRICS = [
  { value: 'api_call', label: 'API Calls', fmt: (v) => `${Math.round(v).toLocaleString()} req` },
  { value: 'bandwidth', label: 'Bandwidth (GB)', fmt: (v) => `${Number(v).toFixed(3)} GB` },
  { value: 'page_view', label: 'Page Views', fmt: (v) => `${Math.round(v).toLocaleString()} views` },
  { value: 'compute', label: 'Compute (min)', fmt: (v) => `${Number(v).toFixed(1)} min` },
  { value: 'storage_snapshot', label: 'Storage (GB)', fmt: (v) => `${Number(v).toFixed(2)} GB` }
];

export function TrendsScreen({ sites }) {
  const { code: currCode, symbol: currSymbol, isNonUSD, convert, fmt } = useCurrency();
  const [days, setDays] = useState('30');
  const [siteId, setSiteId] = useState('');
  const [usageMetric, setUsageMetric] = useState('api_call');
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  const loadTrends = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const res = await api.getTrends({ days: Number(days), siteId });
      setData(res);
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, [days, siteId]);

  useEffect(() => {
    loadTrends();
  }, [loadTrends]);

  const summary = data?.summary || {};
  const points = data?.points || [];
  const drivers = data?.drivers || [];
  const dir = summary.trend_direction || 'flat';
  const activeUsageMeta = USAGE_METRICS.find((m) => m.value === usageMetric) || USAGE_METRICS[0];

  const dirTagClass = dir === 'rising' ? 'tag-warn' : dir === 'dropping' ? 'tag-ok' : '';
  const dirLabel =
    dir === 'rising'
      ? `▲ Rising +${summary.trend_delta_pct || '0.0'}%`
      : dir === 'dropping'
      ? `▼ Dropping ${summary.trend_delta_pct || '0.0'}%`
      : 'Flat 0.0%';

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Rising &amp; Dropping Cost Trends</h1>
          <div className="page-sub">
            Visual daily movement across cloud spend, metered API/bandwidth usage, active visitors, and top cost drivers ({data?.from || ''} to {data?.to || ''}).
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', alignItems: 'center' }}>
          <select
            aria-label="Filter trends by site"
            className="select"
            style={{ width: 200, height: 34, padding: '0 10px', fontSize: 13 }}
            value={siteId}
            onChange={(e) => setSiteId(e.target.value)}
          >
            <option value="">All Account Spend</option>
            <option value="unallocated">Unallocated Only</option>
            {sites.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </div>
      </div>

      {error && <div className="banner-err" role="alert">{error}</div>}

      <div style={{ marginBottom: 18 }}>
        <SlidingTabs
          value={days}
          onChange={setDays}
          options={[
            { value: '7', label: '7 Days' },
            { value: '14', label: '14 Days' },
            { value: '30', label: '30 Days' },
            { value: '90', label: '90 Days' }
          ]}
        />
      </div>

      <section className="summary-strip" aria-label="Trend Summary">
        <div className="summary-cell">
          <div className="cell-label">Window Spend ({data?.days || days}d{isNonUSD ? ` · ${currCode}` : ''})</div>
          <div className="cell-figure">
            <CountUp value={convert(summary.total_spend_usd || 0)} decimals={2} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub mono">
            Avg {fmt(summary.avg_daily_usd || 0, isNonUSD ? 2 : 4)} / day
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Spend Direction</div>
          <div style={{ margin: '8px 0 6px' }}>
            <span className={`tag ${dirTagClass}`} style={{ fontSize: 13, padding: '4px 10px', fontWeight: 600 }}>
              {dirLabel}
            </span>
          </div>
          <div className="cell-sub">
            2nd half vs. 1st half of {data?.days || days}-day window
            {data?.days && Number(days) > Number(data.days) ? ' (capped to Free 14d limit)' : ''}
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Peak Spend Day</div>
          <div className="cell-figure">
            <CountUp value={convert(summary.peak_day_usd || 0)} decimals={2} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub mono">
            {summary.peak_date_utc ? `Peak on ${summary.peak_date_utc} UTC` : 'No spend spikes recorded'}
          </div>
        </div>
      </section>

      {loading && !data ? (
        <div className="sheet">
          <ShimmerRows rows={5} />
        </div>
      ) : (
        <div style={{ display: 'grid', gap: 20 }}>
          <div className="sheet">
            <div className="sheet-head">
              <div>
                <h2 className="sheet-title">Daily Cloud Spend ({currCode})</h2>
                <div className="field-hint">
                  Tracks exact daily rises and drops across all connected providers.
                </div>
              </div>
              <span className={`tag ${dirTagClass}`}>{dirLabel}</span>
            </div>
            <AreaLineChart
              data={points}
              valueKey="cost_usd"
              labelKey="date_utc"
              formatValue={(v) => fmt(v, 2)}
              strokeColor={dir === 'rising' ? 'var(--cost-red)' : dir === 'dropping' ? 'var(--ok)' : 'var(--ink)'}
              fillColor={dir === 'rising' ? 'var(--cost-red)' : dir === 'dropping' ? 'var(--ok)' : 'var(--ink)'}
              height={220}
            />
          </div>

          <div className="split-2">
            <div className="sheet">
              <div className="sheet-head">
                <div>
                  <h2 className="sheet-title">Metered Usage Trend</h2>
                  <div className="field-hint">
                    Compare API calls, bandwidth, or compute spikes alongside daily cost.
                  </div>
                </div>
                <select
                  aria-label="Choose usage metric"
                  className="select"
                  style={{ width: 160, height: 32, padding: '0 8px', fontSize: 12.5 }}
                  value={usageMetric}
                  onChange={(e) => setUsageMetric(e.target.value)}
                >
                  {USAGE_METRICS.map((m) => (
                    <option key={m.value} value={m.value}>
                      {m.label}
                    </option>
                  ))}
                </select>
              </div>
              <AreaLineChart
                data={points}
                valueKey={usageMetric}
                labelKey="date_utc"
                formatValue={activeUsageMeta.fmt}
                strokeColor="var(--ink)"
                fillColor="var(--ink)"
                height={190}
              />
            </div>

            <div className="sheet">
              <div className="sheet-head">
                <div>
                  <h2 className="sheet-title">Daily Unique Visitors (pulse.js)</h2>
                  <div className="field-hint">
                    {Number(summary.total_visitors || 0).toLocaleString()} visitor-days · {Number(summary.total_hits || 0).toLocaleString()} total hits
                  </div>
                </div>
              </div>
              <AreaLineChart
                data={points}
                valueKey="visitors"
                labelKey="date_utc"
                formatValue={(v) => `${Math.round(v).toLocaleString()} vis`}
                strokeColor="var(--ok)"
                fillColor="var(--ok)"
                height={190}
              />
            </div>
          </div>

          <div className="sheet">
            <div className="sheet-head">
              <div>
                <h2 className="sheet-title">Top Cost Drivers ({days} Days)</h2>
                <div className="field-hint">
                  Exact cloud services consuming the largest share of your spend.
                </div>
              </div>
            </div>
            <DriverBarList drivers={drivers} />
          </div>
        </div>
      )}
    </div>
  );
}
