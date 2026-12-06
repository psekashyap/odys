// The incident report of one verified decision (odys.incident-report.v1,
// apps/odys-reports), exactly as the brain server serves it: the
// deterministic template, or an LLM's restatement of it that passed the
// grounding check, with the badge that says which. The text is untrusted:
// it is rendered as React text from a small markdown subset (## headings,
// "- " items, paragraphs). No HTML is ever set, a markdown link stays text,
// and the only links are [ev:ID] citations to the cited evidence listed
// below the text, inside this view. Nothing here is computed: every value
// is a served value (data-src names its route and JSON pointer).
import type { ReactNode } from 'react'
import type { Schemas } from '../api/client'
import { useODYS } from '../api/hooks'
import { Loading, StateChip } from './DataState'
import { shortSha } from '../lib/format'

type Report = Schemas['ODYSIncidentReport']

const ROUTE = (id: string) => `/api/v1/brain/odys/incident-reports/${encodeURIComponent(id)}`
const CITATION = /\[ev:[^\]\n]*\]/g
const ID = /^[A-Za-z0-9][A-Za-z0-9._:+-]{0,127}$/
const anchor = (id: string) => `report-evidence-${id}`

// One line of text, with each [ev:ID, ev:ID] citation of a known evidence id
// (any spaces around the comma, as the grounding check accepts)
// as an in-view link; anything else (an unknown id, a malformed citation, any
// markup) stays text.
function inline(line: string, known: Set<string>, key: string): ReactNode[] {
  const out: ReactNode[] = []
  let at = 0
  for (const m of line.matchAll(CITATION)) {
    const ids = m[0].slice(1, -1).split(/\s*,\s*/).map((p) => (p.startsWith('ev:') ? p.slice(3) : ''))
    if (!ids.length || !ids.every((id) => ID.test(id) && known.has(id))) continue
    out.push(line.slice(at, m.index))
    out.push(
      <span className="citation" key={`${key}-${m.index}`}>
        [
        {ids.map((id, i) => (
          <span key={id + i}>
            {i ? ', ' : ''}
            <a href={`#${anchor(id)}`}>ev:{id}</a>
          </span>
        ))}
        ]
      </span>,
    )
    at = (m.index ?? 0) + m[0].length
  }
  out.push(line.slice(at))
  return out
}

// The markdown subset of a report: "## " headings, "- " items and paragraphs.
export function ReportText({ text, citations, testId }: { text: string; citations: Report['citations']; testId: string }) {
  const known = new Set(citations.map((c) => c.id))
  const blocks: ReactNode[] = []
  let items: ReactNode[] = []
  const flush = () => {
    if (items.length) blocks.push(<ul key={`ul-${blocks.length}`}>{items}</ul>)
    items = []
  }
  text.split('\n').forEach((raw, n) => {
    const line = raw.trimEnd()
    if (line.startsWith('## ')) {
      flush()
      blocks.push(<h5 key={n}>{line.slice(3)}</h5>)
    } else if (line.startsWith('- ')) {
      items.push(<li key={n}>{inline(line.slice(2), known, String(n))}</li>)
    } else if (line.trim()) {
      flush()
      blocks.push(<p key={n}>{inline(line, known, String(n))}</p>)
    } else {
      flush()
    }
  })
  flush()
  return (
    <div className="incident-report-text" data-testid={testId}>
      {blocks}
    </div>
  )
}

const usd = (v: number) => `$${v.toFixed(4)} (estimate)`

export function IncidentReportView({ report: r, route }: { report: Report; route: string }) {
  const l = r.llm
  return (
    <div className="incident-report">
      <p className={`incident-report-badge ${r.shown === 'llm' ? 'badge-llm' : 'badge-template'}`}>
        <b data-testid="incident-report-badge" data-src={`${route}#/data/badge`}>
          {r.badge}
        </b>
      </p>
      <ReportText text={r.markdown} citations={r.citations} testId="incident-report-text" />

      <h5>Cited evidence</h5>
      <ul className="incident-report-evidence" data-testid="incident-report-evidence">
        {r.citations.map((c, i) =>
          ID.test(c.id) ? (
            <li key={c.id} id={anchor(c.id)} data-src={`${route}#/data/citations/${i}`}>
              <code>{c.id}</code> {c.kind} · {c.summary}
            </li>
          ) : null,
        )}
      </ul>

      <details>
        <summary>How this report was written</summary>
        <div className="odys-kv" data-testid="incident-report-record">
          <span>Narrator</span>
          <span>
            {l.provider} {l.model ?? '(no model)'} · <b>{l.status}</b>
            {l.reason ? ` · ${l.reason}` : ''}
            {l.cache_hit ? ' · replayed from the cache' : ''}
          </span>
          {l.input_tokens !== null || l.output_tokens !== null ? (
            <>
              <span>Tokens</span>
              <span className="mono">
                {l.input_tokens ?? '?'} in · {l.output_tokens ?? '?'} out{l.latency_ms !== null ? ` · ${l.latency_ms} ms` : ''}
              </span>
            </>
          ) : null}
          <span>Cost</span>
          <span className="mono" title={l.cost_note ?? ''}>
            {l.cost_estimate_usd !== null ? usd(l.cost_estimate_usd) : 'no estimate'}
          </span>
          <span>Grounding</span>
          <span>
            {r.grounding.passed === null ? 'no LLM text was checked' : r.grounding.passed ? 'grounding passed' : 'grounding failed: the template is shown'}
          </span>
          {r.grounding.problems.length ? (
            <>
              <span>Problems</span>
              <ul className="odys-problems">
                {r.grounding.problems.map((p) => (
                  <li key={p}>{p}</li>
                ))}
              </ul>
            </>
          ) : null}
          <span>Hashes</span>
          <span className="mono">
            decision {shortSha(r.decision_sha256)} · record {shortSha(r.content_sha256)}
            {l.prompt_sha256 ? ` · prompt ${shortSha(l.prompt_sha256)}` : ''}
            {l.response_sha256 ? ` · response ${shortSha(l.response_sha256)}` : ''}
          </span>
          <span>Inputs</span>
          <span className="mono">{r.inputs.map((i) => i.file).join(', ')}</span>
        </div>
      </details>
      {r.shown === 'llm' ? (
        <details>
          <summary>Template report</summary>
          <ReportText text={r.template_markdown} citations={r.citations} testId="incident-report-template" />
        </details>
      ) : null}
    </div>
  )
}

const ABSENT: Record<string, string> = {
  NOT_CONFIGURED: 'No incident reports are loaded on this server (odys report <episode> writes them; the brain server reads --incident-reports).',
  NO_INCIDENT_REPORT: 'No incident report was written for this decision.',
  REPORT_NOT_BOUND_TO_DECISION: 'The incident report on file was not written from this decision (its decision hash differs), so it is not shown.',
}

export function OdysIncidentReport({ scope, id }: { scope: string; id: string }) {
  const q = useODYS<Report>(scope, ROUTE(id))
  const e = q.data
  let body: ReactNode
  if (q.error) {
    body = (
      <p className="note dim" data-testid="incident-report-absent">
        The incident report could not be read.
      </p>
    )
  } else if (!e) {
    body = <Loading />
  } else if ('data' in e && e.data) {
    body = <IncidentReportView report={e.data} route={e.route} />
  } else {
    const reason = 'reason' in e ? e.reason : e.state
    body = (
      <p className="note dim" data-testid="incident-report-absent">
        {ABSENT[reason] ?? 'No incident report is available.'} <code>{reason}</code>
      </p>
    )
  }
  return (
    <div className="odys-incident-report" data-testid="odys-incident-report">
      {e && 'data' in e && e.data ? <StateChip state={e.state} compact /> : null}
      {body}
    </div>
  )
}
