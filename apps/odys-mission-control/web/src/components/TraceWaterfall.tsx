// Trace waterfall: spans of one trace laid out by parent/child depth.
import { useMemo } from 'react'
import type { Schemas } from '../api/client'
import { ms, tplus } from '../lib/format'

interface Props {
  spans: Schemas['Span'][]
  onService?: (svc: string) => void
  onCursor?: (t: number) => void
}

export default function TraceWaterfall({ spans, onService, onCursor }: Props) {
  const rows = useMemo(() => {
    const byId = new Map(spans.map((s) => [s.span_id, s]))
    const kids = new Map<string, Schemas['Span'][]>()
    const roots: Schemas['Span'][] = []
    for (const s of spans) {
      if (s.parent_span_id && byId.has(s.parent_span_id)) {
        const l = kids.get(s.parent_span_id) ?? []
        l.push(s)
        kids.set(s.parent_span_id, l)
      } else roots.push(s)
    }
    const out: { s: Schemas['Span']; depth: number }[] = []
    const walk = (s: Schemas['Span'], depth: number) => {
      out.push({ s, depth })
      for (const c of (kids.get(s.span_id) ?? []).sort((a, b) => a.start_s - b.start_s)) walk(c, depth + 1)
    }
    roots.sort((a, b) => a.start_s - b.start_s).forEach((r) => walk(r, 0))
    return out
  }, [spans])
  if (rows.length === 0) return <div className="empty">No spans.</div>
  const t0 = Math.min(...rows.map((r) => r.s.start_s))
  const t1 = Math.max(...rows.map((r) => r.s.end_s))
  const span = Math.max(t1 - t0, 1e-6)
  return (
    <div className="waterfall" role="list" aria-label={`Trace with ${rows.length} spans`}>
      <div className="wf-meta mono">
        {tplus(t0)} · {ms((t1 - t0) * 1000)} · {rows.length} spans
      </div>
      {rows.map(({ s, depth }) => {
        const left = ((s.start_s - t0) / span) * 100
        const width = Math.max(0.6, ((s.end_s - s.start_s) / span) * 100)
        return (
          <div key={s.span_id} className={`wf-row ${s.status === 'ERROR' ? 'err' : ''}`} role="listitem">
            <button type="button" className="wf-label" style={{ paddingLeft: 6 + depth * 12 }} onClick={() => onService?.(s.service)} title={`${s.service} · ${s.name}`}>
              <span className={`kind kind-${s.kind.toLowerCase()}`}>{s.kind[0]}</span>
              <span className="mono">{s.service}</span>
              <span className="wf-name">{s.name}</span>
            </button>
            <div className="wf-track" onClick={() => onCursor?.(s.start_s)}>
              <div className="wf-bar" style={{ left: `${left}%`, width: `${width}%` }} />
            </div>
            <span className="mono wf-dur">{ms((s.end_s - s.start_s) * 1000)}</span>
          </div>
        )
      })}
    </div>
  )
}
