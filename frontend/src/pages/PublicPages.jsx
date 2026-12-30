import React, { useEffect, useRef, useState } from 'react';
import { api, checkDisposableEmail } from '../api/client';
import { CountUp, ValidTick, useScrollReveal } from '../components/MicroUI';

const isEmailSyntaxValid = (v) => /^[^\s@]+@[^\s@]+\.[^\s@]{2,}$/.test((v || '').trim());

export function PasswordInput({ id, value, onChange, autoComplete, placeholder, minLength = 8, required = true }) {
  const [visible, setVisible] = useState(false);
  return (
    <div className="pw-wrap">
      <input
        id={id}
        className="input"
        type={visible ? 'text' : 'password'}
        autoComplete={autoComplete}
        required={required}
        minLength={minLength}
        placeholder={placeholder}
        value={value}
        onChange={onChange}
      />
      <button
        type="button"
        className="pw-toggle"
        aria-label={visible ? 'Hide password' : 'Show password'}
        title={visible ? 'Hide password' : 'Show password'}
        onClick={() => setVisible((v) => !v)}
      >
        {visible ? (
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="M17.94 17.94A10.07 10.07 0 0 1 12 20c-7 0-11-8-11-8a18.45 18.45 0 0 1 5.06-5.94" />
            <path d="M9.9 4.24A9.12 9.12 0 0 1 12 4c7 0 11 8 11 8a18.5 18.5 0 0 1-2.16 3.19" />
            <path d="M14.12 14.12a3 3 0 1 1-4.24-4.24" />
            <line x1="1" y1="1" x2="23" y2="23" />
          </svg>
        ) : (
          <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
            <path d="M1 12s4-8 11-8 11 8 11 8-4 8-11 8-11-8-11-8z" />
            <circle cx="12" cy="12" r="3" />
          </svg>
        )}
      </button>
    </div>
  );
}

export function ThemeIconButton({ theme, toggleTheme }) {
  const isDark = theme === 'carbon';
  return (
    <button
      type="button"
      className="btn-icon"
      onClick={toggleTheme}
      aria-label={isDark ? 'Switch to Light theme' : 'Switch to Carbon theme'}
      title={isDark ? 'Light theme' : 'Carbon theme'}
    >
      {isDark ? (
        <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <circle cx="12" cy="12" r="4" />
          <path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41" />
        </svg>
      ) : (
        <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z" />
        </svg>
      )}
    </button>
  );
}

export function BrandLogo({ onClick, small = false }) {
  const [tapOpen, setTapOpen] = useState(false);
  const slotRef = useRef(null);

  useEffect(() => {
    if (!tapOpen) return undefined;
    const timer = setTimeout(() => setTapOpen(false), 3400);
    function onDocPointer(e) {
      if (slotRef.current && !slotRef.current.contains(e.target)) {
        setTapOpen(false);
      }
    }
    document.addEventListener('pointerdown', onDocPointer);
    return () => {
      clearTimeout(timer);
      document.removeEventListener('pointerdown', onDocPointer);
    };
  }, [tapOpen]);

  return (
    <span className={`brand-slot ${small ? 'brand-slot-sm' : ''}`} ref={slotRef}>
      <a
        href="/"
        className={`brand-link ${tapOpen ? 'is-open' : ''}`}
        aria-label="MIC: My Incurred Cost. See what it actually costs."
        onClick={(e) => {
          const isTouch = typeof window !== 'undefined' && window.matchMedia?.('(hover: none)').matches;
          if (isTouch && !tapOpen) {
            e.preventDefault();
            setTapOpen(true);
            return;
          }
          setTapOpen(false);
          if (onClick) {
            e.preventDefault();
            onClick('/');
          }
        }}
      >
        <span className={`brand-wordmark ${small ? 'brand-wordmark-sm' : ''}`}>
          MI<span className="brand-c-red">C</span>
        </span>
        <span className="brand-expand" aria-hidden="true">
          <span className="brand-expand-colon">:</span>
          <span className="brand-expand-name">
            My Incurred <span className="brand-c-red">C</span>ost.
          </span>
          <span className="brand-expand-sub">See what it actually costs.</span>
        </span>
      </a>
    </span>
  );
}

export function PublicNav({ navigate, user, theme, toggleTheme }) {
  const [productOpen, setProductOpen] = useState(false);
  const [mobileOpen, setMobileOpen] = useState(false);
  const ddRef = useRef(null);

  useEffect(() => {
    function onDocClick(e) {
      if (ddRef.current && !ddRef.current.contains(e.target)) {
        setProductOpen(false);
      }
    }
    function onEsc(e) {
      if (e.key === 'Escape') {
        setProductOpen(false);
        setMobileOpen(false);
      }
    }
    document.addEventListener('mousedown', onDocClick);
    document.addEventListener('keydown', onEsc);
    return () => {
      document.removeEventListener('mousedown', onDocClick);
      document.removeEventListener('keydown', onEsc);
    };
  }, []);

  function jumpSection(sectionId) {
    setProductOpen(false);
    setMobileOpen(false);
    navigate('/');
    setTimeout(() => {
      const el = document.getElementById(sectionId);
      if (el) el.scrollIntoView({ behavior: 'smooth', block: 'start' });
    }, 40);
  }

  function go(to) {
    setProductOpen(false);
    setMobileOpen(false);
    navigate(to);
  }

  return (
    <header className="pub-nav">
      <div className="pub-nav-inner">
        <div className="pub-nav-left">
          <BrandLogo onClick={go} />

          <div className="dd-wrap pub-desktop-only" ref={ddRef}>
            <button
              type="button"
              className={`dd-trigger ${productOpen ? 'open' : ''}`}
              aria-expanded={productOpen}
              onClick={() => setProductOpen((v) => !v)}
            >
              <span>Product</span>
              <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <polyline points="6 9 12 15 18 9" />
              </svg>
            </button>

            {productOpen && (
              <div className="dd-menu" role="menu">
                <button type="button" className="dd-item" onClick={() => jumpSection('sec-split')}>
                  <span className="dd-item-title">Per-Site Cost Split</span>
                  <span className="dd-item-desc">Tag attribution & unallocated isolation</span>
                </button>
                <button type="button" className="dd-item" onClick={() => jumpSection('sec-readonly')}>
                  <span className="dd-item-title">Read-Only Security</span>
                  <span className="dd-item-desc">Scoped IAM role with zero stored secrets</span>
                </button>
                <button type="button" className="dd-item" onClick={() => jumpSection('sec-decimal')}>
                  <span className="dd-item-title">Live Event Metering</span>
                  <span className="dd-item-desc">Idempotent API & 8-decimal Postgres ledger</span>
                </button>
              </div>
            )}
          </div>
        </div>

        {/* Desktop Right Controls */}
        <div className="pub-nav-right pub-desktop-only">
          <ThemeIconButton theme={theme} toggleTheme={toggleTheme} />
          {user ? (
            <button type="button" className="btn btn-sm" onClick={() => go('/app')}>
              Dashboard
            </button>
          ) : (
            <>
              <button type="button" className="btn btn-outline btn-sm" onClick={() => go('/login')}>
                Log In
              </button>
              <button type="button" className="btn btn-sm" onClick={() => go('/register')}>
                Sign Up
              </button>
            </>
          )}
        </div>

        {/* Mobile / Tablet Right Controls (Clean Single Row) */}
        <div className="pub-mobile-only">
          <ThemeIconButton theme={theme} toggleTheme={toggleTheme} />
          <button
            type="button"
            className="btn-icon"
            aria-label={mobileOpen ? 'Close menu' : 'Open menu'}
            aria-expanded={mobileOpen}
            onClick={() => setMobileOpen((v) => !v)}
          >
            {mobileOpen ? (
              <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <line x1="18" y1="6" x2="6" y2="18" />
                <line x1="6" y1="6" x2="18" y2="18" />
              </svg>
            ) : (
              <svg width="17" height="17" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <line x1="4" y1="8" x2="20" y2="8" />
                <line x1="4" y1="16" x2="20" y2="16" />
              </svg>
            )}
          </button>
        </div>
      </div>

      {mobileOpen && (
        <div className="mobile-drawer">
          <div className="mobile-drawer-btns">
            {user ? (
              <button type="button" className="btn" style={{ width: '100%' }} onClick={() => go('/app')}>
                Open Dashboard
              </button>
            ) : (
              <>
                <button type="button" className="btn" style={{ width: '100%' }} onClick={() => go('/register')}>
                  Sign Up
                </button>
                <button type="button" className="btn btn-outline" style={{ width: '100%' }} onClick={() => go('/login')}>
                  Log In
                </button>
              </>
            )}
          </div>
          <button type="button" className="mobile-drawer-link" onClick={() => jumpSection('sec-split')}>
            <span>Per-Site Cost Split</span>
            <span aria-hidden="true">&rarr;</span>
          </button>
          <button type="button" className="mobile-drawer-link" onClick={() => jumpSection('sec-readonly')}>
            <span>Read-Only IAM Security</span>
            <span aria-hidden="true">&rarr;</span>
          </button>
          <button type="button" className="mobile-drawer-link" onClick={() => jumpSection('sec-decimal')}>
            <span>Live Event Metering</span>
            <span aria-hidden="true">&rarr;</span>
          </button>
        </div>
      )}
    </header>
  );
}

export function PublicFooter({ navigate }) {
  return (
    <footer className="pub-footer">
      <div className="pub-footer-inner">
        <div style={{ display: 'flex', alignItems: 'center', gap: 10, flexWrap: 'wrap' }}>
          <BrandLogo onClick={navigate} small />
          <span>&copy; 2026 My Incurred Cost</span>
          <span aria-hidden="true">&middot;</span>
          <a href="mailto:myincurredcost@gmail.com" className="mono" style={{ color: 'var(--ink-2)' }}>
            myincurredcost@gmail.com
          </a>
        </div>
        <div style={{ display: 'flex', gap: 16, flexWrap: 'wrap' }}>
          <a
            href="/contact"
            onClick={(e) => {
              e.preventDefault();
              navigate('/contact');
            }}
          >
            Contact
          </a>
          <a
            href="/privacy"
            onClick={(e) => {
              e.preventDefault();
              navigate('/privacy');
            }}
          >
            Privacy
          </a>
          <a
            href="/terms"
            onClick={(e) => {
              e.preventDefault();
              navigate('/terms');
            }}
          >
            Terms
          </a>
        </div>
      </div>
    </footer>
  );
}

export function HomePage({ navigate, user }) {
  const revealRef = useScrollReveal();
  return (
    <main className="pub-container" ref={revealRef}>
      <section className="hero-split">
        <div>
          <div className="hero-kicker">Infrastructure Cost Visibility</div>
          <h1 className="hero-title">
            See what every site and cloud account costs before the monthly invoice lands.
          </h1>
          <p className="hero-lead">
            MIC tracks cloud and hosting spend across <strong>any custom domain or hosting stack</strong> — direct read-only billing APIs for AWS, cPanel, Vercel, Cloudflare, GCP, and Azure, plus zero-setup domain &amp; plan tracking for Hostinger, Namecheap, DigitalOcean, Render, WordPress, and custom VPS.
          </p>
          <div style={{ display: 'flex', gap: 10, flexWrap: 'wrap' }}>
            {user ? (
              <button type="button" className="btn" onClick={() => navigate('/app')}>
                Open Dashboard
              </button>
            ) : (
              <>
                <button type="button" className="btn" onClick={() => navigate('/register')}>
                  Get Started Free
                </button>
                <button type="button" className="btn btn-outline" onClick={() => navigate('/login')}>
                  Log In
                </button>
              </>
            )}
          </div>
          <p className="field-hint" style={{ marginTop: 14 }}>
            Read-only infrastructure ledger. Cancel anytime, zero raw secrets stored.
          </p>
        </div>

        <div className="sheet" aria-label="Sample Monthly Reconciliation Ledger">
          <div className="sheet-head">
            <div>
              <div className="sheet-title">Monthly Reconciliation Sheet (Sample)</div>
              <div className="field-hint" style={{ marginTop: 2 }}>
                AWS Cost Explorer · Reconciled to Billing Console
              </div>
            </div>
            <span className="tag tag-ok">Matched 100%</span>
          </div>
          <div className="table-scroll">
            <table className="ledger-table">
              <thead>
                <tr>
                  <th>Site / Scope</th>
                  <th>Tag Rule</th>
                  <th className="num">MTD (USD)</th>
                  <th className="num hide-mobile">Exact Ledger</th>
                </tr>
              </thead>
              <tbody>
                <tr>
                  <td>
                    <strong>Client Portal</strong>
                    <div className="field-hint">EKS, EC2, ELB</div>
                  </td>
                  <td>
                    <span className="tag">Site=portal</span>
                  </td>
                  <td className="num">
                    <strong>$19.22</strong>
                    <span className="mobile-exact-sub">$19.21790000</span>
                  </td>
                  <td className="num hide-mobile" style={{ color: 'var(--ink-3)' }}>
                    $19.21790000
                  </td>
                </tr>
                <tr>
                  <td>
                    <strong>Marketing Web</strong>
                    <div className="field-hint">S3, CloudFront</div>
                  </td>
                  <td>
                    <span className="tag">Site=marketing</span>
                  </td>
                  <td className="num">
                    <strong>$5.65</strong>
                    <span className="mobile-exact-sub">$5.65493570</span>
                  </td>
                  <td className="num hide-mobile" style={{ color: 'var(--ink-3)' }}>
                    $5.65493570
                  </td>
                </tr>
                <tr>
                  <td>
                    <strong style={{ color: 'var(--warn)' }}>Unallocated</strong>
                    <div className="field-hint">Untagged VPC, Tax, disks</div>
                  </td>
                  <td>
                    <span className="tag tag-warn">Untagged</span>
                  </td>
                  <td className="num" style={{ color: 'var(--warn)' }}>
                    <strong>$1.87</strong>
                    <span className="mobile-exact-sub">$1.87000000</span>
                  </td>
                  <td className="num hide-mobile" style={{ color: 'var(--ink-3)' }}>
                    $1.87000000
                  </td>
                </tr>
                <tr style={{ background: 'var(--subtle)' }}>
                  <td colSpan={2}>
                    <strong>Account Grand Total</strong>
                  </td>
                  <td className="num">
                    <strong>
                      <CountUp value={26.74} decimals={2} prefix="$" />
                    </strong>
                    <span className="mobile-exact-sub">$26.74283570</span>
                  </td>
                  <td className="num hide-mobile">
                    <strong>$26.74283570</strong>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </section>

      <section id="how-it-works" className="arch-rows">
        <div id="sec-domain" className="arch-row reveal-item">
          <div>
            <strong>Works With Any Custom Domain</strong>
            <div className="field-hint">No DNS changes or transfers</div>
          </div>
          <div style={{ color: 'var(--ink-2)' }}>
            Already have your own domain on Namecheap, GoDaddy, Hostinger, Render, Railway, DigitalOcean, WordPress, Shopify, or a private VPS? Add your domain &amp; hosting plan under <strong>Cloud &amp; Domain Connections</strong> and paste MIC&apos;s 1-line zero-cookie <span className="mono">pulse.js</span> tag to track daily cost, live active visitors, Cost per Visitor, and cheaper platform benchmarks — without moving your domain.
          </div>
        </div>

        <div id="sec-split" className="arch-row reveal-item">
          <div>
            <strong>Per-Site Cost Split</strong>
            <div className="field-hint">Tag-driven attribution</div>
          </div>
          <div style={{ color: 'var(--ink-2)' }}>
            Map each website, client workload, or microservice to a cloud allocation tag (for example <span className="mono">Site=marketing</span>). Every cloud billing line without a matching tag remains visible in <span className="mono">Unallocated</span> so orphaned disks, load balancers, and idle Elastic IPs never hide inside a lump-sum invoice.
          </div>
        </div>

        <div id="sec-readonly" className="arch-row reveal-item">
          <div>
            <strong>Read-Only by Design</strong>
            <div className="field-hint">Secret isolation</div>
          </div>
          <div style={{ color: 'var(--ink-2)' }}>
            MIC never asks for root keys or write permissions. You grant AWS&apos;s managed <span className="mono">AWSBillingReadOnlyAccess</span> policy through an IAM Role protected by an <span className="mono">ExternalId</span>. PostgreSQL stores only non-secret role metadata.
          </div>
        </div>

        <div id="sec-decimal" className="arch-row reveal-item">
          <div>
            <strong>Live Metering & Exact Math</strong>
            <div className="field-hint">Hourly rollups + numeric(20,8)</div>
          </div>
          <div style={{ color: 'var(--ink-2)' }}>
            Stream live traffic, API calls, bandwidth, and storage snapshots via per-site hashed API keys while storing every figure in PostgreSQL <span className="mono">numeric(20,8)</span> so totals reconcile against your provider&apos;s billing console to the cent.
          </div>
        </div>
      </section>
    </main>
  );
}

export function LoginPage({ navigate, onAuthenticated }) {
  const [form, setForm] = useState({ email: '', password: '' });
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');

  async function handleSubmit(e) {
    e.preventDefault();
    if (busy) return;
    setError('');
    setBusy(true);
    try {
      const res = await api.login(form);
      await onAuthenticated(res.user);
      navigate('/app');
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="auth-wrap">
      <div className="auth-sheet">
        <div style={{ marginBottom: 20 }}>
          <h1 style={{ fontSize: 22, margin: '0 0 6px' }}>Log in to MIC</h1>
          <p className="field-hint" style={{ margin: 0 }}>
            Access your site cost ledger and cloud integrations.
          </p>
        </div>

        {error && (
          <div className="banner-err" role="alert">
            {error}
          </div>
        )}

        <form onSubmit={handleSubmit}>
          <div className="field">
            <label htmlFor="login-email">Email address</label>
            <div className="input-tick-wrap">
              <input
                id="login-email"
                className="input"
                type="email"
                autoComplete="email"
                required
                placeholder="you@domain.com"
                value={form.email}
                onChange={(e) => setForm({ ...form, email: e.target.value })}
              />
              <ValidTick show={isEmailSyntaxValid(form.email)} />
            </div>
          </div>

          <div className="field">
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
              <label htmlFor="login-password">Password</label>
              <a
                href="/forgot-password"
                onClick={(e) => {
                  e.preventDefault();
                  navigate('/forgot-password');
                }}
                style={{ fontSize: 12, color: 'var(--ink-3)', marginBottom: 5 }}
              >
                Forgot?
              </a>
            </div>
            <PasswordInput
              id="login-password"
              autoComplete="current-password"
              value={form.password}
              onChange={(e) => setForm({ ...form, password: e.target.value })}
            />
          </div>

          <button type="submit" className="btn" disabled={busy} style={{ width: '100%', marginTop: 4 }}>
            {busy ? 'Signing in...' : 'Log In'}
          </button>
        </form>

        <div style={{ marginTop: 18, paddingTop: 16, borderTop: '1px solid var(--line)', fontSize: 13, color: 'var(--ink-2)' }}>
          New to MIC?{' '}
          <a
            href="/register"
            onClick={(e) => {
              e.preventDefault();
              navigate('/register');
            }}
            style={{ fontWeight: 600, color: 'var(--ink)', textDecoration: 'underline' }}
          >
            Create an account
          </a>
        </div>
      </div>
    </main>
  );
}

export function RegisterPage({ navigate, onAuthenticated }) {
  const [form, setForm] = useState({ name: '', email: '', password: '' });
  const [otpStep, setOtpStep] = useState(null);
  const [code, setCode] = useState('');
  const [expiresAtMs, setExpiresAtMs] = useState(0);
  const [cooldownUntilMs, setCooldownUntilMs] = useState(0);
  const [secondsLeft, setSecondsLeft] = useState(0);
  const [cooldownLeft, setCooldownLeft] = useState(0);
  const [busy, setBusy] = useState(false);
  const [resending, setResending] = useState(false);
  const [error, setError] = useState('');
  const [info, setInfo] = useState('');

  const isDisposable = checkDisposableEmail(form.email);

  // UI-2: Wall-clock countdown so switching apps on mobile (to read email) never freezes the 3m timer.
  useEffect(() => {
    if (!otpStep) return undefined;
    const syncTimers = () => {
      const now = Date.now();
      setSecondsLeft(Math.max(0, Math.ceil((expiresAtMs - now) / 1000)));
      setCooldownLeft(Math.max(0, Math.ceil((cooldownUntilMs - now) / 1000)));
    };
    syncTimers();
    const timer = setInterval(syncTimers, 1000);
    document.addEventListener('visibilitychange', syncTimers);
    window.addEventListener('focus', syncTimers);
    return () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', syncTimers);
      window.removeEventListener('focus', syncTimers);
    };
  }, [otpStep, expiresAtMs, cooldownUntilMs]);

  const fmtMMSS = (sec) => {
    const m = String(Math.floor(sec / 60)).padStart(2, '0');
    const s = String(sec % 60).padStart(2, '0');
    return `${m}:${s}`;
  };

  async function handleSubmit(e) {
    e.preventDefault();
    if (busy) return;
    if (isDisposable) {
      setError("Disposable emails aren't allowed");
      return;
    }
    setError('');
    setInfo('');
    setBusy(true);
    try {
      const res = await api.register(form);
      if (res.verification_required) {
        const now = Date.now();
        const ttl = res.expires_in_seconds || 180;
        const cool = res.cooldown_seconds || 30;
        setOtpStep({
          email: res.email,
          requestsRemaining: res.requests_remaining ?? 2,
          maxRequests: res.max_requests ?? 3,
          delivery: res.delivery || 'smtp'
        });
        setCode('');
        setExpiresAtMs(now + ttl * 1000);
        setCooldownUntilMs(now + cool * 1000);
        setSecondsLeft(ttl);
        setCooldownLeft(cool);
      } else if (res.user) {
        await onAuthenticated(res.user);
        navigate('/app');
      }
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  async function handleVerify(e) {
    e.preventDefault();
    if (busy || !otpStep) return;
    if (code.length !== 6) {
      setError('Enter the 6-digit verification code');
      return;
    }
    setError('');
    setInfo('');
    setBusy(true);
    try {
      const res = await api.verifySignup({ email: otpStep.email, code });
      await onAuthenticated(res.user);
      navigate('/app');
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  async function handleResend() {
    if (resending || busy || !otpStep || cooldownLeft > 0 || otpStep.requestsRemaining <= 0) return;
    setError('');
    setInfo('');
    setResending(true);
    try {
      const res = await api.resendSignupCode({ email: otpStep.email });
      const now = Date.now();
      const ttl = res.expires_in_seconds || 180;
      const cool = res.cooldown_seconds || 30;
      setOtpStep({
        email: res.email,
        requestsRemaining: res.requests_remaining ?? 0,
        maxRequests: res.max_requests ?? 3,
        delivery: res.delivery || otpStep.delivery
      });
      setCode('');
      setExpiresAtMs(now + ttl * 1000);
      setCooldownUntilMs(now + cool * 1000);
      setSecondsLeft(ttl);
      setCooldownLeft(cool);
      setInfo('A new 6-digit code was sent. Valid for 3 minutes.');
    } catch (err) {
      setError(err.message);
    } finally {
      setResending(false);
    }
  }

  return (
    <main className="auth-wrap">
      <div className="auth-sheet">
        {otpStep ? (
          <>
            <div style={{ marginBottom: 18 }}>
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8, marginBottom: 6 }}>
                <h1 style={{ fontSize: 22, margin: 0 }}>Confirm your email</h1>
                <span
                  className={`tag mono ${secondsLeft === 0 ? 'tag-err' : secondsLeft <= 30 ? 'tag-warn' : 'tag-ok'}`}
                  aria-live="polite"
                >
                  {secondsLeft > 0 ? `Expires ${fmtMMSS(secondsLeft)}` : 'Code expired'}
                </span>
              </div>
              <p className="field-hint" style={{ margin: 0 }}>
                Enter the 6-digit verification code sent to <strong style={{ color: 'var(--ink)' }}>{otpStep.email}</strong>.
              </p>
              {otpStep.delivery === 'local_log' && (
                <p className="field-hint" style={{ margin: '6px 0 0' }}>
                  Local dev mode active (set <span className="mono">SMTP_USER</span> &amp; <span className="mono">SMTP_PASS</span> in <span className="mono">.env</span> for live inbox delivery).
                </p>
              )}
            </div>

            {error && (
              <div className="banner-err" role="alert">
                {error}
              </div>
            )}
            {info && (
              <div className="banner-ok" role="status">
                {info}
              </div>
            )}

            <form onSubmit={handleVerify}>
              <div className="field">
                <label htmlFor="otp-code">6-digit verification code</label>
                <div className="input-tick-wrap">
                  <input
                    id="otp-code"
                    className="input mono"
                    type="text"
                    inputMode="numeric"
                    autoComplete="one-time-code"
                    maxLength={6}
                    required
                    placeholder="000000"
                    style={{ fontSize: 18, letterSpacing: '0.24em', fontWeight: 600 }}
                    value={code}
                    onChange={(e) => {
                      setError('');
                      setCode(e.target.value.replace(/\D/g, '').slice(0, 6));
                    }}
                  />
                  <ValidTick show={code.length === 6 && secondsLeft > 0} />
                </div>
                <div className="field-hint" style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginTop: 6 }}>
                  <span>
                    {otpStep.requestsRemaining > 0
                      ? `${otpStep.requestsRemaining} of ${otpStep.maxRequests - 1} resend(s) remaining`
                      : 'Maximum code requests used for this window'}
                  </span>
                  <span>3 min validity</span>
                </div>
              </div>

              <button
                type="submit"
                className="btn"
                disabled={busy || code.length !== 6 || secondsLeft === 0}
                style={{ width: '100%', marginTop: 4 }}
              >
                {busy ? 'Verifying...' : 'Verify & Create Account'}
              </button>
            </form>

            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, marginTop: 16, paddingTop: 16, borderTop: '1px solid var(--line)', fontSize: 13 }}>
              <button
                type="button"
                className="btn btn-outline btn-sm"
                disabled={resending || cooldownLeft > 0 || otpStep.requestsRemaining <= 0}
                onClick={handleResend}
              >
                {resending
                  ? 'Sending...'
                  : otpStep.requestsRemaining <= 0
                  ? 'Limit Reached'
                  : cooldownLeft > 0
                  ? `Resend in ${cooldownLeft}s`
                  : 'Resend Code'}
              </button>

              <button
                type="button"
                onClick={() => {
                  setOtpStep(null);
                  setError('');
                  setInfo('');
                  setCode('');
                }}
                style={{ background: 'none', border: 'none', padding: 0, color: 'var(--ink-2)', textDecoration: 'underline', cursor: 'pointer', fontSize: 13 }}
              >
                Change email
              </button>
            </div>
          </>
        ) : (
          <>
            <div style={{ marginBottom: 20 }}>
              <h1 style={{ fontSize: 22, margin: '0 0 6px' }}>Create your account</h1>
              <p className="field-hint" style={{ margin: 0 }}>
                Full access to site attribution, live metering, and read-only AWS sync.
              </p>
            </div>

            {error && !isDisposable && (
              <div className="banner-err" role="alert">
                {error}
              </div>
            )}

            <form onSubmit={handleSubmit}>
              <div className="field">
                <label htmlFor="reg-name">Name or studio</label>
                <input
                  id="reg-name"
                  className="input"
                  type="text"
                  autoComplete="name"
                  placeholder="e.g. Bisoye's Studio"
                  value={form.name}
                  onChange={(e) => setForm({ ...form, name: e.target.value })}
                />
              </div>

              <div className="field">
                <label htmlFor="reg-email">Email address</label>
                <div className="input-tick-wrap">
                  <input
                    id="reg-email"
                    className={`input ${isDisposable ? 'input-err input-strike mono' : ''}`}
                    type="email"
                    autoComplete="email"
                    required
                    placeholder="you@domain.com"
                    value={form.email}
                    onChange={(e) => {
                      setError('');
                      setForm({ ...form, email: e.target.value });
                    }}
                  />
                  <ValidTick show={!isDisposable && isEmailSyntaxValid(form.email)} />
                </div>
                {isDisposable && (
                  <div className="inline-err" role="alert">
                    <span aria-hidden="true">!</span> Disposable emails aren&apos;t allowed
                  </div>
                )}
              </div>

              <div className="field">
                <label htmlFor="reg-password">Password</label>
                <PasswordInput
                  id="reg-password"
                  autoComplete="new-password"
                  placeholder="Minimum 8 characters"
                  value={form.password}
                  onChange={(e) => setForm({ ...form, password: e.target.value })}
                />
              </div>

              <button
                type="submit"
                className="btn"
                disabled={busy || isDisposable}
                style={{ width: '100%', marginTop: 4 }}
              >
                {busy ? 'Sending code...' : 'Sign Up'}
              </button>

              <p className="field-hint" style={{ marginTop: 12 }}>
                By signing up, you agree to our{' '}
                <a
                  href="/terms"
                  onClick={(e) => {
                    e.preventDefault();
                    navigate('/terms');
                  }}
                  style={{ textDecoration: 'underline' }}
                >
                  Terms
                </a>{' '}
                and{' '}
                <a
                  href="/privacy"
                  onClick={(e) => {
                    e.preventDefault();
                    navigate('/privacy');
                  }}
                  style={{ textDecoration: 'underline' }}
                >
                  Privacy Policy
                </a>
                .
              </p>
            </form>

            <div style={{ marginTop: 16, paddingTop: 16, borderTop: '1px solid var(--line)', fontSize: 13, color: 'var(--ink-2)' }}>
              Already have an account?{' '}
              <a
                href="/login"
                onClick={(e) => {
                  e.preventDefault();
                  navigate('/login');
                }}
                style={{ fontWeight: 600, color: 'var(--ink)', textDecoration: 'underline' }}
              >
                Log in
              </a>
            </div>
          </>
        )}
      </div>
    </main>
  );
}

export function ForgotPasswordPage({ navigate }) {
  const [email, setEmail] = useState('');
  const [step, setStep] = useState('request'); // 'request' | 'confirm' | 'done'
  const [code, setCode] = useState('');
  const [newPassword, setNewPassword] = useState('');
  const [expiresAtMs, setExpiresAtMs] = useState(0);
  const [cooldownUntilMs, setCooldownUntilMs] = useState(0);
  const [secondsLeft, setSecondsLeft] = useState(0);
  const [cooldownLeft, setCooldownLeft] = useState(0);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [info, setInfo] = useState('');

  useEffect(() => {
    if (step !== 'confirm') return undefined;
    const syncTimers = () => {
      const now = Date.now();
      setSecondsLeft(Math.max(0, Math.ceil((expiresAtMs - now) / 1000)));
      setCooldownLeft(Math.max(0, Math.ceil((cooldownUntilMs - now) / 1000)));
    };
    syncTimers();
    const timer = setInterval(syncTimers, 1000);
    document.addEventListener('visibilitychange', syncTimers);
    window.addEventListener('focus', syncTimers);
    return () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', syncTimers);
      window.removeEventListener('focus', syncTimers);
    };
  }, [step, expiresAtMs, cooldownUntilMs]);

  const fmtMMSS = (sec) => {
    const m = String(Math.floor(sec / 60)).padStart(2, '0');
    const s = String(sec % 60).padStart(2, '0');
    return `${m}:${s}`;
  };

  async function sendCode(e) {
    if (e) e.preventDefault();
    if (busy) return;
    setError('');
    setInfo('');
    setBusy(true);
    try {
      const res = await api.requestPasswordReset({ email });
      const now = Date.now();
      const ttl = res.expires_in_seconds || 180;
      const cool = res.cooldown_seconds || 30;
      setExpiresAtMs(now + ttl * 1000);
      setCooldownUntilMs(now + cool * 1000);
      setSecondsLeft(ttl);
      setCooldownLeft(cool);
      setStep('confirm');
      setCode('');
      setInfo('If an account exists for that email, a 6-digit reset code was sent (valid 3 minutes).');
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  async function confirmReset(e) {
    e.preventDefault();
    if (busy) return;
    if (code.length !== 6) {
      setError('Enter the 6-digit reset code');
      return;
    }
    setError('');
    setInfo('');
    setBusy(true);
    try {
      await api.confirmPasswordReset({ email, code, new_password: newPassword });
      setStep('done');
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy(false);
    }
  }

  return (
    <main className="auth-wrap">
      <div className="auth-sheet">
        {step === 'done' ? (
          <>
            <h1 style={{ fontSize: 21, margin: '0 0 8px' }}>Password updated</h1>
            <div className="banner-ok" role="status">
              Your password has been reset and all previous sessions were signed out.
            </div>
            <button type="button" className="btn" style={{ width: '100%' }} onClick={() => navigate('/login')}>
              Log In with New Password
            </button>
          </>
        ) : step === 'confirm' ? (
          <>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 8, marginBottom: 6 }}>
              <h1 style={{ fontSize: 21, margin: 0 }}>Reset your password</h1>
              <span className={`tag mono ${secondsLeft === 0 ? 'tag-err' : secondsLeft <= 30 ? 'tag-warn' : 'tag-ok'}`}>
                {secondsLeft > 0 ? `Expires ${fmtMMSS(secondsLeft)}` : 'Code expired'}
              </span>
            </div>
            <p className="field-hint" style={{ margin: '0 0 16px' }}>
              Enter the 6-digit code sent to <strong style={{ color: 'var(--ink)' }}>{email}</strong> and choose a new password.
            </p>
            {error && <div className="banner-err" role="alert">{error}</div>}
            {info && <div className="banner-ok" role="status">{info}</div>}

            <form onSubmit={confirmReset}>
              <div className="field">
                <label htmlFor="reset-code">6-digit reset code</label>
                <div className="input-tick-wrap">
                  <input
                    id="reset-code"
                    className="input mono"
                    type="text"
                    inputMode="numeric"
                    autoComplete="one-time-code"
                    maxLength={6}
                    required
                    placeholder="000000"
                    style={{ fontSize: 18, letterSpacing: '0.24em', fontWeight: 600 }}
                    value={code}
                    onChange={(e) => {
                      setError('');
                      setCode(e.target.value.replace(/\D/g, '').slice(0, 6));
                    }}
                  />
                  <ValidTick show={code.length === 6 && secondsLeft > 0} />
                </div>
              </div>

              <div className="field">
                <label htmlFor="reset-new-pw">New password (min 8 characters)</label>
                <PasswordInput
                  id="reset-new-pw"
                  autoComplete="new-password"
                  placeholder="Minimum 8 characters"
                  value={newPassword}
                  onChange={(e) => setNewPassword(e.target.value)}
                />
              </div>

              <button
                type="submit"
                className="btn"
                disabled={busy || code.length !== 6 || secondsLeft === 0}
                style={{ width: '100%', marginTop: 4 }}
              >
                {busy ? 'Resetting...' : 'Reset Password'}
              </button>
            </form>

            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10, marginTop: 16, paddingTop: 16, borderTop: '1px solid var(--line)', fontSize: 13 }}>
              <button
                type="button"
                className="btn btn-outline btn-sm"
                disabled={busy || cooldownLeft > 0}
                onClick={() => sendCode(null)}
              >
                {cooldownLeft > 0 ? `Resend in ${cooldownLeft}s` : 'Resend Code'}
              </button>
              <button
                type="button"
                onClick={() => {
                  setStep('request');
                  setError('');
                  setInfo('');
                }}
                style={{ background: 'none', border: 'none', padding: 0, color: 'var(--ink-2)', textDecoration: 'underline', cursor: 'pointer', fontSize: 13 }}
              >
                Change email
              </button>
            </div>
          </>
        ) : (
          <>
            <h1 style={{ fontSize: 21, margin: '0 0 8px' }}>Password recovery</h1>
            <p className="field-hint" style={{ margin: '0 0 18px' }}>
              Enter your account email and we&apos;ll send a 6-digit recovery code valid for 3 minutes.
            </p>
            {error && <div className="banner-err" role="alert">{error}</div>}
            <form onSubmit={sendCode}>
              <div className="field">
                <label htmlFor="forgot-email">Account email</label>
                <div className="input-tick-wrap">
                  <input
                    id="forgot-email"
                    className="input"
                    type="email"
                    autoComplete="email"
                    required
                    placeholder="you@domain.com"
                    value={email}
                    onChange={(e) => setEmail(e.target.value)}
                  />
                  <ValidTick show={isEmailSyntaxValid(email)} />
                </div>
              </div>
              <button type="submit" className="btn" disabled={busy} style={{ width: '100%', marginTop: 4 }}>
                {busy ? 'Sending code...' : 'Send Reset Code'}
              </button>
            </form>
            <button type="button" className="btn btn-outline" style={{ width: '100%', marginTop: 10 }} onClick={() => navigate('/login')}>
              Back to Log In
            </button>
          </>
        )}
      </div>
    </main>
  );
}

export function ContactPage({ navigate }) {
  return (
    <main className="pub-container">
      <article className="prose-sheet">
        <div className="hero-kicker">Contact &amp; Support</div>
        <h1>Contact My Incurred Cost (MIC)</h1>
        <p>
          Need help connecting AWS, cPanel, Vercel, Cloudflare, GCP, or Azure, or have a question about Pro &amp; Agency subscriptions? Reach our support desk directly by email.
        </p>

        <h2>Support &amp; Billing Email</h2>
        <p>
          <a
            href="mailto:myincurredcost@gmail.com"
            className="mono"
            style={{ fontWeight: 600, color: 'var(--ink)', textDecoration: 'underline', fontSize: 15 }}
          >
            myincurredcost@gmail.com
          </a>
        </p>
        <p>Typical response time: within 24 hours (Monday &ndash; Saturday).</p>

        <h2>What We Can Help With</h2>
        <ul>
          <li><strong>Account &amp; Subscriptions:</strong> Plan upgrades, invoices, cancellations, and refund requests (include your MIC account email).</li>
          <li><strong>Cloud Integrations:</strong> Read-only IAM role setup, cPanel UAPI token questions, or tag attribution mapping.</li>
          <li><strong>Security &amp; Privacy:</strong> Vulnerability disclosures, data export assistance, or account deletion confirmation.</li>
        </ul>

        <div style={{ display: 'flex', gap: 10, flexWrap: 'wrap', marginTop: 22 }}>
          <a href="mailto:myincurredcost@gmail.com" className="btn btn-sm">
            Email Support
          </a>
          <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/terms')}>
            Terms &amp; Refund Policy
          </button>
          <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/privacy')}>
            Privacy Policy
          </button>
        </div>
      </article>
    </main>
  );
}

export function PrivacyPage() {
  return (
    <main className="pub-container">
      <article className="prose-sheet">
        <div className="hero-kicker">Privacy</div>
        <h1>Privacy Policy</h1>
        <p>Updated December 2026</p>

        <h2>Data Stored</h2>
        <p>
          MIC stores only your account email, one-way bcrypt password hash, configured site tag mappings, non-secret cloud role ARNs, subscription plan status, and imported cloud cost or metered usage records.
        </p>

        <h2>Credential Isolation</h2>
        <p>
          Raw cloud secret keys and access tokens are rejected from database storage. Cloud integrations connect strictly via read-only IAM roles (<span className="mono">AWSBillingReadOnlyAccess</span> + External ID) or environment-referenced read-only tokens. Payment card details are never stored on MIC servers; billing checkouts are processed directly by PCI-DSS compliant payment providers.
        </p>

        <h2>Cookies &amp; Deletion</h2>
        <p>
          MIC uses a single essential <span className="mono">HttpOnly</span> authentication session cookie and loads zero advertising or third-party ad trackers. You can export your data as JSON or permanently delete your account at any time in <strong>Settings</strong>.
        </p>

        <h2>Contact &amp; Privacy Inquiries</h2>
        <p>
          For privacy questions or data removal requests, email{' '}
          <a href="mailto:myincurredcost@gmail.com" className="mono" style={{ textDecoration: 'underline' }}>
            myincurredcost@gmail.com
          </a>
          .
        </p>
      </article>
    </main>
  );
}

export function TermsPage() {
  return (
    <main className="pub-container">
      <article className="prose-sheet">
        <div className="hero-kicker">Terms</div>
        <h1>Terms of Service</h1>
        <p>Updated December 2026</p>

        <h2>Service Scope</h2>
        <p>
          MIC (My Incurred Cost) is a read-only cloud cost attribution, waste detection, and live usage metering SaaS platform. MIC never modifies or deletes resources in your connected cloud or hosting accounts.
        </p>

        <h2>Subscriptions, Cancellation &amp; Refunds</h2>
        <ul>
          <li><strong>Free &amp; Paid Plans:</strong> MIC offers a Free starter tier and optional paid monthly subscriptions (<strong>Pro</strong> at $9/mo or ₦15,000/mo and <strong>Agency</strong> at $29/mo or ₦45,000/mo).</li>
          <li><strong>Billing &amp; Cancellation:</strong> Paid subscriptions renew monthly through our third-party payment partners (such as Paystack). You may cancel at any time before your next billing date; cancelled accounts revert cleanly to the Free tier without deleting your stored cost ledger.</li>
          <li><strong>Refund Policy:</strong> If you were charged in error or are unsatisfied within <strong>7 days</strong> of a first-time subscription charge, email{' '}
            <a href="mailto:myincurredcost@gmail.com" className="mono" style={{ textDecoration: 'underline' }}>
              myincurredcost@gmail.com
            </a>{' '}
            with your account email and payment reference for a full review and refund.
          </li>
        </ul>

        <h2>Provider Sync Costs</h2>
        <p>
          External cloud APIs update on delayed schedules and may meter billing queries (such as AWS Cost Explorer&apos;s $0.01 per paginated request). Configure sync intervals accordingly.
        </p>

        <h2>Third-Party Trademarks</h2>
        <p>
          All third-party cloud, hosting, and payment provider names, marks, and icons referenced in MIC (including AWS, Google Cloud, Microsoft Azure, Cloudflare, Vercel, cPanel, and Paystack) remain the property of their respective owners and are displayed strictly to identify supported customer integrations. MIC is an independent platform and is not endorsed by or affiliated with those providers unless explicitly stated.
        </p>

        <h2>Account Ownership &amp; Support</h2>
        <p>
          You retain full ownership of your usage and cost records and may disconnect integrations or delete your account at any time. Questions? Contact{' '}
          <a href="mailto:myincurredcost@gmail.com" className="mono" style={{ textDecoration: 'underline' }}>
            myincurredcost@gmail.com
          </a>
          .
        </p>
      </article>
    </main>
  );
}
