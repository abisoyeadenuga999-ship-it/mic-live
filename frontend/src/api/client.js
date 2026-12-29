const API_BASE = import.meta.env.VITE_API_BASE_URL ?? '';
const TOKEN_KEY = 'mic_token';

const DISPOSABLE_DOMAINS = new Set([
  '10min.example',
  '10minutemail.com',
  '10minutemail.net',
  '20minutemail.com',
  'burnermail.io',
  'dispostable.com',
  'discard.email',
  'emailondeck.com',
  'fakeinbox.com',
  'getairmail.com',
  'getnada.com',
  'guerrillamail.com',
  'guerrillamail.net',
  'guerrillamail.org',
  'harakirimail.com',
  'inboxbear.com',
  'jetable.org',
  'mailcatch.com',
  'maildrop.cc',
  'mailinator.com',
  'mailnesia.com',
  'mailnull.com',
  'mohmal.com',
  'mytemp.email',
  'nada.email',
  'sharklasers.com',
  'spam4.me',
  'spamgourmet.com',
  'temp-mail.io',
  'temp-mail.org',
  'tempail.com',
  'tempmail.com',
  'tempmail.dev',
  'tempmail.net',
  'tempmailo.com',
  'throwawaymail.com',
  'trashmail.com',
  'trashmail.net',
  'yopmail.com',
  'yopmail.fr',
  'yopmail.net'
]);

export function checkDisposableEmail(email) {
  const clean = (email || '').trim().toLowerCase();
  const at = clean.lastIndexOf('@');
  if (at < 0 || at === clean.length - 1) return false;
  const domain = clean.slice(at + 1);
  if (domain === 'privaterelay.appleid.com') return false;
  if (DISPOSABLE_DOMAINS.has(domain)) return true;
  for (const d of DISPOSABLE_DOMAINS) {
    if (domain.endsWith(`.${d}`)) return true;
  }
  return domain.startsWith('10min') || domain.includes('tempmail') || domain.includes('throwaway');
}

// SEC-6: Session auth relies strictly on HttpOnly; Secure; SameSite=Lax cookies.
// Purge any legacy localStorage token left from pre-Wave-2 sessions so JS never holds raw session tokens.
export function clearLegacyStoredToken() {
  try {
    localStorage.removeItem(TOKEN_KEY);
  } catch {
    // Ignore storage access errors in private browsing modes
  }
}

export function getStoredToken() {
  return '';
}

export function setStoredToken() {
  clearLegacyStoredToken();
}

const TECHNICAL_PATTERN = /sql:|pgx|gorm|panic|stack|syntax error|econnrefused|failed to fetch|networkerror|load failed|statuscode:|requestid:|arn:aws|internal server/i;

function toSafeUserMessage(rawMsg, status = 0) {
  if (status >= 500) {
    return 'This action is temporarily unavailable. Please try again in a moment.';
  }
  const msg = String(rawMsg || '').trim();
  if (!msg || TECHNICAL_PATTERN.test(msg) || msg.length > 180) {
    return 'Unable to complete that request right now. Please try again.';
  }
  return msg;
}

async function request(path, options = {}) {
  const headers = {
    'Content-Type': 'application/json',
    ...(options.headers || {})
  };

  let res;
  try {
    res = await fetch(`${API_BASE}${path}`, {
      ...options,
      headers,
      credentials: 'include'
    });
  } catch {
    throw new Error('Connection temporarily unavailable. Please check your connection and try again.');
  }

  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    // UI-5: Notify App shell when an authenticated session expires or is revoked elsewhere
    if (
      res.status === 401 &&
      !path.startsWith('/api/auth/login') &&
      !path.startsWith('/api/auth/register') &&
      !path.startsWith('/api/auth/password') &&
      !path.startsWith('/api/auth/me') &&
      typeof window !== 'undefined'
    ) {
      window.dispatchEvent(new CustomEvent('mic:unauthorized'));
    }
    throw new Error(toSafeUserMessage(data.error, res.status));
  }
  return data;
}

export const api = {
  me: () => request('/api/auth/me'),
  login: (payload) => request('/api/auth/login', { method: 'POST', body: JSON.stringify(payload) }),
  register: (payload) => request('/api/auth/register', { method: 'POST', body: JSON.stringify(payload) }),
  verifySignup: (payload) => request('/api/auth/register/verify', { method: 'POST', body: JSON.stringify(payload) }),
  resendSignupCode: (payload) => request('/api/auth/register/resend', { method: 'POST', body: JSON.stringify(payload) }),
  requestPasswordReset: (payload) => request('/api/auth/password/reset-request', { method: 'POST', body: JSON.stringify(payload) }),
  confirmPasswordReset: (payload) => request('/api/auth/password/reset-confirm', { method: 'POST', body: JSON.stringify(payload) }),
  logout: () => request('/api/auth/logout', { method: 'POST' }),
  updateAccount: (payload) => request('/api/auth/account', { method: 'PATCH', body: JSON.stringify(payload) }),
  changePassword: (payload) => request('/api/auth/password', { method: 'POST', body: JSON.stringify(payload) }),
  deleteAccount: () => request('/api/auth/account', { method: 'DELETE' }),

  getCurrentCosts: () => request('/api/costs/current'),
  getDailyCosts: (siteId = '') =>
    request(`/api/costs/daily${siteId ? `?site_id=${encodeURIComponent(siteId)}` : ''}`),

  listSites: () => request('/api/sites'),
  createSite: (payload) => request('/api/sites', { method: 'POST', body: JSON.stringify(payload) }),
  deleteSite: (id) => request(`/api/sites/${id}`, { method: 'DELETE' }),

  listIntegrations: () => request('/api/integrations'),
  connectAWS: (payload) => request('/api/integrations/aws', { method: 'POST', body: JSON.stringify(payload) }),
  connectProvider: (provider, payload) =>
    request(`/api/integrations/${encodeURIComponent(provider)}`, { method: 'POST', body: JSON.stringify(payload) }),
  syncIntegration: (id) => request(`/api/integrations/${id}/sync`, { method: 'POST' }),
  deleteIntegration: (id) => request(`/api/integrations/${id}`, { method: 'DELETE' }),

  listKeys: () => request('/api/keys'),
  createKey: (siteId) => request(`/api/sites/${siteId}/keys`, { method: 'POST' }),
  revokeKey: (id) => request(`/api/keys/${id}`, { method: 'DELETE' }),

  getUsage: ({ siteId = '', granularity = 'hour', from = '', to = '' } = {}) => {
    const params = new URLSearchParams();
    if (siteId) params.set('site_id', siteId);
    if (granularity) params.set('granularity', granularity);
    if (from) params.set('from', from);
    if (to) params.set('to', to);
    return request(`/api/usage?${params.toString()}`);
  },
  triggerRollup: () => request('/api/usage/rollup', { method: 'POST' }),

  listRates: () => request('/api/rates'),
  createRate: (payload) => request('/api/rates', { method: 'POST', body: JSON.stringify(payload) }),
  listCustomers: () => request('/api/customers'),
  createCustomer: (payload) => request('/api/customers', { method: 'POST', body: JSON.stringify(payload) }),
  deleteCustomer: (id) => request(`/api/customers/${id}`, { method: 'DELETE' }),
  getCostHistory: (siteId = '') =>
    request(`/api/costs/history${siteId ? `?site_id=${encodeURIComponent(siteId)}` : ''}`),
  recomputeTotals: () => request('/api/costs/recompute', { method: 'POST' }),
  finalizePeriod: (payload) => request('/api/costs/finalize', { method: 'POST', body: JSON.stringify(payload) }),

  getCrossCheck: ({ period = '', siteId = '' } = {}) => {
    const params = new URLSearchParams();
    if (period) params.set('period', period);
    if (siteId) params.set('site_id', siteId);
    const qs = params.toString();
    return request(`/api/crosscheck${qs ? `?${qs}` : ''}`);
  },
  listCrossCheckRules: () => request('/api/crosscheck/rules'),
  createCrossCheckRule: (payload) =>
    request('/api/crosscheck/rules', { method: 'POST', body: JSON.stringify(payload) }),
  deleteCrossCheckRule: (id) => request(`/api/crosscheck/rules/${id}`, { method: 'DELETE' }),

  // Phase 5: Multi-provider ranking, snapshots, and signed budget-alert webhooks
  getCostRanking: (rankBy = 'cost') =>
    request(`/api/costs/ranking?rank_by=${encodeURIComponent(rankBy)}`),
  captureSnapshots: () => request('/api/costs/snapshots', { method: 'POST' }),
  listBudgetAlerts: () => request('/api/alerts'),
  ackBudgetAlert: (id) => request(`/api/alerts/${id}/ack`, { method: 'POST' }),
  listWebhookEndpoints: () => request('/api/alerts/webhooks'),
  createWebhookEndpoint: (payload) =>
    request('/api/alerts/webhooks', { method: 'POST', body: JSON.stringify(payload) }),
  revokeWebhookEndpoint: (id) => request(`/api/alerts/webhooks/${id}`, { method: 'DELETE' }),
  sendTestAlert: (payload) =>
    request('/api/alerts/test', { method: 'POST', body: JSON.stringify(payload) }),

  // Ps6 #1: Owner Admin Console
  adminOverview: () => request('/api/admin/overview'),
  adminSuspendUser: (id) => request(`/api/admin/users/${id}/suspend`, { method: 'POST' }),
  adminUnsuspendUser: (id) => request(`/api/admin/users/${id}/unsuspend`, { method: 'POST' }),
  adminDeleteUser: (id) => request(`/api/admin/users/${id}`, { method: 'DELETE' }),
  adminSetUserPlan: (id, plan) =>
    request(`/api/admin/users/${id}/plan`, { method: 'POST', body: JSON.stringify({ plan }) }),
  adminUnlockOTP: (email) =>
    request('/api/admin/otp/unlock', { method: 'POST', body: JSON.stringify({ email }) }),
  adminListMigrations: () => request('/api/admin/migrations'),
  adminGetMigrationThread: (id) => request(`/api/admin/migrations/${id}`),
  adminPostMigrationMessage: (id, message) =>
    request(`/api/admin/migrations/${id}/messages`, { method: 'POST', body: JSON.stringify({ message }) }),
  adminUpdateMigrationThread: (id, payload) =>
    request(`/api/admin/migrations/${id}`, { method: 'PATCH', body: JSON.stringify(payload) }),
  adminWipeMigrationVault: (id) =>
    request(`/api/admin/migrations/${id}/vault`, { method: 'DELETE' }),

  // AI-7, AI-8 & AI-9: Multi-Currency FX Rates, Proactive Spike/Digest Alerts & Billing Plan
  getCurrencyRates: () => request('/api/currency/rates'),
  getBillingPlan: () => request('/api/billing/plan'),
  listAlertChannels: () => request('/api/alerts/channels'),
  createAlertChannel: (payload) =>
    request('/api/alerts/channels', { method: 'POST', body: JSON.stringify(payload) }),
  updateAlertChannel: (id, payload) =>
    request(`/api/alerts/channels/${id}`, { method: 'PATCH', body: JSON.stringify(payload) }),
  deleteAlertChannel: (id) => request(`/api/alerts/channels/${id}`, { method: 'DELETE' }),
  testAlertChannel: (id) => request(`/api/alerts/channels/${id}/test`, { method: 'POST' }),
  evaluateAlertChannels: () => request('/api/alerts/channels/evaluate', { method: 'POST' }),

  // Ps6 #2: Live Active Visitors & Cost-per-Visitor
  getVisitors: (siteId = '') =>
    request(`/api/visitors${siteId ? `?site_id=${encodeURIComponent(siteId)}` : ''}`),
  sendTestVisit: (payload) =>
    request('/api/visitors/test', { method: 'POST', body: JSON.stringify(payload) }),

  // Ps6 #3, #4, #5, #7 & #8: Savings, Waste Detector, Trend Graphs & Website Uptime/SSL Monitor
  getSavings: () => request('/api/savings'),
  getWaste: () => request('/api/waste'),
  getUptime: () => request('/api/uptime'),
  createUptimeMonitor: (payload) =>
    request('/api/uptime', { method: 'POST', body: JSON.stringify(payload) }),
  checkUptimeMonitorNow: (id) =>
    request(`/api/uptime/${id}/check`, { method: 'POST' }),
  updateUptimeMonitor: (id, payload) =>
    request(`/api/uptime/${id}`, { method: 'PATCH', body: JSON.stringify(payload) }),
  deleteUptimeMonitor: (id) =>
    request(`/api/uptime/${id}`, { method: 'DELETE' }),
  getTrends: ({ days = 30, siteId = '' } = {}) => {
    const params = new URLSearchParams();
    if (days) params.set('days', String(days));
    if (siteId) params.set('site_id', siteId);
    return request(`/api/trends?${params.toString()}`);
  },
  askAssistant: (question) =>
    request('/api/assistant/ask', { method: 'POST', body: JSON.stringify({ question }) }),

  // Ps6 #9 (Ps-9): Private 1-on-1 Zero-Downtime Migration & Server Help Chat
  listMigrations: () => request('/api/migrations'),
  createMigration: (payload) =>
    request('/api/migrations', { method: 'POST', body: JSON.stringify(payload) }),
  getMigrationThread: (id) => request(`/api/migrations/${id}`),
  postMigrationMessage: (id, message) =>
    request(`/api/migrations/${id}/messages`, { method: 'POST', body: JSON.stringify({ message }) }),
  updateMigrationVault: (id, vault_credentials) =>
    request(`/api/migrations/${id}/vault`, { method: 'PUT', body: JSON.stringify({ vault_credentials }) }),
  wipeMigrationVault: (id) =>
    request(`/api/migrations/${id}/vault`, { method: 'DELETE' }),

  sendEventWithKey: async (siteKey, payload) => {
    let res;
    try {
      res = await fetch(`${API_BASE}/api/events`, {
        method: 'POST',
        headers: {
          'Content-Type': 'application/json',
          Authorization: `Bearer ${siteKey.trim()}`
        },
        body: JSON.stringify(payload)
      });
    } catch {
      throw new Error('Connection temporarily unavailable. Please try again.');
    }
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(toSafeUserMessage(data.error, res.status));
    }
    return data;
  }
};
