import React, { useEffect, useRef, useState } from 'react';
import { api } from '../api/client';

const STARTER_PROMPTS = [
  'Give me a monthly summary',
  "What am I paying for that I don't need?",
  'How do I cut AWS EKS & NAT Gateway costs?',
  'How can I save money?',
  'How many visitors are active right now?'
];

export function AssistantWidget({ navigate }) {
  const [open, setOpen] = useState(false);
  const [input, setInput] = useState('');
  const [busy, setBusy] = useState(false);
  const [messages, setMessages] = useState([
    {
      role: 'assistant',
      answer:
        'Ask me anything about your live MIC ledger or cloud stack — monthly spend, unused cost leaks, AWS/EKS/VPS teardown steps, custom domains, or cheaper hosting platforms.',
      highlights: [],
      quick_links: [],
      follow_ups: STARTER_PROMPTS
    }
  ]);
  const endRef = useRef(null);

  useEffect(() => {
    if (!open) return undefined;
    const onKey = (e) => {
      if (e.key === 'Escape') setOpen(false);
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [open]);

  useEffect(() => {
    if (open && endRef.current) {
      endRef.current.scrollIntoView({ behavior: 'smooth', block: 'end' });
    }
  }, [messages, open]);

  async function ask(text) {
    const q = (text || '').trim();
    if (!q || busy) return;
    setInput('');
    setMessages((prev) => [...prev, { role: 'user', answer: q }]);
    setBusy(true);
    try {
      const res = await api.askAssistant(q);
      setMessages((prev) => [
        ...prev,
        {
          role: 'assistant',
          mode: res.mode || 'local',
          answer: res.answer,
          highlights: res.highlights || [],
          quick_links: res.quick_links || [],
          follow_ups: res.follow_ups || []
        }
      ]);
    } catch (err) {
      setMessages((prev) => [
        ...prev,
        {
          role: 'assistant',
          answer: err.message || 'Unable to query your ledger right now. Please try again.',
          highlights: [],
          quick_links: [],
          follow_ups: []
        }
      ]);
    } finally {
      setBusy(false);
    }
  }

  function handleSubmit(e) {
    e.preventDefault();
    ask(input);
  }

  return (
    <>
      {open && (
        <section className="asst-panel" role="dialog" aria-label="Ask MIC Assistant">
          <div className="asst-head">
            <div>
              <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
                <strong style={{ fontSize: 13.5 }}>Ask MI<span className="brand-c-red">C</span></strong>
                <span className="tag tag-ok" style={{ fontSize: 10, padding: '1px 6px' }}>HYBRID AI</span>
              </div>
              <div className="field-hint" style={{ marginTop: 1 }}>
                Live ledger math + Cloud &amp; FinOps AI
              </div>
            </div>
            <button
              type="button"
              className="btn-icon"
              aria-label="Close Ask MIC"
              onClick={() => setOpen(false)}
            >
              <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
                <line x1="18" y1="6" x2="6" y2="18" />
                <line x1="6" y1="6" x2="18" y2="18" />
              </svg>
            </button>
          </div>

          <div className="asst-body">
            {messages.map((m, idx) => (
              <div key={idx} className={`asst-msg ${m.role === 'user' ? 'asst-msg-user' : 'asst-msg-bot'}`}>
                <div style={{ whiteSpace: 'pre-line' }}>{m.answer}</div>

                {m.highlights && m.highlights.length > 0 && (
                  <div className="asst-highlights">
                    {m.highlights.map((h, i) => (
                      <div key={i} className="asst-pill">
                        <span className="asst-pill-lbl">{h.label}</span>
                        <span className="mono" style={{ fontWeight: 600 }}>{h.value}</span>
                      </div>
                    ))}
                  </div>
                )}

                {m.quick_links && m.quick_links.length > 0 && (
                  <div className="asst-links">
                    {m.quick_links.map((lk) => (
                      <button
                        key={lk.to + lk.label}
                        type="button"
                        className="btn btn-outline btn-sm"
                        style={{ height: 28, fontSize: 11.5 }}
                        onClick={() => {
                          navigate(lk.to);
                          setOpen(false);
                        }}
                      >
                        {lk.label} &rarr;
                      </button>
                    ))}
                  </div>
                )}

                {m.role === 'assistant' && idx === messages.length - 1 && m.follow_ups && m.follow_ups.length > 0 && (
                  <div className="asst-chips">
                    {m.follow_ups.map((fu) => (
                      <button
                        key={fu}
                        type="button"
                        className="asst-chip"
                        disabled={busy}
                        onClick={() => ask(fu)}
                      >
                        {fu}
                      </button>
                    ))}
                  </div>
                )}
              </div>
            ))}
            {busy && (
              <div className="asst-msg asst-msg-bot" style={{ color: 'var(--ink-3)' }}>
                Checking your ledger...
              </div>
            )}
            <div ref={endRef} />
          </div>

          <form className="asst-foot" onSubmit={handleSubmit}>
            <input
              type="text"
              className="input"
              style={{ height: 36, fontSize: 13 }}
              placeholder="Ask about spend, AWS/EKS, VPS, savings..."
              value={input}
              onChange={(e) => setInput(e.target.value)}
            />
            <button type="submit" className="btn btn-sm" disabled={busy || !input.trim()}>
              Ask
            </button>
          </form>
        </section>
      )}

      <button
        type="button"
        className="asst-fab"
        aria-expanded={open}
        aria-label={open ? 'Close Ask MIC Assistant' : 'Open Ask MIC Assistant'}
        onClick={() => setOpen((v) => !v)}
      >
        <svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
          <path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" />
        </svg>
        <span>Ask MIC</span>
      </button>
    </>
  );
}
