// RecordNavigator: every log record (or span) of an episode in one
// virtualized list, loaded page by page in both directions from an anchor
// instant (G4.5). Pages come from the chunked plane's time cursor: the
// anchored page starts at at_s, earlier pages follow prev_cursor with
// order=desc, later ones next_cursor. Only visible rows are mounted, and
// rows prepended above the viewport keep the view where it was.
import { keepPreviousData, useInfiniteQuery } from '@tanstack/react-query'
import { useVirtualizer } from '@tanstack/react-virtual'
import { memo, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from 'react'
import { getEnvelope, type Envelope, type Schemas } from '../api/client'
import { tplus } from '../lib/format'
import { useMission } from '../state/mission'

export type Plane = 'logs' | 'spans'
type Rec<P extends Plane> = P extends 'logs' ? Schemas['LogRecord'] : Schemas['Span']
export interface Column<P extends Plane> {
  head: string
  cell: (r: Rec<P>) => ReactNode
  className?: string
}

interface PageParam {
  dir: 'asc' | 'desc'
  cursor: string | null
}

interface PageOut {
  dir: 'asc' | 'desc'
  env: Envelope<Schemas['LogPage'] | Schemas['SpanPage']>
}

interface Props<P extends Plane> {
  plane: P
  scope: string
  episode: string
  anchor: number
  range: { from: number; to: number } | null
  filter: string
  // columns, rowClass, onPick and keyOf must be stable (module constants):
  // rows are memoized on them, and the cursor mark is an overlay, so
  // scrubbing re-renders no row (G4.3 budget, G4 closure)
  columns: Column<P>[]
  rowClass?: (r: Rec<P>) => string
  onPick?: (r: Rec<P>) => void
  selectedKey?: string | null
  keyOf: (r: Rec<P>) => string
  label: string
  height?: number
  onTotal?: (n: number) => void
}

const ROW = 26
const PAGE = 400

const recordsOf = (env: PageOut['env']): unknown[] =>
  'data' in env ? (('records' in env.data ? env.data.records : (env.data as Schemas['SpanPage']).spans) as unknown[]) : []

function RecordNavigator<P extends Plane>(p: Props<P>) {
  const base = `/api/v1/brain/episodes/${p.episode}/${p.plane}?limit=${PAGE}${p.range ? `&from_s=${p.range.from.toFixed(3)}&to_s=${p.range.to.toFixed(3)}` : ''}${p.filter}`
  const q = useInfiniteQuery<PageOut, Error, { pages: PageOut[] }, (string | number)[], PageParam>({
    queryKey: [p.scope, 'navigator', base, p.anchor],
    initialPageParam: { dir: 'asc', cursor: null },
    queryFn: async ({ pageParam, signal }): Promise<PageOut> => {
      const at = pageParam.cursor === null ? `&at_s=${p.anchor.toFixed(3)}` : `&cursor=${pageParam.cursor}`
      const env = await getEnvelope<Schemas['LogPage'] | Schemas['SpanPage']>(`${base}${pageParam.dir === 'desc' ? '&order=desc' : ''}${at}`, signal)
      return { dir: pageParam.dir, env }
    },
    getNextPageParam: (last): PageParam | undefined =>
      'data' in last.env && last.dir === 'asc' && last.env.data.next_cursor ? { dir: 'asc', cursor: last.env.data.next_cursor } : undefined,
    getPreviousPageParam: (first): PageParam | undefined => {
      if (!('data' in first.env)) return undefined
      const c = first.dir === 'asc' ? first.env.data.prev_cursor : first.env.data.next_cursor
      return c ? { dir: 'desc', cursor: c } : undefined
    },
    placeholderData: keepPreviousData,
    staleTime: Infinity,
    gcTime: 5 * 60_000,
    retry: false,
  })

  const pages = q.data?.pages
  const rows = useMemo(() => {
    const out: Rec<P>[] = []
    for (const pg of pages ?? []) {
      const recs = recordsOf(pg.env) as Rec<P>[]
      out.push(...(pg.dir === 'desc' ? [...recs].reverse() : recs))
    }
    return out
  }, [pages])
  // rows above the anchored page: prepending them shifts the view by as much
  const before = useMemo(() => (pages ?? []).filter((pg) => pg.dir === 'desc').reduce((n, pg) => n + recordsOf(pg.env).length, 0), [pages])
  const total = pages?.[0] && 'data' in pages[0].env ? pages[0].env.data.total : 0
  const onTotal = p.onTotal
  useEffect(() => onTotal?.(total), [total, onTotal])

  const scroller = useRef<HTMLDivElement>(null)
  // TanStack Virtual returns non-memoizable functions; this component is intentionally not compiled.
  // eslint-disable-next-line react-hooks/incompatible-library
  const v = useVirtualizer({ count: rows.length, getScrollElement: () => scroller.current, estimateSize: () => ROW, overscan: 16 })

  // keep the view anchored when earlier rows are prepended. A new list
  // (filter, range or anchor) is placed once its own first page is in,
  // never on the previous list's placeholder rows; the first rows loaded
  // above the anchor leave three of them in view as context.
  const prevBefore = useRef(0)
  const context = useRef(false)
  const [placed, setPlaced] = useState<string | null>(null)
  const placeholder = q.isPlaceholderData
  useLayoutEffect(() => {
    const el = scroller.current
    if (!el || placeholder) return
    const key = `${base}@${p.anchor}`
    if (placed !== key) {
      if (!rows.length) return
      prevBefore.current = before
      context.current = before > 0
      el.scrollTop = Math.max(0, before * ROW - ROW * 3)
      setPlaced(key)
      return
    }
    const added = before - prevBefore.current
    prevBefore.current = before
    if (added > 0) {
      el.scrollTop += added * ROW - (context.current ? 0 : ROW * 3)
      context.current = true
    }
  }, [before, rows.length, base, p.anchor, placed, placeholder])

  // load more when the visible window nears either end
  const items = v.getVirtualItems()
  const firstIdx = items[0]?.index ?? 0
  const lastIdx = items[items.length - 1]?.index ?? 0
  const { hasPreviousPage, hasNextPage, isFetchingPreviousPage, isFetchingNextPage, fetchPreviousPage, fetchNextPage } = q
  useEffect(() => {
    if (!rows.length) {
      // an anchored page can be empty (the anchor is past the range's last
      // match, or a filter matched nothing in one scan): keep loading the
      // way records remain
      if (hasPreviousPage && !isFetchingPreviousPage) void fetchPreviousPage()
      else if (hasNextPage && !isFetchingNextPage) void fetchNextPage()
      return
    }
    if (firstIdx < 40 && hasPreviousPage && !isFetchingPreviousPage) void fetchPreviousPage()
    if (lastIdx > rows.length - 40 && hasNextPage && !isFetchingNextPage) void fetchNextPage()
  }, [firstIdx, lastIdx, rows.length, hasPreviousPage, hasNextPage, isFetchingPreviousPage, isFetchingNextPage, fetchPreviousPage, fetchNextPage])

  // a selected record (a click, or a deep link) is scrolled into view once
  // it is loaded, unless it already shows
  const revealed = useRef<string | null>(null)
  const selectedKey = p.selectedKey
  const keyOf = p.keyOf
  useEffect(() => {
    const el = scroller.current
    if (!el || !selectedKey || revealed.current === selectedKey) return
    const idx = rows.findIndex((r) => keyOf(r) === selectedKey)
    if (idx < 0) return
    revealed.current = selectedKey
    const top = idx * ROW
    if (top < el.scrollTop || top + ROW > el.scrollTop + el.clientHeight) el.scrollTop = Math.max(0, top - el.clientHeight / 2)
  }, [rows, selectedKey, keyOf])

  const env = pages?.[0]?.env
  if (env && !('data' in env)) return <div className="empty">Records unavailable: {'reason' in env ? env.reason : env.contract}.</div>
  if (q.isLoading || (rows.length === 0 && (hasPreviousPage || hasNextPage))) return <div className="empty">Loading records…</div>
  if (rows.length === 0) return <div className="empty">No records match.</div>

  return (
    <div className="navigator" data-plane={p.plane} data-rows={rows.length} data-total={total}>
      <div className="logtable" role="table" aria-label={p.label} aria-rowcount={p.filter ? -1 : total}>
        <div role="rowgroup">
          <div className="lt-head" role="row">
            {p.columns.map((c) => (
              <span key={c.head} role="columnheader">
                {c.head}
              </span>
            ))}
          </div>
        </div>
        <div ref={scroller} className="lt-body" style={{ height: p.height ?? 360 }} tabIndex={0} role="rowgroup" aria-label={`${p.label} (scrollable)`} data-testid={`${p.plane}-scroller`}>
          <div role="presentation" style={{ height: v.getTotalSize(), position: 'relative' }}>
            <CursorBar rows={rows as (Schemas['LogRecord'] | Schemas['Span'])[]} />
            {items.map((it) => {
              const r = rows[it.index]!
              return (
                <Row
                  key={it.key}
                  r={r as Schemas['LogRecord'] & Schemas['Span']}
                  start={it.start}
                  index={it.index}
                  cls={p.rowClass?.(r) ?? ''}
                  selected={p.selectedKey === p.keyOf(r)}
                  columns={p.columns as unknown as Column<Plane>[]}
                  onPick={p.onPick as ((r: unknown) => void) | undefined}
                />
              )
            })}
          </div>
        </div>
      </div>
      <div className="nav-foot mono dim" aria-live="polite">
        {p.filter ? `${rows.length.toLocaleString()} matching loaded · ${total.toLocaleString()} in range before filters` : `${rows.length.toLocaleString()} of ${total.toLocaleString()} loaded`} · anchored at {tplus(p.anchor)}
        {isFetchingPreviousPage || isFetchingNextPage ? ' · loading…' : ''}
      </div>
    </div>
  )
}

export default memo(RecordNavigator) as typeof RecordNavigator

const tOf = (r: Schemas['LogRecord'] | Schemas['Span']) => ('t_s' in r ? r.t_s : r.start_s)

// lastAtOrBefore is the index of the last row at or before t (-1: none).
function lastAtOrBefore(rows: (Schemas['LogRecord'] | Schemas['Span'])[], t: number): number {
  let lo = 0
  let hi = rows.length - 1
  let best = -1
  while (lo <= hi) {
    const mid = (lo + hi) >> 1
    if (tOf(rows[mid]!) <= t) {
      best = mid
      lo = mid + 1
    } else hi = mid - 1
  }
  return best
}

// CursorBar marks the row at the cursor (the last loaded record at or
// before it) with one bar moved by a CSS transform. Only the bar follows
// the cursor: no row re-renders or repaints while scrubbing.
function CursorBar({ rows }: { rows: (Schemas['LogRecord'] | Schemas['Span'])[] }) {
  const idx = useMission((m) => lastAtOrBefore(rows, m.cursor))
  return idx >= 0 ? <div className="nav-cursor" aria-hidden="true" data-row={idx} style={{ transform: `translateY(${idx * ROW}px)`, height: ROW }} /> : null
}

interface RowProps {
  r: Schemas['LogRecord'] & Schemas['Span']
  index: number
  start: number
  cls: string
  selected: boolean
  columns: Column<Plane>[]
  onPick?: (r: unknown) => void
}

const Row = memo(function Row({ r, index, start, cls, selected, columns, onPick }: RowProps) {
  return (
    <div role="row" data-index={index} aria-selected={selected} className={`lt-row ${cls} ${selected ? 'selected' : ''}`} style={{ transform: `translateY(${start}px)`, height: ROW }} onClick={() => onPick?.(r)}>
      {columns.map((c) => (
        <span key={c.head} role="cell" className={c.className}>
          {c.cell(r)}
        </span>
      ))}
    </div>
  )
})
