import { render, screen, within } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { scenarioName } from '../lib/scenarios'
import { setMission } from '../state/mission'
import CatalogView, { CATALOG } from './CatalogView'

// The catalogue is served by the same web build on the Brain-safe and the
// evaluator origin: it must carry no evaluator-only value and must not depend
// on the loaded or replayed episode.
describe('Fault Catalog', () => {
  it('ships no evaluator-only key in its data copy', () => {
    const walk = (v: unknown): string[] =>
      Array.isArray(v) ? v.flatMap(walk) : v && typeof v === 'object' ? Object.entries(v).flatMap(([k, x]) => [k, ...walk(x)]) : []
    const rows = [...CATALOG.families, ...CATALOG.compounds]
    expect(walk(rows).filter((k) => /evaluator_only/.test(k))).toEqual([])
    expect(walk(CATALOG.tiers).filter((k) => /evaluator_only/.test(k))).toEqual([])
    // no row is singled out for the 5 s pilot (the loaded episode may be a 5 s one)
    expect(JSON.stringify(rows)).not.toMatch(/pilot/i)
  })

  it('renders the same DOM whatever episode is loaded, and names only Factory evidence episodes', () => {
    setMission({ episode: 'ep-00000000000000000001', view: 'catalog', selection: null })
    const a = render(<CatalogView />)
    const first = a.container.innerHTML
    a.unmount()
    setMission({ episode: 'ep-00000000000000000002', view: 'replay', selection: { kind: 'service', id: 'svc-001' } })
    const b = render(<CatalogView />)
    expect(b.container.innerHTML).toBe(first)
    // no episode id at all on the page: neither a shadow-episode id nor a
    // cited Factory evidence episode (a scenario-to-episode mapping is
    // evaluator truth; the evidence is named by SHA256SUMS prefix and record)
    expect(b.container.textContent?.match(/ep-[0-9a-f]{20}/g) ?? []).toEqual([])
    expect(JSON.stringify(CATALOG).match(/ep-[0-9a-f]{20}/g) ?? []).toEqual([])
    expect(b.container.querySelector('[aria-current], .selected, [data-highlight]')).toBeNull()
    b.unmount()
  })

  it('shows the three tiers apart, qualified 0, and the exclusions with their reasons', () => {
    render(<CatalogView />)
    const tiers = screen.getByTestId('catalog-tiers')
    expect(within(tiers).getByText('Factory LIVE_VERIFIED')).toBeTruthy()
    expect(within(tiers).getByText('ODYS shadow episode')).toBeTruthy()
    expect(screen.getByTestId('catalog-qualified-total').textContent).toBe(String(CATALOG.qualified_total))
    const excluded = [...document.querySelectorAll('tr[data-release="EXCLUDED"]')].map((r) => r.getAttribute('data-catalog-row'))
    expect(excluded.sort()).toEqual(
      [...CATALOG.families, ...CATALOG.compounds]
        .filter((r) => r.release_status === 'EXCLUDED')
        .map((r) => r.id)
        .sort(),
    )
    for (const tr of document.querySelectorAll('tr[data-release="EXCLUDED"]')) expect(tr.textContent).toContain('EXCLUDED FROM THIS RELEASE')
  })

  it('names every row by its plain scenario name, the code only as an alias', () => {
    render(<CatalogView />)
    const names = [...document.querySelectorAll('[data-testid="catalog-scenario-name"]')].map((b) => b.textContent)
    expect(names).toEqual([...CATALOG.families, ...CATALOG.compounds].map((r) => scenarioName(r.id)))
    expect(names).toContain('pod-crash')
    expect(names).toContain('chained-errors-pod-crash')
    for (const n of names) expect(n).not.toMatch(/^(F0[1-9]|DC-|IC-|QW-)|v2/)
  })
})
