import { useQueryClient } from '@tanstack/react-query'
import { memo, useCallback, useEffect, useMemo, useRef, useState, type ComponentProps } from 'react'
import type { Envelope, Meta, Schemas } from './api/client'
import { useCases, useEpisodes, useHealth, useKubernetes, useMeta, useRecord, useTopology, useTruth } from './api/hooks'
import { activeWindow, AppProvider, type AppCtx } from './app/context'
import type { Cadence } from './components/Cadence'
import Chronostrip, { type PhaseBand } from './components/Chronostrip'
import CommandPalette from './components/CommandPalette'
import { Failure, Loading } from './components/DataState'
import Inspector from './components/Inspector'
import { ContextBar, PERSPECTIVES, Rail, SignIn } from './components/Shell'
import { setMission, useMission, type Perspective, type Rate } from './state/mission'
import AIObsView from './views/AIObsView'
import CatalogView from './views/CatalogView'
import BrainView from './views/BrainView'
import LiveView from './views/LiveView'
import EvaluatorView from './views/EvaluatorView'
import ReplayView from './views/ReplayView'
import WorldView from './views/WorldView'

export default function App() {
  const qc = useQueryClient()
  const meta = useMeta()
  const reset = useCallback(() => {
    qc.clear()
    void meta.refetch()
  }, [qc, meta])
  if (meta.isLoading) return <Splash />
  if (meta.error || !meta.data) return <Splash error={meta.error ?? new Error('no meta')} />
  if (meta.data.server_kind === 'EVALUATOR' && !meta.data.authenticated) return <SignIn meta={meta.data} onSignedIn={reset} />
  return <Mission meta={meta.data} onSignOut={reset} />
}

function Splash({ error }: { error?: unknown }) {
  return (
    <div className="splash">
      <span className="wordmark">ODYS</span>
      {error ? <Failure error={error} /> : <Loading label="Connecting" />}
    </div>
  )
}

const VIEWS: Record<Perspective, () => React.JSX.Element> = {
  world: WorldView,
  brain: BrainView,
  aiobs: AIObsView,
  evaluator: EvaluatorView,
  replay: ReplayView,
  catalog: CatalogView,
  live: LiveView,
}
// perspectives that are not about one episode at a cursor: no inspector, no timeline
const EPISODE_FREE: Perspective[] = ['replay', 'catalog', 'live']

function Mission({ meta, onSignOut }: { meta: Meta; onSignOut: () => void }) {
  const evaluator = meta.server_kind === 'EVALUATOR' && meta.authenticated && meta.role === 'evaluator'
  const scope = `${meta.server_kind}:${meta.bundle_id}`
  // The root never subscribes to the cursor: scrubbing re-renders only the
  // components that read it (G4.3).
  const view = useMission((m) => m.view)
  const selected = useMission((m) => m.episode)
  const hasSel = useMission((m) => m.selection !== null)

  const eps = useEpisodes(scope)
  const list = useMemo(() => (eps.data && 'data' in eps.data ? eps.data.data.episodes : []), [eps.data])
  const ids = useMemo(() => list.map((e) => e.episode_id), [list])
  const cases = useCases(evaluator)
  const caseMap = useMemo(() => {
    const m = new Map<string, Schemas['CaseEpisode']>()
    if (cases.data && 'data' in cases.data) for (const c of cases.data.data.cases) for (const e of c.episodes) m.set(e.episode_id, e)
    return m
  }, [cases.data])
  // The Brain role gets no default other than the first id in sorted order.
  const fallback = evaluator ? (ids.find((id) => caseMap.get(id)?.arm === 'CONTROLLED_FAULT') ?? ids[0]) : ids[0]
  const episode = selected && ids.includes(selected) ? selected : (fallback ?? null)
  useEffect(() => {
    if (episode && episode !== selected) setMission({ episode })
  }, [episode, selected])

  // the selected episode's own window: a dual-cadence bundle lists one
  // episode at 15 s and at 5 s
  const win = (list.find((e) => e.episode_id === episode) ?? list[0])?.window
  const cadences = useMemo(() => {
    const m = new Map<string, Cadence>()
    for (const e of list)
      m.set(e.episode_id, {
        profile: e.window.profile ?? 'FACTORY_72427B7',
        step: e.window.step_s,
        preroll: e.window.metrics_from_s ?? 0,
        twin: e.twin_episode_id ?? null,
      })
    return m
  }, [list])
  const dualCadence = useMemo(() => list.some((e) => e.twin_episode_id), [list])
  const duration = win?.duration_s ?? 0
  const truth = useTruth(evaluator, episode)
  const phases = useRecord<Schemas['PhasesRecord']>(evaluator, episode, 'phases')
  const topo = useTopology(scope, episode)
  const health = useHealth(scope, episode)
  const k8s = useKubernetes(scope, episode)
  const truthData = truth.data && 'data' in truth.data ? truth.data.data : null

  const truthState = truth.data?.state ?? null
  const winDuration = win?.duration_s
  const winStep = win?.step_s
  const ctx = useMemo<AppCtx>(
    () => ({
      meta,
      scope,
      evaluator,
      episode,
      episodes: ids,
      window: winDuration !== undefined && winStep !== undefined ? { duration: winDuration, step: winStep } : null,
      truth: truthData,
      truthState,
      caseEpisode: (id) => caseMap.get(id) ?? null,
      cadence: (id) => cadences.get(id) ?? null,
      dualCadence,
    }),
    [meta, scope, evaluator, episode, ids, winDuration, winStep, truthData, truthState, caseMap, cadences, dualCadence],
  )

  // Global keyboard map (ignored while typing or on the timeline slider).
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      const t = e.target as HTMLElement
      if (t.closest('input, select, textarea, [role="slider"]') || e.metaKey || e.ctrlKey || e.altKey) return
      const p = PERSPECTIVES.find((x) => x.key === e.key)
      if (p) {
        setMission({ view: p.id })
        e.preventDefault()
      } else if (e.key === ' ' && !t.closest('button')) {
        setMission((m) => ({ playing: !m.playing }))
        e.preventDefault()
      } else if (e.key === '[' || e.key === ']') {
        const step = win?.step_s ?? 15
        setMission((m) => ({ playing: false, cursor: Math.min(duration, Math.max(0, m.cursor + (e.key === ']' ? step : -step))) }))
      } else if (e.key === '/') {
        const search = document.querySelector<HTMLInputElement>('.topology input[type="search"], .nav-tools input[type="search"]')
        if (search) {
          search.focus()
          e.preventDefault()
        }
      } else if (e.key === 'Escape') setMission({ selection: null })
      else if (e.key === 'r' || e.key === 'R') setMission({ range: null })
      else if (e.key === '{' || e.key === '}') {
        setMission((m) => {
          const cur = m.range
          const from = e.key === '{' ? m.cursor : cur && cur.from < m.cursor ? cur.from : Math.max(0, m.cursor - 60)
          const to = e.key === '}' ? m.cursor : cur && cur.to > m.cursor ? cur.to : Math.min(duration, m.cursor + 60)
          return { range: to > from ? { from, to } : null }
        })
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [duration, win?.step_s])

  const phaseData = phases.data
  const experiment = useMemo(
    () => (evaluator && truthData ? { stages: truthData.truth.lifecycle, active: activeWindow(truthData), bands: phaseBands(phaseData), windowStart: truthData.window_start } : null),
    [evaluator, truthData, phaseData],
  )

  const View = VIEWS[view]
  return (
    <AppProvider value={ctx}>
      <div className={`app ${evaluator ? 'privileged' : ''}`} data-perspective={view} data-role={evaluator ? 'evaluator' : 'brain'} data-sel={hasSel ? '1' : '0'}>
        <a className="skip" href="#main">
          Skip to content
        </a>
        <ContextBar onSignOut={onSignOut} />
        <Rail />
        <main id="main" className="main" tabIndex={0} aria-label={`${view} perspective`}>
          {eps.isLoading && view !== 'catalog' ? <Loading label="Loading episodes" /> : null}
          {eps.error ? <Failure error={eps.error} /> : null}
          {episode || view === 'catalog' || view === 'live' ? <View /> : null}
        </main>
        {EPISODE_FREE.includes(view) ? null : <Inspector />}
        <CommandPalette />
        <div className="strip-wrap">
          {win && !EPISODE_FREE.includes(view) ? (
            <Strip
              duration={duration}
              step={win.step_s}
              health={health.data && 'data' in health.data ? health.data.data : undefined}
              topology={topo.data && 'data' in topo.data ? topo.data.data : undefined}
              events={k8s.data && 'data' in k8s.data ? k8s.data.data.events : undefined}
              experiment={experiment}
              synthetic={meta.synthetic}
            />
          ) : null}
        </div>
        {meta.synthetic && view !== 'live' ? (
          <div className="synthetic-ribbon" role="note" data-testid="synthetic-banner">
            {view === 'replay'
              ? 'This server was started with a labeled synthetic interaction bundle (World, Brain, AI Observability and Evaluator perspectives): not scientific evidence. The ODYS Replay perspective does not use it; each of its panels states its own data state.'
              : 'Labeled synthetic interaction fixture — not scientific evidence. No sealed lab episode is loaded in this perspective; verified ODYS records are in ODYS Replay (5).'}
          </div>
        ) : null}
      </div>
    </AppProvider>
  )
}

// Strip owns everything that changes with the cursor at the root: the
// Chronostrip and playback. The rest of the shell does not re-render while
// scrubbing or playing.
const Strip = memo(function Strip(p: Omit<ComponentProps<typeof Chronostrip>, 'cursor' | 'onCursor' | 'playing' | 'onPlaying' | 'rate' | 'onRate' | 'range' | 'onRange' | 'domain' | 'zoomed' | 'onZoom'>) {
  const cursor = useMission((m) => m.cursor)
  const playing = useMission((m) => m.playing)
  const rate = useMission((m) => m.rate)
  const range = useMission((m) => m.range)
  const [zoomed, setZoomed] = useState(false)
  const duration = p.duration
  const domain: [number, number] = zoomed && range ? [range.from, range.to] : [0, duration]

  // Playback: advance the shared cursor in real time × rate; stop at the end.
  const raf = useRef<number | null>(null)
  useEffect(() => {
    if (!playing || duration <= 0) return
    let last = performance.now()
    const tick = (now: number) => {
      const dt = (now - last) / 1000
      last = now
      setMission((m) => {
        const t = m.cursor + dt * m.rate
        return t >= duration ? { cursor: duration, playing: false } : { cursor: t }
      })
      raf.current = requestAnimationFrame(tick)
    }
    raf.current = requestAnimationFrame(tick)
    return () => {
      if (raf.current) cancelAnimationFrame(raf.current)
    }
  }, [playing, duration])

  return (
    <Chronostrip
      {...p}
      cursor={Math.min(cursor, duration)}
      onCursor={onCursor}
      playing={playing}
      onPlaying={(pl) => setMission((m) => ({ playing: pl, cursor: pl && m.cursor >= duration ? 0 : m.cursor }))}
      rate={rate}
      onRate={onRate}
      range={range}
      onRange={onRange}
      domain={domain}
      zoomed={zoomed && range !== null}
      onZoom={setZoomed}
    />
  )
})

const onCursor = (t: number) => setMission({ cursor: t })
const onRate = (r: Rate) => setMission({ rate: r })
const onRange = (r: { from: number; to: number } | null) => setMission({ range: r })

// phaseBands turns the dataset-manifest phases into Chronostrip bands: the
// measured effect and the harness restoration, labelled as such.
function phaseBands(env: Envelope<Schemas['PhasesRecord']> | undefined): PhaseBand[] {
  if (!env || !('data' in env)) return []
  const out: PhaseBand[] = []
  for (const f of env.data.faults) {
    if (f.effect) out.push({ kind: 'effect', from: f.effect.from_s, to: f.effect.to_s, label: `Measured effect (${f.fault_id})` })
    if (f.recovery) out.push({ kind: 'restoration', from: f.recovery.from_s, to: f.recovery.to_s, label: f.recovery_label })
  }
  return out
}
