import React, { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import { CountUp, ShimmerRows, useSentState } from '../components/MicroUI';
import { useCurrency } from '../utils/currency';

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

export function AdminConsoleScreen({ user }) {
  const { fmt } = useCurrency();
  const [data, setData] = useState(null);
  const [loading, setLoading] = useState(true);
  const [query, setQuery] = useState('');
  const [unlockEmail, setUnlockEmail] = useState('');
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [sentKey, markSent] = useSentState();

  const loadAdmin = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const res = await api.adminOverview();
      setData(res);
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    if (user?.is_admin) {
      loadAdmin();
    } else {
      setLoading(false);
    }
  }, [user, loadAdmin]);

  if (!user?.is_admin) {
    return (
      <div className="sheet">
        <div className="sheet-body">
          <h1 className="page-title" style={{ marginBottom: 6 }}>Owner Admin Console</h1>
          <p style={{ color: 'var(--ink-2)', margin: 0 }}>
            This section is restricted to the platform owner account configured in <span className="mono">MIC_ADMIN_EMAILS</span>.
          </p>
        </div>
      </div>
    );
  }

  async function handleSuspendToggle(target) {
    const action = target.suspended ? 'unsuspend' : 'suspend';
    if (
      action === 'suspend' &&
      !window.confirm(`Suspend "${target.email}"? Their active sessions will be signed out immediately.`)
    ) {
      return;
    }
    setBusy(`${action}-${target.id}`);
    setError('');
    setMessage('');
    try {
      if (target.suspended) {
        await api.adminUnsuspendUser(target.id);
        setMessage(`Restored access for ${target.email}.`);
      } else {
        await api.adminSuspendUser(target.id);
        setMessage(`Suspended ${target.email} and revoked active sessions.`);
      }
      await loadAdmin();
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy('');
    }
  }

  async function handlePlanChange(target, nextPlan) {
    if (!nextPlan || nextPlan === (target.plan || 'free')) return;
    setBusy(`plan-${target.id}`);
    setError('');
    setMessage('');
    try {
      await api.adminSetUserPlan(target.id, nextPlan);
      setMessage(`Updated ${target.email} to ${nextPlan.toUpperCase()} plan.`);
      await loadAdmin();
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy('');
    }
  }

  async function handleDeleteUser(target) {
    if (
      !window.confirm(
        `Permanently delete "${target.email}" and all their MIC sites, keys, and imported cost rows? This cannot be undone.`
      )
    ) {
      return;
    }
    setBusy(`del-${target.id}`);
    setError('');
    setMessage('');
    try {
      await api.adminDeleteUser(target.id);
      setMessage(`Deleted account ${target.email}.`);
      await loadAdmin();
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy('');
    }
  }

  async function handleUnlockOTP(emailToUnlock) {
    const clean = (emailToUnlock || '').trim();
    if (!clean) return;
    setBusy(`otp-${clean}`);
    setError('');
    setMessage('');
    try {
      await api.adminUnlockOTP(clean);
      setUnlockEmail('');
      markSent('unlock');
      setMessage(`Cleared OTP rate-limits and login lockouts for ${clean}.`);
      await loadAdmin();
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy('');
    }
  }

  const summary = data?.summary || {};
  const allUsers = data?.users || [];
  const pendingOtps = data?.pending_otps || [];
  const q = query.trim().toLowerCase();
  const filteredUsers = q
    ? allUsers.filter(
        (u) =>
          (u.email || '').toLowerCase().includes(q) ||
          (u.name || '').toLowerCase().includes(q)
      )
    : allUsers;

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Owner Admin Console</h1>
          <div className="page-sub">
            Privacy-safe platform directory for <strong>{user.email}</strong> · Password hashes &amp; cloud secrets are never displayed.
          </div>
        </div>
        <button
          type="button"
          className="btn btn-outline btn-sm"
          disabled={loading}
          onClick={loadAdmin}
        >
          {loading ? 'Refreshing...' : 'Refresh Directory'}
        </button>
      </div>

      {error && <div className="banner-err" role="alert">{error}</div>}
      {message && <div className="banner-ok" role="status">{message}</div>}

      <section className="summary-strip" aria-label="Platform Overview">
        <div className="summary-cell">
          <div className="cell-label">Registered Accounts</div>
          <div className="cell-figure">
            <CountUp value={summary.total_users || 0} decimals={0} />
          </div>
          <div className="cell-sub">
            {summary.active_sessions || 0} active session(s) · {summary.suspended_users || 0} suspended
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Sites &amp; Cloud Connections</div>
          <div className="cell-figure">
            <CountUp value={summary.total_sites || 0} decimals={0} />
          </div>
          <div className="cell-sub">
            {summary.active_integrations || 0} active cloud integration(s)
          </div>
        </div>

        <div className="summary-cell">
          <div className="cell-label">Pending OTPs / Active Visitors</div>
          <div className="cell-figure">
            <CountUp value={summary.pending_otps || 0} decimals={0} />
          </div>
          <div className="cell-sub">
            {summary.active_visitors_5m || 0} live visitor(s) across all sites (5m)
          </div>
        </div>
      </section>

      <div className="sheet" style={{ marginBottom: 22 }}>
        <div className="sheet-head">
          <div>
            <h2 className="sheet-title">User Accounts ({filteredUsers.length})</h2>
            <div className="field-hint">
              Monitor signups, site/integration usage, and suspend or remove spam accounts.
            </div>
          </div>
          <input
            type="search"
            aria-label="Filter users by email or name"
            className="input"
            style={{ width: 240, height: 34 }}
            placeholder="Search email or name..."
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </div>

        {loading && !data ? (
          <ShimmerRows rows={4} />
        ) : filteredUsers.length === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
            No matching user accounts found.
          </div>
        ) : (
          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th>User</th>
                  <th>Plan</th>
                  <th>Status</th>
                  <th className="num">Sites</th>
                  <th className="num">Clouds</th>
                  <th className="num">Sessions</th>
                  <th className="num hide-mobile">MTD Tracked</th>
                  <th className="hide-mobile">Joined</th>
                  <th className="num">Actions</th>
                </tr>
              </thead>
              <tbody>
                {filteredUsers.map((u) => {
                  const isSelf = u.id === user.id;
                  return (
                    <tr key={u.id}>
                      <td>
                        <strong>{u.name || 'Unnamed account'}</strong>
                        <div className="field-hint mono">{u.email}</div>
                      </td>
                      <td>
                        {u.is_admin ? (
                          <span className="tag tag-ok">owner agency</span>
                        ) : (
                          <select
                            aria-label={`Plan for ${u.email}`}
                            className="select"
                            style={{ width: 96, height: 28, padding: '0 6px', fontSize: 12 }}
                            value={u.plan || 'free'}
                            disabled={busy === `plan-${u.id}`}
                            onChange={(e) => handlePlanChange(u, e.target.value)}
                          >
                            <option value="free">Free</option>
                            <option value="pro">Pro</option>
                            <option value="agency">Agency</option>
                          </select>
                        )}
                      </td>
                      <td>
                        <div style={{ display: 'flex', gap: 5, flexWrap: 'wrap' }}>
                          {u.is_admin && <span className="tag">owner</span>}
                          <span className={`tag ${u.suspended ? 'tag-err' : 'tag-ok'}`}>
                            {u.suspended ? 'suspended' : 'active'}
                          </span>
                        </div>
                      </td>
                      <td className="num">{u.site_count}</td>
                      <td className="num">{u.integration_count}</td>
                      <td className="num">{u.active_sessions}</td>
                      <td className="num hide-mobile">{fmt(u.mtd_cloud_cost, 2)}</td>
                      <td className="hide-mobile" style={{ fontSize: 12, color: 'var(--ink-2)', whiteSpace: 'nowrap' }}>
                        {fmtDate(u.created_at)}
                      </td>
                      <td className="num" style={{ whiteSpace: 'nowrap' }}>
                        {isSelf ? (
                          <span className="field-hint">Current owner</span>
                        ) : (
                          <div style={{ display: 'inline-flex', gap: 6 }}>
                            <button
                              type="button"
                              className="btn btn-outline btn-sm"
                              disabled={busy === `suspend-${u.id}` || busy === `unsuspend-${u.id}`}
                              onClick={() => handleSuspendToggle(u)}
                            >
                              {u.suspended ? 'Restore' : 'Suspend'}
                            </button>
                            <button
                              type="button"
                              className="btn btn-danger btn-sm"
                              disabled={busy === `del-${u.id}`}
                              onClick={() => handleDeleteUser(u)}
                            >
                              Delete
                            </button>
                          </div>
                        )}
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>

      <div className="split-2">
        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title">Unlock OTP / Login Lockout</h2>
          </div>
          <div className="sheet-body">
            <p className="field-hint" style={{ marginTop: 0, marginBottom: 12 }}>
              Clears stuck 15-minute signup/reset OTP caps and failed login lockouts for any user email.
            </p>
            <form
              onSubmit={(e) => {
                e.preventDefault();
                handleUnlockOTP(unlockEmail);
              }}
              style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}
            >
              <input
                type="email"
                required
                className="input"
                style={{ flex: 1, minWidth: 200 }}
                placeholder="user@domain.com"
                value={unlockEmail}
                onChange={(e) => setUnlockEmail(e.target.value)}
              />
              <button
                type="submit"
                className={`btn ${sentKey === 'unlock' ? 'btn-sent' : ''}`}
                disabled={busy.startsWith('otp-')}
              >
                {sentKey === 'unlock' ? '✓ Unlocked' : 'Unlock Email'}
              </button>
            </form>
          </div>
        </div>

        <div className="sheet">
          <div className="sheet-head">
            <h2 className="sheet-title">Pending / Recent OTP Codes ({pendingOtps.length})</h2>
          </div>
          {pendingOtps.length === 0 ? (
            <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
              No pending signup or password-reset OTP locks right now.
            </div>
          ) : (
            <div className="table-scroll">
              <table className="ledger-table">
                <thead>
                  <tr>
                    <th>Email</th>
                    <th>Type</th>
                    <th className="num">Req / Tries</th>
                    <th className="num">Action</th>
                  </tr>
                </thead>
                <tbody>
                  {pendingOtps.map((o) => (
                    <tr key={`${o.kind}-${o.email}`}>
                      <td className="mono" style={{ fontSize: 12.5 }}>{o.email}</td>
                      <td>
                        <span className={`tag ${o.expired ? '' : 'tag-warn'}`}>{o.kind}</span>
                      </td>
                      <td className="num mono">{o.request_count} / {o.verify_attempts}</td>
                      <td className="num">
                        <button
                          type="button"
                          className="btn btn-outline btn-sm"
                          disabled={busy === `otp-${o.email}`}
                          onClick={() => handleUnlockOTP(o.email)}
                        >
                          Clear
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
