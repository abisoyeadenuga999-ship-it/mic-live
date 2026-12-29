import React, { useCallback, useEffect, useMemo, useState } from 'react';
import { api } from '../api/client';
import { CountUp, ShimmerRows } from '../components/MicroUI';
import { useCurrency } from '../utils/currency';

const CATEGORY_LABELS = {
  platform_switch: 'Cheaper Platform',
  idle_cleanup: 'Idle / Untagged Burn',
  zombie_site: 'Zero-Traffic Spend',
  unit_economics: 'Unit Economics'
};

const WASTE_LABELS = {
  hidden_idle_service: 'Idle Infrastructure',
  flatline_burn: 'Flat-Line Zero-Traffic Charge',
  duplicate_stack: 'Duplicate / Overlapping Service',
  bloated_storage_logs: 'Old Logs / Snapshots Bloat',
  orphaned_line: 'Untagged / Orphaned Service'
};

const DEFAULT_PARTNER_META = {
  Cloudflare: {
    partner_url: 'https://workers.cloudflare.com/',
    action_label: 'Compare Tier',
    is_partner: false
  },
  'Cloud VPS': {
    partner_url: 'https://whogohost.com/hosting/vps/?aff=14129',
    action_label: 'View Linux VPS',
    is_partner: true
  },
  'cPanel Shared': {
    partner_url: 'https://whogohost.com/hosting/web-hosting?aff=14129',
    action_label: 'View cPanel Plans',
    is_partner: true
  },
  Vercel: {
    partner_url: 'https://vercel.com/pricing',
    action_label: 'Compare Tier',
    is_partner: false
  },
  AWS: {
    partner_url: 'https://aws.amazon.com/pricing/',
    action_label: 'Compare Tier',
    is_partner: false
  }
};

function buildMigrationMailto({ siteName, currentPlatform, targetPlatform, currentSpendText, savingsText, workloadNote }) {
  const subject = siteName
    ? `Zero-Downtime Migration Inquiry — ${siteName} (${currentPlatform || 'Cloud'} to ${targetPlatform || 'Lower-Cost Tier'})`
    : 'Zero-Downtime Cloud Migration & Cost Reduction Inquiry (via MIC)';
  const lines = [
    'Hello MIC Cloud Engineering Team,',
    '',
    'I would like a quote/plan for a zero-downtime hosting migration:',
    siteName ? `- Site / Workload: ${siteName}` : '- Workload: MIC Workspace Stack',
    currentPlatform ? `- Current Stack: ${currentPlatform} (${currentSpendText || 'see ledger'})` : `- Current Projected Spend: ${currentSpendText || 'see ledger'}`,
    targetPlatform ? `- Target Platform: ${targetPlatform}` : '',
    savingsText ? `- Estimated Monthly Savings: ~${savingsText}/mo` : '',
    workloadNote ? `- Metered Usage: ${workloadNote}` : '',
    '',
    'Please share the next steps and one-time migration estimate.'
  ].filter(Boolean);
  return `mailto:myincurredcost@gmail.com?subject=${encodeURIComponent(subject)}&body=${encodeURIComponent(lines.join('\n'))}`;
}

// Client-side instant "What-If" estimator matching the backend 5-platform model
function estimatePlatforms(bwGB, storageGB, monthlyRequests, serverMatrix) {
  const bw = Math.max(0, Number(bwGB) || 0);
  const st = Math.max(0, Number(storageGB) || 0);
  const req = Math.max(0, Number(monthlyRequests) || 0);

  let cf = 0;
  let cfTier = 'Free Tier (Workers + R2)';
  if (st > 10 || req > 2000000 || bw > 100) {
    cf = 5 + Math.max(0, st - 10) * 0.015 + (Math.max(0, req - 10000000) / 1000000) * 0.3;
    cfTier = 'Workers Paid ($5) + R2 ($0 egress)';
  }

  let vps = 6;
  let vpsTier = '2 vCPU / 4 GB VPS ($6/mo)';
  if (st > 40 || bw > 1000 || req > 5000000) {
    vps = 12;
    vpsTier = '4 vCPU / 8 GB VPS ($12/mo)';
  }
  if (st > 120 || bw > 5000) {
    vps = 24;
    vpsTier = '8 vCPU / 16 GB VPS ($24/mo)';
  }

  let cp = 6;
  let cpTier = 'Starter Shared cPanel ($6/mo)';
  if (st > 10 || bw > 100) {
    cp = 12;
    cpTier = 'Standard Shared cPanel ($12/mo)';
  }
  if (st > 50 || bw > 500) {
    cp = 24;
    cpTier = 'Business Shared cPanel ($24/mo)';
  }

  let vc = 20;
  let vcTier = 'Vercel Pro ($20/mo, 1 TB transfer)';
  if (bw <= 50 && st <= 1 && req <= 500000) {
    vc = 0;
    vcTier = 'Vercel Hobby ($0, personal/small)';
  } else if (bw > 1000) {
    vc += (bw - 1000) * 0.15;
  }

  let aws = 18 + Math.max(0, st - 20) * 0.08 + Math.max(0, bw - 100) * 0.09;
  let awsTier = 'EC2/EBS + Public IPv4 + Egress';
  if (req > 3000000) {
    aws += 16;
    awsTier = 'EC2 + ALB + EBS + Egress';
  }

  const serverLookup = {};
  (serverMatrix || []).forEach((row) => {
    serverLookup[row.platform] = row;
  });

  const list = [
    { platform: 'Cloudflare', tier_label: cfTier, val: cf, best_for: 'Zero egress fees, static sites, edge APIs & R2 storage' },
    { platform: 'Cloud VPS', tier_label: vpsTier, val: vps, best_for: 'Full-stack Docker apps, predictable flat billing & high transfer' },
    { platform: 'cPanel Shared', tier_label: cpTier, val: cp, best_for: 'WordPress, PHP & bundled email + domains on a fixed plan' },
    { platform: 'Vercel', tier_label: vcTier, val: vc, best_for: 'Next.js / React teams wanting zero-config git previews' },
    { platform: 'AWS', tier_label: awsTier, val: aws, best_for: 'Enterprise compliance, private VPCs & specialized cloud services' }
  ];

  const minVal = Math.min(...list.map((x) => x.val));
  return list.map((x) => {
    const srv = serverLookup[x.platform];
    const def = DEFAULT_PARTNER_META[x.platform] || {};
    return {
      ...x,
      partner_url: srv?.partner_url || def.partner_url || '',
      action_label: srv?.action_label || def.action_label || 'Compare Tier',
      is_partner: Boolean(srv?.is_partner ?? def.is_partner),
      monthly_usd: x.val.toFixed(2),
      cheapest: x.val === minVal
    };
  });
}

export function SavingsScreen({ user, navigate }) {
  const { symbol: currSymbol, isNonUSD, convert, fmt } = useCurrency();
  const [data, setData] = useState(null);
  const [waste, setWaste] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');
  const [sim, setSim] = useState({ bw: '25', st: '5', req: '50000' });
  const [customSim, setCustomSim] = useState(false);

  const loadSavings = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const [res, wRes] = await Promise.all([
        api.getSavings(),
        api.getWaste().catch(() => null)
      ]);
      setData(res);
      if (wRes) setWaste(wRes);
      if (res?.workload_inputs) {
        setSim({
          bw: String(res.workload_inputs.bandwidth_gb || '0'),
          st: String(res.workload_inputs.storage_gb || '0'),
          req: String(res.workload_inputs.monthly_requests || '0')
        });
        setCustomSim(false);
      }
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    loadSavings();
  }, [loadSavings]);

  const matrix = useMemo(() => {
    if (!customSim && data?.platform_matrix?.length) {
      return data.platform_matrix;
    }
    return estimatePlatforms(sim.bw, sim.st, sim.req, data?.platform_matrix);
  }, [customSim, data, sim]);

  const summary = data?.summary || {};
  const recs = data?.recommendations || [];
  const effectivePlan = (user?.effective_plan || 'free').toLowerCase();

  // Profit Lever #3: Net Savings After MIC Pro ($9/mo) ROI Banner for Free plan users
  const detectedMonthlySavingsUSD = Math.max(
    Number(summary.estimated_monthly_savings || 0),
    Number(waste?.wasted_monthly_usd || 0)
  );
  const netAfterProUSD = detectedMonthlySavingsUSD > 9.5 ? detectedMonthlySavingsUSD - 9 : 0;

  const cheapestRow = matrix.find((r) => r.cheapest) || matrix[0];
  const generalMigrationHref = buildMigrationMailto({
    siteName: '',
    currentPlatform: '',
    targetPlatform: cheapestRow ? `${cheapestRow.platform} (${cheapestRow.tier_label})` : 'Flat-Rate VPS / Edge Tier',
    currentSpendText: `${fmt(summary.projected_monthly_usd || 0, 2)}/mo`,
    savingsText: detectedMonthlySavingsUSD > 0 ? fmt(detectedMonthlySavingsUSD, 2) : '',
    workloadNote: `${sim.bw} GB bandwidth, ${sim.st} GB storage, ${sim.req} monthly requests`
  });

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Auto Cost-Saving Suggestions</h1>
          <div className="page-sub">
            Two-way platform &amp; idle-burn math using your real MTD cloud spend (Day {data?.days_elapsed || 1} of {data?.days_in_month || 30} projected).
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          <button type="button" className="btn btn-outline btn-sm" onClick={loadSavings} disabled={loading}>
            {loading ? 'Analyzing...' : 'Re-Run Analysis'}
          </button>
          <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/trends')}>
            View Spend Graphs &rarr;
          </button>
        </div>
      </div>

      {error && <div className="banner-err" role="alert">{error}</div>}

      <section className="summary-strip" aria-label="Savings Summary">
        <div className="summary-cell">
          <div className="cell-label">Projected Monthly Spend</div>
          <div className="cell-figure">
            <CountUp value={convert(summary.projected_monthly_usd || 0)} decimals={2} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub mono">
            {fmt(summary.mtd_cloud_cost_usd, 2)} actual MTD so far
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Est. Monthly Savings</div>
          <div className="cell-figure" style={{ color: Number(summary.estimated_monthly_savings || 0) > 0 ? 'var(--ok)' : 'var(--ink)' }}>
            <CountUp value={convert(summary.estimated_monthly_savings || 0)} decimals={2} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub">
            {summary.recommendation_count || 0} actionable recommendation(s)
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Est. Annual Savings</div>
          <div className="cell-figure" style={{ color: Number(summary.estimated_annual_savings || 0) > 0 ? 'var(--ok)' : 'var(--ink)' }}>
            <CountUp value={convert(summary.estimated_annual_savings || 0)} decimals={2} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub">12-month projected impact</div>
        </div>
      </section>

      {effectivePlan === 'free' && netAfterProUSD > 0 && (
        <div
          className="sheet"
          style={{
            marginBottom: 22,
            borderColor: 'var(--ok)',
            background: 'var(--ok-bg)'
          }}
        >
          <div
            className="sheet-body"
            style={{
              display: 'flex',
              justifyContent: 'space-between',
              alignItems: 'center',
              gap: 14,
              flexWrap: 'wrap'
            }}
          >
            <div>
              <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap', marginBottom: 4 }}>
                <span className="tag tag-ok">INSTANT ROI</span>
                <strong style={{ fontSize: 14.5 }}>
                  Net Savings After MIC Pro: +{fmt(netAfterProUSD, 2)}/mo (+{fmt(netAfterProUSD * 12, 2)}/yr)
                </strong>
              </div>
              <div style={{ fontSize: 13, color: 'var(--ink-2)' }}>
                MIC detected <strong className="mono">{fmt(detectedMonthlySavingsUSD, 2)}/mo</strong> in recoverable cloud spend — that pays for <strong>MIC Pro ($9/mo · ₦15,000/mo)</strong> and still leaves <strong className="mono" style={{ color: 'var(--ok)' }}>+{fmt(netAfterProUSD, 2)}/mo</strong> in your pocket while unlocking every hidden waste line, 90-day trend graph, and 100/day AI answers.
              </div>
            </div>
            <button type="button" className="btn btn-sm" onClick={() => navigate('/app/billing')}>
              Upgrade to MIC Pro &rarr;
            </button>
          </div>
        </div>
      )}

      <div className="sheet" style={{ marginBottom: 22 }}>
        <div className="sheet-head">
          <div>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <h2 className="sheet-title">Unused / Unneeded Cost Detector</h2>
              <span className={`tag ${waste?.unlocked ? 'tag-ok' : 'tag-warn'}`}>
                {waste?.unlocked
                  ? 'PRO / AGENCY UNLOCKED'
                  : waste?.locked_count > 0
                  ? `FREE TEASER · 1 OF ${waste.total_findings} SHOWN`
                  : 'PRO FEATURE'}
              </span>
            </div>
            <div className="field-hint">
              Scans every cloud billing line for idle NAT gateways, unused load balancers, flat-line zero-traffic charges, old logs, and duplicate stacks.
            </div>
          </div>
          {Number(waste?.total_findings || 0) > 0 && (
            <div style={{ textAlign: 'right' }}>
              <div className="cell-label">Detected Monthly Leak</div>
              <div className="mono" style={{ fontSize: 16, fontWeight: 700, color: 'var(--cost-red)' }}>
                ~{fmt(waste?.wasted_monthly_usd || 0, 2)}/mo
              </div>
              <div className="field-hint mono">({fmt(waste?.wasted_annual_usd || 0, 2)}/yr)</div>
            </div>
          )}
        </div>

        {loading && !waste ? (
          <ShimmerRows rows={3} />
        ) : !waste || waste.total_findings === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-2)', fontSize: 13.5 }}>
            <strong>Zero unneeded line items detected.</strong> No idle NAT gateways, zero-traffic flat-line charges, or duplicate hosting stacks were found in your current {waste?.period || 'MTD'} billing lines.
          </div>
        ) : (
          <div className="sheet-body" style={{ display: 'grid', gap: 14 }}>
            {(waste.findings || []).map((f, idx) => (
              <div key={f.id} className="savings-card">
                <div className="savings-card-top">
                  <div>
                    <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', alignItems: 'center', marginBottom: 6 }}>
                      <span className={`tag ${f.impact === 'high' ? 'tag-err' : 'tag-warn'}`}>
                        {f.impact === 'high' ? 'High Waste' : 'Review'}
                      </span>
                      <span className="tag">{WASTE_LABELS[f.category] || f.category}</span>
                      <span className="tag mono">{f.provider}</span>
                      <span className="tag">{f.site_name}</span>
                      {!waste.unlocked && idx === 0 && (
                        <span className="tag tag-ok">Free Teaser Preview</span>
                      )}
                    </div>
                    <h3 style={{ margin: '0 0 6px', fontSize: 15 }}>{f.title}</h3>
                    <p style={{ margin: 0, color: 'var(--ink-2)', fontSize: 13.5 }}>{f.reason}</p>
                  </div>

                  <div className="savings-math-box">
                    <div className="cell-label">Est. Unneeded Cost</div>
                    <div className="mono" style={{ fontSize: 20, fontWeight: 700, color: 'var(--cost-red)' }}>
                      ~{fmt(f.wasted_monthly_usd, 2)}/mo
                    </div>
                    <div className="field-hint mono" style={{ marginTop: 2 }}>
                      {f.active_days} billing day(s) · MTD {fmt(f.mtd_usd, 2)}
                    </div>
                    <div className="field-hint mono">
                      ({fmt(f.wasted_annual_usd, 2)}/yr)
                    </div>
                  </div>
                </div>

                {f.cleanup_steps && f.cleanup_steps.length > 0 && (
                  <ol style={{ margin: '12px 0 0', paddingLeft: 20, display: 'grid', gap: 4, fontSize: 12.5, color: 'var(--ink-2)' }}>
                    {f.cleanup_steps.map((st, sIdx) => (
                      <li key={sIdx}>{st}</li>
                    ))}
                  </ol>
                )}
              </div>
            ))}

            {!waste.unlocked && (waste.locked_previews || []).length > 0 && (
              <div className="waste-lock-box">
                <div style={{ display: 'grid', gap: 8, marginBottom: 14 }}>
                  {waste.locked_previews.map((lp) => (
                    <div key={lp.id} className="waste-locked-row">
                      <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                        <span className={`tag ${lp.impact === 'high' ? 'tag-err' : 'tag-warn'}`}>
                          {lp.category_label}
                        </span>
                        <span className="waste-blur-bar" aria-hidden="true">Locked cloud service line</span>
                        <span className="field-hint">{lp.hint}</span>
                      </div>
                      <div className="mono" style={{ fontWeight: 700, color: 'var(--cost-red)', whiteSpace: 'nowrap' }}>
                        ~{fmt(lp.wasted_monthly_usd, 2)}/mo
                      </div>
                    </div>
                  ))}
                </div>

                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap', paddingTop: 10, borderTop: '1px solid var(--line)' }}>
                  <div>
                    <strong style={{ fontSize: 14 }}>
                      {waste.locked_count} more unneeded charge(s) hidden on Free
                    </strong>
                    <div className="field-hint" style={{ marginTop: 2 }}>
                      Total detected leak: <strong className="mono">{fmt(waste.wasted_monthly_usd, 2)}/mo</strong> — upgrading to Pro ($9/mo · ₦15,000/mo) unlocks every service name &amp; step-by-step cleanup checklist.
                    </div>
                  </div>
                  <button
                    type="button"
                    className="btn"
                    onClick={() => navigate('/app/billing')}
                  >
                    Unlock All on Pro &rarr;
                  </button>
                </div>
              </div>
            )}
          </div>
        )}
      </div>

      <div className="sheet" style={{ marginBottom: 22 }}>
        <div className="sheet-head">
          <div>
            <h2 className="sheet-title">Actionable Recommendations ({recs.length})</h2>
            <div className="field-hint">
              Ranked by highest projected monthly savings. Compares AWS, Vercel, Cloudflare, cPanel, and flat-rate VPS tiers.
            </div>
          </div>
        </div>

        {loading && !data ? (
          <ShimmerRows rows={4} />
        ) : recs.length === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-2)' }}>
            <strong>Looking lean!</strong> No high-waste cloud spend or cheaper platform switches triggered for your current month-to-date bills. Sync a cloud provider or use the What-If Platform Matrix below to compare hosting options.
          </div>
        ) : (
          <div className="sheet-body" style={{ display: 'grid', gap: 14 }}>
            {recs.map((rec) => {
              const recMigrationHref = buildMigrationMailto({
                siteName: rec.site_name,
                currentPlatform: rec.current_platform,
                targetPlatform: rec.recommended_platform,
                currentSpendText: `${fmt(rec.current_monthly_usd, 2)}/mo`,
                savingsText: fmt(rec.monthly_savings_usd, 2),
                workloadNote: ''
              });
              return (
                <div key={rec.id} className="savings-card">
                  <div className="savings-card-top">
                    <div>
                      <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', alignItems: 'center', marginBottom: 6 }}>
                        <span className={`tag ${rec.impact === 'high' ? 'tag-err' : 'tag-warn'}`}>
                          {rec.impact === 'high' ? 'High Impact' : 'Quick Win'}
                        </span>
                        <span className="tag">{CATEGORY_LABELS[rec.category] || rec.category}</span>
                        <span className="tag mono">
                          {rec.current_platform} &rarr; {rec.recommended_platform}
                        </span>
                      </div>
                      <h3 style={{ margin: '0 0 6px', fontSize: 15 }}>{rec.title}</h3>
                      <p style={{ margin: 0, color: 'var(--ink-2)', fontSize: 13.5 }}>{rec.reason}</p>
                    </div>

                    <div className="savings-math-box">
                      <div className="cell-label">Est. Savings</div>
                      <div className="mono" style={{ fontSize: 20, fontWeight: 700, color: 'var(--ok)' }}>
                        ~{fmt(rec.monthly_savings_usd, 2)}/mo
                      </div>
                      <div className="field-hint mono" style={{ marginTop: 2 }}>
                        {fmt(rec.current_monthly_usd, 2)} &rarr; {fmt(rec.estimated_target_usd, 2)}/mo
                      </div>
                      <div className="field-hint mono">
                        ({fmt(rec.annual_savings_usd, 2)}/yr)
                      </div>
                    </div>
                  </div>

                  {rec.steps && rec.steps.length > 0 && (
                    <ol style={{ margin: '12px 0 0', paddingLeft: 20, display: 'grid', gap: 4, fontSize: 12.5, color: 'var(--ink-2)' }}>
                      {rec.steps.map((st, idx) => (
                        <li key={idx}>{st}</li>
                      ))}
                    </ol>
                  )}

                  <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', marginTop: 12, paddingTop: 10, borderTop: '1px solid var(--line)' }}>
                    {rec.partner_url && (
                      <a
                        href={rec.partner_url}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="btn btn-sm"
                        style={{ textDecoration: 'none' }}
                      >
                        {rec.action_label || 'View Recommended Host'} &rarr;
                      </a>
                    )}
                    <a
                      href={recMigrationHref}
                      className="btn btn-outline btn-sm"
                      style={{ textDecoration: 'none' }}
                    >
                      Request Zero-Downtime Migration
                    </a>
                  </div>
                </div>
              );
            })}
          </div>
        )}
      </div>

      <div className="sheet" style={{ marginBottom: 22 }}>
        <div className="sheet-head">
          <div>
            <h2 className="sheet-title">5-Platform Hosting Cost Comparison (What-If Calculator)</h2>
            <div className="field-hint">
              Pre-filled with your current metered usage — adjust Bandwidth, Storage, or Requests to see which platform stays cheapest as you grow.
            </div>
          </div>
          {customSim && (
            <button
              type="button"
              className="btn btn-outline btn-sm"
              onClick={() => {
                setCustomSim(false);
                if (data?.workload_inputs) {
                  setSim({
                    bw: String(data.workload_inputs.bandwidth_gb || '0'),
                    st: String(data.workload_inputs.storage_gb || '0'),
                    req: String(data.workload_inputs.monthly_requests || '0')
                  });
                }
              }}
            >
              Reset to Live Usage
            </button>
          )}
        </div>

        <div className="sheet-body" style={{ borderBottom: '1px solid var(--line)' }}>
          <div className="form-grid-3">
            <div className="field" style={{ marginBottom: 0 }}>
              <label htmlFor="sim-bw">Monthly Bandwidth (GB)</label>
              <input
                id="sim-bw"
                type="number"
                min="0"
                step="1"
                className="input mono"
                value={sim.bw}
                onChange={(e) => {
                  setCustomSim(true);
                  setSim((p) => ({ ...p, bw: e.target.value }));
                }}
              />
            </div>
            <div className="field" style={{ marginBottom: 0 }}>
              <label htmlFor="sim-st">Storage Used (GB)</label>
              <input
                id="sim-st"
                type="number"
                min="0"
                step="0.5"
                className="input mono"
                value={sim.st}
                onChange={(e) => {
                  setCustomSim(true);
                  setSim((p) => ({ ...p, st: e.target.value }));
                }}
              />
            </div>
            <div className="field" style={{ marginBottom: 0 }}>
              <label htmlFor="sim-req">Monthly API / Page Requests</label>
              <input
                id="sim-req"
                type="number"
                min="0"
                step="1000"
                className="input mono"
                value={sim.req}
                onChange={(e) => {
                  setCustomSim(true);
                  setSim((p) => ({ ...p, req: e.target.value }));
                }}
              />
            </div>
          </div>
        </div>

        <div className="table-scroll">
          <table className="ledger-table">
            <thead>
              <tr>
                <th>Platform</th>
                <th>Estimated Tier</th>
                <th className="hide-mobile">Best For</th>
                <th className="num">Est. Monthly</th>
                <th className="num">Action</th>
              </tr>
            </thead>
            <tbody>
              {matrix.map((row) => (
                <tr key={row.platform} style={row.cheapest ? { background: 'var(--ok-bg)' } : undefined}>
                  <td>
                    <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                      <strong>{row.platform}</strong>
                      {row.cheapest && <span className="tag tag-ok">Cheapest</span>}
                      {row.is_partner && <span className="tag">NGN / Card Ready</span>}
                    </div>
                  </td>
                  <td className="mono" style={{ fontSize: 12.5 }}>{row.tier_label}</td>
                  <td className="hide-mobile" style={{ fontSize: 12.5, color: 'var(--ink-2)' }}>{row.best_for}</td>
                  <td className="num">
                    <strong style={row.cheapest ? { color: 'var(--ok)' } : undefined}>
                      {fmt(row.monthly_usd, 2)}/mo
                    </strong>
                  </td>
                  <td className="num">
                    {row.partner_url ? (
                      <a
                        href={row.partner_url}
                        target="_blank"
                        rel="noopener noreferrer"
                        className={row.is_partner || row.cheapest ? 'btn btn-sm' : 'btn btn-outline btn-sm'}
                        style={{ height: 28, fontSize: 12, textDecoration: 'none', whiteSpace: 'nowrap' }}
                      >
                        {row.action_label || 'View Plans'} &rarr;
                      </a>
                    ) : (
                      <span className="field-hint">—</span>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </div>

      <div className="sheet">
        <div
          className="sheet-body"
          style={{
            display: 'flex',
            justifyContent: 'space-between',
            alignItems: 'center',
            gap: 16,
            flexWrap: 'wrap'
          }}
        >
          <div style={{ maxWidth: 680 }}>
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap', marginBottom: 4 }}>
              <span className="tag">MANAGED CLOUD ENGINEERING</span>
              <strong style={{ fontSize: 15 }}>Need a Done-For-You Zero-Downtime Migration?</strong>
            </div>
            <div style={{ fontSize: 13.5, color: 'var(--ink-2)' }}>
              Don&apos;t want to risk DNS outages, SSL breakage, or database data loss moving off expensive cloud servers? Our engineering team migrates your app, Docker containers, WordPress/cPanel sites, and PostgreSQL/MySQL databases end-to-end with zero downtime.
            </div>
          </div>
          <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
            <a
              href={generalMigrationHref}
              className="btn btn-sm"
              style={{ textDecoration: 'none' }}
            >
              Book Migration Review &rarr;
            </a>
            <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/contact')}>
              Contact Team
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
