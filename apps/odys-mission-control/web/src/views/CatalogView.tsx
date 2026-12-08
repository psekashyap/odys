// Fault Catalog: release-level product facts about the fault families and
// compounds, from a static data file shipped with this web build
// (src/data/fault-catalog.json, schema odys.product.fault-catalog.v1).
//
// Isolation. The same build is served on the Brain-safe and the evaluator
// origin, so the shipped copy carries no evaluator-only value: the
// per-family shadow-episode ids were removed (a family-to-episode mapping of
// a replayed episode is ground truth); only their counts remain. For the same
// reason the cited Factory evidence episode ids are withheld (web_copy
// .redacted_values): a row names its evidence by stage SHA256SUMS prefix,
// store run and record, and counts its further VALID episodes. This view
// reads nothing from the mission context (no episode, cursor or selection),
// so no row is ever linked to, highlighted for or filtered by the episode
// that is loaded or replayed. It renders identically on both origins and for
// every episode.
import rawCatalog from '../data/fault-catalog.json'
import { ProvChip } from '../components/Provenance'
import { scenarioName, scenarioOf } from '../lib/scenarios'

interface LiveVerified {
  stage_sha256sums: string
  store_ref: string
  record?: string
  additional_valid_count?: number
}

export interface CatalogRow {
  id: string
  name: string
  release_status: 'INCLUDED' | 'EXCLUDED' | string
  exclusion_reason?: string
  factory_live_verified: LiveVerified
  authorization_history?: string[]
  launch_readiness?: string
  shadow_episodes: number
  qualified: number
}

export interface Catalog {
  schema: string
  produced_at: string
  release_scope: string
  statement: string
  tiers: Record<'FACTORY_LIVE_VERIFIED' | 'ODYS_SHADOW_EPISODE' | 'SCIENTIFICALLY_QUALIFIED', string>
  qualified_total: number
  families: CatalogRow[]
  compounds: CatalogRow[]
  web_copy?: {
    derived_from_sha256: string
    removed_keys: string[]
    removed_remarks?: number
    reason: string
    redacted_values?: { keys: string[]; replaced: string; reason: string }
  }
}

export const CATALOG = rawCatalog as unknown as Catalog

// readiness: the leading code of the catalogue's text, then its explanation
function readiness(text: string | undefined, excluded: boolean): { code: string; note: string; tone: string } {
  if (excluded) return { code: 'EXCLUDED', note: '', tone: 'excluded' }
  if (!text) return { code: 'NOT STATED', note: 'the catalogue states no launch readiness for this row', tone: 'unknown' }
  const m = /^([A-Z_]+)\s*(?:\((.*)\))?\s*$/.exec(text.trim())
  const code = m?.[1] ?? text
  const note = m ? (m[2] ?? '') : ''
  const tone = code === 'READY' ? 'ready' : code === 'EXCLUDED' ? 'excluded' : 'blocked'
  return { code: code.replace(/_/g, ' '), note, tone }
}

export default function CatalogView() {
  const c = CATALOG
  const included = [...c.families, ...c.compounds].filter((r) => r.release_status === 'INCLUDED')
  return (
    <div className="view view-catalog" data-testid="view-catalog">
      <div className="view-head">
        <div>
          <h1>Fault Catalog</h1>
          <p className="view-sub">
            What the Factory can inject today and what the evidence behind each fault says, release by release. {c.release_scope}. Static product data
            ({c.schema}, {c.produced_at}): it is not tied to the loaded episode, and no row is linked to any episode replayed in this product.
          </p>
        </div>
      </div>

      <section className="tier-legend" aria-label="Evidence tiers" data-testid="catalog-tiers">
        <div className="tier-card tier-factory">
          <TierMark tier="factory" />
          <div>
            <h3>Factory LIVE_VERIFIED</h3>
            <p>{c.tiers.FACTORY_LIVE_VERIFIED}</p>
            <p className="dim">A historical live Factory run, shown here as its sealed evidence reference; nothing on this page is live now.</p>
          </div>
        </div>
        <div className="tier-card tier-shadow">
          <TierMark tier="shadow" />
          <div>
            <h3>ODYS shadow episode</h3>
            <p>{c.tiers.ODYS_SHADOW_EPISODE}</p>
            <p className="dim">Counts only. Which episode belongs to which family is evaluator-only and is not in this web build.</p>
          </div>
        </div>
        <div className="tier-card tier-qualified">
          <TierMark tier="qualified" />
          <div>
            <h3>
              Scientifically QUALIFIED <span className="tier-count" data-testid="catalog-qualified-total">{c.qualified_total}</span>
            </h3>
            <p>{c.tiers.SCIENTIFICALLY_QUALIFIED}</p>
            <ProvChip kind={c.qualified_total > 0 ? 'QUALIFIED' : 'NOT_QUALIFIED'} />
          </div>
        </div>
      </section>

      <p className="note catalog-statement">
        {c.statement} {included.length} of {c.families.length + c.compounds.length} rows are included in this release.
      </p>

      <CatalogTable title="Fault families" rows={c.families} testId="catalog-families" />
      <CatalogTable title="Compound faults" rows={c.compounds} testId="catalog-compounds" />

      {c.web_copy ? (
        <p className="note dim" data-testid="catalog-web-copy">
          This web copy was derived from catalogue {c.web_copy.derived_from_sha256.slice(0, 12)}… with the per-row shadow-episode id lists removed ({c.web_copy.removed_keys.length}{' '}
          key{c.web_copy.removed_keys.length === 1 ? '' : 's'}){c.web_copy.removed_remarks ? ` and ${c.web_copy.removed_remarks} release-planning remarks` : ''}. {c.web_copy.reason}
          {c.web_copy.redacted_values ? ` ${c.web_copy.redacted_values.reason}` : ''}
        </p>
      ) : null}
    </div>
  )
}

function TierMark({ tier }: { tier: 'factory' | 'shadow' | 'qualified' }) {
  return <span className={`tier-mark tier-mark-${tier}`} aria-hidden />
}

function CatalogTable({ title, rows, testId }: { title: string; rows: CatalogRow[]; testId: string }) {
  return (
    <section className="panel catalog-panel" aria-label={title} data-testid={testId}>
      <header className="panel-head">
        <div className="panel-titles">
          <h3>{title}</h3>
          <div className="panel-sub">One row per {title === 'Fault families' ? 'family' : 'compound'}; the three evidence tiers are separate columns and never merge.</div>
        </div>
      </header>
      <div className="panel-body catalog-scroll">
        <table className="odys-table catalog-table">
          <thead>
            <tr>
              <th>Fault</th>
              <th className="th-factory">
                <TierMark tier="factory" /> Factory LIVE_VERIFIED evidence
              </th>
              <th className="th-shadow">
                <TierMark tier="shadow" /> ODYS shadow episodes
              </th>
              <th className="th-qualified">
                <TierMark tier="qualified" /> Qualified
              </th>
              <th>Launch readiness</th>
              <th>Launch authorization history</th>
            </tr>
          </thead>
          <tbody>
            {rows.map((r) => {
              const excluded = r.release_status === 'EXCLUDED'
              const rd = readiness(r.launch_readiness, excluded)
              const lv = r.factory_live_verified
              return (
                <tr key={r.id} className={excluded ? 'cat-excluded' : ''} data-catalog-row={r.id} data-release={r.release_status}>
                  <td className="cat-fault">
                    <b className="mono" data-testid="catalog-scenario-name">{scenarioName(r.id)}</b> <span title={r.name}>{scenarioOf(r.id)?.injects ?? r.name}</span>{' '}
                    <span className="dim mono" title="the code: an alias of the name, as the records carry it">
                      ({r.id})
                    </span>
                    {excluded ? (
                      <div className="cat-exclusion" data-testid="catalog-excluded">
                        <span className="cat-badge excluded">EXCLUDED FROM THIS RELEASE</span>
                        <div>{r.exclusion_reason}</div>
                      </div>
                    ) : (
                      <div>
                        <span className="cat-badge included">INCLUDED</span>
                      </div>
                    )}
                  </td>
                  <td className="cat-factory">
                    <code title="Factory episode with VALID / OBSERVED / RECOVERED / CLEAN sealed evidence (episode id withheld)">FACTORY EVIDENCE</code>
                    <div className="dim mono" title={`stage SHA256SUMS prefix · store ${lv.store_ref}`}>
                      SHA256SUMS {lv.stage_sha256sums}… · {lv.store_ref}
                    </div>
                    {lv.record ? <div className="dim mono cat-record">{lv.record}</div> : <div className="dim">no record document cited</div>}
                    {lv.additional_valid_count ? <div className="dim">+ {lv.additional_valid_count} further VALID episodes</div> : null}
                  </td>
                  <td className="cat-shadow">
                    <b className="mono">{r.shadow_episodes}</b>
                    <div className="dim">{r.shadow_episodes === 0 ? 'none evaluated' : r.shadow_episodes === 1 ? 'episode evaluated (retrospective, NON_BLIND)' : 'episodes evaluated (retrospective, NON_BLIND)'}</div>
                  </td>
                  <td className="cat-qualified">
                    <b className="mono">{r.qualified}</b>
                  </td>
                  <td className="cat-ready">
                    <span className={`cat-badge ${rd.tone}`}>{rd.code}</span>
                    {rd.note ? <div className="dim">{rd.note}</div> : null}
                  </td>
                  <td className="cat-history">
                    {r.authorization_history?.length ? (
                      <ol>
                        {r.authorization_history.map((h) => (
                          <li key={h}>{h}</li>
                        ))}
                      </ol>
                    ) : (
                      <span className="dim">no authorization history recorded in the catalogue</span>
                    )}
                  </td>
                </tr>
              )
            })}
          </tbody>
        </table>
      </div>
    </section>
  )
}
