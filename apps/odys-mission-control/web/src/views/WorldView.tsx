import { useMemo } from 'react'
import { useHealth, useTopology, useWorld } from '../api/hooks'
import { faultActiveAt, useApp } from '../app/context'
import { Failure, Loading, SourceLine, StateChip } from '../components/DataState'
import Topology from '../components/Topology'
import { ms, num, pct } from '../lib/format'
import { healthMap, statusTable, stepIndex } from '../lib/health'
import { declaredFits } from '../lib/layout'
import { setMission, useMission } from '../state/mission'
import { CadenceTag } from '../components/Cadence'

export default function WorldView() {
  const { scope, episode, evaluator, truth } = useApp()
  const cursor = useMission((m) => m.cursor)
  const selection = useMission((m) => m.selection)
  const declared = useMission((m) => m.declared)
  const topo = useTopology(scope, episode)
  const health = useHealth(scope, episode)
  const world = useWorld(evaluator, episode)

  const h = health.data && 'data' in health.data ? health.data.data : undefined
  const t = topo.data && 'data' in topo.data ? topo.data.data : undefined
  const w = world.data && 'data' in world.data ? world.data.data : undefined
  const declaredOk = Boolean(t && w && declaredFits(t, w))
  const idx = stepIndex(h, cursor)
  const hm = useMemo(() => healthMap(h), [h])
  const statuses = useMemo(() => statusTable(h), [h])
  const kpi = useMemo(() => {
    if (!h || !t) return null
    const f = t.nodes.filter((n) => n.role === 'front_door').map((n) => hm.get(n.service))[0]
    // off-nominal is judged from HTTP metrics, so the denominator is the
    // traced services that have a health series (queue workers may have none)
    let affected = 0
    let metered = 0
    for (const n of t.nodes) {
      if (hm.has(n.service)) metered++
      const st = idx >= 0 ? statuses.get(n.service)?.[idx] : undefined
      if (st && st !== 'ok' && st !== 'unknown') affected++
    }
    return { rps: f?.rps[idx] ?? null, err: f?.error_ratio[idx] ?? null, p95: f?.p95_ms[idx] ?? null, affected, metered, total: t.nodes.length, edges: t.edges.length }
  }, [h, t, idx, hm, statuses])

  const ex = truth?.truth.experiment
  const fault = evaluator && ex ? { target: ex.target_service, actuator: ex.actuator_id, active: faultActiveAt(truth, cursor) } : null

  return (
    <div className="view view-world" data-testid="view-world">
      <div className="view-head">
        <div>
          <h1>World</h1>
          <CadenceTag />
          <p className="view-sub">
            Observed service dependencies from the trace plane, with request health at the cursor.
            {evaluator ? ' Evaluator mode adds declared world bindings and the fault target.' : ''}
          </p>
        </div>
        <div className="view-head-right">
          {evaluator ? (
            <div className="seg" role="radiogroup" aria-label="Topology source">
              <button type="button" role="radio" aria-checked={!declared} className={!declared ? 'on' : ''} onClick={() => setMission({ declared: false })}>
                Observed
              </button>
              <button
                type="button"
                role="radio"
                aria-checked={declared && declaredOk}
                className={declared && declaredOk ? 'on' : ''}
                onClick={() => setMission({ declared: true })}
                disabled={!declaredOk}
                title={w && !declaredOk ? 'The declared overlay is drawn for worlds under 60 nodes and 300 dependencies; this graph is laid out by clusters' : undefined}
              >
                + Declared
              </button>
            </div>
          ) : null}
          {topo.data ? <StateChip state={topo.data.state} /> : null}
        </div>
      </div>
      {kpi ? (
        <div className="kpi-band" aria-label="World at cursor">
          <div className="kpi">
            <span>Ingress</span>
            <b>{num(kpi.rps)}</b>
            <i>rps</i>
          </div>
          <div className="kpi">
            <span>Front-door errors</span>
            <b className={kpi.err !== null && kpi.err >= 0.01 ? 'bad' : ''}>{pct(kpi.err)}</b>
          </div>
          <div className="kpi">
            <span>Front-door p95</span>
            <b>{ms(kpi.p95)}</b>
          </div>
          <div className="kpi">
            <span>Services off-nominal</span>
            <b className={kpi.affected ? 'warn' : ''} title={`${kpi.total} services in the trace graph; ${kpi.metered} have HTTP metrics`}>
              {kpi.affected}
              <i> / {kpi.metered} with HTTP metrics</i>
            </b>
            {kpi.metered !== kpi.total ? <i>{kpi.total - kpi.metered} of {kpi.total} traced services have no HTTP metrics</i> : null}
          </div>
          <div className="kpi">
            <span>Observed dependencies</span>
            <b>{kpi.edges}</b>
          </div>
        </div>
      ) : null}
      <div className="world-canvas">
        {topo.isLoading || health.isLoading ? <Loading label="Loading topology" /> : null}
        {topo.error ? <Failure error={topo.error} /> : null}
        {t ? (
          <Topology
            key={`${episode}-${declared && evaluator ? 'd' : 'o'}`}
            topology={t}
            health={h}
            cursor={cursor}
            selected={selection?.kind === 'service' ? selection.id : null}
            onSelect={(s) => setMission({ selection: s ? { kind: 'service', id: s } : null })}
            onSelectEdge={(a, b) => setMission({ selection: { kind: 'edge', id: `${a}>${b}` } })}
            world={w}
            declared={declared && evaluator && declaredOk}
            fault={fault}
            healthRoute={health.data?.route ?? ''}
          />
        ) : null}
      </div>
      {topo.data && 'source' in topo.data ? (
        <div className="view-foot">
          <SourceLine source={topo.data.source} route={topo.data.route} />
        </div>
      ) : null}
    </div>
  )
}
