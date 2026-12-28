import React, { useId, useState } from 'react';
import { useCurrency } from '../utils/currency';

// Zero-library responsive SVG area/line chart with interactive hover/tap crosshair & tooltip (Ps6 #4)
export function AreaLineChart({
  data = [],
  valueKey = 'value',
  labelKey = 'date_utc',
  formatValue = (v) => String(v),
  strokeColor = 'var(--ink)',
  fillColor = 'var(--ink)',
  height = 200,
  emptyText = 'No trend data recorded in this window yet.'
}) {
  const gradId = useId().replace(/:/g, '');
  const [hoverIdx, setHoverIdx] = useState(null);

  if (!data || data.length === 0) {
    return (
      <div className="sheet-body" style={{ color: 'var(--ink-3)', fontSize: 13 }}>
        {emptyText}
      </div>
    );
  }

  const values = data.map((d) => Number(d[valueKey] || 0));
  const maxVal = Math.max(...values, 0);
  const minVal = Math.min(...values, 0);
  const span = maxVal - minVal || 1;

  const W = 720;
  const H = height;
  const padL = 56;
  const padR = 16;
  const padT = 16;
  const padB = 28;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;

  const coords = values.map((v, i) => {
    const x = data.length === 1 ? padL + plotW / 2 : padL + (i / (data.length - 1)) * plotW;
    const normY = (v - minVal) / span;
    const y = padT + plotH - normY * plotH;
    return { x, y, v, raw: data[i] };
  });

  const linePath = coords
    .map((pt, i) => `${i === 0 ? 'M' : 'L'} ${pt.x.toFixed(1)} ${pt.y.toFixed(1)}`)
    .join(' ');
  const areaPath =
    coords.length > 0
      ? `${linePath} L ${coords[coords.length - 1].x.toFixed(1)} ${(padT + plotH).toFixed(1)} L ${coords[0].x.toFixed(1)} ${(padT + plotH).toFixed(1)} Z`
      : '';

  const yTicks = [maxVal, minVal + span * 0.5, minVal];
  const xIndices =
    data.length <= 4
      ? data.map((_, i) => i)
      : [0, Math.floor((data.length - 1) * 0.33), Math.floor((data.length - 1) * 0.66), data.length - 1];

  const activeIdx = hoverIdx !== null && hoverIdx < coords.length ? hoverIdx : coords.length - 1;
  const activePt = coords[activeIdx];
  const prevPt = activeIdx > 0 ? coords[activeIdx - 1] : null;
  const stepDiff = prevPt ? activePt.v - prevPt.v : 0;

  return (
    <div className="trend-chart-wrap">
      <div className="trend-readout">
        <div style={{ display: 'flex', alignItems: 'baseline', gap: 10, flexWrap: 'wrap' }}>
          <span className="mono" style={{ fontSize: 12, color: 'var(--ink-3)' }}>
            {activePt.raw[labelKey]}
          </span>
          <strong className="mono" style={{ fontSize: 15 }}>
            {formatValue(activePt.v)}
          </strong>
          {prevPt && (
            <span
              className="mono"
              style={{
                fontSize: 11.5,
                fontWeight: 600,
                color: stepDiff > 0 ? 'var(--warn)' : stepDiff < 0 ? 'var(--ok)' : 'var(--ink-3)'
              }}
            >
              {stepDiff > 0 ? '▲' : stepDiff < 0 ? '▼' : '•'}{' '}
              {stepDiff > 0 ? '+' : stepDiff < 0 ? '-' : ''}
              {formatValue(Math.abs(stepDiff))} vs prev day
            </span>
          )}
        </div>
        <span className="field-hint" style={{ margin: 0 }}>
          Hover or tap chart points
        </span>
      </div>

      <svg
        viewBox={`0 0 ${W} ${H}`}
        className="trend-svg"
        role="img"
        aria-label="Daily trend graph"
        onMouseLeave={() => setHoverIdx(null)}
      >
        <defs>
          <linearGradient id={`grad-${gradId}`} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor={fillColor} stopOpacity="0.22" />
            <stop offset="100%" stopColor={fillColor} stopOpacity="0.01" />
          </linearGradient>
        </defs>

        {yTicks.map((tv, idx) => {
          const y = padT + (idx / 2) * plotH;
          return (
            <g key={idx}>
              <line
                x1={padL}
                x2={W - padR}
                y1={y}
                y2={y}
                stroke="var(--line)"
                strokeWidth="1"
                strokeDasharray={idx === 2 ? undefined : '3 3'}
              />
              <text
                x={padL - 8}
                y={y + 4}
                textAnchor="end"
                fill="var(--ink-3)"
                fontSize="10.5"
                fontFamily="var(--font-mono)"
              >
                {formatValue(tv)}
              </text>
            </g>
          );
        })}

        {areaPath && <path d={areaPath} fill={`url(#grad-${gradId})`} />}
        {linePath && (
          <path
            d={linePath}
            fill="none"
            stroke={strokeColor}
            strokeWidth="2.2"
            strokeLinejoin="round"
            strokeLinecap="round"
          />
        )}

        {activePt && (
          <>
            <line
              x1={activePt.x}
              x2={activePt.x}
              y1={padT}
              y2={padT + plotH}
              stroke="var(--line-strong)"
              strokeWidth="1"
              strokeDasharray="3 3"
            />
            <circle
              cx={activePt.x}
              cy={activePt.y}
              r="4.5"
              fill="var(--sheet)"
              stroke={strokeColor}
              strokeWidth="2.2"
            />
          </>
        )}

        {xIndices.map((idx) => {
          const pt = coords[idx];
          if (!pt) return null;
          const label = String(pt.raw[labelKey] || '').slice(5);
          return (
            <text
              key={idx}
              x={pt.x}
              y={H - 8}
              textAnchor={idx === 0 ? 'start' : idx === data.length - 1 ? 'end' : 'middle'}
              fill="var(--ink-3)"
              fontSize="10.5"
              fontFamily="var(--font-mono)"
            >
              {label}
            </text>
          );
        })}

        {coords.map((pt, i) => {
          const sliceW = data.length === 1 ? plotW : plotW / (data.length - 1);
          const rx = Math.max(padL, pt.x - sliceW / 2);
          return (
            <rect
              key={i}
              x={rx}
              y={padT}
              width={Math.max(8, sliceW)}
              height={plotH}
              fill="transparent"
              style={{ cursor: 'crosshair' }}
              onMouseEnter={() => setHoverIdx(i)}
              onClick={() => setHoverIdx(i)}
            />
          );
        })}
      </svg>
    </div>
  );
}

export function DriverBarList({ drivers = [] }) {
  const { fmt } = useCurrency();
  if (!drivers || drivers.length === 0) {
    return (
      <div className="sheet-body" style={{ color: 'var(--ink-3)', fontSize: 13 }}>
        No cloud service charges recorded in this window yet.
      </div>
    );
  }
  const maxCost = Math.max(...drivers.map((d) => Number(d.cost_usd || 0)), 0.0001);

  return (
    <div className="sheet-body" style={{ display: 'grid', gap: 12 }}>
      {drivers.map((d) => {
        const val = Number(d.cost_usd || 0);
        const pctWidth = Math.max(2, Math.round((val / maxCost) * 100));
        return (
          <div key={`${d.provider}-${d.service}`}>
            <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'baseline', gap: 10, marginBottom: 4 }}>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6, minWidth: 0 }}>
                <span className="tag">{String(d.provider || '').toUpperCase()}</span>
                <span style={{ fontWeight: 500, fontSize: 13, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
                  {d.service}
                </span>
              </div>
              <div className="mono" style={{ fontSize: 12.5, whiteSpace: 'nowrap' }}>
                <strong>{fmt(val, 2)}</strong>{' '}
                <span style={{ color: 'var(--ink-3)' }}>({d.share_pct}%)</span>
              </div>
            </div>
            <div className="driver-bar-track">
              <div className="driver-bar-fill" style={{ width: `${pctWidth}%` }} />
            </div>
          </div>
        );
      })}
    </div>
  );
}
