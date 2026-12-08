import { describe, expect, it } from 'vitest'
import { SCENARIO_NAMES, scenarioAlias, scenarioName, scenarioOf } from './scenarios'

// The table itself is pinned to factory/scenario_names.py by factory/tests/test_scenario_names.py (the JSON is its
// generated copy); these tests hold the display helpers.
describe('scenario names', () => {
  it('cover exactly the 14 scenarios and the 3 healthy controls, with unique names and no version suffix', () => {
    expect(SCENARIO_NAMES.map((s) => s.alias)).toEqual(['F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09', 'DC-1v2', 'DC-2v2', 'IC-1', 'IC-2v2', 'QW-1v2', 'HC-1', 'HC-2', 'HC-3'])
    expect(new Set(SCENARIO_NAMES.map((s) => s.name)).size).toBe(17)
    expect(SCENARIO_NAMES.filter((s) => s.kind === 'control').map((s) => s.name)).toEqual(['healthy', 'healthy-harmless-deploy', 'healthy-traffic-surge'])
    for (const s of SCENARIO_NAMES) expect(s.name).toMatch(/^[a-z][a-z0-9-]*$/)
    for (const s of SCENARIO_NAMES) expect(s.name).not.toMatch(/v[0-9]/)
  })

  it('show a name for a code, a name and an offered compound id, and anything else as recorded', () => {
    expect(scenarioName('F01')).toBe('pod-crash')
    expect(scenarioName('DC-1v2')).toBe('chained-latency-pod-crash')
    expect(scenarioName('IC-2v2')).toBe('errors-plus-pod-crash')
    expect(scenarioName('V2-QW-1:F07>F01/v2')).toBe('chained-kafka-lag-pod-crash')
    expect(scenarioName('errors-plus-bad-deploy')).toBe('errors-plus-bad-deploy')
    expect(scenarioName('E4/v11')).toBe('E4/v11')
    expect(scenarioName('CANARY-SCENARIO-Q7X9')).toBe('CANARY-SCENARIO-Q7X9')
    expect(scenarioName(null)).toBe('')
    expect(scenarioOf('f01')).toBeUndefined()
  })

  it('keep the code as the alias', () => {
    expect(scenarioAlias('F06')).toBe('code F06')
    expect(scenarioAlias('V2-DC-2:F03>F01/v2')).toBe('code DC-2v2 (recorded as V2-DC-2:F03>F01/v2)')
    expect(scenarioAlias('E3')).toBeUndefined()
  })
})
