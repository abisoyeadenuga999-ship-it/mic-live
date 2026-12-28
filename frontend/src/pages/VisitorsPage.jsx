import React, { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import { CountUp, ShimmerRows, useSentState } from '../components/MicroUI';
import { useCurrency } from '../utils/currency';

function fmtLastSeen(iso) {
  if (!iso) return 'No visits yet';
  return new Date(iso).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  });
}

export function VisitorsScreen({ sites, navigate }) {
  const { symbol: currSymbol, isNonUSD, convert, fmt } = useCurrency();
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(true);
  const [selectedSiteId, setSelectedSiteId] = useState('');
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [sentKey, markSent] = useSentState();

  const loadVisitors = useCallback(async (silent = false) => {
    if (!silent) setLoading(true);
    setError('');
    try {
      const res = await api.getVisitors();
      setData(res);
    } catch (e) {
      if (!silent) setError(e.message);
    } finally {
      if (!silent) setLoading(false);
    }
  }, []);

  useEffect(() => {
    loadVisitors(false);
    const interval = setInterval(() => {
      if (document.visibilityState === 'visible') {
        loadVisitors(true);
      }
    }, 30000);
    return () => clearInterval(interval);
  }, [loadVisitors]);

  const visitorSites = data?.sites || [];
  const activeSelectedId = selectedSiteId || visitorSites[0]?.site_id || sites[0]?.id || '';
  const selectedSite =
    visitorSites.find((s) => s.site_id === activeSelectedId) ||
    visitorSites[0] ||
    null;

  const origin = typeof window !== 'undefined' ? window.location.origin : 'https://mic-live.onrender.com';
  const buildSnippet = (pulseToken) =>
    `<script defer src="${origin}/pulse.js" data-site="${pulseToken}"></script>`;

  function copySnippet(site) {
    if (!site?.pulse_token) return;
    navigator.clipboard
      .writeText(buildSnippet(site.pulse_token))
      .then(() => {
        markSent(`copy-${site.site_id}`);
        setMessage(`Copied 1-line pulse.js embed tag for "${site.site_name}". Paste it inside <head> or before </body>.`);
      })
      .catch(() => {});
  }

  async function handleTestVisit(site) {
    if (!site || busy) return;
    setBusy(`test-${site.site_id}`);
    setError('');
    setMessage('');
    try {
      await api.sendTestVisit({ site_id: site.site_id, path: '/' });
      markSent(`test-${site.site_id}`);
      setMessage(`Recorded a live test visitor on "${site.site_name}" — Active Now and Cost/Visitor updated.`);
      await loadVisitors(true);
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy('');
    }
  }

  const summary = data?.summary || {};
  const topPaths = data?.top_paths || [];

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Live Visitors &amp; Cost per Visitor</h1>
          <div className="page-sub">
            Zero-cookie active presence (5-minute live window), daily/monthly unique visitors, and exact <span className="mono">Cloud Spend &divide; Visitors</span>. Auto-refreshes every 30s.
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          <button
            type="button"
            className="btn btn-outline btn-sm"
            onClick={() => loadVisitors(false)}
          >
            Refresh Now
          </button>
          {sites.length === 0 && (
            <button type="button" className="btn btn-sm" onClick={() => navigate('/app/sites')}>
              Register a Site
            </button>
          )}
        </div>
      </div>

      {error && <div className="banner-err" role="alert">{error}</div>}
      {message && <div className="banner-ok" role="status">{message}</div>}

      <section className="summary-strip" aria-label="Live Visitor Totals">
        <div className="summary-cell">
          <div className="cell-label" style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
            <span className={`live-dot ${Number(summary.active_now || 0) > 0 ? 'on' : ''}`} aria-hidden="true" />
            <span>Active Now (5 min)</span>
          </div>
          <div className="cell-figure" style={{ color: Number(summary.active_now || 0) > 0 ? 'var(--ok)' : 'var(--ink)' }}>
            <CountUp value={summary.active_now || 0} decimals={0} formatCommas />
          </div>
          <div className="cell-sub">
            Today (DAU): <strong className="mono">{summary.today_unique || 0}</strong> unique
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">This Month Unique (MAU)</div>
          <div className="cell-figure">
            <CountUp value={summary.month_unique || 0} decimals={0} formatCommas />
          </div>
          <div className="cell-sub">
            Total hits: <strong className="mono">{Number(summary.month_hits || 0).toLocaleString()}</strong> ({data?.period || 'MTD'})
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Avg Cost per Visitor (MTD)</div>
          <div className="cell-figure">
            <CountUp value={convert(summary.avg_cost_per_visitor || 0)} decimals={isNonUSD ? 2 : 4} prefix={currSymbol} formatCommas={isNonUSD} />
          </div>
          <div className="cell-sub mono">
            {fmt(summary.allocated_cloud_cost, 2)} allocated &divide; {summary.month_unique || 0} visitor(s)
          </div>
        </div>
      </section>

      {selectedSite && (
        <div className="sheet" style={{ marginBottom: 22 }}>
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title">1-Line Website Embed (<span className="mono">pulse.js</span>)</h2>
              <div className="field-hint">
                Zero cookies · Zero raw IPs stored · Works on HTML, cPanel, WordPress, React, Next.js, and Vercel.
              </div>
            </div>
            <div style={{ display: 'flex', gap: 8, alignItems: 'center', flexWrap: 'wrap' }}>
              {visitorSites.length > 1 && (
                <select
                  aria-label="Choose site for embed snippet"
                  className="select"
                  style={{ width: 190, height: 32, padding: '0 8px', fontSize: 12.5 }}
                  value={selectedSite.site_id}
                  onChange={(e) => setSelectedSiteId(e.target.value)}
                >
                  {visitorSites.map((s) => (
                    <option key={s.site_id} value={s.site_id}>
                      {s.site_name}
                    </option>
                  ))}
                </select>
              )}
              <button
                type="button"
                className={`btn btn-sm ${sentKey === `copy-${selectedSite.site_id}` ? 'btn-sent' : ''}`}
                onClick={() => copySnippet(selectedSite)}
              >
                {sentKey === `copy-${selectedSite.site_id}` ? '✓ Copied Tag' : 'Copy Embed Tag'}
              </button>
              <button
                type="button"
                className={`btn btn-outline btn-sm ${sentKey === `test-${selectedSite.site_id}` ? 'btn-sent' : ''}`}
                disabled={busy === `test-${selectedSite.site_id}`}
                onClick={() => handleTestVisit(selectedSite)}
              >
                {busy === `test-${selectedSite.site_id}`
                  ? 'Pinging...'
                  : sentKey === `test-${selectedSite.site_id}`
                  ? '✓ Recorded'
                  : 'Send Test Visit'}
              </button>
            </div>
          </div>
          <div className="sheet-body">
            <pre className="code-block code-block-env" style={{ margin: 0 }}>
              {buildSnippet(selectedSite.pulse_token)}
            </pre>
          </div>
        </div>
      )}

      <div className="sheet" style={{ marginBottom: 22 }}>
        <div className="sheet-head">
          <div>
            <h2 className="sheet-title">Per-Site Active Visitors &amp; Unit Cost ({visitorSites.length})</h2>
            <div className="field-hint">
              Compare live user traffic directly against each site&apos;s month-to-date cloud spend.
            </div>
          </div>
        </div>
        {loading && !data ? (
          <ShimmerRows rows={4} />
        ) : visitorSites.length === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
            No sites registered yet. Add a website under <strong>Sites &amp; Tags</strong> to get your 1-line <span className="mono">pulse.js</span> embed snippet.
          </div>
        ) : (
          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th>Site</th>
                  <th className="num">Active Now</th>
                  <th className="num">Today (DAU)</th>
                  <th className="num">Month (MAU)</th>
                  <th className="num hide-mobile">Hits</th>
                  <th className="num">MTD Spend</th>
                  <th className="num">Cost / Visitor</th>
                  <th className="num">Actions</th>
                </tr>
              </thead>
              <tbody>
                {visitorSites.map((s) => (
                  <tr key={s.site_id}>
                    <td>
                      <strong>{s.site_name}</strong>
                      <div className="field-hint">Last visit: {fmtLastSeen(s.last_visit_at)}</div>
                    </td>
                    <td className="num">
                      <span className={`tag ${s.active_now > 0 ? 'tag-ok' : ''}`}>
                        {s.active_now} online
                      </span>
                    </td>
                    <td className="num">{s.today_unique}</td>
                    <td className="num"><strong>{s.month_unique}</strong></td>
                    <td className="num hide-mobile">{Number(s.month_hits || 0).toLocaleString()}</td>
                    <td className="num">{fmt(s.mtd_cloud_cost, 2)}</td>
                    <td className="num">
                      <strong>{s.month_unique > 0 ? fmt(s.cost_per_visitor, isNonUSD ? 2 : 4) : '—'}</strong>
                      {s.month_unique > 0 && (
                        <span className="mobile-exact-sub">${s.cost_per_visitor}</span>
                      )}
                    </td>
                    <td className="num" style={{ whiteSpace: 'nowrap' }}>
                      <div style={{ display: 'inline-flex', gap: 6 }}>
                        <button
                          type="button"
                          className="btn btn-outline btn-sm"
                          onClick={() => copySnippet(s)}
                        >
                          Copy Tag
                        </button>
                        <button
                          type="button"
                          className="btn btn-outline btn-sm"
                          disabled={busy === `test-${s.site_id}`}
                          onClick={() => handleTestVisit(s)}
                        >
                          Test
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

      {topPaths.length > 0 && (
        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title">Top Visited Pages ({data?.period || 'MTD'})</h2>
          </div>
          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th>Site</th>
                  <th>Page Path</th>
                  <th className="num">Unique Visitors</th>
                  <th className="num">Page Hits</th>
                </tr>
              </thead>
              <tbody>
                {topPaths.map((tp, idx) => (
                  <tr key={`${tp.site_id}-${tp.path}-${idx}`}>
                    <td><strong>{tp.site_name}</strong></td>
                    <td className="mono" style={{ fontSize: 12.5 }}>{tp.path}</td>
                    <td className="num">{tp.visitors}</td>
                    <td className="num"><strong>{tp.hits}</strong></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </div>
      )}
    </div>
  );
}
