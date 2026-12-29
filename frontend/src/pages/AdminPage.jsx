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

  // Ps-9: Admin Private Migration Request Chats Inbox
  const [migThreads, setMigThreads] = useState([]);
  const [migUnread, setMigUnread] = useState(0);
  const [activeMigId, setActiveMigId] = useState('');
  const [activeMig, setActiveMig] = useState(null);
  const [migMessages, setMigMessages] = useState([]);
  const [migReply, setMigReply] = useState('');
  const [migMeta, setMigMeta] = useState({ status: 'open', quote_display: '', payment_url: '' });
  const [revealVault, setRevealVault] = useState(false);

  const loadAdmin = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const [res, mRes] = await Promise.all([
        api.adminOverview(),
        api.adminListMigrations().catch(() => ({ threads: [], unread_total: 0 }))
      ]);
      setData(res);
      const list = mRes.threads || [];
      setMigThreads(list);
      setMigUnread(Number(mRes.unread_total || 0));
      if (list.length > 0) {
        setActiveMigId((prev) => prev || list[0].id);
      }
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, []);

  const loadAdminMigThread = useCallback(async (threadId) => {
    if (!threadId) return;
    setRevealVault(false);
    try {
      const res = await api.adminGetMigrationThread(threadId);
      if (res.thread) {
        setActiveMig(res.thread);
        setMigMeta({
          status: res.thread.status || 'open',
          quote_display: res.thread.quote_display || '',
          payment_url: res.thread.payment_url || ''
        });
        setMigThreads((prev) =>
          prev.map((t) => (t.id === threadId ? { ...t, ...res.thread, unread_by_admin: false } : t))
        );
      }
      setMigMessages(res.messages || []);
    } catch (e) {
      setError(e.message);
    }
  }, []);

  useEffect(() => {
    if (user?.is_admin && activeMigId) {
      loadAdminMigThread(activeMigId);
    }
  }, [user, activeMigId, loadAdminMigThread]);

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

  async function handleAdminSendMigReply(e) {
    e.preventDefault();
    const clean = migReply.trim();
    if (!clean || !activeMigId) return;
    setBusy('mig-reply');
    setError('');
    try {
      const msg = await api.adminPostMigrationMessage(activeMigId, clean);
      setMigReply('');
      setMigMessages((prev) => [...prev, msg]);
      await loadAdmin();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleAdminSaveMigMeta(e) {
    e.preventDefault();
    if (!activeMigId) return;
    setBusy('mig-meta');
    setError('');
    setMessage('');
    try {
      const updated = await api.adminUpdateMigrationThread(activeMigId, migMeta);
      setActiveMig((prev) =>
        prev
          ? {
              ...prev,
              ...updated,
              ...(updated.vault_wiped ? { has_vault: false, vault_plaintext: '' } : {})
            }
          : prev
      );
      setMessage(
        updated.vault_wiped
          ? 'Updated migration status & automatically wiped temporary Encrypted Vault credentials.'
          : 'Updated migration thread status & official quote.'
      );
      await loadAdmin();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleAdminWipeVault() {
    if (!activeMigId) return;
    setBusy('mig-wipe');
    setError('');
    setMessage('');
    try {
      await api.adminWipeMigrationVault(activeMigId);
      setRevealVault(false);
      setActiveMig((prev) => (prev ? { ...prev, has_vault: false, vault_plaintext: '' } : prev));
      setMessage('Permanently wiped temporary Encrypted Vault credentials for this thread.');
      await loadAdmin();
    } catch (err) {
      setError(err.message);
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
            <div style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
              <h2 className="sheet-title">Private Migration Request Chats ({migThreads.length})</h2>
              {migUnread > 0 && <span className="tag tag-err">{migUnread} UNREAD</span>}
            </div>
            <div className="field-hint">
              Reply directly to client server/domain migration inquiries, attach a Paystack quote link, and insert your GO54 referral links in 1 click.
            </div>
          </div>
        </div>

        {migThreads.length === 0 ? (
          <div className="sheet-body" style={{ color: 'var(--ink-3)', fontSize: 13.5 }}>
            No client migration chats opened yet. When a user clicks <strong>Start Private Migration Chat</strong> on Savings Tips, their thread appears here and alerts <span className="mono">myincurredcost@gmail.com</span>.
          </div>
        ) : (
          <div className="split-2" style={{ padding: 14, gap: 14, alignItems: 'start' }}>
            <div style={{ border: '1px solid var(--line)', borderRadius: 8, overflow: 'hidden' }}>
              {migThreads.map((t) => {
                const selected = t.id === activeMigId;
                return (
                  <button
                    key={t.id}
                    type="button"
                    onClick={() => setActiveMigId(t.id)}
                    style={{
                      width: '100%',
                      textAlign: 'left',
                      padding: '11px 13px',
                      border: 'none',
                      borderBottom: '1px solid var(--line)',
                      background: selected ? 'var(--surface-2)' : 'transparent',
                      color: 'var(--ink)',
                      cursor: 'pointer'
                    }}
                  >
                    <div style={{ display: 'flex', justifyContent: 'space-between', gap: 6, alignItems: 'center', marginBottom: 3 }}>
                      <div style={{ display: 'flex', gap: 5, alignItems: 'center', flexWrap: 'wrap' }}>
                        <span className="tag">{(t.status || 'open').toUpperCase()}</span>
                        <span className="tag mono">{(t.user_plan || 'free').toUpperCase()}</span>
                        {t.unread_by_admin && <span className="tag tag-err">NEW</span>}
                      </div>
                      <span className="field-hint mono">{fmtDate(t.last_message_at)}</span>
                    </div>
                    <div style={{ fontWeight: 600, fontSize: 13 }}>{t.subject}</div>
                    <div className="field-hint mono">
                      {t.user_name ? `${t.user_name} · ` : ''}{t.user_email}
                    </div>
                    {(t.current_platform || t.target_platform) && (
                      <div className="field-hint mono">
                        {t.current_platform || 'Cloud'} {t.current_spend ? `(${t.current_spend})` : ''} &rarr; {t.target_platform || 'Target'}
                      </div>
                    )}
                  </button>
                );
              })}
            </div>

            {activeMig && (
              <div style={{ border: '1px solid var(--line)', borderRadius: 8, overflow: 'hidden' }}>
                <form
                  onSubmit={handleAdminSaveMigMeta}
                  style={{
                    padding: 12,
                    borderBottom: '1px solid var(--line)',
                    background: 'var(--surface-2)',
                    display: 'grid',
                    gap: 8
                  }}
                >
                  <div style={{ fontSize: 12.5, fontWeight: 600 }}>
                    Client: <span className="mono">{activeMig.user_email}</span>
                    {activeMig.site_name ? ` · Site: ${activeMig.site_name}` : ''}
                    {activeMig.estimated_savings ? ` · Est. Save: ~${activeMig.estimated_savings}/mo` : ''}
                  </div>
                  <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap', fontSize: 11.5 }}>
                    {activeMig.source_type && <span className="tag mono">SRC: {activeMig.source_type}</span>}
                    {activeMig.dns_provider && <span className="tag mono">DNS: {activeMig.dns_provider.toUpperCase()}</span>}
                    <span className="tag">{activeMig.preserve_mx ? 'Preserve MX Email: YES' : 'Preserve MX: NO'}</span>
                    {activeMig.authorized_by_owner && <span className="tag tag-ok">Owner Authorized ✓</span>}
                    {activeMig.repo_or_backup_url && (
                      <a
                        href={activeMig.repo_or_backup_url}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="tag mono"
                        style={{ textDecoration: 'underline' }}
                      >
                        Open Repo / Backup &rarr;
                      </a>
                    )}
                  </div>
                  {activeMig.handoff_checklist && (
                    <div className="field-hint">Handoff: {activeMig.handoff_checklist}</div>
                  )}
                  {activeMig.has_vault && (
                    <div
                      style={{
                        padding: '8px 10px',
                        borderRadius: 6,
                        border: '1px solid var(--line-strong)',
                        background: 'var(--surface)'
                      }}
                    >
                      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                        <strong style={{ fontSize: 12 }}>AES-256 Temporary Access Vault Attached</strong>
                        <div style={{ display: 'flex', gap: 6 }}>
                          <button
                            type="button"
                            className="btn btn-outline btn-sm"
                            style={{ height: 24, fontSize: 11 }}
                            onClick={() => setRevealVault((v) => !v)}
                          >
                            {revealVault ? 'Hide Secrets' : 'Reveal Vault'}
                          </button>
                          <button
                            type="button"
                            className="btn btn-danger btn-sm"
                            style={{ height: 24, fontSize: 11 }}
                            disabled={busy === 'mig-wipe'}
                            onClick={handleAdminWipeVault}
                          >
                            Wipe Vault Now
                          </button>
                        </div>
                      </div>
                      {revealVault && (
                        <pre
                          className="mono"
                          style={{
                            margin: '8px 0 0',
                            padding: 8,
                            borderRadius: 4,
                            background: 'var(--surface-2)',
                            fontSize: 11.5,
                            whiteSpace: 'pre-wrap',
                            wordBreak: 'break-all'
                          }}
                        >
                          {activeMig.vault_plaintext || '(Empty)'}
                        </pre>
                      )}
                    </div>
                  )}
                  <div className="form-grid-3">
                    <select
                      aria-label="Migration status"
                      className="select"
                      style={{ height: 32, fontSize: 12.5 }}
                      value={migMeta.status}
                      onChange={(e) => setMigMeta((p) => ({ ...p, status: e.target.value }))}
                    >
                      <option value="open">Open</option>
                      <option value="quoted">Quoted</option>
                      <option value="in_progress">In Progress</option>
                      <option value="completed">Completed</option>
                      <option value="closed">Closed</option>
                    </select>
                    <input
                      type="text"
                      className="input"
                      style={{ height: 32, fontSize: 12.5 }}
                      placeholder="Quote (e.g. ₦50,000 one-time)"
                      value={migMeta.quote_display}
                      onChange={(e) => setMigMeta((p) => ({ ...p, quote_display: e.target.value }))}
                    />
                    <input
                      type="url"
                      className="input mono"
                      style={{ height: 32, fontSize: 12 }}
                      placeholder="https://paystack.shop/pay/..."
                      value={migMeta.payment_url}
                      onChange={(e) => setMigMeta((p) => ({ ...p, payment_url: e.target.value }))}
                    />
                  </div>
                  <div style={{ display: 'flex', justifyContent: 'flex-end' }}>
                    <button type="submit" className="btn btn-outline btn-sm" disabled={busy === 'mig-meta'}>
                      {busy === 'mig-meta' ? 'Saving...' : 'Save Status & Quote Banner'}
                    </button>
                  </div>
                </form>

                <div
                  style={{
                    maxHeight: 290,
                    overflowY: 'auto',
                    padding: 12,
                    display: 'grid',
                    gap: 8,
                    background: 'var(--bg)'
                  }}
                >
                  {migMessages.map((m) => {
                    const isAdminMsg = m.sender_role === 'admin';
                    return (
                      <div
                        key={m.id}
                        style={{
                          justifySelf: isAdminMsg ? 'end' : 'start',
                          maxWidth: '88%',
                          padding: '8px 11px',
                          borderRadius: 8,
                          border: '1px solid var(--line)',
                          background: isAdminMsg ? 'var(--ink)' : 'var(--surface)',
                          color: isAdminMsg ? 'var(--bg)' : 'var(--ink)'
                        }}
                      >
                        <div style={{ fontSize: 11, opacity: 0.75, marginBottom: 3 }}>
                          <strong>{isAdminMsg ? 'MIC Engineering (You)' : m.sender_name || activeMig.user_email}</strong> · {fmtDate(m.created_at)}
                        </div>
                        <div style={{ fontSize: 13, whiteSpace: 'pre-wrap' }}>{m.body}</div>
                      </div>
                    );
                  })}
                </div>

                <form
                  onSubmit={handleAdminSendMigReply}
                  style={{ padding: 12, borderTop: '1px solid var(--line)', display: 'grid', gap: 8 }}
                >
                  <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
                    <button
                      type="button"
                      className="btn btn-outline btn-sm"
                      style={{ height: 26, fontSize: 11.5 }}
                      onClick={() =>
                        setMigReply((prev) =>
                          `${prev ? prev + ' ' : ''}Order your Linux VPS here first so the account stays in your name: https://whogohost.com/hosting/vps/?aff=14129`
                        )
                      }
                    >
                      + Insert GO54 VPS Link
                    </button>
                    <button
                      type="button"
                      className="btn btn-outline btn-sm"
                      style={{ height: 26, fontSize: 11.5 }}
                      onClick={() =>
                        setMigReply((prev) =>
                          `${prev ? prev + ' ' : ''}Order your cPanel Web Hosting plan here first: https://whogohost.com/hosting/web-hosting?aff=14129`
                        )
                      }
                    >
                      + Insert GO54 cPanel Link
                    </button>
                  </div>
                  <div style={{ display: 'flex', gap: 8 }}>
                    <input
                      type="text"
                      className="input"
                      placeholder="Reply to client in private chat (also notifies their email)..."
                      value={migReply}
                      onChange={(e) => setMigReply(e.target.value)}
                    />
                    <button type="submit" className="btn btn-sm" disabled={busy === 'mig-reply' || !migReply.trim()}>
                      {busy === 'mig-reply' ? 'Sending...' : 'Reply'}
                    </button>
                  </div>
                </form>
              </div>
            )}
          </div>
        )}
      </div>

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
