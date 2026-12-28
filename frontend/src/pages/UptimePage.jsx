import React, { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import { CountUp, ShimmerRows, useSentState } from '../components/MicroUI';
import { useCurrency } from '../utils/currency';

function fmtDateTime(iso) {
  if (!iso) return 'Not checked yet';
  return new Date(iso).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  });
}

export function UptimeScreen({ sites, navigate, onRefreshWorkspace }) {
  const { fmt, isNonUSD } = useCurrency();
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [sentKey, markSent] = useSentState();

  const [form, setForm] = useState({
    site_id: '',
    name: '',
    target_url: '',
    interval_minutes: 15
  });

  const loadUptime = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    setError('');
    try {
      const res = await api.getUptime();
      setData(res);
    } catch (e) {
      if (!silent) setError(e.message);
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  useEffect(() => {
    loadUptime(false);
    const interval = setInterval(() => {
      if (document.visibilityState === 'visible') {
        loadUptime(true);
      }
    }, 30000);
    return () => clearInterval(interval);
  }, [loadUptime]);

  const limits = data?.limits || {};
  const minInterval = limits.min_uptime_interval_min || 15;
  const isProIntervalUnlocked = minInterval <= 5;
  const monitors = data?.monitors || [];
  const incidents = data?.incidents || [];
  const summary = data?.summary || {};

  function handleSiteSelect(nextSiteId) {
    const picked = sites.find((s) => s.id === nextSiteId);
    setForm((prev) => ({
      ...prev,
      site_id: nextSiteId,
      name: picked && !prev.name ? picked.name : prev.name
    }));
  }

  async function handleCreate(e) {
    e.preventDefault();
    if (busy) return;
    setBusy('add');
    setError('');
    setMessage('');
    try {
      const created = await api.createUptimeMonitor({
        site_id: form.site_id,
        name: form.name,
        target_url: form.target_url,
        interval_minutes: Number(form.interval_minutes) || minInterval
      });
      setForm({
        site_id: '',
        name: '',
        target_url: '',
        interval_minutes: isProIntervalUnlocked ? 5 : 15
      });
      markSent('add');
      setMessage(
        created.status === 'up'
          ? `Monitor "${created.name}" is UP (HTTP ${created.status_code} · ${created.latency_ms} ms).`
          : `Monitor "${created.name}" saved — initial check returned: ${created.cause || 'unreachable'}.`
      );
      await loadUptime(true);
      if (onRefreshWorkspace) onRefreshWorkspace();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleCheckNow(mon) {
    if (busy) return;
    setBusy(`chk-${mon.id}`);
    setError('');
    setMessage('');
    try {
      const res = await api.checkUptimeMonitorNow(mon.id);
      markSent(`chk-${mon.id}`);
      setMessage(
        res.status === 'up'
          ? `${mon.name} is UP (HTTP ${res.status_code} · ${res.latency_ms} ms).`
          : `${mon.name} returned DOWN (${res.cause}).`
      );
      await loadUptime(true);
      if (onRefreshWorkspace) onRefreshWorkspace();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleToggle(mon) {
    setBusy(`tog-${mon.id}`);
    setError('');
    try {
      await api.updateUptimeMonitor(mon.id, { enabled: !mon.enabled });
      await loadUptime(true);
      if (onRefreshWorkspace) onRefreshWorkspace();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleDelete(mon) {
    if (!window.confirm(`Delete uptime monitor "${mon.name}" (${mon.target_url})?`)) return;
    setBusy(`del-${mon.id}`);
    setError('');
    try {
      await api.deleteUptimeMonitor(mon.id);
      await loadUptime(true);
      if (onRefreshWorkspace) onRefreshWorkspace();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  const downCount = Number(summary.down_count || 0);
  const upCount = Number(summary.up_count || 0);

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Website Uptime, Outage &amp; SSL Monitor</h1>
          <div className="page-sub">
            2-check confirmed DOWN &amp; RECOVERED alerts via Email, Slack, Discord, or Telegram — paired with live SSL certificate expiry and daily cloud burn while down.
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          <button type="button" className="btn btn-outline btn-sm" onClick={() => loadUptime(false)} disabled={loading}>
            {loading ? 'Refreshing...' : 'Refresh Status'}
          </button>
          <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/ranking')}>
            Alert Channels &rarr;
          </button>
        </div>
      </div>

      {error && <div className="banner-err" role="alert">{error}</div>}
      {message && <div className="banner-ok" role="status">{message}</div>}

      <section className="summary-strip" aria-label="Uptime Overview">
        <div className="summary-cell">
          <div className="cell-label" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <span className={`live-dot ${downCount === 0 && upCount > 0 ? 'on' : ''}`} aria-hidden="true" />
            <span>Current Status</span>
          </div>
          <div
            className="cell-figure"
            style={{ color: downCount > 0 ? 'var(--err)' : upCount > 0 ? 'var(--ok)' : 'var(--ink)' }}
          >
            {downCount > 0 ? `${downCount} DOWN` : `${upCount} UP`}
          </div>
          <div className="cell-sub">
            {summary.total_monitors || 0} monitor(s) · {summary.open_incidents || 0} active incident(s)
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Avg Response Time</div>
          <div className="cell-figure">
            <CountUp value={summary.avg_latency_ms || 0} decimals={0} />{' '}
            <span style={{ fontSize: 15, fontWeight: 500, color: 'var(--ink-3)' }}>ms</span>
          </div>
          <div className="cell-sub">
            Check cadence: {isProIntervalUnlocked ? 'down to 3 min' : '15 min (Free)'}
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">SSL Expiry Guard</div>
          <div
            className="cell-figure"
            style={{ color: Number(summary.ssl_expiring_soon || 0) > 0 ? 'var(--warn)' : 'var(--ink)' }}
          >
            {limits.ssl_expiry_alerts
              ? Number(summary.ssl_expiring_soon || 0) > 0
                ? `${summary.ssl_expiring_soon} Expiring`
                : 'All Valid'
              : 'Pro+'}
          </div>
          <div className="cell-sub">
            {limits.ssl_expiry_alerts
              ? 'Warns 14 days before HTTPS cert expires'
              : 'Upgrade to Pro for 14-day SSL expiry alerts'}
          </div>
        </div>
      </section>

      <div className="split-2" style={{ marginBottom: 22 }}>
        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title">Add Website Monitor</h2>
            <span className="tag">
              {limits.max_uptime_monitors < 0
                ? 'Unlimited'
                : `${monitors.length} / ${limits.max_uptime_monitors || 2} Free`}
            </span>
          </div>
          <div className="sheet-body">
            <form onSubmit={handleCreate}>
              <div className="field">
                <label htmlFor="up-url">Website or Health Endpoint URL</label>
                <input
                  id="up-url"
                  className="input mono"
                  required
                  placeholder="https://mybusiness.com or https://app.com/health"
                  value={form.target_url}
                  onChange={(e) => setForm({ ...form, target_url: e.target.value })}
                />
              </div>

              <div className="form-grid-2">
                <div className="field">
                  <label htmlFor="up-name">Monitor Label</label>
                  <input
                    id="up-name"
                    className="input"
                    placeholder="e.g. Production Web"
                    value={form.name}
                    onChange={(e) => setForm({ ...form, name: e.target.value })}
                  />
                </div>

                <div className="field">
                  <label htmlFor="up-int">Check Frequency</label>
                  <select
                    id="up-int"
                    className="select"
                    value={form.interval_minutes}
                    onChange={(e) => setForm({ ...form, interval_minutes: Number(e.target.value) })}
                  >
                    <option value={3} disabled={!isProIntervalUnlocked}>
                      Every 3 minutes {isProIntervalUnlocked ? '' : '(Pro+)'}
                    </option>
                    <option value={5} disabled={!isProIntervalUnlocked}>
                      Every 5 minutes {isProIntervalUnlocked ? '' : '(Pro+)'}
                    </option>
                    <option value={15}>Every 15 minutes</option>
                    <option value={30}>Every 30 minutes</option>
                    <option value={60}>Every 60 minutes</option>
                  </select>
                </div>
              </div>

              <div className="field">
                <label htmlFor="up-site">Link to Registered MIC Site (optional — shows cloud burn while down)</label>
                <select
                  id="up-site"
                  className="select"
                  value={form.site_id}
                  onChange={(e) => handleSiteSelect(e.target.value)}
                >
                  <option value="">Standalone URL (no cost link)</option>
                  {sites.map((s) => (
                    <option key={s.id} value={s.id}>
                      {s.name} ({s.cloud_tag_key}={s.cloud_tag_value})
                    </option>
                  ))}
                </select>
                <div className="field-hint">
                  Outage alerts automatically email your MIC account (plus any Slack, Discord, or Telegram channels added under Ranking &amp; Alerts).
                </div>
              </div>

              <button
                type="submit"
                className={`btn ${sentKey === 'add' ? 'btn-sent' : ''}`}
                disabled={busy === 'add'}
              >
                {busy === 'add' ? 'Checking Site...' : sentKey === 'add' ? '✓ Monitor Active' : 'Start Monitoring'}
              </button>
            </form>
          </div>
        </div>

        <div className="sheet">
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title">Monitored Websites ({monitors.length})</h2>
              <div className="field-hint">
                Double-checks failures before alerting to avoid deploy false alarms.
              </div>
            </div>
          </div>

          {loading && !data ? (
            <ShimmerRows rows={4} />
          ) : monitors.length === 0 ? (
            <div className="sheet-body" style={{ color: 'var(--ink-3)', fontSize: 13.5 }}>
              No websites monitored yet. Add your domain on the left to run an instant live HTTP &amp; SSL check.
            </div>
          ) : (
            <div className="table-scroll">
              <table className="ledger-table">
                <thead>
                  <tr>
                    <th>Website</th>
                    <th>Status</th>
                    <th className="num">Latency</th>
                    <th className="hide-mobile">SSL Cert</th>
                    <th className="num hide-mobile">Burn / Day</th>
                    <th className="num">Actions</th>
                  </tr>
                </thead>
                <tbody>
                  {monitors.map((m) => {
                    const isDown = m.enabled && m.status === 'down';
                    const isUp = m.enabled && m.status === 'up';
                    return (
                      <tr key={m.id}>
                        <td>
                          <strong>{m.name}</strong>
                          <div className="field-hint mono" style={{ wordBreak: 'break-all' }}>
                            {m.target_url}
                          </div>
                          <div className="field-hint">
                            Every {m.interval_minutes}m · Checked: {fmtDateTime(m.last_checked_at)}
                            {m.site_name ? ` · Site: ${m.site_name}` : ''}
                          </div>
                          {isDown && m.last_error && (
                            <div className="inline-err" style={{ marginTop: 4 }}>
                              {m.last_error}
                            </div>
                          )}
                        </td>
                        <td>
                          <span className={`tag ${!m.enabled ? '' : isDown ? 'tag-err' : isUp ? 'tag-ok' : 'tag-warn'}`}>
                            {!m.enabled
                              ? 'paused'
                              : isDown
                              ? `DOWN${m.status_code ? ` ${m.status_code}` : ''}`
                              : isUp
                              ? `UP ${m.status_code || 200}`
                              : 'checking'}
                          </span>
                          <div className="field-hint mono" style={{ marginTop: 3 }}>
                            {m.uptime_pct}% up
                          </div>
                        </td>
                        <td className="num mono">
                          {m.latency_ms > 0 ? `${m.latency_ms} ms` : '—'}
                        </td>
                        <td className="hide-mobile">
                          {!m.ssl_unlocked ? (
                            <button
                              type="button"
                              className="tag"
                              style={{ cursor: 'pointer' }}
                              onClick={() => navigate('/app/billing')}
                            >
                              Pro+
                            </button>
                          ) : typeof m.ssl_days_left === 'number' ? (
                            <span className={`tag ${m.ssl_days_left <= 14 ? 'tag-warn' : 'tag-ok'}`}>
                              {m.ssl_days_left}d left
                            </span>
                          ) : (
                            <span className="field-hint">HTTP / N/A</span>
                          )}
                        </td>
                        <td className="num hide-mobile mono">
                          {Number(m.mtd_cost_usd || 0) > 0
                            ? `${fmt(m.daily_burn_usd, isNonUSD ? 2 : 3)}/d`
                            : '—'}
                        </td>
                        <td className="num" style={{ whiteSpace: 'nowrap' }}>
                          <div style={{ display: 'inline-flex', gap: 6 }}>
                            <button
                              type="button"
                              className={`btn btn-outline btn-sm ${sentKey === `chk-${m.id}` ? 'btn-sent' : ''}`}
                              disabled={busy === `chk-${m.id}`}
                              onClick={() => handleCheckNow(m)}
                            >
                              {busy === `chk-${m.id}` ? '...' : sentKey === `chk-${m.id}` ? '✓' : 'Check'}
                            </button>
                            <button
                              type="button"
                              className="btn btn-outline btn-sm"
                              disabled={busy === `tog-${m.id}`}
                              onClick={() => handleToggle(m)}
                            >
                              {m.enabled ? 'Pause' : 'Resume'}
                            </button>
                            <button
                              type="button"
                              className="btn btn-danger btn-sm"
                              disabled={busy === `del-${m.id}`}
                              onClick={() => handleDelete(m)}
                            >
                              Delete
                            </button>
                          </div>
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

      <div className="sheet">
        <div className="sheet-head">
          <div>
            <h2 className="sheet-title">Outage &amp; Recovery Incident History ({incidents.length})</h2>
            <div className="field-hint">
              Logged only when a real outage starts or recovers (zero idle database noise).
            </div>
          </div>
        </div>
        {incidents.length === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-3)', fontSize: 13 }}>
            Zero downtime incidents recorded across your monitored websites.
          </div>
        ) : (
          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th>Monitor</th>
                  <th>Root Cause</th>
                  <th>Started</th>
                  <th className="hide-mobile">Recovered</th>
                  <th className="num">Duration</th>
                </tr>
              </thead>
              <tbody>
                {incidents.map((inc) => (
                  <tr key={inc.id}>
                    <td>
                      <strong>{inc.monitor_name}</strong>
                      <div className="field-hint mono">{inc.target_url}</div>
                    </td>
                    <td>
                      <span className={`tag ${inc.ongoing ? 'tag-err' : ''}`}>{inc.cause}</span>
                    </td>
                    <td style={{ fontSize: 12.5, whiteSpace: 'nowrap' }}>{fmtDateTime(inc.started_at)}</td>
                    <td className="hide-mobile" style={{ fontSize: 12.5, whiteSpace: 'nowrap', color: 'var(--ink-2)' }}>
                      {inc.resolved_at ? fmtDateTime(inc.resolved_at) : 'Still down'}
                    </td>
                    <td className="num mono">
                      <strong style={{ color: inc.ongoing ? 'var(--err)' : 'var(--ok)' }}>
                        {inc.duration_label}
                      </strong>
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
