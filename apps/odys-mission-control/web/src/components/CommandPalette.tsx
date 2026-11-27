// Command palette (G4.5): ⌘K / Ctrl+K opens a modal ARIA combobox over
// every place the operator can jump to: perspectives, episodes, services
// (fuzzy), a time ("T+04:30"), a trace by its 32-hex id, and the range and
// declared-world toggles. Everything is keyboard-reachable: arrows move,
// Enter runs, Escape closes and returns focus where it was. Commands only
// navigate; none changes data or reaches an operator action.
import { useEffect, useId, useMemo, useRef, useState } from 'react'
import { useTopology } from '../api/hooks'
import { useApp } from '../app/context'
import { tplus } from '../lib/format'
import { fuzzy, parseTime, requestFocus, TRACE_ID } from '../lib/palette'
import { mission, setMission, useMission } from '../state/mission'
import { PERSPECTIVES } from './Shell'

interface Command {
  id: string
  group: string
  label: string
  hint?: string
  run: () => void
}

const MAX = 40

export default function CommandPalette() {
  const [open, setOpen] = useState(false)
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.metaKey || e.ctrlKey) && !e.altKey && (e.key === 'k' || e.key === 'K')) {
        e.preventDefault()
        setOpen((o) => !o)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])
  return open ? <Palette onClose={() => setOpen(false)} /> : null
}

function Palette({ onClose }: { onClose: () => void }) {
  const { scope, episode, episodes, evaluator, window: win } = useApp()
  const range = useMission((m) => m.range)
  const declared = useMission((m) => m.declared)
  const topo = useTopology(scope, episode)
  const services = useMemo(() => (topo.data && 'data' in topo.data ? topo.data.data.nodes.map((n) => n.service) : []), [topo.data])
  const [q, setQ] = useState('')
  const [active, setActive] = useState(0)
  const input = useRef<HTMLInputElement>(null)
  const list = useRef<HTMLUListElement>(null)
  const back = useRef<Element | null>(null)
  const uid = useId()

  useEffect(() => {
    back.current = document.activeElement
    input.current?.focus()
    return () => {
      if (back.current instanceof HTMLElement && back.current.isConnected) back.current.focus()
    }
  }, [])

  const commands = useMemo(() => {
    const duration = win?.duration ?? 0
    const out: (Command & { score: number })[] = []
    const add = (c: Command, text = c.label) => {
      const s = fuzzy(q, text)
      if (s !== null) out.push({ ...c, score: s })
    }
    // exact forms first: a time or a trace id
    const t = parseTime(q)
    if (t !== null && duration > 0 && t <= duration)
      out.push({ id: 'time', group: 'Time', label: `Go to ${tplus(t)}`, score: 1e6, run: () => setMission({ cursor: t, playing: false }) })
    const tq = q.trim().toLowerCase()
    if (TRACE_ID.test(tq))
      out.push({ id: 'trace', group: 'Trace', label: `Open trace ${tq}`, score: 1e6, run: () => setMission({ selection: { kind: 'trace', id: tq } }) })
    for (const p of PERSPECTIVES) {
      if (p.id === 'evaluator' && !evaluator) continue
      add({ id: `view:${p.id}`, group: 'Perspective', label: `${p.label} view`, hint: p.key, run: () => setMission({ view: p.id }) })
    }
    for (const s of services)
      add({
        id: `svc:${s}`,
        group: 'Service',
        label: s,
        run: () => {
          setMission({ selection: { kind: 'service', id: s } })
          requestFocus(s)
        },
      })
    for (const ep of episodes) add({ id: `ep:${ep}`, group: 'Episode', label: ep, hint: ep === episode ? 'current' : undefined, run: () => setMission({ episode: ep, selection: null }) })
    add({ id: 'logs', group: 'Navigate', label: 'Logs at the cursor', run: () => setMission({ view: 'brain' }) })
    if (range) {
      add({ id: 'range:clear', group: 'Range', label: `Clear range ${tplus(range.from)} – ${tplus(range.to)}`, hint: 'R', run: () => setMission({ range: null }) })
    } else if (duration > 0) {
      add({
        id: 'range:set',
        group: 'Range',
        label: 'Select a 2-minute range at the cursor',
        hint: '{ }',
        run: () => {
          const c = mission.get().cursor
          const from = Math.max(0, Math.min(c - 60, duration - 120))
          setMission({ range: { from, to: Math.min(duration, from + 120) } })
        },
      })
    }
    if (evaluator)
      add({ id: 'declared', group: 'World', label: declared ? 'Show observed topology only' : 'Overlay declared world bindings', run: () => setMission({ declared: !declared, view: 'world' }) })
    add({ id: 'clear', group: 'Selection', label: 'Clear selection', hint: 'Esc', run: () => setMission({ selection: null }) })
    return out.sort((a, b) => b.score - a.score || a.label.localeCompare(b.label)).slice(0, MAX)
  }, [q, services, episodes, episode, evaluator, range, declared, win])

  const cur = Math.min(active, Math.max(0, commands.length - 1))
  useEffect(() => {
    list.current?.querySelector(`[data-idx="${cur}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [cur])

  const run = (c: Command | undefined) => {
    if (!c) return
    onClose()
    c.run()
  }

  const onKey = (e: React.KeyboardEvent) => {
    if (e.key === 'ArrowDown') setActive((a) => Math.min(commands.length - 1, a + 1))
    else if (e.key === 'ArrowUp') setActive((a) => Math.max(0, a - 1))
    else if (e.key === 'Home') setActive(0)
    else if (e.key === 'End') setActive(commands.length - 1)
    else if (e.key === 'Enter') run(commands[cur])
    else if (e.key === 'Escape') onClose()
    else if (e.key === 'Tab') {
      // focus stays in the dialog: the input is its only tab stop
    } else return
    e.preventDefault()
  }

  const optId = (i: number) => `${uid}-opt-${i}`
  return (
    <div className="palette-backdrop" onMouseDown={(e) => e.target === e.currentTarget && onClose()}>
      <div className="palette" role="dialog" aria-modal="true" aria-label="Command palette" data-testid="palette" onKeyDown={onKey}>
        <input
          ref={input}
          className="palette-input"
          role="combobox"
          aria-expanded="true"
          aria-controls={`${uid}-list`}
          aria-autocomplete="list"
          aria-activedescendant={commands.length ? optId(cur) : undefined}
          aria-label="Search commands, services, episodes, a time or a trace id"
          placeholder="Service, episode, T+04:30, trace id…"
          value={q}
          onChange={(e) => {
            setQ(e.target.value)
            setActive(0)
          }}
          spellCheck={false}
          autoComplete="off"
        />
        <ul ref={list} id={`${uid}-list`} role="listbox" aria-label="Commands" className="palette-list">
          {commands.length === 0 ? (
            <li className="palette-empty" role="presentation">
              No match
            </li>
          ) : (
            commands.map((c, i) => (
              <li
                key={c.id}
                id={optId(i)}
                data-idx={i}
                role="option"
                aria-selected={i === cur}
                className={`palette-opt ${i === cur ? 'on' : ''}`}
                onMouseMove={() => i !== cur && setActive(i)}
                onClick={() => run(c)}
              >
                <span className="palette-group">{c.group}</span>
                <span className="palette-label">{c.label}</span>
                {c.hint ? <kbd className="palette-hint">{c.hint}</kbd> : null}
              </li>
            ))
          )}
        </ul>
        <div className="palette-foot" aria-hidden="true">
          ↑↓ move · Enter open · Esc close
        </div>
      </div>
    </div>
  )
}
