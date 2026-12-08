// The plain names of the 14 scenarios (pod-crash, chained-errors-pod-crash,
// ...) and the 3 healthy controls (healthy, ...), for display only. The table is src/data/scenario-names.json, a
// generated copy of factory/scenario_names.py (the one source of truth;
// factory/tests/test_scenario_names.py fails when the copy drifts). Records
// keep their codes (F01, DC-1v2, V2-DC-1:F02>F01/v2): only what is shown
// changes, and the code stays available as the alias (title attribute).
import table from '../data/scenario-names.json'

export interface ScenarioName {
  name: string
  alias: string
  kind: 'family' | 'compound' | 'control' | string
  members: string[]
  member_codes: string[]
  injects: string
  remediation: string
  tier: string
}

export const SCENARIO_NAMES: ScenarioName[] = table.scenarios as ScenarioName[]

const byCode = new Map<string, ScenarioName>(SCENARIO_NAMES.map((s) => [s.alias, s]))
const byName = new Map<string, ScenarioName>(SCENARIO_NAMES.map((s) => [s.name, s]))
const byId = new Map<string, ScenarioName>(
  Object.entries(table.compound_ids as Record<string, string>).flatMap(([code, id]) => {
    const s = byCode.get(code)
    return s ? [[id, s] as [string, ScenarioName]] : []
  }),
)

/** The scenario of a recorded value (a code, a name or an offered compound's recorded id), or undefined. */
export function scenarioOf(v: string | null | undefined): ScenarioName | undefined {
  if (!v) return undefined
  return byCode.get(v) ?? byName.get(v) ?? byId.get(v)
}

/** What to show for a recorded scenario value: its plain name, else the value as recorded. */
export function scenarioName(v: string | null | undefined): string {
  if (v === null || v === undefined) return ''
  return scenarioOf(v)?.name ?? v
}

/** The alias note for a title attribute: "code F01" for a known value, else undefined. */
export function scenarioAlias(v: string | null | undefined): string | undefined {
  const s = scenarioOf(v)
  return s ? `code ${s.alias}${v && v !== s.alias && v !== s.name ? ` (recorded as ${v})` : ''}` : undefined
}
