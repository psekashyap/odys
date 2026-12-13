// A future capability panel. Its state always comes from the API: today
// every route answers NOT_IMPLEMENTED; when a producer is attached the same
// panel will receive data without a UI redesign.
import { useCapability, useEvaluatorRoute } from '../api/hooks'
import { useApp } from '../app/context'
import type { CapabilitySpec } from '../contracts'
import { Panel } from './DataState'

export default function CapabilityCard({ spec }: { spec: CapabilitySpec }) {
  const { scope, evaluator } = useApp()
  const brain = useCapability(scope, spec.plane === 'brain' ? spec.route : null)
  const evalq = useEvaluatorRoute(evaluator && spec.plane === 'evaluator', spec.route)
  const q = spec.plane === 'evaluator' ? evalq : brain
  return (
    <Panel
      title={spec.title}
      subtitle={<span className="dim">{spec.gate}</span>}
      env={q.data}
      className="cap-card"
      testId={`cap-${spec.id}`}
      extra={
        <div className="cap-meta">
          <span>consumes</span>
          <span>{spec.consumes}</span>
        </div>
      }
    >
      {q.data && q.data.state !== 'NOT_IMPLEMENTED' ? <div className="dim">Producer attached.</div> : null}
      {!q.data ? <div className="dim">…</div> : null}
    </Panel>
  )
}
