// Chronostrip: the synchronized timeline shared by all four perspectives.
// Every lane is drawn from served data; the cursor is the single source of
// "now" for every view. Values are step functions over the capture grid —
// playback never interpolates between samples.
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent as RKE, type PointerEvent as RPE } from 'react'
import type { Schemas } from '../api/client'
import { clock, tplus } from '../lib/format'
import { RATES, type Rate } from '../state/mission'
import { IconPause, IconPlay } from './Icons'

export interface Marker {
  t: number
  label: string
  kind: 'stage' | 'k8s'
  onSelect?: () => void
}

interface Props {
  duration: number
  step: number
  cursor: number
  onCursor: (t: number) => void
  playing: boolean
  onPlaying: (p: boolean) => void
  rate: Rate
  onRate: (r: Rate) => void
  health?: Schemas['Health'] | undefined
  topology?: Schemas['Topology'] | undefined
  events?: Schemas['KubernetesEvent'][] | undefined
  experiment?: { stages: Schemas['Stage'][]; active: [number, number] | null; bands?: PhaseBand[]; windowStart?: string | null } | null
  synthetic: boolean
  // G4.5: the selected range, how to change it, and the visible domain
  range?: { from: number; to: number } | null
  onRange?: (r: { from: number; to: number } | null) => void
  domain?: [number, number]
  zoomed?: boolean
  onZoom?: (z: boolean) => void
}

// PhaseBand is a measured phase from the dataset manifest (evaluator only).
export interface PhaseBand {
  kind: 'effect' | 'restoration'
  from: number
  to: number
  label: string
}

// absolute renders window start + t (evaluator only; UTC, millisecond).
function absolute(windowStart: string, t: number): string {
  const ms = Date.parse(windowStart)
  if (Number.isNaN(ms)) return ''
  return new Date(ms + Math.round(t * 1000)).toISOString().replace('T', ' ').replace('Z', ' UTC')
}

const GUTTER = 108
const PAD_R = 18
const LANE = 22

export default function Chronostrip(p: Props) {
  const ref = useRef<HTMLDivElement>(null)
  const [w, setW] = useState(900)
  const dragging = useRef(false)

  useLayoutEffect(() => {
    const el = ref.current
    if (!el) return
    const ro = new ResizeObserver(([e]) => e && setW(Math.max(320, e.contentRect.width)))
    ro.observe(el)
    return () => ro.disconnect()
  }, [])

  const plotW = Math.max(100, w - GUTTER - PAD_R)
  const [d0, d1] = p.domain ?? [0, p.duration]
  const x = (t: number) => GUTTER + ((t - d0) / (d1 - d0)) * plotW
  const tAt = (px: number) => Math.min(p.duration, Math.max(0, d0 + ((px - GUTTER) / plotW) * (d1 - d0)))

  const lanes = useMemo(() => {
    const hs = p.health
    const out: { ingress: (number | null)[]; maxErr: (number | null)[]; spans: number[]; errSpans: number[] } = { ingress: [], maxErr: [], spans: [], errSpans: [] }
    if (hs) {
      const fronts = hs.services.filter((s) => s.service === 'svc-000')
      const src = fronts.length ? fronts : hs.services
      for (let i = 0; i < hs.t_s.length; i++) {
        let sum: number | null = null
        for (const s of src) {
          const v = s.rps[i]
          if (v !== null && v !== undefined) sum = (sum ?? 0) + v
        }
        out.ingress.push(sum)
        let m: number | null = null
        for (const s of hs.services) {
          const v = s.error_ratio[i]
          if (v !== null && v !== undefined) m = Math.max(m ?? 0, v)
        }
        out.maxErr.push(m)
      }
    }
    if (p.topology) {
      for (let b = 0; b < p.topology.bins; b++) {
        let s = 0
        let e = 0
        for (const ed of p.topology.edges) {
          s += ed.bin_spans[b] ?? 0
          e += ed.bin_errors[b] ?? 0
        }
        out.spans.push(s)
        out.errSpans.push(e)
      }
    }
    return out
  }, [p.health, p.topology])

  const laneNames = ['Ingress rps', 'Peak error', 'Span errors', 'K8s events', ...(p.experiment ? ['Experiment'] : [])]
  const H = 22 + laneNames.length * (LANE + 6) + 20
  const top = (i: number) => 18 + i * (LANE + 6)

  const maxIngress = Math.max(1, ...lanes.ingress.map((v) => v ?? 0))
  const ingressPath = useMemo(() => {
    let d = ''
    let open = false
    lanes.ingress.forEach((v, i) => {
      const t = i * p.step
      if (v === null) {
        open = false
        return
      }
      const yy = top(0) + LANE - (v / maxIngress) * (LANE - 2)
      d += `${open ? 'L' : 'M'}${x(t).toFixed(1)},${yy.toFixed(1)} `
      open = true
    })
    return d
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [lanes.ingress, maxIngress, plotW, p.step, p.duration, d0, d1])

  const scrub = (e: RPE<SVGSVGElement>) => {
    const r = (e.currentTarget as SVGSVGElement).getBoundingClientRect()
    p.onCursor(tAt(e.clientX - r.left))
  }
  const rangeDrag = useRef<number | null>(null)
  const setRange = (a: number, b: number) => p.onRange?.(b - a >= p.step / 2 ? { from: Math.min(a, b), to: Math.max(a, b) } : null)
  const onKey = (e: RKE<SVGSVGElement>) => {
    // range: { and } set its start and end at the cursor, R clears it, Z zooms the strip to it
    if (e.key === '{' || e.key === '}' || e.key === 'r' || e.key === 'R' || e.key === 'z' || e.key === 'Z') {
      e.preventDefault()
      const cur = p.range
      if (e.key === '{') setRange(p.cursor, cur && cur.to > p.cursor ? cur.to : Math.min(p.duration, p.cursor + 60))
      else if (e.key === '}') setRange(cur && cur.from < p.cursor ? cur.from : Math.max(0, p.cursor - 60), p.cursor)
      else if (e.key === 'r' || e.key === 'R') p.onRange?.(null)
      else if (p.range) p.onZoom?.(!p.zoomed)
      return
    }
    const big = e.shiftKey ? 60 : p.step
    let t = p.cursor
    if (e.key === 'ArrowRight') t += big
    else if (e.key === 'ArrowLeft') t -= big
    else if (e.key === 'Home') t = 0
    else if (e.key === 'End') t = p.duration
    else if (e.key === 'PageUp') t += 60
    else if (e.key === 'PageDown') t -= 60
    else return
    e.preventDefault()
    p.onCursor(Math.min(p.duration, Math.max(0, t)))
  }

  const ticks: number[] = []
  const every = d1 - d0 > 240 ? 60 : 15
  for (let t = Math.ceil(d0 / every) * every; t <= d1 + 1e-9; t += every) ticks.push(t)
  const errColor = (v: number | null) =>
    v === null ? 'var(--surface-3)' : v >= 0.05 ? 'var(--critical)' : v >= 0.01 ? 'var(--degraded)' : 'var(--ok-dim)'
  const maxErrSpans = Math.max(1, ...lanes.errSpans)

  // Everything but the cursor mark is drawn once per data set and width:
  // a cursor step re-renders one <g> (G4.3).
  const seek = useRef({ onCursor: p.onCursor, onPlaying: p.onPlaying })
  useEffect(() => {
    seek.current = { onCursor: p.onCursor, onPlaying: p.onPlaying }
  })
  const layer = useMemo(
    () => (
      <>
            {laneNames.map((n, i) => (
              <g key={n}>
                <rect x={GUTTER} y={top(i)} width={plotW} height={LANE} className="lane-bg" rx={3} />
                <text x={GUTTER - 10} y={top(i) + LANE / 2 + 4} textAnchor="end" className="lane-label">
                  {n}
                </text>
              </g>
            ))}
            <defs>
              <clipPath id="strip-clip">
                <rect x={GUTTER} y={0} width={plotW} height={H} />
              </clipPath>
            </defs>
            <g clipPath="url(#strip-clip)">
            {/* ingress */}
            <path d={ingressPath} className="lane-line" />
            {/* peak error heat */}
            {lanes.maxErr.map((v, i) => (
              <rect key={i} x={x(i * p.step) + 0.5} y={top(1) + 3} width={Math.max(1, x((i + 1) * p.step) - x(i * p.step) - 1)} height={LANE - 6} rx={1.5} fill={errColor(v)} />
            ))}
            {/* span error bars */}
            {lanes.errSpans.map((v, i) =>
              v > 0 ? (
                <rect key={i} x={x(i * p.step) + 1} y={top(2) + LANE - (v / maxErrSpans) * (LANE - 3)} width={Math.max(1, x((i + 1) * p.step) - x(i * p.step) - 2)} height={(v / maxErrSpans) * (LANE - 3)} className="bar-err" />
              ) : null,
            )}
            {/* k8s events */}
            {p.events && p.events.length > 0 ? (
              p.events.map((ev, i) => (
                <line key={i} x1={x(ev.t_s)} x2={x(ev.t_s)} y1={top(3) + 4} y2={top(3) + LANE - 4} className={`tick ${ev.type === 'Warning' ? 'warn' : ''}`}>
                  <title>{`${ev.type} ${ev.reason} ${ev.object_kind}/${ev.object_name} ×${ev.count}`}</title>
                </line>
              ))
            ) : (
              <text x={GUTTER + 10} y={top(3) + LANE / 2 + 4} className="lane-empty">
                no Kubernetes events in this window
              </text>
            )}
            {/* experiment lane (evaluator only) */}
            {p.experiment ? (
              <g>
                {p.experiment.active ? (
                  <rect
                    x={x(p.experiment.active[0])}
                    y={top(4) + 3}
                    width={x(p.experiment.active[1]) - x(p.experiment.active[0])}
                    height={LANE - 6}
                    className={p.experiment.bands?.length ? 'phase-active outline' : 'phase-active'}
                    rx={3}
                  />
                ) : p.experiment.bands?.length ? null : (
                  <text x={GUTTER + 10} y={top(4) + LANE / 2 + 4} className="lane-empty">
                    healthy arm: no controlled fault
                  </text>
                )}
                {(p.experiment.bands ?? []).map((b) => (
                  <rect
                    key={`${b.kind}-${b.from}`}
                    x={x(Math.max(0, b.from))}
                    y={top(4) + (b.kind === 'effect' ? 1 : LANE / 2)}
                    width={Math.max(1, x(Math.min(p.duration, b.to)) - x(Math.max(0, b.from)))}
                    height={LANE / 2 - 1}
                    className={`phase-${b.kind}`}
                    rx={2}
                    data-band={b.kind}
                  >
                    <title>{`${b.label}: ${tplus(b.from)} – ${tplus(b.to)}`}</title>
                  </rect>
                ))}
                {p.experiment.stages.map((s) => (
                  <g
                    key={s.stage}
                    className="stage-marker"
                    transform={`translate(${x(s.t_s)},${top(4) + LANE / 2})`}
                    onPointerDown={(e) => {
                      e.stopPropagation()
                      p.onPlaying(false)
                      p.onCursor(s.t_s)
                    }}
                  >
                    <path d="M0,-6 6,0 0,6 -6,0Z" />
                    <title>{`${s.stage} @ ${tplus(s.t_s)}`}</title>
                  </g>
                ))}
              </g>
            ) : null}
            </g>
            {/* axis */}
            {ticks.map((t) => (
              <g key={t}>
                <line x1={x(t)} x2={x(t)} y1={14} y2={H - 16} className="gridline" />
                <text x={x(t)} y={H - 4} textAnchor="middle" className="axis-label">
                  {clock(t).slice(0, 5)}
                </text>
              </g>
            ))}
      </>
    ),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [lanes, w, p.duration, p.step, p.events, p.experiment, ingressPath, H, d0, d1],
  )

  return (
    <div className="chronostrip" data-testid="chronostrip">
      <div className="strip-controls">
        <button type="button" className="play" onClick={() => p.onPlaying(!p.playing)} aria-label={p.playing ? 'Pause playback' : 'Play'} data-testid="play">
          {p.playing ? <IconPause /> : <IconPlay />}
        </button>
        <div className="rates" role="radiogroup" aria-label="Playback rate">
          {RATES.map((r) => (
            <button key={r} type="button" role="radio" aria-checked={p.rate === r} className={p.rate === r ? 'on' : ''} onClick={() => p.onRate(r)}>
              {r}×
            </button>
          ))}
        </div>
        <div className="strip-time" aria-live="off" data-testid="cursor-time">
          <span className="mono big">{tplus(p.cursor)}</span>
          <span className="mono dim"> / {clock(p.duration)}</span>
          {p.experiment?.windowStart ? (
            <span className="mono dim abs-time" data-testid="cursor-abs" title="Absolute time (evaluator only)">
              {' '}
              · {absolute(p.experiment.windowStart, p.cursor)}
            </span>
          ) : null}
        </div>
        {p.range ? (
          <div className="strip-range" role="group" aria-label="Selected range" data-testid="strip-range">
            <span className="mono">
              range {tplus(p.range.from)} – {tplus(p.range.to)}
            </span>
            <button type="button" className="chip" aria-pressed={Boolean(p.zoomed)} onClick={() => p.onZoom?.(!p.zoomed)}>
              {p.zoomed ? 'Show whole window' : 'Zoom strip to range'}
            </button>
            <button type="button" className="icon-btn" aria-label="Clear range" onClick={() => p.onRange?.(null)}>
              ×
            </button>
          </div>
        ) : (
          <div className="strip-note">step {p.step} s · values hold per capture step · shift-drag or {'{ }'} selects a range{p.synthetic ? ' · synthetic fixture' : ''}</div>
        )}
      </div>
      <div ref={ref} className="strip-plot">
        <svg
          width={w}
          height={H}
          role="slider"
          tabIndex={0}
          aria-label="Timeline cursor"
          aria-valuemin={0}
          aria-valuemax={p.duration}
          aria-valuenow={Math.round(p.cursor * 10) / 10}
          aria-valuetext={tplus(p.cursor)}
          onKeyDown={onKey}
          onPointerDown={(e) => {
            dragging.current = true
            ;(e.currentTarget as Element).setPointerCapture(e.pointerId)
            p.onPlaying(false)
            if (e.shiftKey && p.onRange) {
              // shift-drag selects a range instead of moving the cursor
              const r = (e.currentTarget as SVGSVGElement).getBoundingClientRect()
              rangeDrag.current = tAt(e.clientX - r.left)
              return
            }
            rangeDrag.current = null
            scrub(e)
          }}
          onPointerMove={(e) => {
            if (!dragging.current) return
            if (rangeDrag.current !== null) {
              const r = (e.currentTarget as SVGSVGElement).getBoundingClientRect()
              setRange(rangeDrag.current, tAt(e.clientX - r.left))
            } else scrub(e)
          }}
          onPointerUp={() => {
            dragging.current = false
            rangeDrag.current = null
          }}
          onPointerCancel={() => (dragging.current = false)}
          data-testid="chronostrip-svg"
        >
          {layer}
          {p.range ? (
            <g className="range-band" data-testid="range-band" clipPath="url(#strip-clip)">
              <rect x={x(p.range.from)} y={12} width={Math.max(1, x(p.range.to) - x(p.range.from))} height={H - 28} rx={3} />
            </g>
          ) : null}
        </svg>
        {/* the cursor is its own layer, moved by a CSS transform: a cursor
            step repaints neither the static lanes nor the page */}
        <svg className="cursor" aria-hidden="true" width={14} height={H} style={{ transform: `translateX(${x(p.cursor) - 7}px)` }}>
          <line x1={7} x2={7} y1={8} y2={H - 16} />
          <path d="M1,2 13,2 7,10Z" />
        </svg>
      </div>
    </div>
  )
}
