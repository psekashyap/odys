// Honest data states. A panel is either backed by a source (REPLAY /
// SYNTHETIC / SHADOW model output, or LIVE remediation state verified by the
// server on its own host, with schema and sha) or it is value-free (UNAVAILABLE,
// LIVE_NOT_VERIFIED, NOT_IMPLEMENTED) and renders no numbers, no charts and
// no placeholders — only what is missing and why.
import type { ReactNode } from 'react'
import type { DataStateName, Envelope, Source } from '../api/client'
import { shortSha } from '../lib/format'
import { IconContract, IconLock } from './Icons'

const LABEL: Record<DataStateName, string> = {
  REPLAY: 'Replay',
  SYNTHETIC: 'Synthetic',
  SHADOW: 'Shadow',
  LIVE: 'Live',
  LIVE_NOT_VERIFIED: 'Live · not verified',
  UNAVAILABLE: 'Unavailable',
  NOT_IMPLEMENTED: 'Not implemented',
}

export function StateChip({ state, compact = false }: { state: DataStateName; compact?: boolean }) {
  return (
    <span className={`state-chip state-${state.toLowerCase()}`} data-state={state} title={LABEL[state]}>
      <span className="state-dot" aria-hidden />
      {compact ? null : LABEL[state]}
    </span>
  )
}

export function SourceLine({ source, route }: { source: Source; route: string }) {
  return (
    <span className="source-line" title={`${route}\n${source.schema ?? ''}\n${source.sha256 ?? ''}${source.derivation ? `\n${source.derivation}` : ''}`}>
      {source.kind === 'DERIVED' ? 'derived · ' : ''}
      {source.schema ?? source.kind.toLowerCase()}
      {source.sha256 ? <span className="mono"> · {shortSha(source.sha256)}</span> : null}
    </span>
  )
}

const REASONS: Record<string, string> = {
  REQUIRES_SEALED_EVIDENCE: 'Requires an operator-approved sealed evidence export. No such bundle is loaded.',
  NOT_CONFIGURED: 'No source is configured for this adapter.',
  NO_EPISODES: 'The record covers no episode, so there is nothing to show.',
  NO_LEGITIMATE_LIVE_CHECK: 'The producer is documented as deployed, but ODYS has no legitimate current live-status check.',
  EVALUATOR_SERVICE_REQUIRED: 'This perspective is served only by the evaluator service to an authenticated evaluator.',
  CATALOGUE_NOT_CONFIGURED: 'No sealed catalogue was configured for this evaluator server.',
  CATALOGUE_REFUSED: 'The configured catalogue could not be read or failed seal verification, and was refused.',
  DATA_STATE_UNSUPPORTED: 'The server could not name the data state of this answer, so it serves no value.',
  DAY9_CONSTRUCT_NOT_APPLICABLE_TO_FACTORY_V2_EPISODE:
    'This record belongs to the case workflow of the earlier single-VM lab; a Factory episode has none, so nothing is mapped onto it.',
  NOT_APPLICABLE_TO_FACTORY_V2_EPISODE: 'A Factory episode is not part of a case, so there is no case result.',
  APPROVALS_UNREADABLE: 'The approvals directory on this host cannot be read, or it or a record in it is not private to the user running this server, so whether any HIGH action waits for an approval is unknown.',
  LIVE_JOURNAL_DOES_NOT_VERIFY: 'The remediation connector journal on this host does not verify (its hash chain is broken), so nothing from it is served.',
  LIVE_OBSERVATIONS_UNREADABLE: 'The live records of this campaign could not be read within their bounds, so none are shown.',
  LIVE_OPERATIONS_NOT_READ_YET: 'The operations of the live governance state have not been produced and verified yet.',
  LIVE_OPERATIONS_UNREADABLE: 'The live operations could not be read, so none are shown.',
}

// NOT_IMPLEMENTED contracts that do have a producer: the panel says what is missing on this server instead
const NOT_LOADED: Record<string, { title: string; text: string }> = {
  'odys.decision.evaluation.v1': {
    title: 'No records loaded',
    text: 'No decision-evaluation records are loaded on this server. They are written after sealing and served when the evaluator server is given them (--eval-records).',
  },
}

export function ValueFree({ env, title }: { env: Envelope<unknown>; title?: string }) {
  if (env.state === 'NOT_IMPLEMENTED') {
    const loaded = NOT_LOADED[env.contract]
    return (
      <div className="value-free" data-value-free="NOT_IMPLEMENTED">
        <IconContract width={20} height={20} />
        <div>
          <div className="vf-title">{title ?? loaded?.title ?? 'Not implemented'}</div>
          <div className="vf-text">{loaded?.text ?? 'No producer exists. This panel connects to its contract when one is attached.'}</div>
          <code className="vf-contract" data-contract-ref={env.contract}>
            {env.contract}
          </code>
        </div>
      </div>
    )
  }
  if (env.state === 'UNAVAILABLE' || env.state === 'LIVE_NOT_VERIFIED') {
    return (
      <div className="value-free" data-value-free={env.state}>
        <IconLock width={20} height={20} />
        <div>
          <div className="vf-title">{title ?? (env.state === 'UNAVAILABLE' ? 'Unavailable' : 'Live status not verified')}</div>
          <div className="vf-text">{REASONS[env.reason] ?? 'This source is not available.'}</div>
          <code className="vf-contract">{env.reason}</code>
        </div>
      </div>
    )
  }
  return null
}

export function Panel({
  title,
  subtitle,
  env,
  actions,
  children,
  className = '',
  testId,
  extra,
}: {
  title: string
  subtitle?: ReactNode
  env?: Envelope<unknown> | { state: DataStateName; route?: string } | undefined
  actions?: ReactNode
  children?: ReactNode
  className?: string
  testId?: string
  extra?: ReactNode
}) {
  const state = env?.state
  const valueFree = (state === 'NOT_IMPLEMENTED' || state === 'UNAVAILABLE' || state === 'LIVE_NOT_VERIFIED') && !(env && 'data' in env)
  return (
    <section className={`panel ${className}`} data-panel-state={state === 'LIVE_NOT_VERIFIED' && !valueFree ? 'LIVE_OBSERVED' : (state ?? 'NONE')} data-testid={testId} aria-label={title}>
      <header className="panel-head">
        <div className="panel-titles">
          <h3>{title}</h3>
          {subtitle ? <div className="panel-sub">{subtitle}</div> : null}
        </div>
        <div className="panel-actions">
          {actions}
          {state ? <StateChip state={state} /> : null}
        </div>
      </header>
      <div className="panel-body">
        {valueFree && env && 'route' in env && env.route !== undefined ? <ValueFree env={env as Envelope<unknown>} /> : children}
        {extra}
      </div>
      {env && 'source' in env && env.source ? (
        <footer className="panel-foot">
          <SourceLine source={env.source} route={env.route} />
        </footer>
      ) : null}
    </section>
  )
}

export function Loading({ label = 'Loading' }: { label?: string }) {
  return (
    <div className="loading" role="status" aria-live="polite">
      <span className="loading-bar" aria-hidden />
      {label}
    </div>
  )
}

export function Failure({ error }: { error: unknown }) {
  const msg = error instanceof Error ? error.message : 'request failed'
  return (
    <div className="failure" role="alert">
      Could not load: <code>{msg}</code>
    </div>
  )
}
