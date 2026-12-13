// Thin uPlot wrapper. Series are drawn as steps over the capture grid, gaps
// stay gaps (null never becomes zero), and the shared cursor is drawn as a
// line; clicking the plot moves the shared cursor.
import { useEffect, useLayoutEffect, useRef } from 'react'
import uPlot from 'uplot'
import 'uplot/dist/uPlot.min.css'
import { resolveColor } from '../lib/color'

export interface Series {
  label: string
  // a colour token (`var(--series-1)`) or a literal colour; canvas cannot
  // read CSS variables, so tokens are resolved before drawing
  color: string
  values: (number | null)[]
}

interface Props {
  t: number[]
  series: Series[]
  cursor: number
  onCursor?: (t: number) => void
  height?: number
  format?: (v: number) => string
  band?: [number, number] | null
  // the selected range: the x axis shows only it (G4.5)
  range?: { from: number; to: number } | null
  // the top of the y axis when every value is zero or missing
  yFloor?: number
  label: string
}

const translucent = (c: string) => (/^#[0-9a-f]{6}$/i.test(c) ? `${c}1f` : undefined)

export default function TimeSeries({ t, series, cursor, onCursor, height = 120, format, band, range, yFloor, label }: Props) {
  const host = useRef<HTMLDivElement>(null)
  const plot = useRef<uPlot | null>(null)
  const cursorRef = useRef(cursor)
  const bandRef = useRef(band)
  const onCursorRef = useRef(onCursor)
  const formatRef = useRef(format)
  const rangeRef = useRef(range)

  // The plot is built once per data set; the cursor, band, click handler and
  // formatter are read through refs, so scrubbing only redraws (G4.3).
  useEffect(() => {
    cursorRef.current = cursor
    bandRef.current = band
    onCursorRef.current = onCursor
    formatRef.current = format
    plot.current?.redraw(false, false)
  }, [cursor, band, onCursor, format])

  useLayoutEffect(() => {
    const el = host.current
    if (!el) return
    const css = getComputedStyle(document.documentElement)
    const axisStroke = css.getPropertyValue('--text-3').trim() || '#6f7b8b'
    const grid = css.getPropertyValue('--hairline').trim() || 'rgba(255,255,255,.07)'
    const font = `11px ${css.getPropertyValue('--font-mono').trim() || 'monospace'}`
    const accent = css.getPropertyValue('--accent').trim() || '#5cc8e0'
    const bandFill = resolveColor(css, 'var(--band-fill, rgba(237,230,214,0.06))')
    const opts: uPlot.Options = {
      width: Math.max(200, el.clientWidth),
      height,
      legend: { show: false },
      cursor: { drag: { x: false, y: false }, points: { show: false }, x: false, y: false },
      // y starts at zero; a flat or empty series keeps a unit-high axis
      // instead of uPlot's padded default (an all-zero ratio read 10000%)
      scales: { x: { time: false }, y: { range: (_u, _min, max) => [0, max > 0 ? max * 1.1 : (yFloor ?? 1)] } },
      axes: [
        { stroke: axisStroke, grid: { stroke: grid, width: 1 }, ticks: { show: false }, size: 22, font, values: (_u, vals) => vals.map((v) => `${Math.floor(v / 60)}:${String(Math.round(v % 60)).padStart(2, '0')}`) },
        { stroke: axisStroke, grid: { stroke: grid, width: 1 }, ticks: { show: false }, size: 52, font, values: (_u, vals) => vals.map((v) => (formatRef.current ? formatRef.current(v) : String(v))) },
      ],
      series: [
        {},
        ...series.map((s) => ({
          label: s.label,
          stroke: resolveColor(css, s.color),
          width: 1.6,
          fill: translucent(resolveColor(css, s.color)),
          paths: uPlot.paths.stepped!({ align: 1 }),
          spanGaps: false,
          points: { show: false },
        })),
      ],
      hooks: {
        draw: [
          (u) => {
            const ctx = u.ctx
            const b = bandRef.current
            if (b) {
              const x0 = u.valToPos(b[0], 'x', true)
              const x1 = u.valToPos(b[1], 'x', true)
              ctx.save()
              ctx.fillStyle = bandFill
              ctx.fillRect(x0, u.bbox.top, x1 - x0, u.bbox.height)
              ctx.restore()
            }
            const cx = u.valToPos(cursorRef.current, 'x', true)
            ctx.save()
            ctx.strokeStyle = accent
            ctx.lineWidth = 1.5 * devicePixelRatio
            ctx.beginPath()
            ctx.moveTo(cx, u.bbox.top)
            ctx.lineTo(cx, u.bbox.top + u.bbox.height)
            ctx.stroke()
            ctx.restore()
          },
        ],
      },
    }
    const data: uPlot.AlignedData = [t, ...series.map((s) => s.values)] as uPlot.AlignedData
    const u = new uPlot(opts, data, el)
    plot.current = u
    const r = rangeRef.current
    if (r) u.setScale('x', { min: r.from, max: r.to })
    const over = u.over
    const onDown = (e: MouseEvent) => {
      const r = over.getBoundingClientRect()
      const v = u.posToVal(e.clientX - r.left, 'x')
      if (Number.isFinite(v)) onCursorRef.current?.(Math.max(0, v))
    }
    over.addEventListener('mousedown', onDown)
    const ro = new ResizeObserver(([e]) => e && u.setSize({ width: Math.max(200, e.contentRect.width), height }))
    ro.observe(el)
    return () => {
      ro.disconnect()
      over.removeEventListener('mousedown', onDown)
      u.destroy()
      plot.current = null
    }
  }, [t, series, height, yFloor])

  // the range zooms the x axis without rebuilding the plot
  const rFrom = range?.from
  const rTo = range?.to
  useEffect(() => {
    rangeRef.current = rFrom !== undefined && rTo !== undefined ? { from: rFrom, to: rTo } : null
    const u = plot.current
    if (!u) return
    if (rFrom !== undefined && rTo !== undefined) u.setScale('x', { min: rFrom, max: rTo })
    else if (t.length) u.setScale('x', { min: t[0]!, max: t[t.length - 1]! })
  }, [rFrom, rTo, t])

  return <div ref={host} className="ts-chart" role="img" aria-label={label} data-chart="timeseries" />
}
