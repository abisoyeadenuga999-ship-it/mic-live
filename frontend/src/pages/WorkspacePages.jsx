import React, { useEffect, useState } from 'react';
import { api } from '../api/client';
import { PasswordInput } from './PublicPages';
import { CountUp, ShimmerRows, SlidingTabs, ValidTick, useSentState } from '../components/MicroUI';
import { AreaLineChart } from '../components/TrendCharts';
import { SUPPORTED_CURRENCIES, useCurrency } from '../utils/currency';

function fmtTimestamp(iso) {
  if (!iso) return 'Not synced yet';
  const d = new Date(iso);
  return d.toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  });
}

function getLocalTZName() {
  try {
    return Intl.DateTimeFormat().resolvedOptions().timeZone || 'Local';
  } catch {
    return 'Local';
  }
}

export function OverviewScreen({ costs, daily, integrations, crosscheck, navigate, onQuickSync, syncing }) {
  const { code: currCode, symbol: currSymbol, fxRate, isNonUSD, isCustomFX, convert, fmt } = useCurrency();
  const [expanded, setExpanded] = useState({ unallocated: true });
  const [sentKey, markSent] = useSentState();
  const total = Number(costs?.total_cloud_cost || 0);
  const allocated = Number(costs?.allocated_cloud_cost || 0);
  const allocPct = total > 0 ? Math.min(100, Math.round((allocated / total) * 100)) : 0;

  const activeClouds = integrations.filter((i) => i.status === 'active');
  const syncTargets = activeClouds.length > 0 ? activeClouds : integrations.slice(0, 1);
  const recentDays = (daily?.days || []).slice(0, 6);
  const dailyTrendSeries = [...(daily?.days || [])].reverse();
  const [syncErr, setSyncErr] = useState('');

  function toggleRow(key) {
    setExpanded((prev) => ({ ...prev, [key]: !prev[key] }));
  }

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Month-to-Date Cost Ledger</h1>
          <div className="page-sub">
            Billing boundary: UTC month · Timezone: {getLocalTZName()} · Cloud cost as of:{' '}
            <strong>{fmtTimestamp(costs?.cost_as_of)}</strong> · Usage rolled up:{' '}
            <strong>{fmtTimestamp(costs?.usage_as_of)}</strong>
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          {syncTargets.length > 0 ? (
            <button
              type="button"
              className={`btn ${sentKey === 'sync' ? 'btn-sent' : ''}`}
              disabled={syncing}
              onClick={async () => {
                setSyncErr('');
                try {
                  await onQuickSync(syncTargets.map((t) => t.id));
                  markSent('sync');
                } catch (err) {
                  setSyncErr(err.message);
                }
              }}
            >
              {syncing
                ? 'Syncing Cloud...'
                : sentKey === 'sync'
                ? '✓ Synced'
                : syncTargets.length > 1
                ? `Sync All (${syncTargets.length})`
                : `Sync ${syncTargets[0].provider.toUpperCase()} Now`}
            </button>
          ) : (
            <button type="button" className="btn" onClick={() => navigate('/app/integrations')}>
              Connect Cloud Provider
            </button>
          )}
          <button type="button" className="btn btn-outline" onClick={() => navigate('/app/sites')}>
            Manage Sites
          </button>
        </div>
      </div>

      {syncErr && <div className="banner-err">{syncErr}</div>}

      <section className="summary-strip" aria-label="Reconciliation Totals">
        <div className="summary-cell">
          <div className="cell-label">
            Total Cloud Month-to-Date {isNonUSD ? `(${currCode})` : ''}
          </div>
          <div className="cell-figure">
            <CountUp value={convert(costs?.total_cloud_cost || 0)} decimals={2} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub mono">
            ${costs?.total_cloud_cost || '0.00000000'} USD{isNonUSD ? ` · FX ${fxRate}${isCustomFX ? ' custom' : ''}` : ''}
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Allocated to Sites ({allocPct}%)</div>
          <div className="cell-figure" style={{ color: 'var(--ok)' }}>
            <CountUp value={convert(costs?.allocated_cloud_cost || 0)} decimals={2} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub mono">${costs?.allocated_cloud_cost || '0.00000000'} USD</div>
          <div className="alloc-bar" title={`${allocPct}% allocated`}>
            <div className="alloc-bar-fill" style={{ width: `${allocPct}%` }} />
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Unallocated (Untagged)</div>
          <div className="cell-figure" style={{ color: 'var(--warn)' }}>
            <CountUp value={convert(costs?.unallocated_cloud_cost || 0)} decimals={2} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub mono">${costs?.unallocated_cloud_cost || '0.00000000'} USD</div>
        </div>
      </section>

      {Number(crosscheck?.mismatch_count || 0) > 0 && (
        <div
          className="sheet"
          style={{
            marginBottom: 18,
            padding: '12px 16px',
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            gap: 12,
            flexWrap: 'wrap',
            borderColor: 'var(--err)'
          }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: 10 }}>
            <span className="tag tag-err">{crosscheck.mismatch_count} Mismatch(es)</span>
            <span style={{ fontSize: 13.5 }}>
              Provider billing and metered usage differ on {crosscheck.mismatch_count} check(s) this month.
            </span>
          </div>
          <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/crosscheck')}>
            Review Cross-Check &rarr;
          </button>
        </div>
      )}

      {dailyTrendSeries.length > 1 && (
        <div className="sheet" style={{ marginBottom: 22 }}>
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title">Daily Spend Movement (MTD)</h2>
              <div className="field-hint">
                See spend rising or dropping day-by-day across connected providers.
              </div>
            </div>
            <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/trends')}>
              Full Graphs &amp; Drivers &rarr;
            </button>
          </div>
          <AreaLineChart
            data={dailyTrendSeries}
            valueKey="total_usd"
            labelKey="date_utc"
            formatValue={(v) => fmt(v, 2)}
            strokeColor="var(--ink)"
            fillColor="var(--ink)"
            height={175}
          />
        </div>
      )}

      <div className="sheet" style={{ marginBottom: 22 }}>
        <div className="sheet-head">
          <div>
            <h2 className="sheet-title">Per-Site & Unallocated Attribution</h2>
            <div className="field-hint">
              Click any row to inspect the underlying cloud services. Allocated + Unallocated matches your provider billing grand total.
            </div>
          </div>
          <span className="tag">Last sync: {fmtTimestamp(costs?.last_synced_at)}</span>
        </div>

        <div className="table-scroll">
          <table className="ledger-table">
            <thead>
              <tr>
                <th>Site / Bucket</th>
              <th>Tag Mapping</th>
              <th className="num">Share</th>
              <th className="num">MTD ({currCode})</th>
              <th className="num">Exact USD (8-dec)</th>
            </tr>
          </thead>
          <tbody>
            {(costs?.sites || []).map((site) => {
              const sCost = Number(site.cloud_cost || 0);
              const pct = total > 0 ? ((sCost / total) * 100).toFixed(1) : '0.0';
              const isOpen = !!expanded[site.site_id];
              return (
                <React.Fragment key={site.site_id}>
                  <tr
                    style={{ cursor: 'pointer' }}
                    onClick={() => toggleRow(site.site_id)}
                  >
                    <td>
                      <strong>{site.name}</strong>
                      <div className="field-hint">
                        {site.services?.length || 0} cloud service(s) {isOpen ? '▾' : '▸'}
                      </div>
                    </td>
                    <td>
                      <span className="tag">
                        {site.cloud_tag_key}={site.cloud_tag_value}
                      </span>
                    </td>
                    <td className="num">{pct}%</td>
                    <td className="num">
                      <strong>{fmt(site.cloud_cost, 2)}</strong>
                    </td>
                    <td className="num" style={{ color: 'var(--ink-3)' }}>
                      ${site.cloud_cost}
                    </td>
                  </tr>
                  {isOpen &&
                    (site.services || []).map((sv) => (
                      <tr key={`${site.site_id}-${sv.service}`} style={{ background: 'var(--subtle)' }}>
                        <td colSpan={3} style={{ paddingLeft: 32, color: 'var(--ink-2)', fontSize: 12.5 }}>
                          {sv.service}
                        </td>
                        <td className="num" style={{ fontSize: 12.5 }}>{fmt(sv.cost_usd, isNonUSD ? 2 : 4)}</td>
                        <td className="num" style={{ fontSize: 12.5, color: 'var(--ink-3)' }}>${sv.cost_usd}</td>
                      </tr>
                    ))}
                </React.Fragment>
              );
            })}

            <tr
              style={{ cursor: 'pointer' }}
              onClick={() => toggleRow('unallocated')}
            >
              <td>
                <strong style={{ color: 'var(--warn)' }}>Unallocated</strong>
                <div className="field-hint">
                  {costs?.unallocated?.services?.length || 0} untagged cloud service(s) {expanded.unallocated ? '▾' : '▸'}
                </div>
              </td>
              <td>
                <span className="tag tag-warn">site_id = NULL</span>
              </td>
              <td className="num">
                {total > 0 ? ((Number(costs?.unallocated_cloud_cost || 0) / total) * 100).toFixed(1) : '0.0'}%
              </td>
              <td className="num" style={{ color: 'var(--warn)' }}>
                <strong>{fmt(costs?.unallocated_cloud_cost, 2)}</strong>
              </td>
              <td className="num" style={{ color: 'var(--ink-3)' }}>
                ${costs?.unallocated_cloud_cost || '0.00000000'}
              </td>
            </tr>
            {expanded.unallocated &&
              (costs?.unallocated?.services || []).map((sv) => (
                <tr key={`unalloc-${sv.service}`} style={{ background: 'var(--subtle)' }}>
                  <td colSpan={3} style={{ paddingLeft: 32, color: 'var(--ink-2)', fontSize: 12.5 }}>
                    {sv.service}
                  </td>
                  <td className="num" style={{ fontSize: 12.5 }}>{fmt(sv.cost_usd, isNonUSD ? 2 : 4)}</td>
                  <td className="num" style={{ fontSize: 12.5, color: 'var(--ink-3)' }}>${sv.cost_usd}</td>
                </tr>
              ))}
          </tbody>
        </table>
        </div>
      </div>

      <div className="sheet">
        <div className="sheet-head">
          <div>
            <h2 className="sheet-title">Recent Daily Spend (UTC)</h2>
            <div className="field-hint">Latest 6 billing days imported from connected providers</div>
          </div>
          <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/ledger')}>
            Open Full Daily Ledger &rarr;
          </button>
        </div>
        {recentDays.length === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
            No daily billing rows imported yet. Connect a read-only cloud or hosting provider and run a sync.
          </div>
        ) : (
          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th>Date (UTC)</th>
                  <th>Top Services</th>
                  <th className="num">Daily Total</th>
                </tr>
              </thead>
              <tbody>
                {recentDays.map((d) => (
                  <tr key={d.date_utc}>
                    <td className="mono">{d.date_utc}</td>
                    <td style={{ color: 'var(--ink-2)', fontSize: 12.5 }}>
                      {(d.services || [])
                        .slice(0, 3)
                        .map((s) => `${s.service} (${fmt(s.cost_usd, isNonUSD ? 2 : 4)})`)
                        .join(' · ')}
                    </td>
                    <td className="num">
                      <strong>{fmt(d.total_usd, isNonUSD ? 2 : 4)}</strong>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </div>
  );
}

export function DailyLedgerScreen({ sites }) {
  const { code: currCode, isNonUSD, fmt } = useCurrency();
  const [filter, setFilter] = useState('');
  const [ledger, setLedger] = useState({ days: [] });
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  useEffect(() => {
    setLoading(true);
    setError('');
    api
      .getDailyCosts(filter)
      .then((res) => setLedger(res))
      .catch((e) => setError(e.message))
      .finally(() => setLoading(false));
  }, [filter]);

  const days = ledger.days || [];
  const peak = days.reduce((m, d) => Math.max(m, Number(d.total_usd || 0)), 0);

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Daily Cost Ledger</h1>
          <div className="page-sub">
            Day-by-day cloud provider breakdown for the current UTC month ({ledger.period_start || 'MTD'})
          </div>
        </div>
        <div style={{ minWidth: 220 }}>
          <label htmlFor="ledger-scope" className="cell-label" style={{ display: 'block', marginBottom: 4 }}>
            Scope Filter
          </label>
          <select
            id="ledger-scope"
            className="select"
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          >
            <option value="">All Account Spend</option>
            <option value="unallocated">Unallocated (Untagged Only)</option>
            {sites.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name} ({s.cloud_tag_key}={s.cloud_tag_value})
              </option>
            ))}
          </select>
        </div>
      </div>

      {error && <div className="banner-err">{error}</div>}

      <div className="sheet">
        {loading ? (
          <ShimmerRows rows={6} />
        ) : days.length === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
            No daily charges recorded for this scope in the current month.
          </div>
        ) : (
          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th style={{ width: 130 }}>Date (UTC)</th>
                <th style={{ width: 140 }}>Relative Burn</th>
                <th>Service Breakdown</th>
                <th className="num">Daily Total ({currCode})</th>
                <th className="num">Exact USD</th>
              </tr>
            </thead>
            <tbody>
              {days.map((d) => {
                const amt = Number(d.total_usd || 0);
                const barPct = peak > 0 ? Math.max(2, Math.round((amt / peak) * 100)) : 0;
                return (
                  <tr key={d.date_utc}>
                    <td className="mono" style={{ fontWeight: 600 }}>{d.date_utc}</td>
                    <td style={{ verticalAlign: 'middle' }}>
                      <div className="day-bar-track">
                        <div className="day-bar-fill" style={{ width: `${barPct}%` }} />
                      </div>
                    </td>
                    <td style={{ fontSize: 12.5, color: 'var(--ink-2)' }}>
                      {(d.services || []).map((sv) => (
                        <div key={sv.service} style={{ display: 'flex', justifyContent: 'space-between', gap: 12, padding: '1px 0' }}>
                          <span>{sv.service}</span>
                          <span className="mono">{fmt(sv.cost_usd, isNonUSD ? 2 : 4)}</span>
                        </div>
                      ))}
                    </td>
                    <td className="num">
                      <strong>{fmt(d.total_usd, 2)}</strong>
                    </td>
                    <td className="num" style={{ color: 'var(--ink-3)' }}>
                      ${d.total_usd}
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
          </div>
        )}
      </div>
    </div>
  );
}

export function SitesScreen({ costs, onRefresh }) {
  const { fmt } = useCurrency();
  const [form, setForm] = useState({ name: '', cloud_tag_key: 'Site', cloud_tag_value: '' });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [sentKey, markSent] = useSentState();

  async function handleAdd(e) {
    e.preventDefault();
    if (busy) return;
    setError('');
    setBusy(true);
    try {
      await api.createSite(form);
      setForm({ ...form, name: '', cloud_tag_value: '' });
      markSent('site');
      await onRefresh();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  async function handleRemove(site) {
    if (!window.confirm(`Remove site "${site.name}"? Its imported cloud costs will return to Unallocated.`)) {
      return;
    }
    setError('');
    try {
      await api.deleteSite(site.site_id);
      await onRefresh();
    } catch (err) {
      setError(err.message);
    }
  }

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Sites & Tag Allocation</h1>
          <div className="page-sub">
            Map each website, app, or client project to an activated AWS Cost Allocation Tag.
          </div>
        </div>
      </div>

      {error && <div className="banner-err">{error}</div>}

      <div className="split-2">
        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title">Register a Site</h2>
          </div>
          <div className="sheet-body">
            <form onSubmit={handleAdd}>
              <div className="field">
                <label htmlFor="site-name">Site or project name</label>
                <input
                  id="site-name"
                  className="input"
                  required
                  placeholder="e.g. Marketing Website"
                  value={form.name}
                  onChange={(e) => setForm({ ...form, name: e.target.value })}
                />
              </div>
              <div className="field">
                <label htmlFor="tag-key">Cloud tag key</label>
                <input
                  id="tag-key"
                  className="input mono"
                  required
                  placeholder="Site"
                  value={form.cloud_tag_key}
                  onChange={(e) => setForm({ ...form, cloud_tag_key: e.target.value })}
                />
              </div>
              <div className="field">
                <label htmlFor="tag-val">Cloud tag value</label>
                <input
                  id="tag-val"
                  className="input mono"
                  required
                  placeholder="marketing"
                  value={form.cloud_tag_value}
                  onChange={(e) => setForm({ ...form, cloud_tag_value: e.target.value })}
                />
                <div className="field-hint">
                  Remember to activate this tag key in AWS Billing &rarr; Cost allocation tags (takes up to 48h on AWS).
                </div>
              </div>
              <button
                type="submit"
                className={`btn ${sentKey === 'site' ? 'btn-sent' : ''}`}
                disabled={busy}
              >
                {busy ? 'Saving...' : sentKey === 'site' ? '✓ Site Added' : 'Add Site Mapping'}
              </button>
            </form>
          </div>
        </div>

        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title">Configured Sites ({costs?.sites?.length || 0})</h2>
          </div>
          {(costs?.sites || []).length === 0 ? (
            <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
              No sites registered yet. All imported AWS spend currently lands in Unallocated.
            </div>
          ) : (
            <div className="table-scroll">
              <table className="ledger-table">
                <thead>
                  <tr>
                    <th>Site</th>
                    <th>Tag Rule</th>
                  <th className="num">MTD Spend</th>
                  <th className="num">Action</th>
                </tr>
              </thead>
              <tbody>
                {(costs?.sites || []).map((s) => (
                  <tr key={s.site_id}>
                    <td>
                      <strong>{s.name}</strong>
                    </td>
                    <td>
                      <span className="tag">
                        {s.cloud_tag_key}={s.cloud_tag_value}
                      </span>
                    </td>
                    <td className="num">{fmt(s.cloud_cost, 2)}</td>
                    <td className="num">
                      <button
                        type="button"
                        className="btn btn-danger btn-sm"
                        onClick={() => handleRemove(s)}
                      >
                        Delete
                      </button>
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

const PROVIDER_META = {
  custom: {
    label: 'Any Domain',
    auth_type: 'manual',
    secret_ref: '',
    defaultInterval: 24,
    grantNote:
      'Have your own domain on Hostinger, Namecheap, GoDaddy, Render, DigitalOcean, Railway, Hetzner, Netlify, Shopify, WordPress, or a custom VPS? Track its hosting + annual domain renewal right here with zero DNS changes and zero .env tokens.',
    steps: [
      'Register your website under Sites & Tags (e.g. Name: MyShop, Tag: Site=myshop) so MIC maps costs and traffic to it.',
      'Enter your Domain Name, Host/Registrar name, Monthly Hosting Cost, and optional Annual Domain Renewal below — MIC pro-rates both daily into your ledger automatically.',
      'To track live visitors and Cost per Visitor on your domain, open Live Visitors and paste your 1-line pulse.js script inside <head> (works on WordPress, HTML, React, Next.js, Shopify, Webflow, or cPanel).',
      'Optional: Generate a Site API Key under Site API Keys if you also want to stream backend API calls or bandwidth events.'
    ],
    envExample: '',
    demoConfig: {
      domain_name: 'myshop.example.com',
      host_name: 'Hostinger / DigitalOcean',
      monthly_plan_usd: '12.00',
      annual_domain_usd: '14.00',
      site_tag_value: 'marketing',
      tag_key: 'Site'
    }
  },
  aws: {
    label: 'AWS',
    auth_type: 'iam_role',
    secret_ref: 'env:AWS_STS_ASSUME_ROLE',
    defaultInterval: 12,
    grantNote: 'Scoped cross-account STS AssumeRole with read-only Cost Explorer access and External ID guard.',
    steps: [
      'In AWS Billing Console, enable Cost Explorer (leave paid hourly/resource boxes unchecked) and activate IAM Access to Billing under Account settings.',
      'Under Billing -> Cost allocation tags, activate your tag key (e.g. Site or Project; AWS takes up to 48h on first activation).',
      'In AWS IAM -> Roles -> Create role (Custom trust policy), attach managed policy AWSBillingReadOnlyAccess and require your External ID in the trust JSON below.',
      'Keep your zero-privilege mic-sts-caller AWS keys in .env, then paste the Role ARN and External ID below.'
    ],
    envExample: 'AWS_ACCESS_KEY_ID=<mic-sts-caller-key>\nAWS_SECRET_ACCESS_KEY=<mic-sts-caller-secret>',
    demoConfig: {
      role_arn: 'arn:aws:iam::000000000000:role/demo-mic-readonly',
      external_id: 'mic-local-demo',
      tag_key: 'Site'
    }
  },
  cpanel: {
    label: 'cPanel',
    auth_type: 'token',
    secret_ref: 'env:CPANEL_API_TOKEN',
    defaultInterval: 6,
    grantNote: 'Connects to shared hosting cPanel UAPI (:2083) to pull live Disk Space (GB), Bandwidth (GB), and pro-rate your monthly hosting plan cost.',
    steps: [
      'Log into your shared hosting cPanel dashboard (usually https://yourdomain.com:2083 or via your host portal).',
      'Open Security -> Manage API Tokens -> click Create, name the token MIC, and copy the generated token.',
      'Open MIC .env and set CPANEL_API_TOKEN=<your_token> (Rule 7: raw tokens are never saved in PostgreSQL).',
      'Enter your cPanel Host URL, cPanel Username, Monthly Plan Cost (USD), and optional Site Tag Value below, then click Save & Sync Now.'
    ],
    envExample: 'CPANEL_API_TOKEN=<your-cpanel-uapi-token>',
    demoConfig: {
      cpanel_host: 'https://demo-shared.example.com:2083',
      cpanel_username: 'bisoyehost',
      monthly_plan_usd: '12.00',
      site_tag_value: 'marketing',
      tag_key: 'Site'
    }
  },
  vercel: {
    label: 'Vercel',
    auth_type: 'token',
    secret_ref: 'env:VERCEL_API_TOKEN',
    defaultInterval: 6,
    grantNote: 'Imports Vercel FOCUS billing charges (Functions, Fast Data Transfer, Edge). Note: Vercel billing exports typically lag 24-26 hours.',
    steps: [
      'In Vercel Dashboard, open Account Settings -> Tokens -> Create Token (scope to your Team with Billing / Viewer access).',
      'Save VERCEL_API_TOKEN=<your_token> inside MIC .env and reload mic-api.',
      'Go to Vercel Team Settings -> General, copy your Team ID (starts with team_...), and paste it below.',
      'Match project names or resource tags to your registered MIC site tag values for automatic per-site attribution.'
    ],
    envExample: 'VERCEL_API_TOKEN=<your-vercel-access-token>',
    demoConfig: {
      team_id: 'team_demo_mic',
      tag_key: 'Site'
    }
  },
  cloudflare: {
    label: 'Cloudflare',
    auth_type: 'token',
    secret_ref: 'env:CLOUDFLARE_API_TOKEN',
    defaultInterval: 6,
    grantNote: 'Reads Cloudflare account billing history and subscriptions (Workers, R2, WAF, Pages) using a read-only API token.',
    steps: [
      'In Cloudflare Dashboard, go to My Profile -> API Tokens -> Create Token -> Create Custom Token.',
      'Under Permissions, grant Account -> Billing -> Read only, then create and copy the token.',
      'Save CLOUDFLARE_API_TOKEN=<your_token> in MIC .env.',
      'Open any domain or Workers overview in Cloudflare, copy your 32-character Account ID from the right sidebar, and paste it below.'
    ],
    envExample: 'CLOUDFLARE_API_TOKEN=<your-cloudflare-billing-read-token>',
    demoConfig: {
      account_id: 'demo-cf-acct-01',
      tag_key: 'Site'
    }
  },
  gcp: {
    label: 'GCP',
    auth_type: 'export',
    secret_ref: 'env:GCP_ACCESS_TOKEN',
    defaultInterval: 6,
    grantNote: 'Queries Google Cloud Billing BigQuery Standard Usage Export grouped by UTC day, service, and resource label.',
    steps: [
      'In Google Cloud Console -> Billing -> Billing export, enable Standard usage cost export to a BigQuery dataset.',
      'Grant a service account Billing Account Viewer and BigQuery Data Viewer (read-only).',
      'Set GCP_ACCESS_TOKEN=<oauth_bearer_token> in MIC .env.',
      'Enter your GCP Project ID, BigQuery Dataset name, and Billing Export Table below (resource labels matching your Allocation Tag Key map automatically).'
    ],
    envExample: 'GCP_ACCESS_TOKEN=<gcp-readonly-oauth-token>',
    demoConfig: {
      project_id: 'demo-gcp-billing-01',
      bigquery_dataset: 'billing_export',
      billing_table: 'gcp_billing_export_v1',
      tag_key: 'Site'
    }
  },
  azure: {
    label: 'Azure',
    auth_type: 'oauth',
    secret_ref: 'env:AZURE_CLIENT_SECRET',
    defaultInterval: 6,
    grantNote: 'Queries Microsoft Cost Management daily actual cost using an Entra ID app with Cost Management Reader role.',
    steps: [
      'In Azure Portal -> Microsoft Entra ID -> App registrations, register a read-only app and copy its Application (client) ID and Directory (tenant) ID.',
      'Under Certificates & secrets, create a Client Secret and save AZURE_CLIENT_SECRET=<secret_value> in MIC .env.',
      'Open Azure Subscriptions -> select your Subscription -> Access control (IAM) -> Add role assignment -> assign Cost Management Reader to your app.',
      'Paste your Subscription ID, Tenant ID, and Client ID below.'
    ],
    envExample: 'AZURE_CLIENT_SECRET=<entra-app-client-secret>',
    demoConfig: {
      subscription_id: '00000000-0000-0000-0000-000000000001',
      tenant_id: 'demo-tenant-id',
      client_id: 'demo-client-id',
      tag_key: 'Site'
    }
  }
};

function ProviderIcon({ provider, size = 14 }) {
  const s = size;
  const common = { width: s, height: s, viewBox: '0 0 24 24', style: { flexShrink: 0, display: 'block' }, 'aria-hidden': 'true' };
  switch (provider) {
    case 'connected':
      return (
        <svg {...common} fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
          <rect x="3" y="3" width="7" height="7" rx="1.5" />
          <rect x="14" y="3" width="7" height="7" rx="1.5" />
          <rect x="3" y="14" width="7" height="7" rx="1.5" />
          <rect x="14" y="14" width="7" height="7" rx="1.5" />
        </svg>
      );
    case 'custom':
      return (
        <svg {...common} fill="none" stroke="#0d9488" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round">
          <circle cx="12" cy="12" r="9" />
          <line x1="3" y1="12" x2="21" y2="12" />
          <path d="M12 3a14.5 14.5 0 0 1 0 18 14.5 14.5 0 0 1 0-18z" />
        </svg>
      );
    case 'aws':
      return (
        <svg {...common} fill="none">
          <path d="M12 3L4.5 7.2v7.6L12 19l7.5-4.2V7.2L12 3z" stroke="currentColor" strokeWidth="1.8" strokeLinejoin="round" />
          <path d="M4.5 7.2L12 11.4l7.5-4.2M12 11.4V19" stroke="currentColor" strokeWidth="1.6" />
          <path d="M5 20.5c4.2 2.1 9.8 2.1 14 0" stroke="#FF9900" strokeWidth="2.2" strokeLinecap="round" />
        </svg>
      );
    case 'cpanel':
      return (
        <svg {...common} fill="none">
          <rect x="2.5" y="4" width="19" height="16" rx="4" fill="#FF6C2C" />
          <path d="M10.2 9.5a3 3 0 1 0 0 5M14 14.8V9.2h2.4a1.8 1.8 0 0 1 0 3.6H14" stroke="#ffffff" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" />
        </svg>
      );
    case 'vercel':
      return (
        <svg {...common} fill="currentColor">
          <polygon points="12,3.5 22,20.5 2,20.5" />
        </svg>
      );
    case 'cloudflare':
      return (
        <svg {...common} fill="#F38020">
          <path d="M17.6 18H7.2a4.4 4.4 0 0 1-.6-8.76A6 6 0 0 1 18.2 10.5a3.8 3.8 0 0 1-.6 7.5z" />
        </svg>
      );
    case 'gcp':
      return (
        <svg {...common} fill="none">
          <path d="M12 4a6.5 6.5 0 0 0-6.1 4.3A4.5 4.5 0 0 0 6.5 17h3v-3h-2a1.5 1.5 0 0 1 0-3h.8l.3-.8A3.5 3.5 0 0 1 12 7V4z" fill="#EA4335" />
          <path d="M12 4v3a3.5 3.5 0 0 1 3.4 2.7l.3.8h.8a1.5 1.5 0 0 1 0 3h-2v3h3a4.5 4.5 0 0 0 .6-8.96A6.5 6.5 0 0 0 12 4z" fill="#4285F4" />
          <rect x="9.5" y="14" width="5" height="3" fill="#34A853" />
          <circle cx="12" cy="11.5" r="1.8" fill="#FBBC05" />
        </svg>
      );
    case 'azure':
      return (
        <svg {...common} fill="#0078D4">
          <path d="M13.4 3.5L6.2 15.8h4.6l2.6-5.2 3.1 6.9H8.8l-1.5 2.5h14.2L13.4 3.5z" />
        </svg>
      );
    default:
      return null;
  }
}

function integrationSubtitle(intg) {
  const c = intg.config || {};
  switch (intg.provider) {
    case 'custom': {
      const bits = [];
      if (c.monthly_plan_usd && Number(c.monthly_plan_usd) > 0) bits.push(`$${c.monthly_plan_usd}/mo`);
      if (c.annual_domain_usd && Number(c.annual_domain_usd) > 0) bits.push(`$${c.annual_domain_usd}/yr domain`);
      return `${c.domain_name || 'Custom domain'} · ${c.host_name || 'Custom Host'}${bits.length ? ` (${bits.join(' + ')})` : ''}`;
    }
    case 'aws':
      return c.role_arn || 'AWS IAM Role';
    case 'gcp':
      return `${c.project_id || ''}.${c.bigquery_dataset || ''}.${c.billing_table || ''}`;
    case 'azure':
      return `Sub: ${c.subscription_id || ''}`;
    case 'cloudflare':
      return `Account: ${c.account_id || ''}`;
    case 'vercel':
      return `Team: ${c.team_id || ''}`;
    case 'cpanel':
      return `${c.cpanel_username || 'user'}@${c.cpanel_host || 'cpanel'}${c.monthly_plan_usd ? ` ($${c.monthly_plan_usd}/mo)` : ''}`;
    default:
      return intg.provider;
  }
}

export function IntegrationsScreen({ integrations, onRefresh, navigate }) {
  const [provider, setProvider] = useState(() => (integrations && integrations.length > 0 ? 'connected' : 'custom'));
  const [form, setForm] = useState({
    domain_name: '',
    host_name: '',
    annual_domain_usd: '',
    role_arn: '',
    external_id: '',
    project_id: '',
    bigquery_dataset: '',
    billing_table: '',
    subscription_id: '',
    tenant_id: '',
    client_id: '',
    account_id: '',
    team_id: '',
    cpanel_host: '',
    cpanel_username: '',
    monthly_plan_usd: '',
    site_tag_value: '',
    tag_key: 'Site',
    fx_rate_usd: '1',
    sync_interval_hours: 24
  });
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [showPolicyHelp, setShowPolicyHelp] = useState(true);

  const isConnectedSpace = provider === 'connected';
  const meta = PROVIDER_META[provider] || PROVIDER_META.custom;
  const countsByProvider = integrations.reduce((acc, item) => {
    const p = item.provider || 'other';
    acc[p] = (acc[p] || 0) + 1;
    return acc;
  }, {});
  const scopedIntegrations = isConnectedSpace
    ? integrations
    : integrations.filter((intg) => intg.provider === provider);
  const customDomainCount = countsByProvider.custom || 0;
  const cloudApiCount = Math.max(0, integrations.length - customDomainCount);
  const activeIntegrationCount = integrations.filter((i) => i.status === 'active').length;

  function handleProviderSwitch(nextProv) {
    setProvider(nextProv);
    setError('');
    setMessage('');
    if (PROVIDER_META[nextProv]) {
      setForm((prev) => ({
        ...prev,
        sync_interval_hours: PROVIDER_META[nextProv].defaultInterval
      }));
    }
  }

  async function handleSyncAll(listToSync) {
    const targets = Array.isArray(listToSync) && listToSync.length > 0 ? listToSync : integrations;
    if (busy || targets.length === 0) return;
    setError('');
    setMessage('');
    setBusy('sync-all');
    try {
      let totalLines = 0;
      let firstErr = null;
      for (const intg of targets) {
        try {
          const res = await api.syncIntegration(intg.id);
          totalLines += Number(res.lines_upserted || 0);
        } catch (e) {
          if (!firstErr) firstErr = e;
        }
      }
      await onRefresh();
      if (firstErr) {
        setError(firstErr.message);
      } else {
        setMessage(`Synced ${targets.length} connected account(s) (${totalLines} billing line(s) updated).`);
      }
    } finally {
      setBusy('');
    }
  }

  function fillDemo() {
    setForm((prev) => ({
      ...prev,
      ...meta.demoConfig,
      sync_interval_hours: meta.defaultInterval
    }));
  }

  async function handleConnect(e) {
    e.preventDefault();
    if (busy) return;
    setError('');
    setMessage('');
    setBusy('connect');
    try {
      let config = { tag_key: form.tag_key, fx_rate_usd: form.fx_rate_usd };
      if (provider === 'custom') {
        config = {
          domain_name: form.domain_name,
          host_name: form.host_name,
          monthly_plan_usd: form.monthly_plan_usd,
          annual_domain_usd: form.annual_domain_usd,
          site_tag_value: form.site_tag_value,
          tag_key: form.tag_key,
          fx_rate_usd: form.fx_rate_usd
        };
      } else if (provider === 'aws') {
        config = { role_arn: form.role_arn, external_id: form.external_id, tag_key: form.tag_key, fx_rate_usd: form.fx_rate_usd };
      } else if (provider === 'gcp') {
        config = { project_id: form.project_id, bigquery_dataset: form.bigquery_dataset, billing_table: form.billing_table, tag_key: form.tag_key, fx_rate_usd: form.fx_rate_usd };
      } else if (provider === 'azure') {
        config = { subscription_id: form.subscription_id, tenant_id: form.tenant_id, client_id: form.client_id, tag_key: form.tag_key, fx_rate_usd: form.fx_rate_usd };
      } else if (provider === 'cloudflare') {
        config = { account_id: form.account_id, tag_key: form.tag_key, fx_rate_usd: form.fx_rate_usd };
      } else if (provider === 'vercel') {
        config = { team_id: form.team_id, tag_key: form.tag_key, fx_rate_usd: form.fx_rate_usd };
      } else if (provider === 'cpanel') {
        config = {
          cpanel_host: form.cpanel_host,
          cpanel_username: form.cpanel_username,
          monthly_plan_usd: form.monthly_plan_usd,
          site_tag_value: form.site_tag_value,
          tag_key: form.tag_key,
          fx_rate_usd: form.fx_rate_usd
        };
      }

      await api.connectProvider(provider, {
        auth_type: meta.auth_type,
        sync_interval_hours: Number(form.sync_interval_hours) || meta.defaultInterval,
        secret_ref: meta.secret_ref,
        config
      });
      setForm({
        domain_name: '',
        host_name: '',
        annual_domain_usd: '',
        role_arn: '',
        external_id: '',
        project_id: '',
        bigquery_dataset: '',
        billing_table: '',
        subscription_id: '',
        tenant_id: '',
        client_id: '',
        account_id: '',
        team_id: '',
        cpanel_host: '',
        cpanel_username: '',
        monthly_plan_usd: '',
        site_tag_value: '',
        tag_key: 'Site',
        fx_rate_usd: '1',
        sync_interval_hours: meta.defaultInterval
      });
      setMessage(
        provider === 'custom'
          ? 'Custom domain & hosting plan saved and pro-rated into your Daily Ledger.'
          : `${meta.label} read-only billing connection saved.`
      );
      await onRefresh();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleSync(id) {
    if (busy) return;
    setError('');
    setMessage('');
    setBusy(`sync-${id}`);
    try {
      const res = await api.syncIntegration(id);
      setMessage(
        `Synced ${res.lines_upserted} ${String(res.provider || '').toUpperCase()} billing line(s) for ${res.period_start} to ${res.period_end} and captured ${res.snapshots_captured ?? 0} snapshot(s).`
      );
      await onRefresh();
    } catch (err) {
      setError(err.message);
      await onRefresh().catch(() => {});
    } finally {
      setBusy('');
    }
  }

  async function handleDelete(id) {
    if (!window.confirm('Disconnect this cloud integration and delete its imported cost rows?')) {
      return;
    }
    setError('');
    try {
      await api.deleteIntegration(id);
      await onRefresh();
    } catch (err) {
      setError(err.message);
    }
  }

  const tabLabel = (key, base) => (countsByProvider[key] ? `${base} (${countsByProvider[key]})` : base);

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Cloud, Domain &amp; Hosting Connections</h1>
          <div className="page-sub">
            Manage all connected websites &amp; cloud accounts in one space, or pick any provider tab to link and view that provider alone.
          </div>
        </div>
        {isConnectedSpace ? (
          <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
            {integrations.length > 0 && (
              <button
                type="button"
                className="btn btn-outline btn-sm"
                disabled={Boolean(busy)}
                onClick={() => handleSyncAll(integrations)}
              >
                {busy === 'sync-all' ? 'Syncing All...' : `Sync All (${integrations.length})`}
              </button>
            )}
            <button
              type="button"
              className="btn btn-sm"
              onClick={() => handleProviderSwitch('custom')}
            >
              + Link Domain / Host
            </button>
          </div>
        ) : (
          <button
            type="button"
            className="btn btn-outline btn-sm"
            onClick={() => setShowPolicyHelp(!showPolicyHelp)}
          >
            {showPolicyHelp ? `Hide ${meta.label} Instructions` : `How to Link ${meta.label}`}
          </button>
        )}
      </div>

      {error && <div className="banner-err">{error}</div>}
      {message && <div className="banner-ok">{message}</div>}

      <div style={{ marginBottom: 18 }}>
        <SlidingTabs
          value={provider}
          onChange={handleProviderSwitch}
          options={[
            { value: 'connected', label: `Connected (${integrations.length})`, icon: <ProviderIcon provider="connected" size={13} /> },
            { value: 'custom', label: tabLabel('custom', 'Any Domain'), icon: <ProviderIcon provider="custom" size={13} /> },
            { value: 'aws', label: tabLabel('aws', 'AWS'), icon: <ProviderIcon provider="aws" size={13} /> },
            { value: 'cpanel', label: tabLabel('cpanel', 'cPanel'), icon: <ProviderIcon provider="cpanel" size={13} /> },
            { value: 'vercel', label: tabLabel('vercel', 'Vercel'), icon: <ProviderIcon provider="vercel" size={13} /> },
            { value: 'cloudflare', label: tabLabel('cloudflare', 'Cloudflare'), icon: <ProviderIcon provider="cloudflare" size={13} /> },
            { value: 'gcp', label: tabLabel('gcp', 'GCP'), icon: <ProviderIcon provider="gcp" size={13} /> },
            { value: 'azure', label: tabLabel('azure', 'Azure'), icon: <ProviderIcon provider="azure" size={13} /> }
          ]}
        />
      </div>

      {isConnectedSpace ? (
        <div>
          <section className="summary-strip" aria-label="Connected Accounts Summary">
            <div className="summary-cell">
              <div className="cell-label">Total Connected</div>
              <div className="cell-figure">{integrations.length}</div>
              <div className="cell-sub">{activeIntegrationCount} active connection(s)</div>
            </div>
            <div className="summary-cell">
              <div className="cell-label">Connected Websites / Domains</div>
              <div className="cell-figure">{customDomainCount}</div>
              <div className="cell-sub">Custom domains &amp; fixed hosting plans</div>
            </div>
            <div className="summary-cell">
              <div className="cell-label">Connected Cloud Billing APIs</div>
              <div className="cell-figure">{cloudApiCount}</div>
              <div className="cell-sub">AWS, cPanel, Vercel, Cloudflare, GCP &amp; Azure</div>
            </div>
          </section>

          {integrations.length === 0 ? (
            <div className="sheet">
              <div className="sheet-body" style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 14, flexWrap: 'wrap' }}>
                <div>
                  <strong style={{ fontSize: 14.5 }}>No websites or cloud accounts connected yet</strong>
                  <div className="field-hint" style={{ marginTop: 3 }}>
                    Pick <strong>Any Domain</strong> to track any website/host with zero API keys, or pick <strong>AWS</strong>, <strong>cPanel</strong>, <strong>Vercel</strong>, <strong>Cloudflare</strong>, <strong>GCP</strong>, or <strong>Azure</strong> to link read-only billing.
                  </div>
                </div>
                <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                  <button type="button" className="btn btn-sm" onClick={() => handleProviderSwitch('custom')}>
                    + Link Any Domain
                  </button>
                  <button type="button" className="btn btn-outline btn-sm" onClick={() => handleProviderSwitch('aws')}>
                    + Link AWS / Cloud
                  </button>
                </div>
              </div>
            </div>
          ) : (
            <div style={{ display: 'grid', gap: 18 }}>
              {['custom', 'aws', 'cpanel', 'vercel', 'cloudflare', 'gcp', 'azure'].map((provKey) => {
                const group = integrations.filter((i) => i.provider === provKey);
                if (group.length === 0) return null;
                const pMeta = PROVIDER_META[provKey];
                return (
                  <div key={provKey} className="sheet">
                    <div className="sheet-head">
                      <div>
                        <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                          <ProviderIcon provider={provKey} size={16} />
                          <h2 className="sheet-title">{pMeta?.label || provKey.toUpperCase()} ({group.length})</h2>
                          <span className="tag tag-ok">Connected</span>
                        </div>
                      </div>
                      <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                        {group.length > 1 && (
                          <button
                            type="button"
                            className="btn btn-outline btn-sm"
                            disabled={Boolean(busy)}
                            onClick={() => handleSyncAll(group)}
                          >
                            Sync All {pMeta?.shortLabel || pMeta?.label || provKey.toUpperCase()}
                          </button>
                        )}
                        <button
                          type="button"
                          className="btn btn-outline btn-sm"
                          onClick={() => handleProviderSwitch(provKey)}
                        >
                          Open {provKey === 'custom' ? 'Any Domain' : pMeta?.label} Tab &rarr;
                        </button>
                      </div>
                    </div>
                    <div className="table-scroll">
                      <table className="ledger-table">
                        <thead>
                          <tr>
                            <th>{provKey === 'custom' ? 'Website / Domain & Host' : 'Account / Resource'}</th>
                            <th>Schedule</th>
                            <th className="num">Actions</th>
                          </tr>
                        </thead>
                        <tbody>
                          {group.map((intg) => (
                            <tr key={intg.id}>
                              <td>
                                <div style={{ display: 'flex', gap: 6, alignItems: 'center', flexWrap: 'wrap', marginBottom: 4 }}>
                                  <span className="tag" style={{ fontWeight: 600, display: 'inline-flex', alignItems: 'center', gap: 5 }}>
                                    <ProviderIcon provider={intg.provider} size={12} />
                                    {pMeta?.label || String(intg.provider || '').toUpperCase()}
                                  </span>
                                  <span className={`tag ${intg.status === 'active' ? 'tag-ok' : 'tag-err'}`}>
                                    {intg.status}
                                  </span>
                                </div>
                                <div className="mono" style={{ fontSize: 12, wordBreak: 'break-all', fontWeight: 600 }}>
                                  {integrationSubtitle(intg)}
                                </div>
                                <div className="field-hint" style={{ marginTop: 4 }}>
                                  Last synced: {fmtTimestamp(intg.last_synced_at)}
                                </div>
                                {intg.last_error && (
                                  <div className="inline-err" style={{ marginTop: 6 }}>
                                    {intg.last_error}
                                  </div>
                                )}
                              </td>
                              <td style={{ whiteSpace: 'nowrap', fontSize: 12.5, color: 'var(--ink-2)' }}>
                                Every {intg.sync_interval_hours}h
                                <div className="field-hint">Tag: {intg.config?.tag_key || 'None'}</div>
                              </td>
                              <td className="num" style={{ whiteSpace: 'nowrap' }}>
                                <div style={{ display: 'inline-flex', gap: 6 }}>
                                  <button
                                    type="button"
                                    className="btn btn-sm"
                                    disabled={busy === `sync-${intg.id}` || busy === 'sync-all'}
                                    onClick={() => handleSync(intg.id)}
                                  >
                                    {busy === `sync-${intg.id}` ? 'Syncing...' : 'Sync Now'}
                                  </button>
                                  <button
                                    type="button"
                                    className="btn btn-danger btn-sm"
                                    onClick={() => handleDelete(intg.id)}
                                  >
                                    Disconnect
                                  </button>
                                </div>
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      ) : (
        <>
      {showPolicyHelp && (
        <div className="sheet" style={{ marginBottom: 20 }}>
          <div className="sheet-head">
            <h2 className="sheet-title">
              {provider === 'custom'
                ? 'How to Link Any Custom Domain or Hosting Provider to MIC'
                : `How to Link ${meta.label} to MIC`}
            </h2>
            <span className={`tag ${provider === 'custom' ? 'tag-ok' : 'mono'}`}>
              {provider === 'custom' ? 'Zero DNS changes · No .env needed' : meta.secret_ref}
            </span>
          </div>
          <div className="sheet-body">
            <p style={{ marginTop: 0, marginBottom: 10, color: 'var(--ink-2)', fontSize: 13 }}>{meta.grantNote}</p>
            <ol style={{ margin: '0 0 12px', paddingLeft: 20, display: 'grid', gap: 6, fontSize: 13, color: 'var(--ink)' }}>
              {(meta.steps || []).map((st, idx) => (
                <li key={idx}>{st}</li>
              ))}
            </ol>
            {provider === 'custom' && navigate && (
              <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', marginTop: 6 }}>
                <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/sites')}>
                  1. Register Site &rarr;
                </button>
                <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/visitors')}>
                  2. Copy 1-Line pulse.js Tag &rarr;
                </button>
                <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/keys')}>
                  3. Optional Site API Key &rarr;
                </button>
              </div>
            )}
            {meta.envExample && (
              <pre className="code-block code-block-env" style={{ marginBottom: provider === 'aws' ? 10 : 0 }}>
                {`# MIC .env (never stored in DB):\n${meta.envExample}`}
              </pre>
            )}
            {provider === 'aws' && (
              <pre className="code-block">
{`{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Principal": { "AWS": "arn:aws:iam::<ACCOUNT_ID>:user/mic-sts-caller" },
    "Action": "sts:AssumeRole",
    "Condition": { "StringEquals": { "sts:ExternalId": "<YOUR_EXTERNAL_ID>" } }
  }]
}`}
              </pre>
            )}
          </div>
        </div>
      )}

      <div className="split-2">
        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title" style={{ display: 'inline-flex', alignItems: 'center', gap: 7 }}>
              <ProviderIcon provider={provider} size={16} />
              <span>Connect {meta.label} Billing</span>
            </h2>
            <button type="button" className="btn btn-outline btn-sm" onClick={fillDemo}>
              Fill Sandbox Demo
            </button>
          </div>
          <div className="sheet-body">
            <form onSubmit={handleConnect}>
              {provider === 'custom' && (
                <>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="cu-dom">Your Domain Name</label>
                      <input
                        id="cu-dom"
                        className="input mono"
                        required
                        placeholder="e.g. mybusiness.com"
                        value={form.domain_name}
                        onChange={(e) => setForm({ ...form, domain_name: e.target.value })}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="cu-host">Hosting Provider / Registrar</label>
                      <input
                        id="cu-host"
                        className="input"
                        required
                        placeholder="e.g. Hostinger, DigitalOcean, Render, WordPress"
                        value={form.host_name}
                        onChange={(e) => setForm({ ...form, host_name: e.target.value })}
                      />
                    </div>
                  </div>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="cu-monthly">Monthly Hosting Cost (USD)</label>
                      <input
                        id="cu-monthly"
                        className="input mono"
                        placeholder="e.g. 12.00 (or 0 if free tier)"
                        value={form.monthly_plan_usd}
                        onChange={(e) => setForm({ ...form, monthly_plan_usd: e.target.value })}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="cu-annual">Annual Domain Renewal (USD, optional)</label>
                      <input
                        id="cu-annual"
                        className="input mono"
                        placeholder="e.g. 14.00/yr"
                        value={form.annual_domain_usd}
                        onChange={(e) => setForm({ ...form, annual_domain_usd: e.target.value })}
                      />
                    </div>
                  </div>
                  <div className="field">
                    <label htmlFor="cu-tagval">Target Site Tag Value (optional)</label>
                    <input
                      id="cu-tagval"
                      className="input mono"
                      placeholder="Leave blank to split across all sites, or enter e.g. myshop"
                      value={form.site_tag_value}
                      onChange={(e) => setForm({ ...form, site_tag_value: e.target.value })}
                    />
                    <div className="field-hint">
                      MIC automatically pro-rates your monthly hosting + annual domain renewal into daily ledger entries and benchmarks them against Cloudflare, VPS, cPanel, Vercel, and AWS under Savings Tips.
                    </div>
                  </div>
                </>
              )}

              {provider === 'aws' && (
                <>
                  <div className="field">
                    <label htmlFor="aws-arn">Read-only IAM Role ARN</label>
                    <div className="input-tick-wrap">
                      <input
                        id="aws-arn"
                        className="input mono"
                        required
                        placeholder="arn:aws:iam::123456789012:role/mic-billing-readonly"
                        value={form.role_arn}
                        onChange={(e) => setForm({ ...form, role_arn: e.target.value })}
                      />
                      <ValidTick show={/^arn:aws:iam::\d{12}:role\/.+$/.test(form.role_arn.trim())} />
                    </div>
                  </div>
                  <div className="field">
                    <label htmlFor="aws-ext">External ID</label>
                    <input
                      id="aws-ext"
                      className="input mono"
                      required
                      placeholder="mic-external-id"
                      value={form.external_id}
                      onChange={(e) => setForm({ ...form, external_id: e.target.value })}
                    />
                  </div>
                </>
              )}

              {provider === 'gcp' && (
                <>
                  <div className="field">
                    <label htmlFor="gcp-proj">GCP Project ID</label>
                    <input
                      id="gcp-proj"
                      className="input mono"
                      required
                      placeholder="my-billing-project"
                      value={form.project_id}
                      onChange={(e) => setForm({ ...form, project_id: e.target.value })}
                    />
                  </div>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="gcp-ds">BigQuery Dataset</label>
                      <input
                        id="gcp-ds"
                        className="input mono"
                        required
                        placeholder="billing_export"
                        value={form.bigquery_dataset}
                        onChange={(e) => setForm({ ...form, bigquery_dataset: e.target.value })}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="gcp-tbl">Billing Export Table</label>
                      <input
                        id="gcp-tbl"
                        className="input mono"
                        required
                        placeholder="gcp_billing_export_v1"
                        value={form.billing_table}
                        onChange={(e) => setForm({ ...form, billing_table: e.target.value })}
                      />
                    </div>
                  </div>
                </>
              )}

              {provider === 'azure' && (
                <>
                  <div className="field">
                    <label htmlFor="az-sub">Azure Subscription ID</label>
                    <input
                      id="az-sub"
                      className="input mono"
                      required
                      placeholder="xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"
                      value={form.subscription_id}
                      onChange={(e) => setForm({ ...form, subscription_id: e.target.value })}
                    />
                  </div>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="az-ten">Entra Tenant ID</label>
                      <input
                        id="az-ten"
                        className="input mono"
                        placeholder="tenant-uuid"
                        value={form.tenant_id}
                        onChange={(e) => setForm({ ...form, tenant_id: e.target.value })}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="az-cli">App Client ID</label>
                      <input
                        id="az-cli"
                        className="input mono"
                        placeholder="client-uuid"
                        value={form.client_id}
                        onChange={(e) => setForm({ ...form, client_id: e.target.value })}
                      />
                    </div>
                  </div>
                </>
              )}

              {provider === 'cloudflare' && (
                <div className="field">
                  <label htmlFor="cf-acct">Cloudflare Account ID</label>
                  <input
                    id="cf-acct"
                    className="input mono"
                    required
                    placeholder="32-char Cloudflare account ID"
                    value={form.account_id}
                    onChange={(e) => setForm({ ...form, account_id: e.target.value })}
                  />
                </div>
              )}

              {provider === 'vercel' && (
                <div className="field">
                  <label htmlFor="vc-team">Vercel Team ID</label>
                  <input
                    id="vc-team"
                    className="input mono"
                    required
                    placeholder="team_xxxxxxxxxxxx"
                    value={form.team_id}
                    onChange={(e) => setForm({ ...form, team_id: e.target.value })}
                  />
                </div>
              )}

              {provider === 'cpanel' && (
                <>
                  <div className="field">
                    <label htmlFor="cp-host">cPanel Host URL (:2083)</label>
                    <input
                      id="cp-host"
                      className="input mono"
                      required
                      placeholder="https://yourdomain.com:2083"
                      value={form.cpanel_host}
                      onChange={(e) => setForm({ ...form, cpanel_host: e.target.value })}
                    />
                  </div>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="cp-user">cPanel Username</label>
                      <input
                        id="cp-user"
                        className="input mono"
                        required
                        placeholder="e.g. bisoyehost"
                        value={form.cpanel_username}
                        onChange={(e) => setForm({ ...form, cpanel_username: e.target.value })}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="cp-plan">Monthly Plan Cost (USD)</label>
                      <input
                        id="cp-plan"
                        className="input mono"
                        placeholder="e.g. 12.00"
                        value={form.monthly_plan_usd}
                        onChange={(e) => setForm({ ...form, monthly_plan_usd: e.target.value })}
                      />
                    </div>
                  </div>
                  <div className="field">
                    <label htmlFor="cp-tagval">Target Site Tag Value (optional)</label>
                    <input
                      id="cp-tagval"
                      className="input mono"
                      placeholder="Leave blank to split plan across all sites, or enter e.g. marketing"
                      value={form.site_tag_value}
                      onChange={(e) => setForm({ ...form, site_tag_value: e.target.value })}
                    />
                    <div className="field-hint">
                      Sync pulls live cPanel Disk Space (<span className="mono">storage_snapshot</span> GB) &amp; Bandwidth (<span className="mono">bandwidth</span> GB) into Live Usage and pro-rates your monthly plan into the Daily Ledger.
                    </div>
                  </div>
                </>
              )}

              <div className="form-grid-3">
                <div className="field">
                  <label htmlFor="prov-tag">Allocation Tag Key</label>
                  <input
                    id="prov-tag"
                    className="input mono"
                    placeholder="Site"
                    value={form.tag_key}
                    onChange={(e) => setForm({ ...form, tag_key: e.target.value })}
                  />
                </div>
                <div className="field">
                  <label htmlFor="prov-int">Sync Cadence (h)</label>
                  <input
                    id="prov-int"
                    className="input mono"
                    type="number"
                    min={1}
                    max={168}
                    value={form.sync_interval_hours}
                    onChange={(e) => setForm({ ...form, sync_interval_hours: e.target.value })}
                  />
                </div>
                <div className="field">
                  <label htmlFor="prov-fx">FX to USD</label>
                  <input
                    id="prov-fx"
                    className="input mono"
                    placeholder="1"
                    value={form.fx_rate_usd}
                    onChange={(e) => setForm({ ...form, fx_rate_usd: e.target.value })}
                  />
                </div>
              </div>
              <div className="field-hint" style={{ marginBottom: 12 }}>
                {provider === 'custom'
                  ? 'No API token, DNS edit, or domain transfer required — saves and syncs directly into your Daily Ledger.'
                  : <>Secret reference stored in DB: <span className="mono">{meta.secret_ref}</span> (Rule 7: raw tokens live only in <span className="mono">.env</span>).</>}
              </div>
              <button type="submit" className="btn" disabled={busy === 'connect'}>
                {busy === 'connect' ? 'Connecting...' : `Save ${meta.label} Connection`}
              </button>
            </form>
          </div>
        </div>

        <div className="sheet">
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title" style={{ display: 'inline-flex', alignItems: 'center', gap: 7 }}>
                <ProviderIcon provider={provider} size={16} />
                <span>Connected {meta.label} ({scopedIntegrations.length})</span>
              </h2>
              <div className="field-hint">
                Showing only {meta.label} connections.
              </div>
            </div>
            {integrations.length > scopedIntegrations.length && (
              <button
                type="button"
                className="btn btn-outline btn-sm"
                onClick={() => handleProviderSwitch('connected')}
              >
                All Connected ({integrations.length})
              </button>
            )}
          </div>
          {scopedIntegrations.length === 0 ? (
            <div className="sheet-body" style={{ color: 'var(--ink-3)', fontSize: 13.5 }}>
              No <strong>{meta.label}</strong> connections linked yet. Use the form on the left to add your first {meta.label} connection.
            </div>
          ) : (
            <div className="table-scroll">
              <table className="ledger-table">
                <thead>
                  <tr>
                    <th>{provider === 'custom' ? 'Domain &amp; Host' : 'Account / Resource'}</th>
                    <th>Schedule</th>
                    <th className="num">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {scopedIntegrations.map((intg) => (
                    <tr key={intg.id}>
                      <td>
                        <div style={{ display: 'flex', gap: 6, alignItems: 'center', flexWrap: 'wrap', marginBottom: 4 }}>
                          <span className="tag" style={{ fontWeight: 600, display: 'inline-flex', alignItems: 'center', gap: 5 }}>
                            <ProviderIcon provider={intg.provider} size={12} />
                            {PROVIDER_META[intg.provider]?.label || String(intg.provider || '').toUpperCase()}
                          </span>
                          <span className={`tag ${intg.status === 'active' ? 'tag-ok' : 'tag-err'}`}>
                            {intg.status}
                          </span>
                        </div>
                        <div className="mono" style={{ fontSize: 12, wordBreak: 'break-all', fontWeight: 600 }}>
                          {integrationSubtitle(intg)}
                        </div>
                        <div className="field-hint" style={{ marginTop: 4 }}>
                          Last synced: {fmtTimestamp(intg.last_synced_at)}
                        </div>
                        {intg.last_error && (
                          <div className="inline-err" style={{ marginTop: 6 }}>
                            {intg.last_error}
                          </div>
                        )}
                      </td>
                      <td style={{ whiteSpace: 'nowrap', fontSize: 12.5, color: 'var(--ink-2)' }}>
                        Every {intg.sync_interval_hours}h
                        <div className="field-hint">Tag: {intg.config?.tag_key || 'None'}</div>
                      </td>
                      <td className="num" style={{ whiteSpace: 'nowrap' }}>
                        <div style={{ display: 'inline-flex', gap: 6 }}>
                          <button
                            type="button"
                            className="btn btn-sm"
                            disabled={busy === `sync-${intg.id}`}
                            onClick={() => handleSync(intg.id)}
                          >
                            {busy === `sync-${intg.id}` ? 'Syncing...' : 'Sync Now'}
                          </button>
                          <button
                            type="button"
                            className="btn btn-danger btn-sm"
                            onClick={() => handleDelete(intg.id)}
                          >
                            Disconnect
                          </button>
                        </div>
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
        </div>
      </div>
        </>
      )}
    </div>
  );
}

export function SettingsScreen({ user, costs, integrations, navigate, onUserUpdated, onAccountDeleted }) {
  const [profile, setProfile] = useState({
    name: user?.name || '',
    raw_retention_days: user?.raw_retention_days || 90,
    display_currency: user?.display_currency || 'USD',
    custom_fx_rate: user?.custom_fx_rate || ''
  });
  const [passwords, setPasswords] = useState({ current_password: '', new_password: '' });
  const [confirmDelete, setConfirmDelete] = useState('');
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');

  const selectedCurrMeta =
    SUPPORTED_CURRENCIES.find((c) => c.code === profile.display_currency) || SUPPORTED_CURRENCIES[0];
  const canCustomFX = Boolean(user?.plan_limits?.custom_fx_enabled);
  const previewFX =
    profile.display_currency === 'USD'
      ? 1
      : Number(profile.custom_fx_rate) > 0
      ? Number(profile.custom_fx_rate)
      : selectedCurrMeta.reference_fx;

  async function saveProfile(e) {
    e.preventDefault();
    if (busy) return;
    setError('');
    setMessage('');
    setBusy('profile');
    try {
      const payload = {
        name: profile.name,
        raw_retention_days: Number(profile.raw_retention_days) || 90,
        display_currency: profile.display_currency
      };
      if (canCustomFX || profile.display_currency === 'USD') {
        payload.custom_fx_rate = profile.display_currency === 'USD' ? '' : String(profile.custom_fx_rate || '').trim();
      }
      const updated = await api.updateAccount(payload);
      onUserUpdated(updated);
      setProfile({
        name: updated.name || '',
        raw_retention_days: updated.raw_retention_days || 90,
        display_currency: updated.display_currency || 'USD',
        custom_fx_rate: updated.custom_fx_rate || ''
      });
      setMessage(`Account & currency preferences saved (${updated.display_currency || 'USD'}).`);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function savePassword(e) {
    e.preventDefault();
    if (busy) return;
    setError('');
    setMessage('');
    setBusy('pw');
    try {
      await api.changePassword(passwords);
      setPasswords({ current_password: '', new_password: '' });
      setMessage('Password updated and other sessions revoked.');
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  function exportJSON() {
    const payload = {
      exported_at: new Date().toISOString(),
      account: user,
      integrations,
      month_to_date_costs: costs
    };
    const blob = new Blob([JSON.stringify(payload, null, 2)], { type: 'application/json' });
    const url = URL.createObjectURL(blob);
    const a = document.createElement('a');
    a.href = url;
    a.download = `mic-export-${new Date().toISOString().slice(0, 10)}.json`;
    a.click();
    URL.revokeObjectURL(url);
  }

  async function handleDeleteAccount(e) {
    e.preventDefault();
    if (confirmDelete.trim().toLowerCase() !== user.email.toLowerCase()) {
      setError('Type your exact account email to confirm permanent deletion.');
      return;
    }
    setBusy('delete');
    setError('');
    try {
      await api.deleteAccount();
      onAccountDeleted();
    } catch (err) {
      setError(err.message);
      setBusy('');
    }
  }

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Account & Data Settings</h1>
          <div className="page-sub">
            Manage profile details, raw event retention policy, JSON export, and permanent account deletion.
          </div>
        </div>
        <button type="button" className="btn btn-outline btn-sm" onClick={exportJSON}>
          Export Ledger JSON
        </button>
      </div>

      {error && <div className="banner-err">{error}</div>}
      {message && <div className="banner-ok">{message}</div>}

      <div className="split-2" style={{ marginBottom: 22 }}>
        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title">Profile, Currency &amp; Retention</h2>
            <span className="tag">{profile.display_currency}</span>
          </div>
          <div className="sheet-body">
            <form onSubmit={saveProfile}>
              <div className="field">
                <label htmlFor="set-email">Account email</label>
                <input id="set-email" className="input mono" value={user.email} disabled />
              </div>
              <div className="field">
                <label htmlFor="set-name">Display name</label>
                <input
                  id="set-name"
                  className="input"
                  value={profile.name}
                  onChange={(e) => setProfile({ ...profile, name: e.target.value })}
                  placeholder="Bisoye's Studio"
                />
              </div>

              <div className="form-grid-2">
                <div className="field">
                  <label htmlFor="set-curr">Display Currency</label>
                  <select
                    id="set-curr"
                    className="select"
                    value={profile.display_currency}
                    onChange={(e) => setProfile({ ...profile, display_currency: e.target.value })}
                  >
                    {SUPPORTED_CURRENCIES.map((c) => (
                      <option key={c.code} value={c.code}>
                        {c.code} ({c.symbol.trim()}) — {c.name}
                      </option>
                    ))}
                  </select>
                </div>

                <div className="field">
                  <label htmlFor="set-fx">Custom Bank / Card FX (per 1 USD)</label>
                  <input
                    id="set-fx"
                    className="input mono"
                    disabled={profile.display_currency === 'USD' || !canCustomFX}
                    placeholder={
                      profile.display_currency === 'USD'
                        ? '1.00 (USD base)'
                        : `Default ${selectedCurrMeta.reference_fx}`
                    }
                    value={profile.display_currency === 'USD' ? '' : profile.custom_fx_rate}
                    onChange={(e) => setProfile({ ...profile, custom_fx_rate: e.target.value })}
                  />
                </div>
              </div>
              <div className="field-hint" style={{ marginTop: -6, marginBottom: 14 }}>
                {profile.display_currency === 'USD' ? (
                  'All cloud charges are stored in exact 8-decimal USD. Switch currency anytime to view totals in NGN, GBP, EUR, CAD, AUD, ZAR, KES, or GHS.'
                ) : (
                  <>
                    Live preview: <strong className="mono">$10.00 USD = {selectedCurrMeta.symbol}{(10 * previewFX).toLocaleString(undefined, { minimumFractionDigits: 2, maximumFractionDigits: 2 })}</strong>{' '}
                    (rate: {previewFX} {profile.display_currency}/USD).{' '}
                    {!canCustomFX && (
                      <>
                        Custom virtual-card/bank FX rates unlock on{' '}
                        <button
                          type="button"
                          onClick={() => navigate && navigate('/app/billing')}
                          style={{ border: 'none', background: 'none', padding: 0, color: 'var(--ink)', textDecoration: 'underline', cursor: 'pointer', fontSize: 'inherit' }}
                        >
                          Pro &amp; Agency
                        </button>
                        .
                      </>
                    )}
                  </>
                )}
              </div>

              <div className="field">
                <label htmlFor="set-ret">Raw event retention after rollup (days)</label>
                <input
                  id="set-ret"
                  className="input mono"
                  type="number"
                  min={7}
                  max={3650}
                  value={profile.raw_retention_days}
                  onChange={(e) => setProfile({ ...profile, raw_retention_days: e.target.value })}
                />
                <div className="field-hint">
                  v4 Master Spec default is 90 days after hourly rollup completion.
                </div>
              </div>
              <button type="submit" className="btn" disabled={busy === 'profile'}>
                {busy === 'profile' ? 'Saving...' : 'Save Preferences'}
              </button>
            </form>
          </div>
        </div>

        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title">Change Password</h2>
          </div>
          <div className="sheet-body">
            <form onSubmit={savePassword}>
              <div className="field">
                <label htmlFor="pw-cur">Current password</label>
                <PasswordInput
                  id="pw-cur"
                  autoComplete="current-password"
                  minLength={1}
                  value={passwords.current_password}
                  onChange={(e) => setPasswords({ ...passwords, current_password: e.target.value })}
                />
              </div>
              <div className="field">
                <label htmlFor="pw-new">New password (min 8 chars)</label>
                <PasswordInput
                  id="pw-new"
                  autoComplete="new-password"
                  value={passwords.new_password}
                  onChange={(e) => setPasswords({ ...passwords, new_password: e.target.value })}
                />
              </div>
              <button type="submit" className="btn btn-outline" disabled={busy === 'pw'}>
                {busy === 'pw' ? 'Updating...' : 'Update Password'}
              </button>
            </form>
          </div>
        </div>
      </div>

      <div className="sheet" style={{ borderColor: 'var(--err)' }}>
        <div className="sheet-head">
          <h2 className="sheet-title" style={{ color: 'var(--err)' }}>Delete Account & All Stored Data</h2>
        </div>
        <div className="sheet-body">
          <p style={{ marginTop: 0, color: 'var(--ink-2)', fontSize: 13.5 }}>
            Permanently deletes your MIC login, active sessions, site tag rules, cloud role references, and all imported cost records from PostgreSQL. Your actual AWS account is never touched.
          </p>
          <form onSubmit={handleDeleteAccount} style={{ maxWidth: 420 }}>
            <div className="field">
              <label htmlFor="del-confirm">
                Type <span className="mono">{user.email}</span> to confirm deletion
              </label>
              <input
                id="del-confirm"
                className="input mono"
                placeholder={user.email}
                value={confirmDelete}
                onChange={(e) => setConfirmDelete(e.target.value)}
              />
            </div>
            <button type="submit" className="btn btn-danger" disabled={busy === 'delete'}>
              {busy === 'delete' ? 'Deleting...' : 'Permanently Delete Account'}
            </button>
          </form>
        </div>
      </div>
    </div>
  );
}
