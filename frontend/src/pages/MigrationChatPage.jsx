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

const SOURCE_GUIDES = {
  aws_cloud: {
    label: 'AWS (EC2 / EKS / RDS / S3)',
    steps: [
      'GitHub / GitLab Code: Open Repo -> Settings -> Collaborators -> Invite myincurredcost@gmail.com (Read access).',
      'Database & App Env: Put temporary DB connection URL + required production .env variables inside the Encrypted Auto-Wiping Vault below (never in normal chat).',
      'Avoid 2FA Lockouts: Do NOT send your root AWS password — if AWS console inspection is needed, create a temporary IAM user without SMS MFA and place it in the Encrypted Vault.'
    ]
  },
  cpanel_wp: {
    label: 'cPanel / WordPress / Shared Hosting',
    steps: [
      'Option A (Fastest — Zero Login Needed): In cPanel -> Backup Wizard -> Full Backup, upload to Google Drive/Dropbox, and paste the link in "Repo or Backup URL" below.',
      'Option B (Direct Move): Create a temporary WordPress Admin user or temporary cPanel login with 2FA turned OFF, and put the URL + login inside the Encrypted Auto-Wiping Vault.',
      'Keep your personal email password private — we never need access to your Gmail/Outlook.'
    ]
  },
  vercel_paas: {
    label: 'Vercel / Render / Railway / Netlify',
    steps: [
      'Code Repository: Invite myincurredcost@gmail.com as a Read Collaborator on your GitHub/GitLab repository.',
      'Runtime Variables: Paste your app’s non-local .env key/values + database export URL inside the Encrypted Auto-Wiping Vault below.',
      'Leave your current deployment active — we build and verify your new server first before switching DNS.'
    ]
  },
  vps_docker: {
    label: 'Linux VPS / DigitalOcean / Docker',
    steps: [
      'Invite myincurredcost@gmail.com to your GitHub repo or Docker image registry if applicable.',
      'Create a temporary SSH user (password or key auth without phone OTP) and drop the Server IP + temp login + .env notes inside the Encrypted Auto-Wiping Vault.',
      'Keep the old VPS running until we confirm DNS propagation is complete.'
    ]
  },
  other: {
    label: 'Other Host / Custom Setup',
    steps: [
      'Invite myincurredcost@gmail.com as a Collaborator/Team Member wherever your host supports multi-user access (avoids 2FA blocks while you are offline).',
      'If a temporary login or database dump is required, place it inside the Encrypted Auto-Wiping Vault below with 2FA disabled on that temporary user.',
      'Keep your current site running — we switch DNS only after verifying the new server.'
    ]
  }
};

const DNS_GUIDES = {
  cloudflare: {
    label: 'Cloudflare DNS',
    how: 'Cloudflare Dashboard -> Manage Account -> Members -> Invite -> enter myincurredcost@gmail.com with Domain DNS permission (zero password or 2FA code needed).'
  },
  namecheap: {
    label: 'Namecheap',
    how: 'Namecheap -> Domain List -> Manage -> Sharing & Transfer -> Add New User -> enter myincurredcost@gmail.com with Manage Domain DNS.'
  },
  godaddy: {
    label: 'GoDaddy',
    how: 'GoDaddy -> Account Settings -> Delegate Access -> Invite to Access -> enter myincurredcost@gmail.com with Domains Only access.'
  },
  go54: {
    label: 'GO54 / Whogohost',
    how: 'GO54 Client Area -> Top-Right Account -> User Management -> Invite New User -> enter myincurredcost@gmail.com with Manage Domains & Services.'
  },
  other: {
    label: 'Other Domain Registrar',
    how: 'Lower your A / CNAME record TTL to 300 seconds, then either invite myincurredcost@gmail.com as a DNS Delegate or put a temporary 2FA-free DNS login in the Encrypted Vault.'
  }
};

function inferSourceType(currentPlatform) {
  const low = String(currentPlatform || '').toLowerCase();
  if (low.includes('cpanel') || low.includes('wordpress')) return 'cpanel_wp';
  if (low.includes('vercel') || low.includes('render') || low.includes('netlify')) return 'vercel_paas';
  if (low.includes('vps') || low.includes('docker')) return 'vps_docker';
  if (low.includes('aws') || low.includes('eks') || low.includes('ec2')) return 'aws_cloud';
  return 'aws_cloud';
}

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
  if (low.includes('cpanel') || low.includes('shared') || low.includes('wordpress')) {
    return {
      url: 'https://whogohost.com/hosting/web-hosting?aff=14129',
      label: 'Order Target cPanel Hosting'
    };
  }
  return {
    url: 'https://whogohost.com/hosting/vps/?aff=14129',
    label: 'Order Target Linux VPS'
  };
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
    target_platform: 'Cloud VPS ($6-$12/mo)',
    current_spend: '',
    estimated_savings: '',
    source_type: 'aws_cloud',
    dns_provider: 'cloudflare',
    preserve_mx: true,
    repo_or_backup_url: '',
    check_target_ordered: false,
    check_dns_invited: false,
    vault_credentials: '',
    authorized: false,
    message: ''
  });

  const [replyText, setReplyText] = useState('');
  const [vaultDraft, setVaultDraft] = useState('');
  const [showVaultUpdate, setShowVaultUpdate] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [notice, setNotice] = useState('');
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
    const targ = prefill.target_platform || 'Cloud VPS ($6-$12/mo)';
    const spend = prefill.current_spend || '';
    const sav = prefill.estimated_savings || '';
    const note = prefill.workload_note ? ` (${prefill.workload_note})` : '';
    const spendPart = spend ? ` (${spend})` : '';
    const savPart = sav ? ` (saving ~${sav}/mo)` : '';
    setForm((prev) => ({
      ...prev,
      subject: site ? `Zero-Downtime Migration: ${site} (${curr} -> ${targ})` : `Zero-Downtime Migration to ${targ}`,
      site_name: site,
      current_platform: curr,
      target_platform: targ,
      current_spend: spend,
      estimated_savings: sav,
      source_type: inferSourceType(curr),
      message: `Hi MIC Support, please migrate ${site || 'my workload'} from ${curr}${spendPart} to ${targ}${savPart}${note} asynchronously with zero downtime. I have included my handoff details below.`
    }));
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
    if (!form.authorized) {
      setError('Please check the ownership & async DNS cutover authorization box before submitting.');
      return;
    }
    setBusy(true);
    setError('');
    setNotice('');
    try {
      const checklistItems = [];
      if (form.check_target_ordered) checklistItems.push('Target host ordered & collaborator invited');
      if (form.check_dns_invited) checklistItems.push('DNS / Repo delegate invite sent');
      if (form.vault_credentials.trim()) checklistItems.push('Encrypted vault attached');
      const payload = {
        subject: form.subject,
        site_name: form.site_name,
        current_platform: form.current_platform,
        target_platform: form.target_platform,
        current_spend: form.current_spend,
        estimated_savings: form.estimated_savings,
        source_type: form.source_type,
        dns_provider: form.dns_provider,
        preserve_mx: form.preserve_mx,
        repo_or_backup_url: form.repo_or_backup_url,
        handoff_checklist: checklistItems.join(' · ') || 'Submitted for initial quote',
        vault_credentials: form.vault_credentials,
        authorized: form.authorized,
        message: form.message
      };
      const created = await api.createMigration(payload);
      setForm((p) => ({ ...p, vault_credentials: '' }));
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

  async function handleSaveVaultUpdate(e) {
    e.preventDefault();
    if (!activeId || !vaultDraft.trim() || busy) return;
    setBusy(true);
    setError('');
    setNotice('');
    try {
      await api.updateMigrationVault(activeId, vaultDraft);
      setVaultDraft('');
      setShowVaultUpdate(false);
      setNotice('Temporary credentials encrypted with AES-256 (auto-wipes on completion or after 72h).');
      await loadActiveThread(activeId, false);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  async function handleWipeVaultNow() {
    if (!activeId || busy) return;
    setBusy(true);
    setError('');
    setNotice('');
    try {
      await api.wipeMigrationVault(activeId);
      setNotice('Temporary credentials permanently wiped from the Encrypted Vault.');
      await loadActiveThread(activeId, false);
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  const srcGuide = SOURCE_GUIDES[form.source_type] || SOURCE_GUIDES.aws_cloud;
  const dnsGuide = DNS_GUIDES[form.dns_provider] || DNS_GUIDES.cloudflare;
  const formTargetHost = partnerHostLinkForTarget(form.target_platform);
  const hostShortcut = activeThread ? partnerHostLinkForTarget(activeThread.target_platform) : null;
  const statusInfo = STATUS_META[activeThread?.status] || STATUS_META.open;

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Private Migration &amp; Server Chat</h1>
          <div className="page-sub">
            100% asynchronous &amp; private — send all details in one submission so MIC Support can migrate your server/domain even while you&apos;re offline.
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
              setNotice('');
              setShowNewForm((v) => !v);
            }}
          >
            {showNewForm && threads.length > 0 ? 'Back to Active Chat' : '+ New Migration Request'}
          </button>
        </div>
      </div>

      {error && <div className="banner-err" role="alert">{error}</div>}
      {notice && <div className="banner-ok" role="status">{notice}</div>}

      {showNewForm ? (
        <div className="sheet">
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title">All-At-Once Async Migration Handoff</h2>
              <div className="field-hint">
                No calls, no meetings, and no screen-sharing required. Follow the quick platform guide below so our engineers can complete everything without 2FA lockouts while you&apos;re offline.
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

            <div className="form-grid-3">
              <div className="field">
                <label htmlFor="mig-srctype">1. Current Stack Type</label>
                <select
                  id="mig-srctype"
                  className="select"
                  value={form.source_type}
                  onChange={(e) => setForm((p) => ({ ...p, source_type: e.target.value }))}
                >
                  {Object.entries(SOURCE_GUIDES).map(([k, v]) => (
                    <option key={k} value={k}>{v.label}</option>
                  ))}
                </select>
              </div>
              <div className="field">
                <label htmlFor="mig-targ">2. Target Host You Want</label>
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
              <div className="field">
                <label htmlFor="mig-dns">3. Domain / DNS Registrar</label>
                <select
                  id="mig-dns"
                  className="select"
                  value={form.dns_provider}
                  onChange={(e) => setForm((p) => ({ ...p, dns_provider: e.target.value }))}
                >
                  {Object.entries(DNS_GUIDES).map(([k, v]) => (
                    <option key={k} value={k}>{v.label}</option>
                  ))}
                </select>
              </div>
            </div>

            {/* Dynamic Step-by-Step Instructions Panel */}
            <div
              style={{
                marginBottom: 16,
                padding: '14px 16px',
                borderRadius: 8,
                border: '1px solid var(--line)',
                background: 'var(--surface-2)',
                display: 'grid',
                gap: 10
              }}
            >
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
                <strong style={{ fontSize: 13.5 }}>
                  Step-by-Step Handoff Guide ({srcGuide.label} &rarr; {form.target_platform})
                </strong>
                <a
                  href={formTargetHost.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="btn btn-outline btn-sm"
                  style={{ height: 28, fontSize: 12, textDecoration: 'none' }}
                >
                  {formTargetHost.label} &rarr;
                </a>
              </div>

              <div style={{ fontSize: 12.5, color: 'var(--ink-2)', display: 'grid', gap: 6 }}>
                <div>
                  <strong style={{ color: 'var(--ink)' }}>A. Source Stack ({srcGuide.label}):</strong>
                  <ol style={{ margin: '4px 0 0', paddingLeft: 18, display: 'grid', gap: 3 }}>
                    {srcGuide.steps.map((s, idx) => (
                      <li key={idx}>{s}</li>
                    ))}
                  </ol>
                </div>

                <div>
                  <strong style={{ color: 'var(--ink)' }}>B. New Target Server (Keep Billing in Your Own Name):</strong>{' '}
                  Order your target plan using <strong>{formTargetHost.label}</strong> above, then inside GO54 click{' '}
                  <span className="mono">Account &rarr; User Management &rarr; Invite New User &rarr; myincurredcost@gmail.com</span>{' '}
                  so we can deploy onto it immediately without needing your card or 2FA code.
                </div>

                <div>
                  <strong style={{ color: 'var(--ink)' }}>C. Zero-Downtime DNS Cutover ({dnsGuide.label}):</strong>{' '}
                  {dnsGuide.how}
                </div>
              </div>
            </div>

            <div className="form-grid-3">
              <div className="field">
                <label htmlFor="mig-curr">Current Host Name (Optional)</label>
                <input
                  id="mig-curr"
                  type="text"
                  className="input"
                  placeholder="e.g. AWS eu-west-1, Vercel Pro..."
                  value={form.current_platform}
                  onChange={(e) => setForm((p) => ({ ...p, current_platform: e.target.value }))}
                />
              </div>
              <div className="field">
                <label htmlFor="mig-spend">Current Monthly Spend</label>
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
                <label htmlFor="mig-repo">GitHub Repo or Backup Link (HTTPS)</label>
                <input
                  id="mig-repo"
                  type="url"
                  className="input mono"
                  placeholder="https://github.com/org/repo or backup URL"
                  value={form.repo_or_backup_url}
                  onChange={(e) => setForm((p) => ({ ...p, repo_or_backup_url: e.target.value }))}
                />
              </div>
            </div>

            <div
              style={{
                marginBottom: 16,
                padding: '12px 14px',
                borderRadius: 8,
                border: '1px solid var(--line)',
                display: 'grid',
                gap: 8,
                fontSize: 13
              }}
            >
              <strong style={{ fontSize: 12.5, textTransform: 'uppercase', letterSpacing: '0.04em', color: 'var(--ink-2)' }}>
                Quick Handoff Status (Check Any You Already Completed)
              </strong>
              <label style={{ display: 'flex', gap: 8, alignItems: 'center', cursor: 'pointer' }}>
                <input
                  type="checkbox"
                  checked={form.preserve_mx}
                  onChange={(e) => setForm((p) => ({ ...p, preserve_mx: e.target.checked }))}
                />
                <span>Keep my existing business email (<strong>MX records</strong>) untouched during DNS switch</span>
              </label>
              <label style={{ display: 'flex', gap: 8, alignItems: 'center', cursor: 'pointer' }}>
                <input
                  type="checkbox"
                  checked={form.check_target_ordered}
                  onChange={(e) => setForm((p) => ({ ...p, check_target_ordered: e.target.checked }))}
                />
                <span>I already ordered my target server &amp; invited <span className="mono">myincurredcost@gmail.com</span></span>
              </label>
              <label style={{ display: 'flex', gap: 8, alignItems: 'center', cursor: 'pointer' }}>
                <input
                  type="checkbox"
                  checked={form.check_dns_invited}
                  onChange={(e) => setForm((p) => ({ ...p, check_dns_invited: e.target.checked }))}
                />
                <span>I sent the DNS Delegate / GitHub Repo invite to <span className="mono">myincurredcost@gmail.com</span></span>
              </label>
            </div>

            <div className="field">
              <label htmlFor="mig-vault">
                AES-256 Encrypted Auto-Wiping Access Vault (Optional — Temporary Logins / .env / DB URLs Only)
              </label>
              <textarea
                id="mig-vault"
                rows={3}
                className="input mono"
                style={{ height: 'auto', padding: '10px 12px', fontSize: 12.5, resize: 'vertical' }}
                placeholder="Optional: temporary 2FA-free cPanel/WP-Admin/SSH login, DB dump URL, or production .env variables. Encrypted with AES-256-GCM and automatically destroyed after 72h or upon completion."
                value={form.vault_credentials}
                onChange={(e) => setForm((p) => ({ ...p, vault_credentials: e.target.value }))}
              />
              <div className="field-hint">
                Never sent over email and never stored in chat history — you or MIC Support can wipe it in 1 click anytime.
              </div>
            </div>

            <div className="field">
              <label htmlFor="mig-msg">Notes &amp; Cutover Instructions for MIC Support</label>
              <textarea
                id="mig-msg"
                required
                rows={3}
                className="input"
                style={{ height: 'auto', padding: '10px 12px', resize: 'vertical' }}
                placeholder="Tell us what your site/app runs, any preferred low-traffic cutover hours, or ask for a quote first..."
                value={form.message}
                onChange={(e) => setForm((p) => ({ ...p, message: e.target.value }))}
              />
            </div>

            <label
              style={{
                display: 'flex',
                gap: 9,
                alignItems: 'flex-start',
                padding: '11px 13px',
                borderRadius: 8,
                border: '1px solid var(--line-strong)',
                background: 'var(--surface-2)',
                marginBottom: 16,
                fontSize: 12.5,
                cursor: 'pointer'
              }}
            >
              <input
                type="checkbox"
                required
                checked={form.authorized}
                onChange={(e) => setForm((p) => ({ ...p, authorized: e.target.checked }))}
                style={{ marginTop: 2 }}
              />
              <span>
                <strong>Owner Authorization:</strong> I confirm I own or manage this domain/workload, authorize MIC Support to copy files/databases and update web DNS (<span className="mono">A/CNAME</span>) asynchronously without calls or screen-sharing, and will rotate any temporary access after completion.
              </span>
            </label>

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
              <button type="submit" className="btn" disabled={busy || !form.message.trim() || !form.authorized}>
                {busy ? 'Encrypting & Submitting...' : 'Submit All & Open Private Chat \u2192'}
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
                        {t.has_vault && <span className="tag mono">VAULT</span>}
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
                Select a request on the left or click <strong>+ New Migration Request</strong> to start.
              </div>
            ) : (
              <>
                <div className="sheet-head">
                  <div>
                    <div style={{ display: 'flex', gap: 6, alignItems: 'center', flexWrap: 'wrap', marginBottom: 4 }}>
                      <span className={`tag ${statusInfo.cls}`}>{statusInfo.label}</span>
                      {activeThread.site_name && <span className="tag mono">{activeThread.site_name}</span>}
                      {activeThread.dns_provider && (
                        <span className="tag mono">DNS: {activeThread.dns_provider.toUpperCase()}</span>
                      )}
                      {activeThread.preserve_mx && <span className="tag">Keep MX Email</span>}
                      {activeThread.estimated_savings && (
                        <span className="tag tag-ok">Est. Save ~{activeThread.estimated_savings}/mo</span>
                      )}
                    </div>
                    <h2 className="sheet-title">{activeThread.subject}</h2>
                    <div className="field-hint mono">
                      {activeThread.current_platform || 'Current Stack'}
                      {activeThread.current_spend ? ` (${activeThread.current_spend})` : ''} &rarr;{' '}
                      {activeThread.target_platform || 'Target Stack'}
                    </div>
                  </div>
                  <div style={{ display: 'flex', gap: 6, flexWrap: 'wrap' }}>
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
                    <button
                      type="button"
                      className="btn btn-outline btn-sm"
                      onClick={() => setShowVaultUpdate((v) => !v)}
                    >
                      {activeThread.has_vault ? 'Manage Encrypted Vault' : '+ Add Encrypted Vault'}
                    </button>
                  </div>
                </div>

                {(activeThread.has_vault || showVaultUpdate) && (
                  <div
                    style={{
                      padding: '11px 16px',
                      borderBottom: '1px solid var(--line)',
                      background: 'var(--surface-2)',
                      display: 'grid',
                      gap: 8
                    }}
                  >
                    <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
                      <div style={{ fontSize: 12.5 }}>
                        <strong>AES-256 Encrypted Vault:</strong>{' '}
                        {activeThread.has_vault
                          ? `Active (auto-wipes on completion${activeThread.vault_expires_at ? ' or ' + fmtTime(activeThread.vault_expires_at) : ''})`
                          : 'Empty'}
                      </div>
                      {activeThread.has_vault && (
                        <button
                          type="button"
                          className="btn btn-danger btn-sm"
                          style={{ height: 26, fontSize: 11.5 }}
                          disabled={busy}
                          onClick={handleWipeVaultNow}
                        >
                          Wipe Vault Now
                        </button>
                      )}
                    </div>
                    {showVaultUpdate && (
                      <form onSubmit={handleSaveVaultUpdate} style={{ display: 'grid', gap: 6 }}>
                        <textarea
                          rows={2}
                          className="input mono"
                          style={{ height: 'auto', padding: '8px 10px', fontSize: 12 }}
                          placeholder="Paste temporary 2FA-free migration login, DB URL, or .env variables (replaces any prior vault entry)..."
                          value={vaultDraft}
                          onChange={(e) => setVaultDraft(e.target.value)}
                        />
                        <div style={{ display: 'flex', justifyContent: 'flex-end', gap: 6 }}>
                          <button type="button" className="btn btn-outline btn-sm" onClick={() => setShowVaultUpdate(false)}>
                            Close
                          </button>
                          <button type="submit" className="btn btn-sm" disabled={busy || !vaultDraft.trim()}>
                            Encrypt &amp; Save Vault
                          </button>
                        </div>
                      </form>
                    )}
                  </div>
                )}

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
                          <strong>{isMe ? 'You' : m.sender_name || 'MIC Support'}</strong>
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
                    placeholder="Message MIC Support (put any temporary logins in Encrypted Vault above)..."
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
