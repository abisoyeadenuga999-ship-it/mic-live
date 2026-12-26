import React, { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import { CountUp, ShimmerRows, SlidingTabs, useSentState } from '../components/MicroUI';

const fmtUSD2 = (v) => `$${Number(v || 0).toFixed(2)}`;
const fmtSignedUSD2 = (v) => {
  const n = Number(v || 0);
  return `${n > 0 ? '+' : n < 0 ? '-' : ''}$${Math.abs(n).toFixed(2)}`;
};

const FLAG_LABELS = {
  unmetered_spend: 'Unmetered Spend',
  unbilled_usage: 'Unbilled Usage',
  cost_drift: 'Cost Drift',
  matched: 'Matched',
  idle: 'Idle'
};

export function CrossCheckScreen({ sites, onRefreshWorkspace }) {
  const [tab, setTab] = useState('audit');
  const [period, setPeriod] = useState(() => new Date().toISOString().slice(0, 7));
  const [siteFilter, setSiteFilter] = useState('');
  const [report, setReport] = useState(null);
  const [rules, setRules] = useState([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [sentKey, markSent] = useSentState();

  const [ruleForm, setRuleForm] = useState({
    name: '',
    site_id: '',
    provider: 'aws',
    service_filter: '*',
    event_type: 'bandwidth',
    expected_usd_per_unit: '',
    tolerance_pct: '10',
    min_drift_usd: '0.50'
  });

  const loadAll = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const [cc, rl] = await Promise.all([
        api.getCrossCheck({ period, siteId: siteFilter }),
        api.listCrossCheckRules()
      ]);
      setReport(cc);
      setRules(rl.rules || []);
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, [period, siteFilter]);

  useEffect(() => {
    loadAll();
  }, [loadAll]);

  async function handleRunAudit() {
    if (busy) return;
    setBusy('audit');
    setError('');
    setMessage('');
    try {
      await loadAll();
      if (onRefreshWorkspace) {
        await onRefreshWorkspace();
      }
      markSent('audit');
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy('');
    }
  }

  async function handleAddRule(e) {
    e.preventDefault();
    if (busy) return;
    setBusy('rule');
    setError('');
    setMessage('');
    try {
      await api.createCrossCheckRule(ruleForm);
      setRuleForm({
        ...ruleForm,
        name: '',
        expected_usd_per_unit: ''
      });
      markSent('rule');
      setMessage('Cross-check rule saved and evaluated against current rollups.');
      await loadAll();
      if (onRefreshWorkspace) {
        await onRefreshWorkspace();
      }
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleDeleteRule(rule) {
    if (!window.confirm(`Delete cross-check rule "${rule.name}"?`)) return;
    setError('');
    try {
      await api.deleteCrossCheckRule(rule.id);
      await loadAll();
      if (onRefreshWorkspace) {
        await onRefreshWorkspace();
      }
    } catch (err) {
      setError(err.message);
    }
  }

  const siteChecks = report?.site_checks || [];
  const ruleChecks = report?.rule_checks || [];
  const mismatchCount = Number(report?.mismatch_count || 0);
  const matchedCount = Number(report?.matched_count || 0);

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Provider vs. Metered Cross-Check</h1>
          <div className="page-sub">
            Reconcile cloud billing lines against app-metered usage rollups and flag drift beyond tolerance.
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap', alignItems: 'center' }}>
          <input
            type="month"
            aria-label="Audit month (UTC)"
            className="input mono"
            style={{ width: 156, height: 34, padding: '4px 10px' }}
            value={period}
            onChange={(e) => setPeriod(e.target.value)}
          />
          <select
            aria-label="Filter by site"
            className="select"
            style={{ width: 180, height: 34, padding: '4px 10px' }}
            value={siteFilter}
            onChange={(e) => setSiteFilter(e.target.value)}
          >
            <option value="">All Sites ({sites.length})</option>
            {sites.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
          <button
            type="button"
            className={`btn btn-sm ${sentKey === 'audit' ? 'btn-sent' : ''}`}
            disabled={busy === 'audit'}
            onClick={handleRunAudit}
          >
            {busy === 'audit' ? 'Auditing...' : sentKey === 'audit' ? '✓ Audited' : 'Run Cross-Check'}
          </button>
        </div>
      </div>

      {error && <div className="banner-err">{error}</div>}
      {message && <div className="banner-ok">{message}</div>}

      <section className="summary-strip" aria-label="Cross-Check Summary">
        <div className="summary-cell">
          <div className="cell-label">Flagged Mismatches ({period} UTC)</div>
          <div className="cell-figure" style={{ color: mismatchCount > 0 ? 'var(--err)' : 'var(--ok)' }}>
            <CountUp value={mismatchCount} decimals={0} />
          </div>
          <div className="cell-sub">
            {mismatchCount === 0
              ? 'Zero discrepancies above threshold'
              : 'Requires tag, metering, or unit-cost review'}
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Matched Checks</div>
          <div className="cell-figure" style={{ color: 'var(--ok)' }}>
            <CountUp value={matchedCount} decimals={0} />
          </div>
          <div className="cell-sub">Reconciled site &amp; service rules</div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Active Threshold Rules</div>
          <div className="cell-figure">
            <CountUp value={rules.length} decimals={0} />
          </div>
          <div className="cell-sub">Service-to-metric unit variance guards</div>
        </div>
      </section>

      <div style={{ marginBottom: 18 }}>
        <SlidingTabs
          value={tab}
          onChange={setTab}
          options={[
            { value: 'audit', label: `Reconciliation Audit (${siteChecks.length + ruleChecks.length})` },
            { value: 'rules', label: `Threshold Rules (${rules.length})` }
          ]}
        />
      </div>

      {loading ? (
        <div className="sheet">
          <ShimmerRows rows={5} />
        </div>
      ) : tab === 'audit' ? (
        <div style={{ display: 'grid', gap: 20 }}>
          {ruleChecks.length > 0 && (
            <div className="sheet">
              <div className="sheet-head">
                <div>
                  <h2 className="sheet-title">Service vs. Metered Metric Rules</h2>
                  <div className="field-hint">
                    Compares provider service spend against <span className="mono">metered_amount &times; expected_usd_per_unit</span>.
                  </div>
                </div>
              </div>
              <div className="table-scroll">
                <table className="ledger-table">
                  <thead>
                    <tr>
                      <th>Rule / Site</th>
                      <th>Service &rarr; Metric</th>
                      <th className="num">Metered Qty</th>
                      <th className="num">Expected Cost</th>
                      <th className="num">Provider Cost</th>
                      <th className="num">Variance</th>
                      <th>Status</th>
                    </tr>
                  </thead>
                  <tbody>
                    {ruleChecks.map((rc) => {
                      const isBad = rc.status === 'mismatch';
                      return (
                        <tr key={`${rc.rule_id}-${rc.site_id}`}>
                          <td>
                            <strong>{rc.rule_name}</strong>
                            <div className="field-hint">{rc.site_name}</div>
                          </td>
                          <td>
                            <span className="tag">
                              {rc.provider}:{rc.service_filter}
                            </span>{' '}
                            &rarr; <span className="tag">{rc.event_type}</span>
                          </td>
                          <td className="num mono">
                            {Number(rc.metered_amount).toFixed(2)} {rc.unit}
                          </td>
                          <td className="num">
                            {fmtUSD2(rc.expected_cost_usd)}
                            <span className="mobile-exact-sub">${rc.expected_cost_usd}</span>
                          </td>
                          <td className="num">
                            <strong>{fmtUSD2(rc.provider_cost_usd)}</strong>
                            <span className="mobile-exact-sub">${rc.provider_cost_usd}</span>
                          </td>
                          <td className="num" style={{ color: isBad ? 'var(--err)' : 'var(--ink-2)', fontWeight: isBad ? 600 : 400 }}>
                            {fmtSignedUSD2(rc.drift_usd)} ({rc.drift_pct}%)
                            <div className="field-hint">Tol: &plusmn;{rc.tolerance_pct}%</div>
                          </td>
                          <td>
                            <span className={`tag ${isBad ? 'tag-err' : 'tag-ok'}`}>
                              {isBad ? 'Mismatch' : 'Matched'}
                            </span>
                          </td>
                        </tr>
                      );
                    })}
                  </tbody>
                </table>
              </div>
            </div>
          )}

          <div className="sheet">
            <div className="sheet-head">
              <div>
                <h2 className="sheet-title">Site-Level Provider vs. App Metering Audit</h2>
                <div className="field-hint">
                  Automatic sanity check across every registered site: flags unmetered cloud spend, unbilled live usage, and &gt;10% pricing drift ($0.50 floor).
                </div>
              </div>
            </div>
            {siteChecks.length === 0 ? (
              <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
                No sites registered yet. Add a site under Sites &amp; Tags to run Cross-Check audits.
              </div>
            ) : (
              <div className="table-scroll">
                <table className="ledger-table">
                  <thead>
                    <tr>
                      <th>Site &amp; Finding</th>
                      <th className="hide-mobile">Cloud Tag</th>
                      <th className="num">Metered Events</th>
                      <th className="num">Priced Usage</th>
                      <th className="num">Provider Spend</th>
                      <th>Status</th>
                    </tr>
                  </thead>
                  <tbody>
                    {siteChecks.map((sc) => {
                      const isBad = sc.status === 'mismatch';
                      const tagCls = isBad ? 'tag-err' : sc.status === 'matched' ? 'tag-ok' : '';
                      return (
                        <tr key={sc.site_id}>
                          <td>
                            <strong>{sc.site_name}</strong>
                            <div className="field-hint">{sc.detail}</div>
                          </td>
                          <td className="hide-mobile">
                            <span className="tag">
                              {sc.cloud_tag_key}={sc.cloud_tag_value}
                            </span>
                          </td>
                          <td className="num mono">
                            {sc.event_count}
                            <div className="field-hint">{sc.metric_count} metric(s)</div>
                          </td>
                          <td className="num">
                            {sc.has_rates ? fmtUSD2(sc.priced_usage_usd) : <span className="field-hint">No rate set</span>}
                            {sc.has_rates && <span className="mobile-exact-sub">${sc.priced_usage_usd}</span>}
                          </td>
                          <td className="num">
                            <strong>{fmtUSD2(sc.provider_cost_usd)}</strong>
                            <span className="mobile-exact-sub">${sc.provider_cost_usd}</span>
                          </td>
                          <td>
                            <span className={`tag ${tagCls}`}>
                              {FLAG_LABELS[sc.flag_type] || sc.status}
                            </span>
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
      ) : (
        <div className="split-2">
          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Add Cross-Check Rule</h2>
            </div>
            <div className="sheet-body">
              <form onSubmit={handleAddRule}>
                <div className="field">
                  <label htmlFor="cc-name">Rule label</label>
                  <input
                    id="cc-name"
                    className="input"
                    required
                    placeholder="e.g. CloudFront Egress vs. Bandwidth"
                    value={ruleForm.name}
                    onChange={(e) => setRuleForm({ ...ruleForm, name: e.target.value })}
                  />
                </div>

                <div className="form-grid-2">
                  <div className="field">
                    <label htmlFor="cc-prov">Provider</label>
                    <select
                      id="cc-prov"
                      className="select"
                      value={ruleForm.provider}
                      onChange={(e) => setRuleForm({ ...ruleForm, provider: e.target.value })}
                    >
                      <option value="aws">AWS</option>
                      <option value="cpanel">cPanel Shared Hosting</option>
                      <option value="*">Any provider (*)</option>
                      <option value="gcp">GCP</option>
                      <option value="azure">Azure</option>
                      <option value="cloudflare">Cloudflare</option>
                      <option value="vercel">Vercel</option>
                    </select>
                  </div>

                  <div className="field">
                    <label htmlFor="cc-svc">Cloud service match</label>
                    <input
                      id="cc-svc"
                      className="input mono"
                      placeholder="* or Amazon S3"
                      value={ruleForm.service_filter}
                      onChange={(e) => setRuleForm({ ...ruleForm, service_filter: e.target.value })}
                    />
                  </div>
                </div>

                <div className="form-grid-2">
                  <div className="field">
                    <label htmlFor="cc-ev">Metered event type</label>
                    <select
                      id="cc-ev"
                      className="select"
                      value={ruleForm.event_type}
                      onChange={(e) => setRuleForm({ ...ruleForm, event_type: e.target.value })}
                    >
                      <option value="bandwidth">bandwidth (GB)</option>
                      <option value="storage_snapshot">storage_snapshot (GB)</option>
                      <option value="api_call">api_call (requests)</option>
                      <option value="compute">compute (minutes)</option>
                      <option value="page_view">page_view (views)</option>
                    </select>
                  </div>

                  <div className="field">
                    <label htmlFor="cc-exp">Expected USD / unit</label>
                    <input
                      id="cc-exp"
                      className="input mono"
                      required
                      placeholder="0.085"
                      value={ruleForm.expected_usd_per_unit}
                      onChange={(e) => setRuleForm({ ...ruleForm, expected_usd_per_unit: e.target.value })}
                    />
                  </div>
                </div>

                <div className="form-grid-2">
                  <div className="field">
                    <label htmlFor="cc-tol">Tolerance (%)</label>
                    <input
                      id="cc-tol"
                      className="input mono"
                      required
                      value={ruleForm.tolerance_pct}
                      onChange={(e) => setRuleForm({ ...ruleForm, tolerance_pct: e.target.value })}
                    />
                  </div>

                  <div className="field">
                    <label htmlFor="cc-floor">Noise floor (USD)</label>
                    <input
                      id="cc-floor"
                      className="input mono"
                      required
                      value={ruleForm.min_drift_usd}
                      onChange={(e) => setRuleForm({ ...ruleForm, min_drift_usd: e.target.value })}
                    />
                  </div>
                </div>

                <div className="field">
                  <label htmlFor="cc-site">Site scope</label>
                  <select
                    id="cc-site"
                    className="select"
                    value={ruleForm.site_id}
                    onChange={(e) => setRuleForm({ ...ruleForm, site_id: e.target.value })}
                  >
                    <option value="">All registered sites</option>
                    {sites.map((s) => (
                      <option key={s.id} value={s.id}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                </div>

                <button
                  type="submit"
                  className={`btn ${sentKey === 'rule' ? 'btn-sent' : ''}`}
                  disabled={busy === 'rule'}
                >
                  {busy === 'rule' ? 'Saving...' : sentKey === 'rule' ? '✓ Rule Saved' : 'Save Cross-Check Rule'}
                </button>
              </form>
            </div>
          </div>

          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Configured Rules ({rules.length})</h2>
            </div>
            {rules.length === 0 ? (
              <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
                No custom service rules configured yet. Site-level sanity checks run automatically even without custom rules.
              </div>
            ) : (
              <div className="table-scroll">
                <table className="ledger-table">
                  <thead>
                    <tr>
                      <th>Rule</th>
                      <th>Expected Unit Cost</th>
                      <th>Threshold</th>
                      <th className="num">Action</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rules.map((r) => (
                      <tr key={r.id}>
                        <td>
                          <strong>{r.name}</strong>
                          <div className="field-hint">
                            {r.site_name || 'All sites'} · {r.provider}:{r.service_filter} &rarr; {r.event_type}
                          </div>
                        </td>
                        <td className="mono">
                          ${Number(r.expected_usd_per_unit).toFixed(6)} / {r.unit}
                        </td>
                        <td className="mono" style={{ fontSize: 12 }}>
                          &plusmn;{r.tolerance_pct}% (&ge;${Number(r.min_drift_usd).toFixed(2)})
                        </td>
                        <td className="num">
                          <button
                            type="button"
                            className="btn btn-danger btn-sm"
                            onClick={() => handleDeleteRule(r)}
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
      )}
    </div>
  );
}
