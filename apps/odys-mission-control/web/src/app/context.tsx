import { createContext, useContext, type ReactNode } from 'react'
import type { DataStateName, Meta, Schemas } from '../api/client'
import type { Cadence } from '../components/Cadence'

export interface AppCtx {
  meta: Meta
  // cache scope: server kind + bundle; brain and evaluator data never share cache keys
  scope: string
  evaluator: boolean
  episode: string | null
  episodes: string[]
  window: { duration: number; step: number } | null
  truth: Schemas['TruthView'] | null
  truthState: DataStateName | null
  caseEpisode: (id: string) => Schemas['CaseEpisode'] | null
  // the Brain-plane projection of an episode: profile, step, pre-roll and,
  // in a dual-cadence bundle, the same episode at its other cadence
  cadence: (id: string) => Cadence | null
  dualCadence: boolean
}

const Ctx = createContext<AppCtx | null>(null)

export function AppProvider({ value, children }: { value: AppCtx; children: ReactNode }) {
  return <Ctx.Provider value={value}>{children}</Ctx.Provider>
}

export function useApp(): AppCtx {
  const v = useContext(Ctx)
  if (!v) throw new Error('useApp outside AppProvider')
  return v
}

export function activeWindow(truth: Schemas['TruthView'] | null): [number, number] | null {
  const ex = truth?.truth.experiment
  if (!ex) return null
  const stages = truth.truth.lifecycle
  const start = stages.find((s) => s.stage === 'FAULT_INJECTION_START')?.t_s ?? ex.offset_s
  const end = stages.find((s) => s.stage === 'HARNESS_RECOVERY_COMPLETE')?.t_s ?? ex.offset_s + ex.ttl_s
  return [start, end]
}

export function faultActiveAt(truth: Schemas['TruthView'] | null, t: number): boolean {
  const ex = truth?.truth.experiment
  if (!ex) return false
  const stages = truth.truth.lifecycle
  const start = stages.find((s) => s.stage === 'FAULT_INJECTION_START')?.t_s ?? ex.offset_s
  const removed = stages.find((s) => s.stage === 'FAULT_OBSERVATION_WINDOW_COMPLETE')?.t_s ?? ex.offset_s + ex.ttl_s
  return t >= start && t <= removed
}
