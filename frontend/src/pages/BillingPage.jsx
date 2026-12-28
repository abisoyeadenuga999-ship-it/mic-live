import React, { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import { ShimmerRows } from '../components/MicroUI';

function fmtDate(iso) {
  if (!iso) return '—';
  return new Date(iso).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    year: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  });
}

function UsageBar({ label, used, max, hint }) {
  const isUnlimited = max < 0;
  const pct = isUnlimited ? 12 : max > 0 ? Math.min(100, Math.round((used / max) * 100)) : 100;
  const over = !isUnlimited && used >= max;
  return (
    <div className="summary-cell">
      <div className="cell-label">{label}</div>
      <div className="cell-figure" style={{ fontSize: 22, color: over ? 'var(--warn)' : 'var(--ink)' }}>
        {Number(used || 0).toLocaleString()}{' '}
        <span style={{ fontSize: 13, fontWeight: 500, color: 'var(--ink-3)' }}>
          / {isUnlimited ? 'Unlimited' : Number(max || 0).toLocaleString()}
        </span>
      </div>
      <div className="usage-meter">
        <div
          className={`usage-meter-fill ${over ? 'warn' : ''}`}
          style={{ width: `${Math.max(4, pct)}%` }}
        />
      </div>
      <div className="cell-sub" style={{ marginTop: 6 }}>{hint}</div>
    </div>
  );
}

export function BillingScreen({ user, navigate }) {
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState('');

  const loadPlan = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const res = await api.getBillingPlan();
      setData(res);
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    loadPlan();
  }, [loadPlan]);

  const effectivePlan = data?.effective_plan || user?.effective_plan || 'free';
  const storedPlan = data?.plan || user?.plan || 'free';
  const limits = data?.limits || user?.plan_limits || {};
  const usage = data?.usage || {};
  const tiers = data?.tiers || [];
  const history = data?.history || [];

  const badgeLabel = user?.is_admin
    ? 'Owner Admin (Agency Unlimited)'
    : `${effectivePlan.toUpperCase()} Plan`;

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Billing &amp; Plan Limits</h1>
          <div className="page-sub">
            Start free in 60 seconds and scale cleanly to Pro or Agency as your sites, cloud accounts, and client workloads grow.
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
          <span className={`tag ${effectivePlan === 'free' ? '' : 'tag-ok'}`} style={{ fontWeight: 600 }}>
            {badgeLabel}
          </span>
          <button type="button" className="btn btn-outline btn-sm" onClick={loadPlan} disabled={loading}>
            {loading ? 'Refreshing...' : 'Refresh Usage'}
          </button>
        </div>
      </div>

      {error && <div className="banner-err" role="alert">{error}</div>}

      {loading && !data ? (
        <div className="sheet">
          <ShimmerRows rows={5} />
        </div>
      ) : (
        <>
          <section className="summary-strip" aria-label="Current Plan Usage">
            <UsageBar
              label="Registered Sites"
              used={usage.sites_used || 0}
              max={limits.max_sites ?? 2}
              hint={
                (limits.max_sites ?? 2) < 0
                  ? 'Unlimited websites & tag mappings'
                  : 'Upgrade to Pro for unlimited sites'
              }
            />
            <UsageBar
              label="Cloud Connections"
              used={usage.integrations_used || 0}
              max={limits.max_integrations ?? 1}
              hint={
                (limits.max_integrations ?? 1) < 0
                  ? 'Unlimited AWS, cPanel, Vercel, Cloudflare, GCP & Azure'
                  : 'Free plan includes 1 active cloud or cPanel sync'
              }
            />
            <UsageBar
              label="Monthly Visitors (pulse.js)"
              used={usage.month_visitors || 0}
              max={limits.max_monthly_visitors ?? 5000}
              hint={`Trend graphs: up to ${limits.max_trend_days || 14} days · Custom Card FX: ${limits.custom_fx_enabled ? 'Enabled' : 'Pro+'}`}
            />
          </section>

          <div className="plan-grid-3" style={{ marginBottom: 22 }}>
            {tiers.map((tier) => {
              const isCurrent = effectivePlan === tier.id;
              const isStored = storedPlan === tier.id;
              const hasPaystack = Boolean(tier.paystack_url);
              const hasGlobal = Boolean(tier.global_url);
              const isPaid = tier.id !== 'free';
              return (
                <div
                  key={tier.id}
                  className={`sheet plan-card ${isCurrent ? 'plan-card-active' : ''}`}
                >
                  <div className="sheet-head">
                    <div>
                      <h2 className="sheet-title" style={{ fontSize: 16 }}>{tier.name}</h2>
                      <div className="field-hint" style={{ marginTop: 2 }}>
                        {tier.id === 'pro' ? 'Most popular for founders' : tier.id === 'agency' ? 'For studios & client billing' : 'Hosted starter tier'}
                      </div>
                    </div>
                    {isCurrent && <span className="tag tag-ok">Active</span>}
                    {!isCurrent && isStored && <span className="tag">Stored</span>}
                  </div>

                  <div className="sheet-body" style={{ display: 'flex', flexDirection: 'column', gap: 14, flex: 1 }}>
                    <div>
                      <div className="mono" style={{ fontSize: 26, fontWeight: 700, letterSpacing: '-0.02em' }}>
                        {tier.price_usd}
                      </div>
                      <div className="mono" style={{ fontSize: 13, color: 'var(--ink-2)', marginTop: 2 }}>
                        or {tier.price_ngn} via Paystack
                      </div>
                    </div>

                    <p style={{ margin: 0, fontSize: 13, color: 'var(--ink-2)' }}>{tier.description}</p>

                    <ul style={{ margin: 0, paddingLeft: 18, display: 'grid', gap: 6, fontSize: 13, color: 'var(--ink)' }}>
                      {(tier.features || []).map((feat, idx) => (
                        <li key={idx}>{feat}</li>
                      ))}
                    </ul>

                    <div style={{ marginTop: 'auto', paddingTop: 10, display: 'grid', gap: 8 }}>
                      {!isPaid ? (
                        <button type="button" className="btn btn-outline" disabled>
                          {isCurrent ? 'Current Plan' : 'Included Free'}
                        </button>
                      ) : isCurrent ? (
                        <button type="button" className="btn btn-outline" disabled>
                          Active on Your Account
                        </button>
                      ) : (
                        <>
                          {hasPaystack && (
                            <a
                              href={tier.paystack_url}
                              target="_blank"
                              rel="noopener noreferrer"
                              className="btn"
                              style={{ textDecoration: 'none', textAlign: 'center' }}
                            >
                              Pay with Paystack ({tier.price_ngn})
                            </a>
                          )}
                          {hasGlobal && (
                            <a
                              href={tier.global_url}
                              target="_blank"
                              rel="noopener noreferrer"
                              className={`btn ${hasPaystack ? 'btn-outline' : ''}`}
                              style={{ textDecoration: 'none', textAlign: 'center' }}
                            >
                              Pay Global Card ({tier.price_usd})
                            </a>
                          )}
                          {!hasPaystack && !hasGlobal && (
                            <div className="field-hint" style={{ border: '1px dashed var(--line-strong)', borderRadius: 6, padding: '8px 10px' }}>
                              Use your account email (<span className="mono">{user?.email}</span>) at checkout, or email{' '}
                              <a href="mailto:myincurredcost@gmail.com" className="mono" style={{ textDecoration: 'underline' }}>
                                myincurredcost@gmail.com
                              </a>{' '}
                              to activate {tier.name} right away.
                            </div>
                          )}
                        </>
                      )}
                    </div>
                  </div>
                </div>
              );
            })}
          </div>

          <div className="split-2" style={{ marginBottom: 22 }}>
            <div className="sheet">
              <div className="sheet-head">
                <h2 className="sheet-title">Annual Billing &amp; Custom Team Plans</h2>
                <span className="tag">Support</span>
              </div>
              <div className="sheet-body">
                <p style={{ marginTop: 0, fontSize: 13.5, color: 'var(--ink-2)' }}>
                  Need annual invoicing, dedicated onboarding for a larger cloud engineering team, or custom multi-account reporting limits? Reach out directly and we&apos;ll tailor a plan for your organization:
                </p>
                <p style={{ margin: '0 0 10px' }}>
                  <a
                    href="mailto:myincurredcost@gmail.com"
                    className="mono"
                    style={{ fontWeight: 600, color: 'var(--ink)', textDecoration: 'underline' }}
                  >
                    myincurredcost@gmail.com
                  </a>
                </p>
                <div className="field-hint">
                  Cancel or switch plans anytime — downgrading back to Free never deletes your stored ledger or historical snapshots.
                </div>
              </div>
            </div>

            <div className="sheet">
              <div className="sheet-head">
                <h2 className="sheet-title">Plan &amp; Billing History ({history.length})</h2>
                {user?.is_admin && (
                  <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/admin')}>
                    Manage Users in Owner Admin &rarr;
                  </button>
                )}
              </div>
              {history.length === 0 ? (
                <div className="sheet-body" style={{ color: 'var(--ink-3)', fontSize: 13 }}>
                  No plan changes recorded yet. Verified Paystack / Lemon Squeezy webhooks and owner plan grants are logged here automatically.
                </div>
              ) : (
                <div className="table-scroll">
                  <table className="ledger-table">
                    <thead>
                      <tr>
                        <th>Change</th>
                        <th>Source</th>
                        <th className="num">Amount</th>
                        <th className="hide-mobile">Date</th>
                      </tr>
                    </thead>
                    <tbody>
                      {history.map((ev) => (
                        <tr key={ev.id}>
                          <td className="mono" style={{ fontSize: 12.5 }}>
                            {ev.from_plan} &rarr; <strong>{ev.to_plan}</strong>
                          </td>
                          <td>
                            <span className="tag">{ev.provider}</span>
                          </td>
                          <td className="num mono">{ev.amount_display || '—'}</td>
                          <td className="hide-mobile" style={{ fontSize: 12, color: 'var(--ink-2)' }}>
                            {fmtDate(ev.created_at)}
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
