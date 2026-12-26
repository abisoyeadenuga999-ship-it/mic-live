import React, { useCallback, useEffect, useState } from 'react';
import { api } from '../api/client';
import { ShimmerRows, SlidingTabs, useSentState } from '../components/MicroUI';

const fmtUSD2 = (v) => `$${Number(v || 0).toFixed(2)}`;
const fmtPeriod = (iso) => (iso ? iso.slice(0, 7) + ' UTC' : '');
const fmtDate = (iso) => (iso ? new Date(iso).toISOString().slice(0, 16).replace('T', ' ') + ' UTC' : '');

export function RatesAndMarginsScreen({ sites }) {
  const [tab, setTab] = useState('totals');
  const [periods, setPeriods] = useState([]);
  const [rates, setRates] = useState([]);
  const [customers, setCustomers] = useState([]);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState('');
  const [error, setError] = useState('');
  const [message, setMessage] = useState('');
  const [sentKey, markSent] = useSentState();

  const [rateForm, setRateForm] = useState({
    event_type: 'api_call',
    rate_per_unit: '',
    site_id: '',
    effective_date: new Date().toISOString().slice(0, 10)
  });
  const [custForm, setCustForm] = useState({ name: '', site_id: '' });

  const loadAll = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const [h, r, c] = await Promise.all([
        api.getCostHistory(),
        api.listRates(),
        api.listCustomers()
      ]);
      setPeriods(h.periods || []);
      setRates(r.rates || []);
      setCustomers(c.customers || []);
    } catch (e) {
      setError(e.message);
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    loadAll();
  }, [loadAll]);

  async function handleRecompute() {
    if (busy) return;
    setBusy('recompute');
    setError('');
    setMessage('');
    try {
      await api.recomputeTotals();
      markSent('recompute');
      await loadAll();
    } catch (e) {
      setError(e.message);
    } finally {
      setBusy('');
    }
  }

  async function handleAddRate(e) {
    e.preventDefault();
    if (busy) return;
    setBusy('rate');
    setError('');
    setMessage('');
    try {
      await api.createRate(rateForm);
      setRateForm({ ...rateForm, rate_per_unit: '' });
      markSent('rate');
      setMessage('Rate appended. Open period totals recomputed automatically.');
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleAddCustomer(e) {
    e.preventDefault();
    if (busy) return;
    setBusy('cust');
    setError('');
    setMessage('');
    try {
      await api.createCustomer(custForm);
      setCustForm({ name: '', site_id: '' });
      markSent('cust');
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  async function handleFinalize(row) {
    if (!window.confirm(`Close period ${fmtPeriod(row.period_start)} for ${row.site_name}? Finalized totals never change, and any late events will roll into the next open period.`)) {
      return;
    }
    setBusy(`fin-${row.id}`);
    setError('');
    try {
      await api.finalizePeriod({ site_id: row.site_id, period_start: row.period_start });
      setMessage(`Period ${fmtPeriod(row.period_start)} locked as final.`);
      await loadAll();
    } catch (err) {
      setError(err.message);
    } finally {
      setBusy('');
    }
  }

  return (
    <div>
      <div className="page-hdr">
        <div>
          <h1 className="page-title">Rates, Customers & Margins</h1>
          <div className="page-sub">
            Optional internal unit pricing, shared-site proportional cloud cost splits, and period close controls.
          </div>
        </div>
        <button
          type="button"
          className={`btn ${sentKey === 'recompute' ? 'btn-sent' : ''}`}
          disabled={busy === 'recompute'}
          onClick={handleRecompute}
        >
          {busy === 'recompute' ? 'Recomputing...' : sentKey === 'recompute' ? '✓ Recomputed' : 'Recompute Totals'}
        </button>
      </div>

      {error && <div className="banner-err">{error}</div>}
      {message && <div className="banner-ok">{message}</div>}

      <div style={{ marginBottom: 18 }}>
        <SlidingTabs
          value={tab}
          onChange={setTab}
          options={[
            { value: 'totals', label: `Period Margins (${periods.length})` },
            { value: 'rates', label: `Rate Table (${rates.length})` },
            { value: 'customers', label: `Customers (${customers.length})` }
          ]}
        />
      </div>

      {loading ? (
        <div className="sheet">
          <ShimmerRows rows={5} />
        </div>
      ) : tab === 'totals' ? (
        <div className="sheet">
          <div className="sheet-head">
            <div>
              <h2 className="sheet-title">Period Totals & Customer Margins</h2>
              <div className="field-hint">
                Shared-site <span className="mono">cloud_cost</span> splits proportionally across active customers. Margin = Usage Charges minus Cloud Cost.
              </div>
            </div>
          </div>
          {periods.length === 0 ? (
            <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
              No period rows yet. Register a site first to track monthly totals and margins.
            </div>
          ) : (
            <div className="table-scroll">
              <table className="ledger-table">
                <thead>
                  <tr>
                    <th>Period</th>
                    <th>Site / Customer</th>
                    <th className="num">Priced Usage</th>
                    <th className="num">Cloud Cost</th>
                    <th className="num">Margin</th>
                    <th>Status</th>
                    <th className="num">Action</th>
                  </tr>
                </thead>
                <tbody>
                  {periods.map((p) => {
                    const mVal = Number(p.margin || 0);
                    return (
                      <tr key={p.id}>
                        <td className="mono">{fmtPeriod(p.period_start)}</td>
                        <td>
                          <strong>{p.site_name}</strong>
                          <div className="field-hint">
                            {p.customer_name ? `Customer: ${p.customer_name}` : 'Site-wide (no customer filter)'}
                          </div>
                        </td>
                        <td className="num">
                          <strong>{fmtUSD2(p.usage_charges)}</strong>
                          <span className="mobile-exact-sub">${p.usage_charges}</span>
                        </td>
                        <td className="num">
                          {fmtUSD2(p.cloud_cost)}
                          <span className="mobile-exact-sub">${p.cloud_cost}</span>
                        </td>
                        <td className="num" style={{ color: mVal < 0 ? 'var(--err)' : 'var(--ok)', fontWeight: 600 }}>
                          {mVal >= 0 ? '+' : ''}
                          {fmtUSD2(p.margin)}
                        </td>
                        <td>
                          <span className={`tag ${p.status === 'final' ? 'tag-warn' : 'tag-ok'}`}>
                            {p.status}
                          </span>
                        </td>
                        <td className="num">
                          {p.status === 'open' ? (
                            <button
                              type="button"
                              className="btn btn-outline btn-sm"
                              disabled={busy === `fin-${p.id}`}
                              onClick={() => handleFinalize(p)}
                            >
                              Close Period
                            </button>
                          ) : (
                            <span className="field-hint">Locked</span>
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
      ) : tab === 'rates' ? (
        <div className="split-2">
          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Append Rate Rule</h2>
            </div>
            <div className="sheet-body">
              <form onSubmit={handleAddRate}>
                <div className="field">
                  <label htmlFor="rt-type">Event type</label>
                  <select
                    id="rt-type"
                    className="select"
                    value={rateForm.event_type}
                    onChange={(e) => setRateForm({ ...rateForm, event_type: e.target.value })}
                  >
                    <option value="api_call">api_call (per 1 request)</option>
                    <option value="bandwidth">bandwidth (per 1 GB)</option>
                    <option value="storage_snapshot">storage_snapshot (per 1 GB-month)</option>
                    <option value="page_view">page_view (per 1 view)</option>
                    <option value="compute">compute (per 1 minute)</option>
                  </select>
                </div>
                <div className="form-grid-2">
                  <div className="field">
                    <label htmlFor="rt-val">Rate (USD per unit)</label>
                    <input
                      id="rt-val"
                      className="input mono"
                      required
                      placeholder="0.05"
                      value={rateForm.rate_per_unit}
                      onChange={(e) => setRateForm({ ...rateForm, rate_per_unit: e.target.value })}
                    />
                  </div>
                  <div className="field">
                    <label htmlFor="rt-date">Effective date (UTC)</label>
                    <input
                      id="rt-date"
                      className="input mono"
                      type="date"
                      required
                      value={rateForm.effective_date}
                      onChange={(e) => setRateForm({ ...rateForm, effective_date: e.target.value })}
                    />
                  </div>
                </div>
                <div className="field">
                  <label htmlFor="rt-site">Scope</label>
                  <select
                    id="rt-site"
                    className="select"
                    value={rateForm.site_id}
                    onChange={(e) => setRateForm({ ...rateForm, site_id: e.target.value })}
                  >
                    <option value="">Account-wide default</option>
                    {sites.map((s) => (
                      <option key={s.id} value={s.id}>
                        Site override: {s.name}
                      </option>
                    ))}
                  </select>
                  <div className="field-hint">
                    Rates are immutable. Adding a new row applies only to events on or after its effective date.
                  </div>
                </div>
                <button
                  type="submit"
                  className={`btn ${sentKey === 'rate' ? 'btn-sent' : ''}`}
                  disabled={busy === 'rate'}
                >
                  {busy === 'rate' ? 'Saving...' : sentKey === 'rate' ? '✓ Rate Added' : 'Append Rate'}
                </button>
              </form>
            </div>
          </div>

          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Immutable Rate History ({rates.length})</h2>
            </div>
            {rates.length === 0 ? (
              <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
                No rates configured. Metered usage defaults to $0.00 until you append a rate.
              </div>
            ) : (
              <div className="table-scroll">
                <table className="ledger-table">
                  <thead>
                    <tr>
                      <th>Metric</th>
                      <th>Scope</th>
                      <th className="num">Rate (USD)</th>
                      <th>Effective From</th>
                    </tr>
                  </thead>
                  <tbody>
                    {rates.map((r) => (
                      <tr key={r.id}>
                        <td>
                          <span className="tag">{r.event_type}</span>
                        </td>
                        <td>{r.site_name ? `Site: ${r.site_name}` : 'Account-wide'}</td>
                        <td className="num">
                          <strong>${Number(r.rate_per_unit).toFixed(6)}</strong> / {r.unit}
                        </td>
                        <td className="mono" style={{ fontSize: 12 }}>{fmtDate(r.effective_date)}</td>
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}
          </div>
        </div>
      ) : (
        <div className="split-2">
          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Add Customer / Tenant</h2>
            </div>
            <div className="sheet-body">
              <form onSubmit={handleAddCustomer}>
                <div className="field">
                  <label htmlFor="cu-name">Customer or client name</label>
                  <input
                    id="cu-name"
                    className="input"
                    required
                    placeholder="e.g. Acme Client"
                    value={custForm.name}
                    onChange={(e) => setCustForm({ ...custForm, name: e.target.value })}
                  />
                </div>
                <div className="field">
                  <label htmlFor="cu-site">Primary site (optional)</label>
                  <select
                    id="cu-site"
                    className="select"
                    value={custForm.site_id}
                    onChange={(e) => setCustForm({ ...custForm, site_id: e.target.value })}
                  >
                    <option value="">Any shared site</option>
                    {sites.map((s) => (
                      <option key={s.id} value={s.id}>
                        {s.name}
                      </option>
                    ))}
                  </select>
                  <div className="field-hint">
                    Pass the generated <span className="mono">customer_id</span> on <span className="mono">POST /api/events</span> to track per-tenant usage and split shared cloud costs.
                  </div>
                </div>
                <button
                  type="submit"
                  className={`btn ${sentKey === 'cust' ? 'btn-sent' : ''}`}
                  disabled={busy === 'cust'}
                >
                  {busy === 'cust' ? 'Adding...' : sentKey === 'cust' ? '✓ Added' : 'Add Customer'}
                </button>
              </form>
            </div>
          </div>

          <div className="sheet">
            <div className="sheet-head">
              <h2 className="sheet-title">Customer Directory ({customers.length})</h2>
            </div>
            {customers.length === 0 ? (
              <div className="sheet-body" style={{ color: 'var(--ink-3)' }}>
                No customers added. Single-user accounts can leave this empty.
              </div>
            ) : (
              <div className="table-scroll">
                <table className="ledger-table">
                  <thead>
                    <tr>
                      <th>Customer</th>
                      <th>Customer UUID (for API events)</th>
                      <th className="num">Action</th>
                    </tr>
                  </thead>
                  <tbody>
                    {customers.map((c) => (
                      <tr key={c.id}>
                        <td>
                          <strong>{c.name}</strong>
                          {c.site_name && <div className="field-hint">{c.site_name}</div>}
                        </td>
                        <td className="mono" style={{ fontSize: 12 }}>{c.id}</td>
                        <td className="num">
                          <button
                            type="button"
                            className="btn btn-danger btn-sm"
                            onClick={() =>
                              window.confirm(`Remove customer "${c.name}"?`) &&
                              api.deleteCustomer(c.id).then(loadAll).catch((e) => setError(e.message))
                            }
                          >
                            Delete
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
      )}
    </div>
  );
}
