import React, { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import { CountUp, ShimmerRows, SlidingTabs, useSentState } from '../components/MicroUI';
import { useCurrency } from '../utils/currency';

function fmtTime(iso) {
  if (!iso) return 'Not yet';
  return new Date(iso).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  });
}

const PROVIDER_LABELS = {
  aws: 'AWS',
  cpanel: 'cPanel',
  gcp: 'GCP',
  azure: 'Azure',
  cloudflare: 'Cloudflare',
  vercel: 'Vercel',
  custom: 'Any Domain',
  '*': 'Any Provider'
};

export function RankingAndAlertsScreen({ sites, onRefreshWorkspace }) {
  const { fmt, fmtSigned } = useCurrency();
  const [tab, setTab] = useState('ranking');
  const [rankBy, setRankBy] = useState('cost');
  const [ranking, setRanking] = useState(null);
  const [alertsData, setAlertsData] = useState({ unacknowledged_count: 0, alerts: [] });
  const [endpoints, setEndpoints] = useState([]);
  const [proactive, setProactive] = useState({ effective_plan: 'free', radar: null, channels: [] });
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [sentKey, markSent] = useSentState();

  const [newTokenReveal, setNewTokenReveal] = useState(null);
  const [copied, setCopied] = useState(false);

  const [chForm, setChForm] = useState({
    channel_type: 'email',
    label: '',
    target: '',
    spike_multiplier: '2.00',
    monthly_cap_usd: '25.00',
    weekly_digest: true
  });

  const [whForm, setWhForm] = useState({
    provider: 'aws',
    label: '',
    secret_ref: 'env:MIC_WEBHOOK_SECRET'
  });

  const [testForm, setTestForm] = useState({
    provider: 'aws',
    site_id: '',
    budget_name: 'Monthly Cloud Guard',
    threshold_usd: '25.00',
    actual_usd: '29.40',
    severity: 'warning'
  });

  const loadAll = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const [rk, al, ep, pr] = await Promise.all([
        api.getCostRanking(rankBy),
        api.listBudgetAlerts(),
        api.listWebhookEndpoints(),
        api.listAlertChannels().catch(() => ({ effective_plan: 'free', radar: null, channels: [] }))
      ]);
      setRanking(rk);
      setAlertsData(al);
      setEndpoints(ep.endpoints || []);
      setProactive(pr || { effective_plan: 'free', radar: null, channels: [] });
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, [rankBy]);

  useEffect(() => {
    loadAll();
  }, [loadAll]);

  async function handleSnapshot() {
    if (busy) return;
    setBusy('snap');
    setError('');
    setMessage('');
    try {
      const res = await api.captureSnapshots();
      markSent('snap');
      setMessage(`Captured ${res.rows_inserted} refresh snapshot row(s) at ${fmtTime(res.taken_at)}.`);
      await loadAll();
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy('');
    }
  }

  async function handleCreateWebhook(e) {
    e.preventDefault();
    if (busy) return;
    setBusy('wh');
    setError('');
    setMessage('');
    setCopied(false);
    try {
      const created = await api.createWebhookEndpoint(whForm);
      setNewTokenReveal(created);
      setWhForm({ ...whForm, label: '' });
      markSent('wh');
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleRevokeWebhook(ep) {
    if (!window.confirm(`Revoke webhook endpoint "${ep.label}" (${ep.prefix}...)?`)) return;
    setBusy(`rev-${ep.id}`);
    setError('');
    try {
      await api.revokeWebhookEndpoint(ep.id);
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleSendTestAlert(e) {
    e.preventDefault();
    if (busy) return;
    setBusy('test-alert');
    setError('');
    setMessage('');
    try {
      await api.sendTestAlert(testForm);
      markSent('test-alert');
      setMessage('Simulated signed provider budget alert recorded.');
      await loadAll();
      if (onRefreshWorkspace) await onRefreshWorkspace();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleAck(alertId) {
    setBusy(`ack-${alertId}`);
    setError('');
    try {
      await api.ackBudgetAlert(alertId);
      await loadAll();
      if (onRefreshWorkspace) await onRefreshWorkspace();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleCreateChannel(e) {
    e.preventDefault();
    if (busy) return;
    setBusy('ch-add');
    setError('');
    setMessage('');
    try {
      await api.createAlertChannel(chForm);
      setChForm((prev) => ({ ...prev, label: '', target: '' }));
      markSent('ch-add');
      setMessage('Proactive spend-spike alert channel saved.');
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleToggleChannel(ch) {
    setBusy(`ch-tog-${ch.id}`);
    setError('');
    try {
      await api.updateAlertChannel(ch.id, { enabled: !ch.enabled });
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleTestChannel(ch) {
    setBusy(`ch-test-${ch.id}`);
    setError('');
    setMessage('');
    try {
      const res = await api.testAlertChannel(ch.id);
      markSent(`ch-test-${ch.id}`);
      setMessage(`Test alert delivered to "${ch.label}" (${res.delivery || 'sent'}).`);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleDeleteChannel(ch) {
    if (!window.confirm(`Delete proactive alert channel "${ch.label}"?`)) return;
    setBusy(`ch-del-${ch.id}`);
    setError('');
    try {
      await api.deleteAlertChannel(ch.id);
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleEvaluateChannels() {
    setBusy('ch-eval');
    setError('');
    setMessage('');
    try {
      const res = await api.evaluateAlertChannels();
      markSent('ch-eval');
      setMessage(
        `Checked ${res.checked} active channel(s): ${res.triggered} threshold hit(s), ${res.sent} notification(s) sent${res.cooldown_skipped ? ` (${res.cooldown_skipped} in 12h cooldown)` : ''}.`
      );
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  function copyWebhookToken() {
    if (!newTokenReveal?.raw_token) return;
    navigator.clipboard
      .writeText(newTokenReveal.raw_token)
      .then(() => {
        setCopied(true);
        setTimeout(() => setCopied(false), 2000);
      })
      .catch(() => {});
  }

  const items = ranking?.items || [];
  const topItem = items[0] || null;
  const alerts = alertsData?.alerts || [];
  const unackedCount = Number(alertsData?.unacknowledged_count || 0);
  const webhookOrigin = typeof window !== 'undefined' ? window.location.origin : 'http://localhost:5173';

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Site Ranking &amp; Budget Alerts</h1>
          <div className="page-sub">
            Day <strong>{ranking?.days_elapsed || 1}</strong> of {ranking?.days_in_month || 30} (UTC month) · Cloud cost as of:{' '}
            <strong>{fmtTime(ranking?.cost_as_of)}</strong> · Usage as of:{' '}
            <strong>{fmtTime(ranking?.usage_as_of)}</strong>
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          <button
            type="button"
            className={`btn ${sentKey === 'snap' ? 'btn-sent' : ''}`}
            disabled={busy === 'snap'}
            onClick={handleSnapshot}
          >
            {busy === 'snap' ? 'Capturing...' : sentKey === 'snap' ? '✓ Snapshot Saved' : 'Capture Snapshot Now'}
          </button>
        </div>
      </div>

      {error && <div className="banner-err">{error}</div>}
      {message && <div className="banner-ok">{message}</div>}

      <section className="summary-strip" aria-label="Ranking & Alert Summary">
        <div className="summary-cell">
          <div className="cell-label">Top Ranked ({rankBy.replace('_', ' ')})</div>
          <div className="cell-figure" style={{ fontSize: 22 }}>
            {topItem ? topItem.name : 'No data yet'}
          </div>
          <div className="cell-sub mono">
            {topItem
              ? `${fmt(rankBy === 'billed_usage' ? topItem.billed_usage : rankBy === 'margin' ? topItem.margin : topItem.running_cost, 2)} MTD`
              : 'Sync a cloud provider to rank sites'}
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Refresh Snapshots (30d Window)</div>
          <div className="cell-figure">
            <CountUp value={ranking?.snapshot_count || 0} decimals={0} />
          </div>
          <div className="cell-sub">
            Latest: {fmtTime(ranking?.last_snapshot_at)}
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Open Budget Alerts</div>
          <div className="cell-figure" style={{ color: unackedCount > 0 ? 'var(--err)' : 'var(--ok)' }}>
            <CountUp value={unackedCount} decimals={0} />
          </div>
          <div className="cell-sub">
            {unackedCount > 0 ? 'Requires review or acknowledgement' : 'All provider budgets within limit'}
          </div>
        </div>
      </section>

      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap', marginBottom: 18 }}>
        <SlidingTabs
          value={tab}
          onChange={setTab}
          options={[
            { value: 'ranking', label: `Site Ranking (${items.length})` },
            { value: 'alerts', label: `Budget Alerts (${unackedCount})` },
            { value: 'proactive', label: `Proactive Alerts (${(proactive.channels || []).length})` }
          ]}
        />

        {tab === 'ranking' && (
          <SlidingTabs
            value={rankBy}
            onChange={setRankBy}
            options={[
              { value: 'cost', label: 'By Cost' },
              { value: 'billed_usage', label: 'By Billed Usage' },
              { value: 'margin', label: 'By Margin' }
            ]}
          />
        )}
      </div>

      {loading ? (
        <div className="sheet">
          <ShimmerRows rows={5} />
        </div>
      ) : tab === 'ranking' ? (
        <div className="sheet">
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title">Multi-Provider Site Ranking (UTC MTD)</h2>
              <div className="field-hint">
                Every site plus Unallocated ranked by <strong>{rankBy.replace('_', ' ')}</strong>. Shows sync-to-sync change from{' '}
                <span className="mono">refresh_snapshots</span> and comparison against last month&apos;s total (Day {ranking?.days_elapsed || 1} elapsed).
              </div>
            </div>
            <span className="tag">
              {ranking?.prev_snapshot_at ? `Prev snap: ${fmtTime(ranking.prev_snapshot_at)}` : 'Need 2+ snapshots for refresh delta'}
            </span>
          </div>

          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th style={{ width: 46 }}>#</th>
                  <th>Site / Providers</th>
                  <th className="num">Cloud Cost</th>
                  <th className="num">Billed Usage</th>
                  <th className="num">Margin</th>
                  <th className="num">Since Last Refresh</th>
                  <th className="num">vs. Prev Period</th>
                </tr>
              </thead>
              <tbody>
                {items.map((row) => {
                  const dRef = Number(
                    rankBy === 'billed_usage'
                      ? row.delta_last_refresh_usage
                      : rankBy === 'margin'
                      ? row.delta_last_refresh_margin
                      : row.delta_last_refresh_cost
                  );
                  const marginVal = Number(row.margin || 0);
                  const dPrev = Number(row.delta_prev_period_cost || 0);
                  return (
                    <tr key={row.site_id || 'unallocated'}>
                      <td className="mono" style={{ color: 'var(--ink-3)', fontWeight: 600 }}>
                        {row.rank}
                      </td>
                      <td>
                        <strong style={row.is_unallocated ? { color: 'var(--warn)' } : undefined}>
                          {row.name}
                        </strong>
                        <div style={{ marginTop: 4, display: 'flex', gap: 5, flexWrap: 'wrap' }}>
                          {row.is_unallocated ? (
                            <span className="tag tag-warn">site_id = NULL</span>
                          ) : (
                            <span className="tag">
                              {row.cloud_tag_key}={row.cloud_tag_value}
                            </span>
                          )}
                          {(row.providers || []).map((p) => (
                            <span key={p} className="tag">
                              {PROVIDER_LABELS[p] || p}
                            </span>
                          ))}
                        </div>
                      </td>
                      <td className="num">
                        <strong>{fmt(row.running_cost, 2)}</strong>
                        <span className="mobile-exact-sub">${row.running_cost}</span>
                      </td>
                      <td className="num">{fmt(row.billed_usage, 2)}</td>
                      <td className="num" style={{ color: marginVal < 0 ? 'var(--err)' : 'var(--ok)', fontWeight: 600 }}>
                        {fmtSigned(row.margin, 2)}
                      </td>
                      <td className="num">
                        {row.has_refresh_delta ? (
                          <span style={{ color: dRef > 0 ? 'var(--warn)' : dRef < 0 ? 'var(--ok)' : 'var(--ink-3)', fontWeight: 600 }}>
                            {fmtSigned(dRef, 2)}
                          </span>
                        ) : (
                          <span className="field-hint">—</span>
                        )}
                      </td>
                      <td className="num">
                        {row.has_prev_period ? (
                          <div>
                            <span style={{ color: dPrev > 0 ? 'var(--warn)' : 'var(--ok)', fontWeight: 600 }}>
                              {fmtSigned(dPrev, 2)}
                            </span>
                            <div className="field-hint">
                              prev {fmt(row.prev_period_cost, 2)} ({row.delta_prev_period_cost_pct}%)
                            </div>
                          </div>
                        ) : (
                          <span className="field-hint">No prior month</span>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        </div>
      ) : tab === 'proactive' ? (
        <div style={{ display: 'grid', gap: 20 }}>
          <div className="sheet">
            <div className="sheet-head">
              <div>
                <h2 className="sheet-title">Live Spend-Spike Radar</h2>
                <div className="field-hint">
                  Compares today&apos;s UTC spend against your 7-day rolling daily average and monthly cap across Email (Brevo), Slack, Discord, Telegram, and custom webhooks.
                </div>
              </div>
              <button
                type="button"
                className={`btn btn-sm ${sentKey === 'ch-eval' ? 'btn-sent' : ''}`}
                disabled={busy === 'ch-eval'}
                onClick={handleEvaluateChannels}
              >
                {busy === 'ch-eval' ? 'Evaluating...' : sentKey === 'ch-eval' ? '✓ Evaluated' : 'Check & Notify Now'}
              </button>
            </div>
            <div className="summary-strip" style={{ marginBottom: 0, border: 'none', borderRadius: 0 }}>
              <div className="summary-cell">
                <div className="cell-label">Today&apos;s Spend (UTC)</div>
                <div className="cell-figure" style={{ fontSize: 22 }}>
                  {fmt(proactive.radar?.today_usd || 0, 2)}
                </div>
                <div className="cell-sub mono">7-day avg: {fmt(proactive.radar?.avg_7d_usd || 0, 2)}/day</div>
              </div>
              <div className="summary-cell">
                <div className="cell-label">Daily Spike Ratio</div>
                <div
                  className="cell-figure"
                  style={{ fontSize: 22, color: proactive.radar?.is_spiking ? 'var(--err)' : 'var(--ok)' }}
                >
                  {proactive.radar?.spike_ratio || '0.00'}x
                </div>
                <div className="cell-sub">
                  {proactive.radar?.is_spiking ? 'Above 2.0x daily baseline' : 'Within normal daily baseline'}
                </div>
              </div>
              <div className="summary-cell">
                <div className="cell-label">MTD Spend Monitored</div>
                <div className="cell-figure" style={{ fontSize: 22 }}>
                  {fmt(proactive.radar?.mtd_usd || 0, 2)}
                </div>
                <div className="cell-sub">12h cooldown prevents duplicate alert spam</div>
              </div>
            </div>
          </div>

          <div className="split-2">
            <div className="sheet">
              <div className="sheet-head">
                <h2 className="sheet-title">Add Proactive Alert Channel</h2>
                <span className="tag">{(proactive.effective_plan || 'free').toUpperCase()}</span>
              </div>
              <div className="sheet-body">
                <form onSubmit={handleCreateChannel}>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="ch-type">Channel Type</label>
                      <select
                        id="ch-type"
                        className="select"
                        value={chForm.channel_type}
                        onChange={(e) => setChForm({ ...chForm, channel_type: e.target.value, target: '' })}
                      >
                        <option value="email">Email (Brevo HTTPS — Free &amp; Paid)</option>
                        <option value="slack">Slack Incoming Webhook (Pro+)</option>
                        <option value="discord">Discord Webhook (Pro+)</option>
                        <option value="telegram">Telegram Chat ID (Pro+)</option>
                        <option value="webhook">Custom HTTPS Webhook (Pro+)</option>
                      </select>
                    </div>
                    <div className="field">
                      <label htmlFor="ch-lbl">Label</label>
                      <input
                        id="ch-lbl"
                        className="input"
                        required
                        placeholder="e.g. Founder Spike Alert"
                        value={chForm.label}
                        onChange={(e) => setChForm({ ...chForm, label: e.target.value })}
                      />
                    </div>
                  </div>

                  <div className="field">
                    <label htmlFor="ch-tgt">
                      {chForm.channel_type === 'email'
                        ? 'Recipient Email Address'
                        : chForm.channel_type === 'telegram'
                        ? 'Telegram Chat ID (bot token lives in .env TELEGRAM_BOT_TOKEN)'
                        : 'Public HTTPS Webhook URL'}
                    </label>
                    <input
                      id="ch-tgt"
                      className="input mono"
                      required
                      type={chForm.channel_type === 'email' ? 'email' : 'text'}
                      placeholder={
                        chForm.channel_type === 'email'
                          ? 'you@domain.com'
                          : chForm.channel_type === 'slack'
                          ? 'https://hooks.slack.com/services/...'
                          : chForm.channel_type === 'discord'
                          ? 'https://discord.com/api/webhooks/...'
                          : chForm.channel_type === 'telegram'
                          ? '123456789 or -1001234567890'
                          : 'https://your-ops-hook.example.com/mic-alert'
                      }
                      value={chForm.target}
                      onChange={(e) => setChForm({ ...chForm, target: e.target.value })}
                    />
                  </div>

                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="ch-mult">Daily Spike Multiplier (x avg)</label>
                      <input
                        id="ch-mult"
                        className="input mono"
                        required
                        value={chForm.spike_multiplier}
                        onChange={(e) => setChForm({ ...chForm, spike_multiplier: e.target.value })}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="ch-cap">Monthly Cap (USD, 0 = off)</label>
                      <input
                        id="ch-cap"
                        className="input mono"
                        value={chForm.monthly_cap_usd}
                        onChange={(e) => setChForm({ ...chForm, monthly_cap_usd: e.target.value })}
                      />
                    </div>
                  </div>

                  <label style={{ display: 'flex', alignItems: 'center', gap: 8, fontSize: 13, marginBottom: 14, cursor: 'pointer' }}>
                    <input
                      type="checkbox"
                      checked={chForm.weekly_digest}
                      onChange={(e) => setChForm({ ...chForm, weekly_digest: e.target.checked })}
                    />
                    <span>Include weekly Monday morning spend &amp; savings digest</span>
                  </label>

                  <button
                    type="submit"
                    className={`btn ${sentKey === 'ch-add' ? 'btn-sent' : ''}`}
                    disabled={busy === 'ch-add'}
                  >
                    {busy === 'ch-add' ? 'Saving...' : sentKey === 'ch-add' ? '✓ Channel Added' : 'Save Alert Channel'}
                  </button>
                </form>
              </div>
            </div>

            <div className="sheet">
              <div className="sheet-head">
                <h2 className="sheet-title">Configured Channels ({(proactive.channels || []).length})</h2>
              </div>
              {(proactive.channels || []).length === 0 ? (
                <div className="sheet-body" style={{ color: 'var(--ink-3)', fontSize: 13 }}>
                  No proactive channels configured yet. Add your email on the left and click <strong>Send Test</strong> to verify instant Brevo delivery.
                </div>
              ) : (
                <div className="table-scroll">
                  <table className="ledger-table">
                    <thead>
                      <tr>
                        <th>Channel</th>
                        <th>Triggers</th>
                        <th>Status</th>
                        <th className="num">Actions</th>
                      </tr>
                    </thead>
                    <tbody>
                      {(proactive.channels || []).map((ch) => (
                        <tr key={ch.id}>
                          <td>
                            <div style={{ display: 'flex', gap: 6, alignItems: 'center', flexWrap: 'wrap' }}>
                              <span className="tag">{String(ch.channel_type || '').toUpperCase()}</span>
                              <strong>{ch.label}</strong>
                            </div>
                            <div className="field-hint mono" style={{ marginTop: 3 }}>
                              {ch.target_display}
                            </div>
                          </td>
                          <td className="mono" style={{ fontSize: 12 }}>
                            &ge;{ch.spike_multiplier}x spike
                            <div className="field-hint">
                              Cap: {Number(ch.monthly_cap_usd || 0) > 0 ? fmt(ch.monthly_cap_usd, 2) : 'Off'}
                              {ch.weekly_digest ? ' · Weekly digest' : ''}
                            </div>
                          </td>
                          <td>
                            <span className={`tag ${ch.enabled ? 'tag-ok' : ''}`}>
                              {ch.enabled ? 'active' : 'paused'}
                            </span>
                          </td>
                          <td className="num" style={{ whiteSpace: 'nowrap' }}>
                            <div style={{ display: 'inline-flex', gap: 6 }}>
                              <button
                                type="button"
                                className={`btn btn-outline btn-sm ${sentKey === `ch-test-${ch.id}` ? 'btn-sent' : ''}`}
                                disabled={busy === `ch-test-${ch.id}`}
                                onClick={() => handleTestChannel(ch)}
                              >
                                {busy === `ch-test-${ch.id}` ? 'Sending...' : sentKey === `ch-test-${ch.id}` ? '✓ Sent' : 'Test'}
                              </button>
                              <button
                                type="button"
                                className="btn btn-outline btn-sm"
                                disabled={busy === `ch-tog-${ch.id}`}
                                onClick={() => handleToggleChannel(ch)}
                              >
                                {ch.enabled ? 'Pause' : 'Resume'}
                              </button>
                              <button
                                type="button"
                                className="btn btn-danger btn-sm"
                                disabled={busy === `ch-del-${ch.id}`}
                                onClick={() => handleDeleteChannel(ch)}
                              >
                                Delete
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
        </div>
      ) : (
        <div style={{ display: 'grid', gap: 20 }}>
          {newTokenReveal && (
            <div className="sheet" style={{ borderColor: 'var(--ok)' }}>
              <div className="sheet-head" style={{ background: 'var(--ok-bg)' }}>
                <div>
                  <strong style={{ color: 'var(--ok)' }}>
                    Webhook Token Created for {newTokenReveal.label} (Shown Once)
                  </strong>
                  <div className="field-hint">
                    Only its SHA-256 hash is saved in PostgreSQL. Send it in <span className="mono">X-MIC-Webhook-Token</span> (and optionally sign body with HMAC-SHA256 in <span className="mono">X-MIC-Signature</span>).
                  </div>
                </div>
                <div style={{ display: 'flex', gap: 8 }}>
                  <button
                    type="button"
                    className={`btn btn-sm ${copied ? 'btn-sent' : ''}`}
                    onClick={copyWebhookToken}
                  >
                    {copied ? '✓ Copied' : 'Copy Token'}
                  </button>
                  <button type="button" className="btn btn-outline btn-sm" onClick={() => setNewTokenReveal(null)}>
                    Dismiss
                  </button>
                </div>
              </div>
              <div className="sheet-body">
                <pre className="code-block" style={{ margin: 0, fontSize: 12.5 }}>
{`curl -X POST ${webhookOrigin}/api/webhooks/budget-alerts \\
  -H "X-MIC-Webhook-Token: ${newTokenReveal.raw_token}" \\
  -H "Content-Type: application/json" \\
  -d '{"provider":"${newTokenReveal.provider === '*' ? 'aws' : newTokenReveal.provider}","budget_name":"Monthly Cap","threshold_usd":"25.00","actual_usd":"28.50","severity":"critical"}'`}
                </pre>
              </div>
            </div>
          )}

          <div className="sheet">
            <div className="sheet-head">
              <div>
                <h2 className="sheet-title">Inbound Provider Budget Alerts ({alerts.length})</h2>
                <div className="field-hint">
                  Receives signed alerts on <span className="mono">POST /api/webhooks/budget-alerts</span> from AWS, GCP, Azure, Cloudflare, and Vercel.
                </div>
              </div>
            </div>
            {alerts.length === 0 ? (
              <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
                No budget alerts received yet. Register a signed webhook endpoint or run a simulated provider alert below.
              </div>
            ) : (
              <div className="table-scroll">
                <table className="ledger-table">
                  <thead>
                    <tr>
                      <th>Provider &amp; Budget</th>
                      <th className="num">Actual / Budget</th>
                      <th>Status</th>
                      <th>Received</th>
                      <th className="num">Action</th>
                    </tr>
                  </thead>
                  <tbody>
                    {alerts.map((a) => (
                      <tr key={a.id}>
                        <td>
                          <div style={{ display: 'flex', gap: 6, alignItems: 'center', flexWrap: 'wrap' }}>
                            <span className="tag">{PROVIDER_LABELS[a.provider] || a.provider}</span>
                            <strong>{a.budget_name}</strong>
                            {a.site_name && <span className="tag">{a.site_name}</span>}
                          </div>
                          <div className="field-hint" style={{ marginTop: 4 }}>{a.message}</div>
                        </td>
                        <td className="num mono">
                          <strong>{fmt(a.actual_usd, 2)}</strong> / {fmt(a.threshold_usd, 2)}
                        </td>
                        <td>
                          <div style={{ display: 'flex', gap: 5, flexWrap: 'wrap' }}>
                            <span className={`tag ${a.severity === 'critical' ? 'tag-err' : a.severity === 'warning' ? 'tag-warn' : ''}`}>
                              {a.severity}
                            </span>
                            {a.signature_valid && <span className="tag tag-ok">signed</span>}
                          </div>
                        </td>
                        <td style={{ fontSize: 12.5, color: 'var(--ink-2)', whiteSpace: 'nowrap' }}>
                          {fmtTime(a.received_at)}
                        </td>
                        <td className="num">
                          {a.acknowledged_at ? (
                            <span className="field-hint">Acknowledged</span>
                          ) : (
                            <button
                              type="button"
                              className="btn btn-outline btn-sm"
                              disabled={busy === `ack-${a.id}`}
                              onClick={() => handleAck(a.id)}
                            >
                              Acknowledge
                            </button>
                          )}
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>

          <div className="split-2">
            <div className="sheet">
              <div className="sheet-head">
                <h2 className="sheet-title">Create Signed Webhook Endpoint</h2>
              </div>
              <div className="sheet-body">
                <form onSubmit={handleCreateWebhook}>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="wh-prov">Provider</label>
                      <select
                        id="wh-prov"
                        className="select"
                        value={whForm.provider}
                        onChange={(e) => setWhForm({ ...whForm, provider: e.target.value })}
                      >
                        <option value="aws">AWS Budgets / SNS</option>
                        <option value="gcp">GCP Pub/Sub Budgets</option>
                        <option value="azure">Azure Cost Alerts</option>
                        <option value="cloudflare">Cloudflare Notifications</option>
                        <option value="vercel">Vercel Spend Alerts</option>
                        <option value="cpanel">cPanel Disk / Quota Alerts</option>
                        <option value="custom">Custom Domain / Host</option>
                        <option value="*">Any Provider (*)</option>
                      </select>
                    </div>
                    <div className="field">
                      <label htmlFor="wh-ref">HMAC Secret Ref (Rule 7)</label>
                      <input
                        id="wh-ref"
                        className="input mono"
                        value={whForm.secret_ref}
                        onChange={(e) => setWhForm({ ...whForm, secret_ref: e.target.value })}
                      />
                    </div>
                  </div>
                  <div className="field">
                    <label htmlFor="wh-label">Endpoint label</label>
                    <input
                      id="wh-label"
                      className="input"
                      required
                      placeholder="e.g. AWS Production Budgets"
                      value={whForm.label}
                      onChange={(e) => setWhForm({ ...whForm, label: e.target.value })}
                    />
                  </div>
                  <button
                    type="submit"
                    className={`btn ${sentKey === 'wh' ? 'btn-sent' : ''}`}
                    disabled={busy === 'wh'}
                  >
                    {busy === 'wh' ? 'Generating...' : sentKey === 'wh' ? '✓ Token Created' : 'Generate Webhook Token'}
                  </button>
                </form>

                {endpoints.length > 0 && (
                  <div style={{ marginTop: 18, paddingTop: 14, borderTop: '1px solid var(--line)' }}>
                    <div className="cell-label" style={{ marginBottom: 8 }}>Issued Endpoints ({endpoints.length})</div>
                    <div className="table-scroll">
                      <table className="ledger-table">
                        <tbody>
                          {endpoints.map((ep) => (
                            <tr key={ep.id}>
                              <td>
                                <strong>{ep.label}</strong>
                                <div className="field-hint mono">
                                  {ep.prefix}... · {PROVIDER_LABELS[ep.provider] || ep.provider}
                                </div>
                              </td>
                              <td>
                                <span className={`tag ${ep.active ? 'tag-ok' : 'tag-err'}`}>
                                  {ep.active ? 'active' : 'revoked'}
                                </span>
                              </td>
                              <td className="num">
                                {ep.active && (
                                  <button
                                    type="button"
                                    className="btn btn-danger btn-sm"
                                    disabled={busy === `rev-${ep.id}`}
                                    onClick={() => handleRevokeWebhook(ep)}
                                  >
                                    Revoke
                                  </button>
                                )}
                              </td>
                            </tr>
                          ))}
                        </tbody>
                      </table>
                    </div>
                  </div>
                )}
              </div>
            </div>

            <div className="sheet">
              <div className="sheet-head">
                <h2 className="sheet-title">Simulate Provider Budget Alert</h2>
              </div>
              <div className="sheet-body">
                <form onSubmit={handleSendTestAlert}>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="ta-prov">Provider</label>
                      <select
                        id="ta-prov"
                        className="select"
                        value={testForm.provider}
                        onChange={(e) => setTestForm({ ...testForm, provider: e.target.value })}
                      >
                        <option value="aws">AWS</option>
                        <option value="gcp">GCP</option>
                        <option value="azure">Azure</option>
                        <option value="cloudflare">Cloudflare</option>
                        <option value="vercel">Vercel</option>
                        <option value="cpanel">cPanel</option>
                        <option value="custom">Custom Domain / Host</option>
                      </select>
                    </div>
                    <div className="field">
                      <label htmlFor="ta-sev">Severity</label>
                      <select
                        id="ta-sev"
                        className="select"
                        value={testForm.severity}
                        onChange={(e) => setTestForm({ ...testForm, severity: e.target.value })}
                      >
                        <option value="warning">Warning</option>
                        <option value="critical">Critical</option>
                        <option value="info">Info</option>
                      </select>
                    </div>
                  </div>
                  <div className="field">
                    <label htmlFor="ta-name">Budget name</label>
                    <input
                      id="ta-name"
                      className="input"
                      required
                      value={testForm.budget_name}
                      onChange={(e) => setTestForm({ ...testForm, budget_name: e.target.value })}
                    />
                  </div>
                  <div className="form-grid-2">
                    <div className="field">
                      <label htmlFor="ta-th">Threshold (USD)</label>
                      <input
                        id="ta-th"
                        className="input mono"
                        required
                        value={testForm.threshold_usd}
                        onChange={(e) => setTestForm({ ...testForm, threshold_usd: e.target.value })}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="ta-ac">Actual (USD)</label>
                      <input
                        id="ta-ac"
                        className="input mono"
                        required
                        value={testForm.actual_usd}
                        onChange={(e) => setTestForm({ ...testForm, actual_usd: e.target.value })}
                      />
                    </div>
                  </div>
                  <div className="field">
                    <label htmlFor="ta-site">Target site (optional)</label>
                    <select
                      id="ta-site"
                      className="select"
                      value={testForm.site_id}
                      onChange={(e) => setTestForm({ ...testForm, site_id: e.target.value })}
                    >
                      <option value="">Account-wide alert</option>
                      {sites.map((s) => (
                        <option key={s.id} value={s.id}>
                          {s.name}
                        </option>
                      ))}
                    </select>
                  </div>
                  <button
                    type="submit"
                    className={`btn btn-outline ${sentKey === 'test-alert' ? 'btn-sent' : ''}`}
                    disabled={busy === 'test-alert'}
                  >
                    {busy === 'test-alert' ? 'Sending...' : sentKey === 'test-alert' ? '✓ Alert Recorded' : 'Trigger Test Budget Alert'}
                  </button>
                </form>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
