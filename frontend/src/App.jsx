import React, { useCallback, useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { api, clearLegacyStoredToken } from './api/client';
import {
  BrandLogo,
  ContactPage,
  ForgotPasswordPage,
  HomePage,
  LoginPage,
  PrivacyPage,
  PublicFooter,
  PublicNav,
  RegisterPage,
  TermsPage,
  ThemeIconButton
} from './pages/PublicPages';
import {
  DailyLedgerScreen,
  IntegrationsScreen,
  OverviewScreen,
  SettingsScreen,
  SitesScreen
} from './pages/WorkspacePages';
import { APIKeysScreen, LiveUsageScreen } from './pages/Phase2Pages';
import { RatesAndMarginsScreen } from './pages/Phase3Pages';
import { CrossCheckScreen } from './pages/Phase4Pages';
import { RankingAndAlertsScreen } from './pages/Phase5Pages';
import { VisitorsScreen } from './pages/VisitorsPage';
import { UptimeScreen } from './pages/UptimePage';
import { AdminConsoleScreen } from './pages/AdminPage';
import { SavingsScreen } from './pages/SavingsPage';
import { MigrationChatScreen } from './pages/MigrationChatPage';
import { TrendsScreen } from './pages/TrendsPage';
import { BillingScreen } from './pages/BillingPage';
import { AssistantWidget } from './components/AssistantWidget';
import { ShimmerRows } from './components/MicroUI';
import { CurrencyProvider } from './utils/currency';

const PAGE_TITLES = {
  '/': 'MIC | My Incurred Cost',
  '/login': 'Log in | MIC',
  '/register': 'Sign up | MIC',
  '/forgot-password': 'Password recovery | MIC',
  '/contact': 'Contact & Support | MIC',
  '/privacy': 'Privacy Policy | MIC',
  '/terms': 'Terms of Service | MIC',
  '/app': 'Overview | MIC',
  '/app/trends': 'Trends & Graphs | MIC',
  '/app/savings': 'Savings Tips | MIC',
  '/app/migrations': 'Migration Chat | MIC',
  '/app/ledger': 'Daily Ledger | MIC',
  '/app/usage': 'Live Usage | MIC',
  '/app/visitors': 'Live Visitors | MIC',
  '/app/uptime': 'Uptime & SSL | MIC',
  '/app/rates': 'Rates & Margins | MIC',
  '/app/crosscheck': 'Cross-Check | MIC',
  '/app/ranking': 'Ranking & Alerts | MIC',
  '/app/sites': 'Sites & Tags | MIC',
  '/app/keys': 'Site API Keys | MIC',
  '/app/integrations': 'Cloud Connections | MIC',
  '/app/billing': 'Billing & Plans | MIC',
  '/app/admin': 'Owner Admin | MIC',
  '/app/settings': 'Settings | MIC'
};

export default function App() {
  const [path, setPath] = useState(() => window.location.pathname || '/');
  const [theme, setTheme] = useState(() => localStorage.getItem('mic_theme') || 'light');

  const [user, setUser] = useState(null);
  const [booting, setBooting] = useState(true);

  const [costs, setCosts] = useState(null);
  const [daily, setDaily] = useState({ days: [] });
  const [sites, setSites] = useState([]);
  const [integrations, setIntegrations] = useState([]);
  const [apiKeys, setApiKeys] = useState([]);
  const [crosscheck, setCrosscheck] = useState(null);
  const [unackedAlerts, setUnackedAlerts] = useState(0);
  const [activeVisitorsNow, setActiveVisitorsNow] = useState(0);
  const [uptimeCounts, setUptimeCounts] = useState({ total: 0, down: 0 });
  const [savingsCount, setSavingsCount] = useState(0);
  const [migrationUnread, setMigrationUnread] = useState(0);
  const [migrationPrefill, setMigrationPrefill] = useState(null);
  const [lastRawKey, setLastRawKey] = useState('');
  const [quickSyncing, setQuickSyncing] = useState(false);

  const [mobileNavOpen, setMobileNavOpen] = useState(false);
  const [acctMenuOpen, setAcctMenuOpen] = useState(false);
  const acctRef = useRef(null);

  const navigate = useCallback((to) => {
    if (to !== window.location.pathname) {
      window.history.pushState({}, '', to);
    }
    setPath(to);
    setMobileNavOpen(false);
    setAcctMenuOpen(false);
    window.scrollTo(0, 0);
  }, []);

  useEffect(() => {
    const onPop = () => setPath(window.location.pathname || '/');
    window.addEventListener('popstate', onPop);
    return () => window.removeEventListener('popstate', onPop);
  }, []);

  useEffect(() => {
    function onDocClick(e) {
      if (acctRef.current && !acctRef.current.contains(e.target)) {
        setAcctMenuOpen(false);
      }
    }
    function onKeyDown(e) {
      if (e.key === 'Escape') {
        setMobileNavOpen(false);
        setAcctMenuOpen(false);
      }
    }
    document.addEventListener('mousedown', onDocClick);
    document.addEventListener('keydown', onKeyDown);
    return () => {
      document.removeEventListener('mousedown', onDocClick);
      document.removeEventListener('keydown', onKeyDown);
    };
  }, []);

  useEffect(() => {
    document.documentElement.setAttribute('data-theme', theme);
    localStorage.setItem('mic_theme', theme);
  }, [theme]);

  useEffect(() => {
    document.title = PAGE_TITLES[path] || 'MIC | My Incurred Cost';
  }, [path]);

  useEffect(() => {
    if (!mobileNavOpen) return undefined;
    const prevOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      document.body.style.overflow = prevOverflow;
    };
  }, [mobileNavOpen]);

  const toggleTheme = () => setTheme((t) => (t === 'carbon' ? 'light' : 'carbon'));

  const refreshWorkspace = useCallback(async () => {
    try {
      const [c, d, s, i, k, cc, al, vis, sav, up, mig] = await Promise.all([
        api.getCurrentCosts(),
        api.getDailyCosts(),
        api.listSites(),
        api.listIntegrations(),
        api.listKeys(),
        api.getCrossCheck().catch(() => null),
        api.listBudgetAlerts().catch(() => null),
        api.getVisitors().catch(() => null),
        api.getSavings().catch(() => null),
        api.getUptime().catch(() => null),
        api.listMigrations().catch(() => null)
      ]);
      setCosts(c);
      setDaily(d);
      setSites(s.sites || []);
      setIntegrations(i.integrations || []);
      setApiKeys(k.keys || []);
      if (cc) setCrosscheck(cc);
      if (al) setUnackedAlerts(Number(al.unacknowledged_count || 0));
      if (vis) setActiveVisitorsNow(Number(vis.summary?.active_now || 0));
      if (sav) setSavingsCount(Number(sav.summary?.recommendation_count || 0));
      if (mig) setMigrationUnread(Number(mig.unread_count || 0));
      if (up) {
        setUptimeCounts({
          total: Number(up.summary?.total_monitors || 0),
          down: Number(up.summary?.down_count || 0)
        });
      }
    } catch {
      // Quiet background guard so transient reload hiccups never flash raw errors
    }
  }, []);

  useEffect(() => {
    // SEC-6: Purge any legacy localStorage token and validate session strictly via HttpOnly cookie.
    clearLegacyStoredToken();
    api
      .me()
      .then(async (u) => {
        setUser(u);
        await refreshWorkspace();
      })
      .catch(() => {
        setUser(null);
      })
      .finally(() => setBooting(false));
  }, [refreshWorkspace]);

  useEffect(() => {
    // UI-5: Redirect cleanly to login whenever an active session expires or is revoked elsewhere.
    function onUnauthorized() {
      clearLegacyStoredToken();
      setUser(null);
      setCosts(null);
      setMobileNavOpen(false);
      setAcctMenuOpen(false);
      navigate('/login');
    }
    window.addEventListener('mic:unauthorized', onUnauthorized);
    return () => window.removeEventListener('mic:unauthorized', onUnauthorized);
  }, [navigate]);

  async function handleAuthenticated(u) {
    setUser(u);
    await refreshWorkspace();
  }

  async function handleLogout() {
    setAcctMenuOpen(false);
    setMobileNavOpen(false);
    await api.logout().catch(() => {});
    clearLegacyStoredToken();
    setUser(null);
    setCosts(null);
    navigate('/');
  }

  async function handleQuickSync(integrationIds) {
    const ids = Array.isArray(integrationIds) ? integrationIds : [integrationIds];
    if (ids.length === 0) return;
    setQuickSyncing(true);
    try {
      let firstErr = null;
      for (const id of ids) {
        try {
          await api.syncIntegration(id);
        } catch (err) {
          if (!firstErr) firstErr = err;
        }
      }
      await refreshWorkspace();
      if (firstErr) throw firstErr;
    } finally {
      setQuickSyncing(false);
    }
  }

  if (booting) {
    return (
      <div style={{ maxWidth: 680, margin: '64px auto', padding: '0 16px' }}>
        <div className="sheet">
          <ShimmerRows rows={4} />
        </div>
      </div>
    );
  }

  if (path.startsWith('/app') && !user) {
    return (
      <>
        <PublicNav navigate={navigate} user={null} theme={theme} toggleTheme={toggleTheme} />
        <LoginPage navigate={navigate} onAuthenticated={handleAuthenticated} />
        <PublicFooter navigate={navigate} />
      </>
    );
  }

  if (path.startsWith('/app') && user) {
    const activeKeyCount = apiKeys.filter((k) => k.active).length;
    const mismatchCount = Number(crosscheck?.mismatch_count || 0);
    const navItems = [
      { to: '/app', label: 'Overview' },
      { to: '/app/trends', label: 'Trends & Graphs' },
      { to: '/app/savings', label: 'Savings Tips', count: savingsCount, live: savingsCount > 0 },
      {
        to: '/app/migrations',
        label: 'Migration Chat',
        count: migrationUnread > 0 ? migrationUnread : undefined,
        alert: migrationUnread > 0
      },
      { to: '/app/ledger', label: 'Daily Ledger', count: daily?.days?.length || 0 },
      { to: '/app/usage', label: 'Live Usage' },
      { to: '/app/visitors', label: 'Live Visitors', count: activeVisitorsNow, live: activeVisitorsNow > 0 },
      {
        to: '/app/uptime',
        label: 'Uptime & SSL',
        count: uptimeCounts.down > 0 ? uptimeCounts.down : uptimeCounts.total,
        alert: uptimeCounts.down > 0,
        live: uptimeCounts.down === 0 && uptimeCounts.total > 0
      },
      { to: '/app/rates', label: 'Rates & Margins' },
      { to: '/app/crosscheck', label: 'Cross-Check', count: mismatchCount, alert: mismatchCount > 0 },
      { to: '/app/ranking', label: 'Ranking & Alerts', count: unackedAlerts, alert: unackedAlerts > 0 },
      { to: '/app/sites', label: 'Sites & Tags', count: sites.length },
      { to: '/app/keys', label: 'Site API Keys', count: activeKeyCount },
      { to: '/app/integrations', label: 'Cloud Connections', count: integrations.length },
      { to: '/app/billing', label: 'Billing & Plans', badge: (user.effective_plan || 'free').toUpperCase() },
      ...(user.is_admin ? [{ to: '/app/admin', label: 'Owner Admin' }] : []),
      { to: '/app/settings', label: 'Settings' }
    ];
    const currentNav = navItems.find((item) => item.to === path) || navItems[0];
    const initial = (user.name || user.email || 'M').trim().charAt(0).toUpperCase();

    return (
      <CurrencyProvider user={user}>
      <div className="app-layout">
        {/* Clean Vercel-Style Mobile / Tablet Header */}
        <div className="mobile-topbar">
          <div style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
            <BrandLogo onClick={navigate} />
            <span style={{ color: 'var(--line-strong)' }}>/</span>
            <button
              type="button"
              className="dd-trigger"
              style={{ padding: '0 6px', fontWeight: 600, color: 'var(--ink)' }}
              aria-expanded={mobileNavOpen}
              onClick={() => setMobileNavOpen((v) => !v)}
            >
              <span>{currentNav.label}</span>
              <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <polyline points="6 9 12 15 18 9" />
              </svg>
            </button>
          </div>

          <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
            <ThemeIconButton theme={theme} toggleTheme={toggleTheme} />
            <button
              type="button"
              className="btn-icon"
              aria-label={mobileNavOpen ? 'Close navigation' : 'Open navigation'}
              aria-expanded={mobileNavOpen}
              onClick={() => setMobileNavOpen((v) => !v)}
            >
              {mobileNavOpen ? (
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

        {mobileNavOpen &&
          typeof document !== 'undefined' &&
          createPortal(
            <>
              <div
                className="mobile-ws-backdrop"
                aria-hidden="true"
                onClick={() => setMobileNavOpen(false)}
              />
              <div className="mobile-ws-drawer" role="dialog" aria-label="Workspace navigation">
                <div style={{ display: 'grid', gap: 2 }}>
                  {navItems.map((item) => (
                    <button
                      key={item.to}
                      type="button"
                      className={`nav-item ${path === item.to ? 'active' : ''}`}
                      onClick={() => navigate(item.to)}
                    >
                      <span>{item.label}</span>
                      {typeof item.count === 'number' && (
                        <span className={`tag ${item.alert ? 'tag-err' : item.live ? 'tag-ok' : ''}`}>{item.count}</span>
                      )}
                      {item.badge && (
                        <span className={`tag ${item.badge !== 'FREE' ? 'tag-ok' : ''}`}>{item.badge}</span>
                      )}
                    </button>
                  ))}
                </div>
                <div className="dd-divider" style={{ margin: '10px 0' }} />
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 10 }}>
                  <span className="mono" style={{ fontSize: 12, color: 'var(--ink-3)', overflow: 'hidden', textOverflow: 'ellipsis' }}>
                    {user.email}
                  </span>
                  <div style={{ display: 'flex', gap: 8 }}>
                    <button type="button" className="btn btn-outline btn-sm" onClick={() => navigate('/')}>
                      Home
                    </button>
                    <button type="button" className="btn btn-outline btn-sm" onClick={handleLogout}>
                      Log Out
                    </button>
                  </div>
                </div>
              </div>
            </>,
            document.body
          )}

        {/* Desktop Left Sidebar with Clean Vercel Account Dropdown */}
        <aside className="sidebar" aria-label="Workspace Navigation">
          <div>
            <div className="sidebar-brand-slot">
              <BrandLogo onClick={navigate} />
            </div>

            <nav className="nav-list">
              {navItems.map((item) => (
                <button
                  key={item.to}
                  type="button"
                  className={`nav-item ${path === item.to ? 'active' : ''}`}
                  onClick={() => navigate(item.to)}
                >
                  <span>{item.label}</span>
                  {typeof item.count === 'number' && (
                    <span className={`tag ${item.alert ? 'tag-err' : item.live ? 'tag-ok' : ''}`}>{item.count}</span>
                  )}
                  {item.badge && (
                    <span className={`tag ${item.badge !== 'FREE' ? 'tag-ok' : ''}`}>{item.badge}</span>
                  )}
                </button>
              ))}
            </nav>
          </div>

          <div className="dd-wrap" ref={acctRef}>
            {acctMenuOpen && (
              <div className="dd-menu dd-menu-up" role="menu">
                <button type="button" className="dd-item" onClick={() => navigate('/app/billing')}>
                  <span className="dd-item-title">Billing &amp; Plans ({(user.effective_plan || 'free').toUpperCase()})</span>
                  <span className="dd-item-desc">Quotas, Paystack &amp; global upgrades</span>
                </button>
                <button type="button" className="dd-item" onClick={() => navigate('/app/settings')}>
                  <span className="dd-item-title">Account &amp; Currency ({user.display_currency || 'USD'})</span>
                  <span className="dd-item-desc">FX rate, retention &amp; JSON export</span>
                </button>
                <button
                  type="button"
                  className="dd-item"
                  onClick={() => {
                    toggleTheme();
                    setAcctMenuOpen(false);
                  }}
                >
                  <span className="dd-item-title">
                    Switch to {theme === 'carbon' ? 'Light' : 'Carbon'} Theme
                  </span>
                </button>
                <button type="button" className="dd-item" onClick={() => navigate('/')}>
                  <span className="dd-item-title">Product Home</span>
                </button>
                <div className="dd-divider" />
                <button type="button" className="dd-item" onClick={handleLogout}>
                  <span className="dd-item-title" style={{ color: 'var(--err)' }}>Log Out</span>
                </button>
              </div>
            )}

            <button
              type="button"
              className="acct-trigger"
              aria-expanded={acctMenuOpen}
              onClick={() => setAcctMenuOpen((v) => !v)}
            >
              <span style={{ display: 'flex', alignItems: 'center', gap: 8, minWidth: 0 }}>
                <span className="acct-avatar">{initial}</span>
                <span style={{ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontWeight: 500 }}>
                  {user.name || user.email}
                </span>
              </span>
              <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true" style={{ flexShrink: 0, color: 'var(--ink-3)' }}>
                <polyline points="6 9 12 15 18 9" />
              </svg>
            </button>
          </div>
        </aside>

        <main className="workspace-main">
          {path === '/app/trends' ? (
            <TrendsScreen sites={sites} />
          ) : path === '/app/savings' ? (
            <SavingsScreen
              user={user}
              navigate={navigate}
              onStartMigrationChat={(draft) => {
                setMigrationPrefill(draft || null);
                navigate('/app/migrations');
              }}
            />
          ) : path === '/app/migrations' ? (
            <MigrationChatScreen
              prefill={migrationPrefill}
              onConsumePrefill={() => setMigrationPrefill(null)}
              onRefreshUnread={refreshWorkspace}
              navigate={navigate}
            />
          ) : path === '/app/ledger' ? (
            <DailyLedgerScreen sites={sites} />
          ) : path === '/app/usage' ? (
            <LiveUsageScreen
              sites={sites}
              navigate={navigate}
              lastCreatedRawKey={lastRawKey}
            />
          ) : path === '/app/visitors' ? (
            <VisitorsScreen sites={sites} navigate={navigate} />
          ) : path === '/app/uptime' ? (
            <UptimeScreen sites={sites} navigate={navigate} onRefreshWorkspace={refreshWorkspace} />
          ) : path === '/app/rates' ? (
            <RatesAndMarginsScreen sites={sites} />
          ) : path === '/app/crosscheck' ? (
            <CrossCheckScreen sites={sites} onRefreshWorkspace={refreshWorkspace} />
          ) : path === '/app/ranking' ? (
            <RankingAndAlertsScreen sites={sites} onRefreshWorkspace={refreshWorkspace} />
          ) : path === '/app/sites' ? (
            <SitesScreen costs={costs} onRefresh={refreshWorkspace} />
          ) : path === '/app/keys' ? (
            <APIKeysScreen
              sites={sites}
              keys={apiKeys}
              onRefreshKeys={refreshWorkspace}
              navigate={navigate}
              onKeyIssued={setLastRawKey}
            />
          ) : path === '/app/integrations' ? (
            <IntegrationsScreen integrations={integrations} onRefresh={refreshWorkspace} navigate={navigate} />
          ) : path === '/app/billing' ? (
            <BillingScreen user={user} navigate={navigate} />
          ) : path === '/app/admin' ? (
            <AdminConsoleScreen user={user} />
          ) : path === '/app/settings' ? (
            <SettingsScreen
              user={user}
              costs={costs}
              integrations={integrations}
              navigate={navigate}
              onUserUpdated={setUser}
              onAccountDeleted={() => {
                clearLegacyStoredToken();
                setUser(null);
                setCosts(null);
                navigate('/');
              }}
            />
          ) : (
            <OverviewScreen
              costs={costs}
              daily={daily}
              integrations={integrations}
              crosscheck={crosscheck}
              navigate={navigate}
              onQuickSync={handleQuickSync}
              syncing={quickSyncing}
            />
          )}
        </main>
        <AssistantWidget navigate={navigate} />
      </div>
      </CurrencyProvider>
    );
  }

  return (
    <>
      <PublicNav navigate={navigate} user={user} theme={theme} toggleTheme={toggleTheme} />
      {path === '/login' ? (
        <LoginPage navigate={navigate} onAuthenticated={handleAuthenticated} />
      ) : path === '/register' ? (
        <RegisterPage navigate={navigate} onAuthenticated={handleAuthenticated} />
      ) : path === '/forgot-password' ? (
        <ForgotPasswordPage navigate={navigate} />
      ) : path === '/contact' ? (
        <ContactPage navigate={navigate} />
      ) : path === '/privacy' ? (
        <PrivacyPage />
      ) : path === '/terms' ? (
        <TermsPage />
      ) : (
        <HomePage navigate={navigate} user={user} />
      )}
      <PublicFooter navigate={navigate} />
    </>
  );
}
