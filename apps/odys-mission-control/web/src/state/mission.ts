// MissionContext: the one shared context of all four perspectives. It lives
// in the URL (so a link reproduces the exact view) and in a tiny external
// store read through useSyncExternalStore.
import { useSyncExternalStore } from 'react'

export type Perspective = 'world' | 'brain' | 'aiobs' | 'evaluator' | 'replay' | 'catalog' | 'live'
export type SelectionKind = 'service' | 'edge' | 'trace' | 'log' | 'check'
export type Selection = { kind: SelectionKind; id: string } | null
export const RATES = [1, 4, 16, 64] as const
export type Rate = (typeof RATES)[number]

export interface Mission {
  view: Perspective
  episode: string | null
  cursor: number
  range: { from: number; to: number } | null
  playing: boolean
  rate: Rate
  selection: Selection
  declared: boolean
  incident: string | null
  modelVersion: string | null
  // the live episode (?live=ep-…, printed by `odys ui up` while an episode runs): the Live perspective shows it
  live: string | null
}

const VIEWS: Perspective[] = ['world', 'brain', 'aiobs', 'evaluator', 'replay', 'catalog', 'live']
const SEL: SelectionKind[] = ['service', 'edge', 'trace', 'log', 'check']
const EP = /^ep-[0-9a-f]{20}$/
const SAFE_ID = /^[A-Za-z0-9._:>-]{1,160}$/
const RANGE = /^(\d{1,6}(?:\.\d)?)-(\d{1,6}(?:\.\d)?)$/

// parseRange reads r=<from>-<to> (seconds, one decimal); an empty or
// inverted range is no range.
export function parseRange(v: string | null): { from: number; to: number } | null {
  const m = v ? RANGE.exec(v) : null
  if (!m) return null
  const from = Number(m[1])
  const to = Number(m[2])
  return to > from ? { from, to } : null
}

export function fromURL(search: string): Mission {
  const q = new URLSearchParams(search)
  const view = q.get('view') as Perspective
  const ep = q.get('ep')
  const t = Number(q.get('t'))
  const rate = Number(q.get('rate')) as Rate
  const sel = q.get('sel')
  let selection: Selection = null
  if (sel) {
    const [kind, ...rest] = sel.split(':')
    const id = rest.join(':')
    if (SEL.includes(kind as SelectionKind) && SAFE_ID.test(id)) selection = { kind: kind as SelectionKind, id }
  }
  return {
    view: VIEWS.includes(view) ? view : 'world',
    episode: ep && EP.test(ep) ? ep : null,
    cursor: Number.isFinite(t) && t >= 0 && t < 1e6 ? t : 0,
    range: parseRange(q.get('r')),
    playing: false,
    rate: (RATES as readonly number[]).includes(rate) ? rate : 4,
    selection,
    declared: q.get('declared') === '1',
    incident: null,
    modelVersion: null,
    live: q.get('live') && EP.test(q.get('live') ?? '') ? q.get('live') : null,
  }
}

export function toURL(m: Mission): string {
  const q = new URLSearchParams()
  q.set('view', m.view)
  if (m.episode) q.set('ep', m.episode)
  q.set('t', String(Math.round(m.cursor * 10) / 10))
  if (m.rate !== 4) q.set('rate', String(m.rate))
  if (m.range) q.set('r', `${Math.round(m.range.from * 10) / 10}-${Math.round(m.range.to * 10) / 10}`)
  if (m.selection) q.set('sel', `${m.selection.kind}:${m.selection.id}`)
  if (m.declared) q.set('declared', '1')
  if (m.live) q.set('live', m.live)
  return `?${q.toString()}`
}

type Listener = () => void

export function createMissionStore(initial: Mission) {
  let state = initial
  const listeners = new Set<Listener>()
  let urlTimer: ReturnType<typeof setTimeout> | null = null
  const syncURL = () => {
    if (typeof window === 'undefined') return
    if (urlTimer) clearTimeout(urlTimer)
    urlTimer = setTimeout(() => window.history.replaceState(null, '', toURL(state)), state.playing ? 500 : 60)
  }
  return {
    get: () => state,
    subscribe(l: Listener) {
      listeners.add(l)
      return () => listeners.delete(l)
    },
    set(patch: Partial<Mission> | ((m: Mission) => Partial<Mission>)) {
      const p = typeof patch === 'function' ? patch(state) : patch
      const next = { ...state, ...p }
      if (Object.keys(p).every((k) => Object.is(state[k as keyof Mission], next[k as keyof Mission]))) return
      state = next
      listeners.forEach((l) => l())
      syncURL()
    },
  }
}

export type MissionStore = ReturnType<typeof createMissionStore>

export const mission = createMissionStore(fromURL(typeof window === 'undefined' ? '' : window.location.search))

export function useMission<T>(select: (m: Mission) => T, store: MissionStore = mission): T {
  return useSyncExternalStore(store.subscribe, () => select(store.get()), () => select(store.get()))
}

export const setMission = (patch: Partial<Mission> | ((m: Mission) => Partial<Mission>)) => mission.set(patch)

// logID identifies a log record in a selection and a deep link: its time,
// service and span (or event when it has no span).
export const logID = (r: { t_s: number; service: string; span_id?: string; event: string }) => `${r.t_s.toFixed(6)}:${r.service}:${r.span_id ?? r.event}`

export function parseLogID(id: string): { t: number; service: string; key: string } | null {
  const [t, service, key] = id.split(':')
  if (!t || !service || !key || !Number.isFinite(Number(t))) return null
  return { t: Number(t), service, key }
}
