import React, { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../api/client';
import { CountUp, ShimmerRows, SlidingTabs, ValidTick, useSentState } from '../components/MicroUI';

const METRIC_META = {
  api_call: { label: 'API Calls', unit: 'requests', decimals: 0 },
  bandwidth: { label: 'Bandwidth', unit: 'GB', decimals: 4 },
  storage_snapshot: { label: 'Storage (Avg)', unit: 'GB', decimals: 4 },
  page_view: { label: 'Page Views', unit: 'views', decimals: 0 },
  compute: { label: 'Compute', unit: 'minutes', decimals: 2 }
};

function fmtQty(amount, eventType) {
  const meta = METRIC_META[eventType] || { decimals: 4 };
  const n = Number(amount || 0);
  return n.toLocaleString(undefined, {
    minimumFractionDigits: meta.decimals,
    maximumFractionDigits: meta.decimals
  });
}

function fmtTime(iso) {
  if (!iso) return 'Never run';
  return new Date(iso).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  });
}

function fmtBucket(iso, granularity) {
  const d = new Date(iso);
  if (granularity === 'month') {
    return iso.slice(0, 7) + ' UTC';
  }
  if (granularity === 'day') {
    return iso.slice(0, 10) + ' UTC';
  }
  return d.toISOString().slice(0, 16).replace('T', ' ') + ' UTC';
}

function randomEventId() {
  return `evt_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 7)}`;
}

export function LiveUsageScreen({ sites, navigate, lastCreatedRawKey }) {
  const [siteId, setSiteId] = useState('');
  const [granularity, setGranularity] = useState('hour');
  const [usage, setUsage] = useState(null);
  const [loading, setLoading] = useState(true);
  const [rollingUp, setRollingUp] = useState(false);
  const [showTester, setShowTester] = useState(false);
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [sentKey, markSent] = useSentState();

  const [testForm, setTestForm] = useState({
    site_key: lastCreatedRawKey || '',
    event_id: randomEventId(),
    event_type: 'api_call',
    amount: '1'
  });
  const [sending, setSending] = useState(false);

  const loadUsage = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const data = await api.getUsage({ siteId, granularity });
      setUsage(data);
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, [siteId, granularity]);

  useEffect(() => {
    loadUsage();
  }, [loadUsage]);

  const lastAppliedKeyRef = useRef(lastCreatedRawKey || '');

  useEffect(() => {
    if (lastCreatedRawKey && lastCreatedRawKey !== lastAppliedKeyRef.current) {
      lastAppliedKeyRef.current = lastCreatedRawKey;
      setTestForm((prev) => ({ ...prev, site_key: lastCreatedRawKey }));
    }
  }, [lastCreatedRawKey]);

  async function handleRunRollup() {
    if (rollingUp) return;
    setRollingUp(true);
    setError('');
    setMessage('');
    try {
      const res = await api.triggerRollup();
      markSent('rollup');
      setMessage(`Rolled up ${res.events_rolled} pending event(s) into hour, day, and month buckets.`);
      await loadUsage();
    } catch (e) {
      setError(e.message);
    } finally {
      setRollingUp(false);
    }
  }

  async function handleSendEvent(e, keepSameId = false) {
    if (e) e.preventDefault();
    if (sending) return;
    if (!testForm.site_key.trim()) {
      setError('Paste a site API key (from Site API Keys) to send an event.');
      return;
    }
    setSending(true);
    setError('');
    setMessage('');
    try {
      const res = await api.sendEventWithKey(testForm.site_key, {
        event_id: testForm.event_id,
        event_type: testForm.event_type,
        amount: testForm.amount
      });
      if (res.status === 'duplicate') {
        markSent('dup');
        setMessage(`Idempotency verified: event_id "${res.event_id}" was accepted as a duplicate and counted 0 extra times.`);
      } else {
        markSent('send');
        setMessage(`Event "${res.event_id}" recorded (${res.amount} ${res.unit}). Click "Run Rollup Now" to fold it into buckets, or click "Repeat Same event_id" to test idempotency.`);
      }
      if (!keepSameId && res.status !== 'duplicate') {
        // Keep current event_id in place so user can test duplicate submission with 1 click if desired
      }
      await loadUsage();
    } catch (err) {
      setError(err.message);
    } finally {
      setSending(false);
    }
  }

  const totalsByType = {};
  for (const t of usage?.totals || []) {
    totalsByType[t.event_type] = t;
  }

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Live Usage & Rollups</h1>
          <div className="page-sub">
            Usage rolled up as of: <strong>{fmtTime(usage?.usage_as_of)}</strong> · Pending unrolled raw events:{' '}
            <strong className="mono">{usage?.unrolled_events ?? 0}</strong>
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          <button
            type="button"
            className={`btn ${sentKey === 'rollup' ? 'btn-sent' : ''}`}
            disabled={rollingUp}
            onClick={handleRunRollup}
          >
            {rollingUp ? 'Rolling up...' : sentKey === 'rollup' ? '✓ Rolled Up' : 'Run Rollup Now'}
          </button>
          <button
            type="button"
            className="btn btn-outline"
            onClick={() => setShowTester((v) => !v)}
          >
            {showTester ? 'Hide Event Tester' : 'Send Test Event / curl'}
          </button>
          <button type="button" className="btn btn-outline" onClick={() => navigate('/app/keys')}>
            Site API Keys
          </button>
        </div>
      </div>

      {error && <div className="banner-err">{error}</div>}
      {message && <div className="banner-ok">{message}</div>}

      {showTester && (
        <div className="sheet" style={{ marginBottom: 22 }}>
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title">Ingest Metered Event (POST /api/events)</h2>
              <div className="field-hint">
                Authenticates with a per-site key. Sending the same <span className="mono">event_id</span> twice proves Rule 2 idempotency.
              </div>
            </div>
            <button
              type="button"
              className="btn btn-outline btn-sm"
              onClick={() => setTestForm({ ...testForm, event_id: randomEventId() })}
            >
              New event_id
            </button>
          </div>
          <div className="sheet-body">
            <form onSubmit={(e) => handleSendEvent(e, true)}>
              <div className="split-2">
                <div>
                  <div className="field">
                    <label htmlFor="ev-key">Per-site API key</label>
                    <div className="input-tick-wrap">
                      <input
                        id="ev-key"
                        className="input mono"
                        placeholder="mic_live_..."
                        required
                        value={testForm.site_key}
                        onChange={(e) => setTestForm({ ...testForm, site_key: e.target.value })}
                      />
                      <ValidTick show={testForm.site_key.trim().startsWith('mic_live_')} />
                    </div>
                  </div>
                  <div className="form-grid-3">
                    <div className="field">
                      <label htmlFor="ev-id">Client event_id</label>
                      <input
                        id="ev-id"
                        className="input mono"
                        required
                        value={testForm.event_id}
                        onChange={(e) => setTestForm({ ...testForm, event_id: e.target.value })}
                      />
                    </div>
                    <div className="field">
                      <label htmlFor="ev-type">Event type</label>
                      <select
                        id="ev-type"
                        className="select"
                        value={testForm.event_type}
                        onChange={(e) => setTestForm({ ...testForm, event_type: e.target.value })}
                      >
                        <option value="api_call">api_call (requests)</option>
                        <option value="bandwidth">bandwidth (GB)</option>
                        <option value="storage_snapshot">storage_snapshot (GB)</option>
                        <option value="page_view">page_view (views)</option>
                        <option value="compute">compute (minutes)</option>
                      </select>
                    </div>
                    <div className="field">
                      <label htmlFor="ev-amt">Quantity</label>
                      <input
                        id="ev-amt"
                        className="input mono"
                        required
                        value={testForm.amount}
                        onChange={(e) => setTestForm({ ...testForm, amount: e.target.value })}
                      />
                    </div>
                  </div>
                  <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                    <button
                      type="submit"
                      className={`btn ${sentKey === 'send' ? 'btn-sent' : ''}`}
                      disabled={sending}
                    >
                      {sending ? 'Sending...' : sentKey === 'send' ? '✓ Sent' : 'Send Event'}
                    </button>
                    <button
                      type="button"
                      className="btn btn-outline"
                      disabled={sending}
                      onClick={() => handleSendEvent(null, true)}
                    >
                      Repeat Same event_id
                    </button>
                  </div>
                </div>

                <div>
                  <label className="cell-label" style={{ display: 'block', marginBottom: 6 }}>
                    Backend Integration Example (curl)
                  </label>
                  <pre className="code-block" style={{ margin: 0 }}>
{`curl -X POST ${typeof window !== 'undefined' ? window.location.origin : 'http://localhost:5173'}/api/events \\
  -H "Authorization: Bearer ${testForm.site_key || '<SITE_API_KEY>'}" \\
  -H "Content-Type: application/json" \\
  -d '{
    "event_id": "${testForm.event_id}",
    "event_type": "${testForm.event_type}",
    "amount": "${testForm.amount}"
  }'`}
                  </pre>
                </div>
              </div>
            </form>
          </div>
        </div>
      )}

      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'flex-end', gap: 12, flexWrap: 'wrap', marginBottom: 14 }}>
        <SlidingTabs
          value={granularity}
          onChange={setGranularity}
          options={[
            { value: 'hour', label: 'Hourly (48h)' },
            { value: 'day', label: 'Daily (MTD)' },
            { value: 'month', label: 'Monthly (12m)' }
          ]}
        />

        <div style={{ minWidth: 230 }}>
          <label htmlFor="usage-site" className="cell-label" style={{ display: 'block', marginBottom: 4 }}>
            Site Filter
          </label>
          <select
            id="usage-site"
            className="select"
            value={siteId}
            onChange={(e) => setSiteId(e.target.value)}
          >
            <option value="">All Registered Sites</option>
            {sites.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
        </div>
      </div>

      <section className="sheet metrics-strip">
        {Object.entries(METRIC_META).map(([type, meta]) => {
          const row = totalsByType[type];
          return (
            <div key={type} className="metrics-cell">
              <div className="cell-label">{meta.label}</div>
              <div className="mono" style={{ fontSize: 22, fontWeight: 600, margin: '4px 0 2px' }}>
                <CountUp value={row?.amount || 0} decimals={meta.decimals} formatCommas />
              </div>
              <div className="field-hint">
                {meta.unit} · {row?.event_count || 0} raw event(s)
              </div>
            </div>
          );
        })}
      </section>

      <div className="sheet">
        <div className="sheet-head">
          <div>
            <h2 className="sheet-title">Rolled-Up Buckets ({usage?.buckets?.length || 0})</h2>
            <div className="field-hint">
              Additive metrics sum raw events; <span className="mono">storage_snapshot</span> computes a time-weighted GB average per bucket.
            </div>
          </div>
        </div>
        {loading ? (
          <ShimmerRows rows={5} />
        ) : (usage?.buckets || []).length === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
            No rolled-up buckets in this window yet. Issue a Site API Key, send events to <span className="mono">POST /api/events</span>, and click <strong>Run Rollup Now</strong>.
          </div>
        ) : (
          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th>Bucket Start (UTC)</th>
                <th>Site</th>
                <th>Event Type</th>
                <th className="num">Quantity</th>
                <th>Unit</th>
                <th className="num">Raw Events</th>
              </tr>
            </thead>
            <tbody>
              {usage.buckets.map((b, i) => (
                <tr key={`${b.bucket_start}-${b.site_id}-${b.event_type}-${i}`}>
                  <td className="mono">{fmtBucket(b.bucket_start, granularity)}</td>
                  <td>
                    <strong>{b.site_name}</strong>
                  </td>
                  <td>
                    <span className="tag">{b.event_type}</span>
                  </td>
                  <td className="num">
                    <strong>{fmtQty(b.amount, b.event_type)}</strong>
                  </td>
                  <td className="mono" style={{ fontSize: 12.5, color: 'var(--ink-2)' }}>{b.unit}</td>
                  <td className="num">{b.event_count}</td>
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

export function APIKeysScreen({ sites, keys, onRefreshKeys, navigate, onKeyIssued }) {
  const [selectedSite, setSelectedSite] = useState(sites[0]?.id || '');
  const [newKeyReveal, setNewKeyReveal] = useState(null);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [copied, setCopied] = useState(false);

  useEffect(() => {
    if (!selectedSite && sites.length > 0) {
      setSelectedSite(sites[0].id);
    }
  }, [sites, selectedSite]);

  async function handleGenerate(e) {
    e.preventDefault();
    if (busy || !selectedSite) return;
    setError('');
    setCopied(false);
    setBusy('create');
    try {
      const created = await api.createKey(selectedSite);
      setNewKeyReveal(created);
      onKeyIssued(created.raw_key);
      await onRefreshKeys();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleRevoke(key) {
    if (!window.confirm(`Revoke key ${key.prefix}...? Any backend sending events with this key will receive 401 Unauthorized.`)) {
      return;
    }
    setError('');
    setBusy(`rev-${key.id}`);
    try {
      await api.revokeKey(key.id);
      await onRefreshKeys();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  function copyRawKey() {
    if (!newKeyReveal?.raw_key) return;
    navigator.clipboard.writeText(newKeyReveal.raw_key).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    });
  }

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Site API Keys</h1>
          <div className="page-sub">
            Per-site credentials for <span className="mono">POST /api/events</span> and <span className="mono">/api/events/batch</span>. Only SHA-256 hashes are stored in PostgreSQL.
          </div>
        </div>
        <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/app/usage')}>
          Go to Live Usage &rarr;
        </button>
      </div>

      {error && <div className="banner-err">{error}</div>}

      {newKeyReveal && (
        <div className="sheet" style={{ marginBottom: 20, borderColor: 'var(--ok)' }}>
          <div className="sheet-head" style={{ background: 'var(--ok-bg)' }}>
            <div>
              <strong style={{ color: 'var(--ok)' }}>
                New Site API Key for {newKeyReveal.site_name} (Shown Once)
              </strong>
              <div className="field-hint">
                Copy and store this secret in your site&apos;s environment variables now. MIC stores only its hash and cannot display it again.
              </div>
            </div>
            <div style={{ display: 'flex', gap: 8 }}>
              <button
                type="button"
                className={`btn btn-sm ${copied ? 'btn-sent' : ''}`}
                onClick={copyRawKey}
              >
                {copied ? '✓ Copied' : 'Copy Key'}
              </button>
              <button
                type="button"
                className="btn btn-outline btn-sm"
                onClick={() => setNewKeyReveal(null)}
              >
                Dismiss
              </button>
            </div>
          </div>
          <div className="sheet-body">
            <pre className="code-block" style={{ margin: 0, fontSize: 13 }}>
              {newKeyReveal.raw_key}
            </pre>
          </div>
        </div>
      )}

      {sites.length === 0 ? (
        <div className="sheet">
          <div className="sheet-body">
            <p style={{ marginTop: 0, color: 'var(--ink-2)' }}>
              Register at least one site first before generating a per-site ingestion key.
            </p>
            <button type="button" className="btn" onClick={() => navigate('/app/sites')}>
              Register Your First Site
            </button>
          </div>
        </div>
      ) : (
        <div className="split-2">
          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Issue New Key</h2>
            </div>
            <div className="sheet-body">
              <form onSubmit={handleGenerate}>
                <div className="field">
                  <label htmlFor="key-site">Target site</label>
                  <select
                    id="key-site"
                    className="select"
                    value={selectedSite}
                    onChange={(e) => setSelectedSite(e.target.value)}
                  >
                    {sites.map((s) => (
                      <option key={s.id} value={s.id}>
                        {s.name} ({s.cloud_tag_key}={s.cloud_tag_value})
                      </option>
                    ))}
                  </select>
                  <div className="field-hint">
                    Events sent with this key are automatically attributed to the selected site.
                  </div>
                </div>
                <button type="submit" className="btn" disabled={busy === 'create'}>
                  {busy === 'create' ? 'Generating...' : 'Generate Site API Key'}
                </button>
              </form>
            </div>
          </div>

          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Issued Keys ({keys.length})</h2>
            </div>
            {keys.length === 0 ? (
              <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
                No site API keys issued yet.
              </div>
            ) : (
              <div className="table-scroll">
                <table className="ledger-table">
                  <thead>
                    <tr>
                      <th>Key Prefix</th>
                    <th>Site</th>
                    <th>Status</th>
                    <th>Created</th>
                    <th className="num">Action</th>
                  </tr>
                </thead>
                <tbody>
                  {keys.map((k) => (
                    <tr key={k.id}>
                      <td className="mono">{k.prefix}...</td>
                      <td>
                        <strong>{k.site_name}</strong>
                      </td>
                      <td>
                        <span className={`tag ${k.active ? 'tag-ok' : 'tag-err'}`}>
                          {k.active ? 'active' : 'revoked'}
                        </span>
                      </td>
                      <td style={{ fontSize: 12.5, color: 'var(--ink-2)' }}>{fmtTime(k.created_at)}</td>
                      <td className="num">
                        {k.active ? (
                          <button
                            type="button"
                            className="btn btn-danger btn-sm"
                            disabled={busy === `rev-${k.id}`}
                            onClick={() => handleRevoke(k)}
                          >
                            Revoke
                          </button>
                        ) : (
                          <span className="field-hint">Revoked</span>
                        )}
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
