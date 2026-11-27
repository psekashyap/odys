"""Bounded remediation executors and the read-only cluster view the engine assesses against.

An Executor runs exactly one planned op. Ops are built by the engine from the adopted policy, never from Brain text:
  rollout_restart {kind, name, namespace} | scale {kind, name, namespace, replicas, current_replicas}
  rollout_undo {name, namespace, to_revision?} | annotate {kind, name, namespace, key, value|None (=remove)}
  escalate {severity, summary, target}  -- an escalation record + a notify line; no cluster call, same for every executor.
KubectlRemediationExecutor is the only cluster writer of this path: explicit --context, a fixed verb allowlist, every token
re-validated, a per-op timeout, never a retry. It never touches an arena experiment namespace EXCEPT an arena-ep-* world
namespace for which the engine hands it the verifying ADOPTED experiment-remediation-grant.v1 that names that namespace, the exact
workload and an executable catalogue-v2 verb (rollout_undo only; restart is observe_only and is refused here too). It is NEVER
constructed by tests and only built by the engine when the operator config enables it (engine.executor_from_config) and the
effective mode is AUTO_RECOVER.
"""
import json
import os
import re
import subprocess
import time

from .. import common
from . import grant as grant_mod, policy as pol, schemas

KUBECTL_VERBS = {'rollout_restart': ('rollout', 'restart'), 'scale': ('scale',), 'rollout_undo': ('rollout', 'undo'),
                 'annotate': ('annotate',)}
ANN_KEY_RE = re.compile(r'[a-z0-9.-]{1,63}/[a-z0-9-]{1,63}')


class ExecutorRefused(RuntimeError):
    pass


def check_op(op, grant=None, now=None, lifecycle_state=None):
    """Refuse any op outside the allowlist or with an invalid token (defense in depth; the engine already validated). An arena-ep-*
    namespace passes only with a grant record for which grant.op_problems(grant, op, now, lifecycle_state) == [] (time window
    and granted lifecycle state included); every other reserved namespace is refused whatever is passed."""
    o = op.get('op')
    if o == 'escalate':
        return
    if o not in KUBECTL_VERBS:
        raise ExecutorRefused('op %r is not allowlisted' % (o,))
    ns = op.get('namespace')
    granted = grant is not None and grant_mod.EPISODE_NS_RE.fullmatch(str(ns)) and \
        not grant_mod.op_problems(grant, op, time.time() if now is None else now, lifecycle_state)
    if not schemas.DNS_RE.fullmatch(str(ns)) or (pol.RESERVED_NS_RE.fullmatch(str(ns)) and not granted):
        raise ExecutorRefused('namespace %r refused' % (ns,))
    if grant is not None and not granted:
        raise ExecutorRefused('the grant does not cover this op')
    if not schemas.DNS_RE.fullmatch(str(op.get('name'))) or op.get('kind', 'deployment') not in schemas.WORKLOAD_KINDS:
        raise ExecutorRefused('workload refused')
    if o == 'scale' and not all(isinstance(op.get(k), int) and not isinstance(op.get(k), bool) and 0 <= op[k] <= 1000
                                for k in ('replicas', 'current_replicas')):
        raise ExecutorRefused('scale replicas refused')
    if o == 'annotate' and (not ANN_KEY_RE.fullmatch(str(op.get('key'))) or
                            (op.get('value') is not None and not re.fullmatch(r'[0-9]{1,3}', str(op['value'])))):
        raise ExecutorRefused('annotation refused')
    if o == 'rollout_undo' and op.get('to_revision') is not None and not isinstance(op['to_revision'], int):
        raise ExecutorRefused('to_revision refused')


class Executor:
    name = 'abstract'

    def __init__(self, escalation_dir, clock=time.time):
        self.escalation_dir, self.clock = escalation_dir, clock

    def execute(self, op, decision_id, timeout_s, grant=None, lifecycle_state=None):
        check_op(op, grant, self.clock(), lifecycle_state)
        t0 = time.time()
        if op['op'] == 'escalate':
            rec = self._escalate(op, decision_id)
        else:
            rec = self._run(op, timeout_s, grant, lifecycle_state)
        rec.update(executor=self.name, op=op['op'], started_at=schemas.iso(t0), finished_at=schemas.iso(time.time()))
        return rec

    def _escalate(self, op, decision_id):
        os.makedirs(self.escalation_dir, mode=0o700, exist_ok=True)
        body = {'schema': common.schema('escalation'), 'decision_id': decision_id, 'severity': op['severity'],
                'summary': op['summary'], 'target': op['target'], 'at': common.utcnow()}
        path = os.path.join(self.escalation_dir, 'ESC-%s.json' % decision_id.replace(':', '_'))
        try:
            sha = common.write_once(path, body)
        except FileExistsError:
            return {'ok': True, 'rc': 0, 'timed_out': False, 'note': 'already escalated', 'record_sha256': common.sha256_file(path)}
        with open(os.path.join(self.escalation_dir, 'NOTIFY.jsonl'), 'a') as f:
            f.write(json.dumps({'decision_id': decision_id, 'severity': op['severity'], 'record': os.path.basename(path),
                                'sha256': sha}, sort_keys=True) + '\n')
        return {'ok': True, 'rc': 0, 'timed_out': False, 'record_sha256': sha}

    def _run(self, op, timeout_s, grant=None, lifecycle_state=None):
        raise NotImplementedError


class FakeExecutor(Executor):
    """Records ops; never touches a cluster. fail/timeout switch the simulated result."""
    name = 'fake'

    def __init__(self, escalation_dir, fail=False, timeout=False, clock=time.time):
        super().__init__(escalation_dir, clock)
        self.ops, self.fail, self.timeout = [], fail, timeout

    def _run(self, op, timeout_s, grant=None, lifecycle_state=None):
        self.ops.append(dict(op))
        if self.timeout:
            return {'ok': False, 'rc': None, 'timed_out': True}
        return {'ok': not self.fail, 'rc': 1 if self.fail else 0, 'timed_out': False}


class KubectlRemediationExecutor(Executor):
    name = 'kubectl'

    def __init__(self, escalation_dir, context, kubectl='kubectl', kubeconfig=None, clock=time.time):
        super().__init__(escalation_dir, clock)
        if not context:
            raise ExecutorRefused('an explicit kube context is required')
        self.context, self.kubectl, self.kubeconfig = context, kubectl, kubeconfig

    def argv(self, op, timeout_s, grant=None, lifecycle_state=None):
        check_op(op, grant, self.clock(), lifecycle_state)
        o, ns = op['op'], op['namespace']
        ref = '%s/%s' % (op.get('kind', 'deployment'), op['name'])
        args = list(KUBECTL_VERBS[o])
        if o == 'rollout_restart':
            args += [ref]
        elif o == 'scale':
            args += [ref, '--current-replicas=%d' % op['current_replicas'], '--replicas=%d' % op['replicas']]
        elif o == 'rollout_undo':
            args += ['deployment/%s' % op['name']] + (['--to-revision=%d' % op['to_revision']] if op.get('to_revision') else [])
        elif o == 'annotate':
            args += [ref, '--overwrite', ('%s=%s' % (op['key'], op['value'])) if op['value'] is not None else op['key'] + '-']
        cmd = [self.kubectl, '--context', self.context] + (['--kubeconfig', self.kubeconfig] if self.kubeconfig else [])
        return cmd + ['--request-timeout=%ds' % timeout_s, '-n', ns] + args

    def _run(self, op, timeout_s, grant=None, lifecycle_state=None):
        cmd = self.argv(op, timeout_s, grant, lifecycle_state)
        shown = ['<kubeconfig>' if self.kubeconfig and a == self.kubeconfig else a for a in cmd[1:]]
        try:
            p = subprocess.run(cmd, capture_output=True, timeout=timeout_s + 5)
        except subprocess.TimeoutExpired:
            return {'ok': False, 'rc': None, 'timed_out': True, 'argv': shown}
        except OSError as e:
            return {'ok': False, 'rc': None, 'timed_out': False, 'argv': shown, 'error': type(e).__name__}
        return {'ok': p.returncode == 0, 'rc': p.returncode, 'timed_out': False, 'argv': shown,
                'stdout_sha256': common.sha256_obj(p.stdout.decode(errors='replace')),
                'stderr_tail': p.stderr.decode(errors='replace')[-300:]}


class ClusterView:
    """Read-only state the policy needs: namespace(ns) -> {exists, labels, deleting}; workload(ns, kind, name) ->
    {replicas, ready_replicas, rollout_in_progress, pod_requests {cpu, memory}}. Raises on read failure."""

    def namespace(self, ns):
        raise NotImplementedError

    def workload(self, ns, kind, name):
        raise NotImplementedError


class FakeClusterView(ClusterView):
    def __init__(self, namespaces=None, workloads=None):
        self.namespaces, self.workloads = namespaces or {}, workloads or {}

    def namespace(self, ns):
        return self.namespaces.get(ns, {'exists': False, 'labels': {}, 'deleting': False})

    def workload(self, ns, kind, name):
        w = self.workloads.get('%s/%s/%s' % (ns, kind, name))
        if w is None:
            raise LookupError('no such workload')
        return w


class KubectlClusterView(ClusterView):
    """Over common.Kubectl (read verbs only, explicit context)."""

    def __init__(self, kubectl):
        self.k = kubectl

    def namespace(self, ns):
        try:
            o = self.k.json('get', 'namespace', ns, '-o', 'json')
        except common.KubectlError as e:
            if 'NotFound' in str(e):
                return {'exists': False, 'labels': {}, 'deleting': False}
            raise
        md = o.get('metadata') or {}
        return {'exists': True, 'labels': md.get('labels') or {}, 'deleting': bool(md.get('deletionTimestamp'))}

    def workload(self, ns, kind, name):
        o = self.k.json('get', kind, name, '-n', ns, '-o', 'json')
        sp, st, md = o.get('spec') or {}, o.get('status') or {}, o.get('metadata') or {}
        rep = sp.get('replicas', 1)
        moving = (st.get('observedGeneration') or 0) < (md.get('generation') or 0) or (st.get('updatedReplicas') or 0) < rep \
            or (st.get('readyReplicas') or 0) < rep or bool(st.get('unavailableReplicas')) \
            or (kind == 'statefulset' and st.get('currentRevision') != st.get('updateRevision'))
        req = {'cpu': 0.0, 'memory': 0.0}
        for c in ((sp.get('template') or {}).get('spec') or {}).get('containers') or []:
            r = (c.get('resources') or {}).get('requests') or {}
            req['cpu'] += common.parse_quantity(r.get('cpu')) or 0
            req['memory'] += common.parse_quantity(r.get('memory')) or 0
        return {'replicas': rep, 'ready_replicas': st.get('readyReplicas') or 0, 'rollout_in_progress': moving,
                'pod_requests': req, 'annotations': md.get('annotations') or {}}
