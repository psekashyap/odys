import type { Schemas } from '../api/client'

// P5: both post-seal leakage verdicts of a Factory V2 episode, each labelled with its version, and which one governed the
// export (evaluator origin only: the Brain origin never receives either verdict).
export function PostSealVerdicts({ ps }: { ps: Schemas['FactoryPostSeal'] }) {
  const recordedGoverns = ps.governing === 'RECORDED'
  const rec = ps.recorded.ok == null ? 'unreadable' : `ok:${String(ps.recorded.ok)}`
  return (
    <div className="kv" data-testid="factory-post-seal" data-governing={ps.governing}>
      <span>Post-seal leakage verdicts</span>
      <span>
        <span data-testid="factory-post-seal-recorded" data-governs={String(recordedGoverns)}>
          Recorded by {ps.recorded.version} (leakage_post_seal): <b>{rec}</b>
          {recordedGoverns ? ' · governed the export' : ' · shown as recorded; did not decide the export'}
        </span>
        <br />
        {ps.v2 ? (
          <span data-testid="factory-post-seal-v2" data-governs="true">
            {ps.v2.rule_version} ({ps.v2.schema}):{' '}
            <b>
              {ps.v2.status} · ok:{String(ps.v2.ok)}
            </b>{' '}
            · governance coverage {ps.v2.governance_coverage} · governed the export
          </span>
        ) : (
          <span data-testid="factory-post-seal-v2" data-governs="false">
            LEAK-VERDICT-V2: no verdict in this bundle
          </span>
        )}
        <br />
        <span className="dim">{ps.statement}</span>
      </span>
    </div>
  )
}
