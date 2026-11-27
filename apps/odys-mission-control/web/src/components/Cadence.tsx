import { useApp } from '../app/context'
import { setMission } from '../state/mission'

// Dual-cadence (SI3 decision 3): every Brain-plane panel says which
// projection it renders. A dual-cadence Factory bundle lists the same
// episode twice: its 72427b7 projection (FACTORY_72427B7, 15 s) and its
// BRAIN_5S projection (5 s, with a metric pre-roll); window.profile tells
// them apart. A single-cadence bundle shows only its step.

export interface Cadence {
  profile: string
  step: number
  preroll: number
  twin: string | null
}

// The cadence is named plainly by its capture step; the projection identity
// (BRAIN_5S, or the Factory release projection FACTORY_72427B7) is kept in
// the tooltip (cadenceTitle), never in the label.
export function cadenceLabel(c: Cadence | null): string {
  if (!c) return ''
  return `${c.step} s cadence`
}

export function cadenceTitle(c: Cadence | null): string {
  if (!c) return ''
  return c.profile === 'BRAIN_5S'
    ? `5 s cadence: the BRAIN_5S projection (5 s capture step${c.preroll < 0 ? `, ${-c.preroll} s metric pre-roll before the window` : ''})`
    : `${c.step} s cadence: the ${c.profile} projection (the Factory release's ${c.step} s capture step)`
}

/** The cadence of the selected episode, labelled for a panel header. */
export function CadenceTag({ what }: { what?: string }) {
  const { episode, cadence, dualCadence } = useApp()
  const c = episode ? cadence(episode) : null
  // a single-cadence bundle renders exactly as before (its step is in the
  // inspector and the timeline)
  if (!c || !dualCadence) return null
  return (
    <span
      className={`cadence-tag ${c.profile === 'BRAIN_5S' ? 'c5' : 'c15'}`}
      data-testid="cadence-tag"
      data-cadence={c.profile}
      title={cadenceTitle(c)}
    >
      {what ? `${what} · ` : ''}
      {cadenceLabel(c)}
    </span>
  )
}

/** Switches to the same episode at its other cadence (dual-cadence bundles only). */
export function CadenceSwitch() {
  const { episode, cadence } = useApp()
  const c = episode ? cadence(episode) : null
  if (!c?.twin) return null
  const other = cadence(c.twin)
  return (
    <button
      type="button"
      className="btn ghost small"
      data-testid="cadence-switch"
      onClick={() => setMission({ episode: c.twin, selection: null, cursor: 0, playing: false })}
      title={`The same Factory episode at its other cadence. ${cadenceTitle(other)}`}
    >
      show {other ? cadenceLabel(other) : 'other cadence'}
    </button>
  )
}
