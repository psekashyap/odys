// Provenance chips: one vocabulary, one look, in every perspective.
//
//   LIVE DATA  the server states data_state LIVE for the data on screen. No
//              server path emits it today; the chip exists so prospective
//              live data is labelled the same way. It is never derived here
//              and never shown for replayed data.
//   REPLAY     a sealed record replayed after sealing (not live).
//   SYNTHETIC  labelled synthetic test data.
//   TEST       the offline demo build (VITE_ODYS_DEMO_AUTHORITY=TEST) over a
//              TEST-authority sealed export: build-time only, never server data.
//   QUALIFIED  scientific qualification under the adopted QUALIFY protocol.
//              Its only source is the static product catalogue, whose count
//              is 0: the chip says NOT QUALIFIED.
//
// A chip states what the served data (or the build) says; it never upgrades
// a state.
import catalog from '../data/fault-catalog.json'

export type Provenance = 'LIVE_DATA' | 'REPLAY' | 'SYNTHETIC' | 'TEST' | 'QUALIFIED' | 'NOT_QUALIFIED'

const TEXT: Record<Provenance, string> = {
  LIVE_DATA: 'LIVE DATA',
  REPLAY: 'REPLAY · NOT LIVE',
  SYNTHETIC: 'SYNTHETIC TEST DATA',
  TEST: 'TEST AUTHORITY · NOT LIVE',
  QUALIFIED: 'QUALIFIED',
  NOT_QUALIFIED: 'NOT QUALIFIED',
}

const HELP: Record<Provenance, string> = {
  LIVE_DATA: 'The server states data_state LIVE for this data.',
  REPLAY: 'Sealed records replayed after sealing. Nothing here is live.',
  SYNTHETIC: 'Labelled synthetic interaction fixture: not scientific evidence.',
  TEST: 'Offline demonstration: a sealed export approved with a disposable TEST-authority key, replayed after sealing. Nothing here is live, production-released or remediating.',
  QUALIFIED: 'Admitted under the adopted QUALIFY protocol.',
  NOT_QUALIFIED: `Scientifically qualified datasets: ${catalog.qualified_total}. The QUALIFY machinery exists; the science policy is PROPOSED and the healthy-control protocol is not implemented (static product catalogue).`,
}

export function ProvChip({ kind, title, testId, label }: { kind: Provenance; title?: string; testId?: string; label?: string }) {
  return (
    <span className={`prov-chip prov-${kind.toLowerCase()}`} data-provenance={kind} data-testid={testId} title={title ?? HELP[kind]}>
      {kind === 'LIVE_DATA' ? <span className="prov-pulse" aria-hidden /> : null}
      {label ?? TEXT[kind]}
    </span>
  )
}

/** The provenance of served data from its envelope state: LIVE only when the
 * server says LIVE, REPLAY for REPLAY or SHADOW over replayed input,
 * SYNTHETIC for synthetic data; anything else has no provenance chip. */
export function provenanceOf(state: string | undefined | null): Provenance | null {
  // The one place a served LIVE state is read (the lint rule reserves the
  // literal): v1 servers never emit it, so this chip cannot appear today; a
  // replayed record is REPLAY whatever else it says.
  // eslint-disable-next-line no-restricted-syntax
  if (state === 'LIVE') return 'LIVE_DATA'
  if (state === 'REPLAY') return 'REPLAY'
  if (state === 'SYNTHETIC') return 'SYNTHETIC'
  return null
}

/** Scientific qualification of what is on screen: NOT_QUALIFIED while the
 * catalogue counts no qualified dataset at all. With a non-zero count the
 * catalogue still does not say which episode is qualified, so no chip is
 * shown (null): QUALIFIED is never inferred. */
export const QUALIFIED_TOTAL: number = catalog.qualified_total
export const qualification = (): Provenance | null => (QUALIFIED_TOTAL === 0 ? 'NOT_QUALIFIED' : null)
