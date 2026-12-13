// Future producer contracts, folded: each card without a producer is still
// rendered (its route still answers its own state, NOT_IMPLEMENTED today) but
// the group opens only on request, so a perspective leads with what exists.
// A capability that an implemented ODYS panel already serves from verified
// records is not shown as a NOT_IMPLEMENTED card: it is listed with the panel
// that serves it.
import type { ReactNode } from 'react'
import CapabilityCard from './CapabilityCard'
import { future, served, type CapabilitySpec } from '../contracts'

export function ServedBy({ specs }: { specs: CapabilitySpec[] }) {
  const s = served(specs)
  if (!s.length) return null
  return (
    <div className="cap-served" data-testid="served-by-odys">
      <p className="note dim">Served by implemented ODYS panels from verified records (no separate card):</p>
      <ul>
        {s.map((c) => (
          <li key={c.id} data-capability={c.id}>
            <b>{c.title}</b> → {c.servedBy}
          </li>
        ))}
      </ul>
    </div>
  )
}

export default function FutureContracts({ label, title, note, specs }: { label: string; title: string; note: ReactNode; specs: CapabilitySpec[] }) {
  const f = future(specs)
  return (
    <section className="cap-section" aria-label={label}>
      <details className="cap-fold" data-testid="future-contracts">
        <summary>
          <b>{title}</b> <span className="dim">· {f.length} contracts without a producer (NOT IMPLEMENTED): show</span>
        </summary>
        <p className="note dim">{note}</p>
        <ServedBy specs={specs} />
        <div className="cap-grid">
          {f.map((c) => (
            <CapabilityCard key={c.id} spec={c} />
          ))}
        </div>
      </details>
    </section>
  )
}
