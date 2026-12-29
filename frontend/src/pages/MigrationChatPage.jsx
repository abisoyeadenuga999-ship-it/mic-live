import React, { useCallback, useEffect, useRef, useState } from 'react';
import { api } from '../api/client';
import { ShimmerRows } from '../components/MicroUI';

const STATUS_META = {
  open: { label: 'OPEN · AWAITING REVIEW', cls: 'tag-warn' },
  quoted: { label: 'QUOTED · READY TO START', cls: 'tag-ok' },
  in_progress: { label: 'MIGRATION IN PROGRESS', cls: 'tag-ok' },
  completed: { label: 'COMPLETED & LIVE', cls: 'tag-ok' },
  closed: { label: 'CLOSED', cls: '' }
};

function fmtTime(iso) {
  if (!iso) return '';
  return new Date(iso).toLocaleString(undefined, {
    month: 'short',
    day: 'numeric',
    hour: '2-digit',
    minute: '2-digit'
  });
}

function partnerHostLinkForTarget(targetPlatform) {
  const low = String(targetPlatform || '').toLowerCase();
  if (low.includes('vps') || low.includes('docker')) {
    return {
      url: 'https://whogohost.com/hosting/vps/?aff=14129',
      label: 'Order Recommended Linux VPS'
    };
  }
  if (low.includes('cpanel') || low.includes('shared') || low.includes('wordpress')) {
    return {
      url: 'https://whogohost.com/hosting/web-hosting?aff=14129',
      label: 'Order Recommended cPanel Hosting'
    };
  }
  return null;
}

export function MigrationChatScreen({ prefill, onConsumePrefill, onRefreshUnread, navigate }) {
  const [threads, setThreads] = useState([]);
  const [loadingList, setLoadingList] = useState(true);
  const [activeId, setActiveId] = useState('');
  const [activeThread, setActiveThread] = useState(null);
  const [messages, setMessages] = useState([]);
  const [loadingThread, setLoadingThread] = useState(false);

  const [showNewForm, setShowNewForm] = useState(false);
  const [form, setForm] = useState({
    subject: '',
    site_name: '',
    current_platform: '',
    target_platform: 'Cloud VPS ($6/mo)',
    current_spend: '',
    estimated_savings: '',
    message: ''
  });

  const [replyText, setReplyText] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const endRef = useRef(null);

  const loadList = useCallback(async (selectFirstIfEmpty = true) => {
    try {
      const res = await api.listMigrations();
      const list = res.threads || [];
      setThreads(list);
      if (onRefreshUnread) onRefreshUnread();
      if (selectFirstIfEmpty && list.length > 0) {
        setActiveId((prev) => prev || list[0].id);
      } else if (list.length === 0) {
        setShowNewForm(true);
      }
    } catch (e) {
      setError(e.message);
    } finally {
      setLoadingList(false);
    }
  }, [onRefreshUnread]);

  const loadActiveThread = useCallback(async (id, quiet = false) => {
    if (!id) return;
    if (!quiet) setLoadingThread(true);
    try {
      const res = await api.getMigrationThread(id);
      setActiveThread(res.thread || null);
      setMessages(res.messages || []);
      if (res.thread) {
        setThreads((prev) =>
          prev.map((t) => (t.id === id ? { ...t, ...res.thread, unread_by_user: false } : t))
        );
      }
      if (onRefreshUnread) onRefreshUnread();
    } catch (e) {
      if (!quiet) setError(e.message);
    } finally {
      if (!quiet) setLoadingThread(false);
    }
  }, [onRefreshUnread]);

  useEffect(() => {
    loadList(true);
  }, [loadList]);

  useEffect(() => {
    if (!prefill) return;
    const site = prefill.site_name || '';
    const curr = prefill.current_platform || 'Current Cloud Host';
    const targ = prefill.target_platform || 'Cloud VPS ($6/mo)';
    const spend = prefill.current_spend || '';
    const sav = prefill.estimated_savings || '';
    const note = prefill.workload_note ? ` (${prefill.workload_note})` : '';
    setForm({
      subject: site ? `Zero-Downtime Migration: ${site} (${curr} -> ${targ})` : `Zero-Downtime Migration to ${targ}`,
      site_name: site,
      current_platform: curr,
      target_platform: targ,
      current_spend: spend,
      estimated_savings: sav,
      message: `Hi MIC team, I want to move ${site || 'my workload'} from ${curr}${spend ? ` (${spend})` : ''} to ${targ}${sav ? ` to save ~${sav}/mo` : ''}${note} with zero downtime. Could you share the steps and a one-time migration quote?`
    });
    setShowNewForm(true);
    if (onConsumePrefill) onConsumePrefill();
  }, [prefill, onConsumePrefill]);

  useEffect(() => {
    if (activeId && !showNewForm) {
      loadActiveThread(activeId, false);
    }
  }, [activeId, showNewForm, loadActiveThread]);

  // Neon-friendly polling: checks every 12s ONLY while this screen is open and browser tab is visible
  useEffect(() => {
    if (!activeId || showNewForm) return undefined;
    const iv = setInterval(() => {
      if (typeof document !== 'undefined' && document.visibilityState !== 'visible') return;
      loadActiveThread(activeId, true);
    }, 12000);
    return () => clearInterval(iv);
  }, [activeId, showNewForm, loadActiveThread]);

  useEffect(() => {
    if (endRef.current) {
      endRef.current.scrollIntoView({ behavior: 'smooth', block: 'end' });
    }
  }, [messages.length]);

  async function handleCreateThread(e) {
    e.preventDefault();
    if (busy || !form.message.trim()) return;
    setBusy(true);
    setError('');
    try {
      const created = await api.createMigration(form);
      setShowNewForm(false);
      await loadList(false);
      if (created?.thread_id) {
        setActiveId(created.thread_id);
        await loadActiveThread(created.thread_id, false);
      }
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  async function handleSendReply(e) {
    e.preventDefault();
    const clean = replyText.trim();
    if (!clean || !activeId || busy) return;
    setBusy(true);
    setError('');
    try {
      const msg = await api.postMigrationMessage(activeId, clean);
      setReplyText('');
      setMessages((prev) => [...prev, msg]);
      await loadList(false);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  const hostShortcut = activeThread ? partnerHostLinkForTarget(activeThread.target_platform) : null;
  const statusInfo = STATUS_META[activeThread?.status] || STATUS_META.open;

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Private Migration &amp; Server Chat</h1>
          <div className="page-sub">
            1-on-1 private chat with MIC Cloud Engineering for zero-downtime server switches, AWS teardowns, and DNS/SSL cutovers.
          </div>
        </div>
        <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
          <button
            type="button"
            className="btn btn-outline btn-sm"
            onClick={() => navigate('/app/savings')}
          >
            &larr; Savings Calculator
          </button>
          <button
            type="button"
            className="btn btn-sm"
            onClick={() => {
              setError('');
              setShowNewForm((v) => !v);
            }}
          >
            {showNewForm && threads.length > 0 ? 'Back to Active Chat' : '+ New Migration Request'}
          </button>
        </div>
      </div>

      {error && <div className="banner-err" role="alert">{error}</div>}

      {showNewForm ? (
        <div className="sheet">
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title">Start a Private Zero-Downtime Migration Chat</h2>
              <div className="field-hint">
                Only you and MIC Cloud Engineering can view this thread. Never paste raw passwords or API keys — we use collaborator invites or screen-share.
              </div>
            </div>
          </div>
          <form className="sheet-body" onSubmit={handleCreateThread}>
            <div className="form-grid-2">
              <div className="field">
                <label htmlFor="mig-subj">Request Topic</label>
                <input
                  id="mig-subj"
                  type="text"
                  className="input"
                  placeholder="e.g. Move production app from AWS EKS to Linux VPS"
                  value={form.subject}
                  onChange={(e) => setForm((p) => ({ ...p, subject: e.target.value }))}
                />
              </div>
              <div className="field">
                <label htmlFor="mig-site">Domain or Site Name</label>
                <input
                  id="mig-site"
                  type="text"
                  className="input"
                  placeholder="e.g. myapp.com"
                  value={form.site_name}
                  onChange={(e) => setForm((p) => ({ ...p, site_name: e.target.value }))}
                />
              </div>
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label htmlFor="mig-curr">Current Host / Cloud</label>
                <input
                  id="mig-curr"
                  type="text"
                  className="input"
                  placeholder="e.g. AWS (EC2 / EKS / RDS), Vercel, GoDaddy..."
                  value={form.current_platform}
                  onChange={(e) => setForm((p) => ({ ...p, current_platform: e.target.value }))}
                />
              </div>
              <div className="field">
                <label htmlFor="mig-targ">Target Host You Want</label>
                <select
                  id="mig-targ"
                  className="select"
                  value={form.target_platform}
                  onChange={(e) => setForm((p) => ({ ...p, target_platform: e.target.value }))}
                >
                  <option value="Cloud VPS ($6-$12/mo)">Cloud Linux VPS ($6-$12/mo + Cloudflare)</option>
                  <option value="cPanel Shared Hosting ($6/mo)">cPanel Shared Hosting (WordPress / PHP / Email)</option>
                  <option value="Cloudflare Pages / Workers">Cloudflare Pages / Workers ($0-$5/mo Edge)</option>
                  <option value="Domain / DNS / SSL Cutover Only">Domain, DNS &amp; SSL Zero-Downtime Cutover</option>
                  <option value="Recommend Best Option">Not sure — recommend the cheapest reliable setup</option>
                </select>
              </div>
            </div>

            <div className="form-grid-2">
              <div className="field">
                <label htmlFor="mig-spend">Current Monthly Spend (Optional)</label>
                <input
                  id="mig-spend"
                  type="text"
                  className="input mono"
                  placeholder="e.g. $96/mo or ₦150,000/mo"
                  value={form.current_spend}
                  onChange={(e) => setForm((p) => ({ ...p, current_spend: e.target.value }))}
                />
              </div>
              <div className="field">
                <label htmlFor="mig-sav">Estimated Monthly Savings (Optional)</label>
                <input
                  id="mig-sav"
                  type="text"
                  className="input mono"
                  placeholder="e.g. $72/mo"
                  value={form.estimated_savings}
                  onChange={(e) => setForm((p) => ({ ...p, estimated_savings: e.target.value }))}
                />
              </div>
            </div>

            <div className="field">
              <label htmlFor="mig-msg">Tell Us About Your Setup &amp; Goal</label>
              <textarea
                id="mig-msg"
                required
                rows={4}
                className="input"
                style={{ height: 'auto', padding: '10px 12px', resize: 'vertical' }}
                placeholder="Describe what your site/app runs (e.g. Docker, WordPress, Postgres/MySQL, custom domain) and when you'd like to switch..."
                value={form.message}
                onChange={(e) => setForm((p) => ({ ...p, message: e.target.value }))}
              />
            </div>

            <div style={{ display: 'flex', gap: 8, justifyContent: 'flex-end', flexWrap: 'wrap' }}>
              {threads.length > 0 && (
                <button
                  type="button"
                  className="btn btn-outline"
                  onClick={() => setShowNewForm(false)}
                >
                  Cancel
                </button>
              )}
              <button type="submit" className="btn" disabled={busy || !form.message.trim()}>
                {busy ? 'Opening Private Chat...' : 'Start Private Chat \u2192'}
              </button>
            </div>
          </form>
        </div>
      ) : loadingList ? (
        <div className="sheet">
          <ShimmerRows rows={4} />
        </div>
      ) : (
        <div className="split-2" style={{ alignItems: 'start' }}>
          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Your Requests ({threads.length})</h2>
            </div>
            <div style={{ display: 'grid' }}>
              {threads.map((t) => {
                const isSelected = t.id === activeId;
                const st = STATUS_META[t.status] || STATUS_META.open;
                return (
                  <button
                    key={t.id}
                    type="button"
                    onClick={() => setActiveId(t.id)}
                    style={{
                      textAlign: 'left',
                      background: isSelected ? 'var(--surface-2)' : 'transparent',
                      border: 'none',
                      borderBottom: '1px solid var(--line)',
                      padding: '12px 16px',
                      cursor: 'pointer',
                      color: 'var(--ink)'
                    }}
                  >
                    <div style={{ display: 'flex', justifyContent: 'space-between', gap: 8, alignItems: 'center', marginBottom: 4 }}>
                      <span className={`tag ${st.cls}`}>{t.status.replace('_', ' ').toUpperCase()}</span>
                      <div style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
                        {t.unread_by_user && <span className="tag tag-err">New Reply</span>}
                        <span className="field-hint mono">{fmtTime(t.last_message_at)}</span>
                      </div>
                    </div>
                    <div style={{ fontWeight: 600, fontSize: 13.5, marginBottom: 3 }}>{t.subject}</div>
                    {(t.current_platform || t.target_platform) && (
                      <div className="field-hint mono" style={{ marginBottom: 3 }}>
                        {t.current_platform || 'Cloud'} &rarr; {t.target_platform || 'New Host'}
                      </div>
                    )}
                    <div className="field-hint" style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                      {t.last_preview}
                    </div>
                  </button>
                );
              })}
            </div>
          </div>

          <div className="sheet">
            {loadingThread && !activeThread ? (
              <ShimmerRows rows={4} />
            ) : !activeThread ? (
              <div className="sheet-body" style={{ color: 'var(--ink-2)' }}>
                Select a request on the left or click <strong>+ New Migration Request</strong> to start chatting.
              </div>
            ) : (
              <>
                <div className="sheet-head">
                  <div>
                    <div style={{ display: 'flex', gap: 6, alignItems: 'center', flexWrap: 'wrap', marginBottom: 4 }}>
                      <span className={`tag ${statusInfo.cls}`}>{statusInfo.label}</span>
                      {activeThread.site_name && <span className="tag mono">{activeThread.site_name}</span>}
                      {activeThread.estimated_savings && (
                        <span className="tag tag-ok">Est. Save ~{activeThread.estimated_savings}/mo</span>
                      )}
                    </div>
                    <h2 className="sheet-title">{activeThread.subject}</h2>
                    {(activeThread.current_platform || activeThread.target_platform) && (
                      <div className="field-hint mono">
                        {activeThread.current_platform || 'Current Stack'}
                        {activeThread.current_spend ? ` (${activeThread.current_spend})` : ''} &rarr;{' '}
                        {activeThread.target_platform || 'Target Stack'}
                      </div>
                    )}
                  </div>
                  {hostShortcut && (
                    <a
                      href={hostShortcut.url}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="btn btn-outline btn-sm"
                      style={{ textDecoration: 'none' }}
                    >
                      {hostShortcut.label} &rarr;
                    </a>
                  )}
                </div>

                {(activeThread.quote_display || activeThread.payment_url) && (
                  <div
                    style={{
                      padding: '12px 18px',
                      background: 'var(--ok-bg)',
                      borderBottom: '1px solid var(--line)',
                      display: 'flex',
                      justifyContent: 'space-between',
                      alignItems: 'center',
                      gap: 12,
                      flexWrap: 'wrap'
                    }}
                  >
                    <div>
                      <div style={{ fontSize: 12, fontWeight: 700, color: 'var(--ok)', textTransform: 'uppercase', letterSpacing: '0.04em' }}>
                        Official Zero-Downtime Migration Quote
                      </div>
                      <div style={{ fontSize: 14, fontWeight: 600 }}>
                        {activeThread.quote_display || 'Ready to begin zero-downtime migration'}
                      </div>
                    </div>
                    {activeThread.payment_url && (
                      <a
                        href={activeThread.payment_url}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="btn btn-sm"
                        style={{ textDecoration: 'none' }}
                      >
                        Pay &amp; Start Migration &rarr;
                      </a>
                    )}
                  </div>
                )}

                <div
                  className="sheet-body"
                  style={{
                    maxHeight: 420,
                    overflowY: 'auto',
                    display: 'grid',
                    gap: 10,
                    background: 'var(--bg)'
                  }}
                >
                  {messages.map((m) => {
                    const isMe = m.sender_role === 'user';
                    return (
                      <div
                        key={m.id}
                        style={{
                          justifySelf: isMe ? 'end' : 'start',
                          maxWidth: '86%',
                          padding: '10px 13px',
                          borderRadius: 10,
                          border: '1px solid var(--line)',
                          background: isMe ? 'var(--ink)' : 'var(--surface)',
                          color: isMe ? 'var(--bg)' : 'var(--ink)'
                        }}
                      >
                        <div
                          style={{
                            fontSize: 11,
                            opacity: 0.75,
                            marginBottom: 4,
                            display: 'flex',
                            justifyContent: 'space-between',
                            gap: 12
                          }}
                        >
                          <strong>{isMe ? 'You' : m.sender_name || 'MIC Cloud Engineering'}</strong>
                          <span>{fmtTime(m.created_at)}</span>
                        </div>
                        <div style={{ fontSize: 13.5, whiteSpace: 'pre-wrap', lineHeight: 1.45 }}>
                          {m.body}
                        </div>
                      </div>
                    );
                  })}
                  <div ref={endRef} />
                </div>

                <form
                  onSubmit={handleSendReply}
                  style={{
                    padding: '12px 16px',
                    borderTop: '1px solid var(--line)',
                    display: 'flex',
                    gap: 8,
                    alignItems: 'center'
                  }}
                >
                  <input
                    type="text"
                    className="input"
                    placeholder="Write a message to MIC Cloud Engineering (never paste raw keys)..."
                    value={replyText}
                    onChange={(e) => setReplyText(e.target.value)}
                  />
                  <button type="submit" className="btn btn-sm" disabled={busy || !replyText.trim()}>
                    {busy ? 'Sending...' : 'Send'}
                  </button>
                </form>
              </>
            )}
          </div>
        </div>
      )}
    </div>
  );
}
