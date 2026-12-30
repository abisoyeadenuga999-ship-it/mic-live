import React, { useEffect, useRef, useState } from 'react';

// #7 Count-up numbers: smooth 420ms cubic ease-out interpolation on financial & usage totals
export function CountUp({ value, decimals = 2, prefix = '', formatCommas = false }) {
  const target = Number(value || 0);
  const [display, setDisplay] = useState(target);
  const prevRef = useRef(target);

  useEffect(() => {
    const from = prevRef.current;
    const to = Number(value || 0);
    prevRef.current = to;

    if (from === to || (typeof window !== 'undefined' && window.matchMedia?.('(prefers-reduced-motion: reduce)').matches)) {
      setDisplay(to);
      return;
    }

    const duration = 420;
    const start = performance.now();
    let rafId = 0;

    const tick = (now) => {
      const t = Math.min(1, (now - start) / duration);
      const eased = 1 - Math.pow(1 - t, 3);
      setDisplay(from + (to - from) * eased);
      if (t < 1) {
        rafId = requestAnimationFrame(tick);
      } else {
        setDisplay(to);
      }
    };

    rafId = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(rafId);
  }, [value]);

  const formatted = formatCommas
    ? display.toLocaleString(undefined, { minimumFractionDigits: decimals, maximumFractionDigits: decimals })
    : display.toFixed(decimals);

  return (
    <>
      {prefix}
      {formatted}
    </>
  );
}

// #2 Loading shimmer: crisp skeleton rows instead of plain "Loading..." text
export function ShimmerRows({ rows = 4 }) {
  return (
    <div className="sheet-body" aria-busy="true" aria-label="Loading data">
      {Array.from({ length: rows }).map((_, idx) => (
        <div key={idx} className="shimmer-row">
          <div className="shimmer-bar" style={{ width: idx % 2 === 0 ? '24%' : '18%' }} />
          <div className="shimmer-bar" style={{ width: idx % 2 === 0 ? '48%' : '56%' }} />
          <div className="shimmer-bar" style={{ width: '14%', marginLeft: 'auto' }} />
        </div>
      ))}
    </div>
  );
}

// #6 Sliding tabs: smooth animated sliding indicator behind active tab
export function SlidingTabs({ options, value, onChange }) {
  const activeIdx = Math.max(
    0,
    options.findIndex((o) => o.value === value)
  );
  const count = options.length || 1;

  return (
    <div
      className={`sliding-tabs ${count > 3 ? 'sliding-tabs-grid' : ''}`}
      role="tablist"
      style={{ '--tab-count': count, '--tab-index': activeIdx }}
    >
      <div className="sliding-tabs-pill" aria-hidden="true" />
      {options.map((opt) => {
        const active = opt.value === value;
        return (
          <button
            key={opt.value}
            type="button"
            role="tab"
            aria-selected={active}
            className={`sliding-tab-btn ${active ? 'active' : ''}`}
            onClick={() => onChange(opt.value)}
          >
            <span style={{ display: 'inline-flex', alignItems: 'center', justifyContent: 'center', gap: 5 }}>
              {opt.icon}
              <span>{opt.label}</span>
            </span>
          </button>
        );
      })}
    </div>
  );
}

// #5 Instant form tick: crisp inline checkmark when an input passes live validation
export function ValidTick({ show }) {
  if (!show) return null;
  return (
    <span className="valid-tick" aria-label="Valid" title="Valid">
      <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.4" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
        <polyline points="20 6 9 17 4 12" />
      </svg>
    </span>
  );
}

// #8 Scroll reveal hook: reveals elements cleanly as they enter the viewport
export function useScrollReveal() {
  const ref = useRef(null);

  useEffect(() => {
    const root = ref.current;
    if (!root || typeof IntersectionObserver === 'undefined') return;
    const nodes = root.querySelectorAll('.reveal-item');
    const obs = new IntersectionObserver(
      (entries) => {
        entries.forEach((entry) => {
          if (entry.isIntersecting) {
            entry.target.classList.add('is-visible');
            obs.unobserve(entry.target);
          }
        });
      },
      { threshold: 0.12 }
    );
    nodes.forEach((n) => obs.observe(n));
    return () => obs.disconnect();
  }, []);

  return ref;
}

// #9 Send -> Sent button confirmation state helper
export function useSentState(timeoutMs = 1800) {
  const [sentKey, setSentKey] = useState('');
  const timerRef = useRef(null);

  const markSent = (key = 'default') => {
    if (timerRef.current) clearTimeout(timerRef.current);
    setSentKey(key);
    timerRef.current = setTimeout(() => setSentKey(''), timeoutMs);
  };

  useEffect(() => () => timerRef.current && clearTimeout(timerRef.current), []);
  return [sentKey, markSent];
}

// Top-level UI Error Boundary: guarantees no React render error ever leaves a raw trace or broken page
export class SafeErrorBoundary extends React.Component {
  constructor(props) {
    super(props);
    this.state = { hasError: false };
  }

  static getDerivedStateFromError() {
    return { hasError: true };
  }

  render() {
    if (this.state.hasError) {
      return (
        <div className="auth-wrap">
          <div className="auth-sheet" style={{ textAlign: 'center' }}>
            <h1 style={{ fontSize: 20, margin: '0 0 8px' }}>View refreshed</h1>
            <p style={{ color: 'var(--ink-2)', fontSize: 13.5, margin: '0 0 18px' }}>
              We ran into a temporary display hiccup. Your account and cost data are safe.
            </p>
            <button
              type="button"
              className="btn"
              onClick={() => {
                this.setState({ hasError: false });
                window.location.reload();
              }}
            >
              Reload MIC
            </button>
          </div>
        </div>
      );
    }
    return this.props.children;
  }
}
