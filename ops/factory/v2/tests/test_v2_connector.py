"""Tests for the external ODYS Brain connector and the bounded remediation executor (stdlib unittest; no cluster, no kubectl).

  nice -n 19 python3 -I -B -m unittest discover -s ops/factory/v2/tests -t ops/factory -p 'test_v2_connector.py'
Every executor here is FakeExecutor; every cluster read is FakeClusterView; lock holders are faked (no /proc/locks reads).
"""
import json
import os
import shutil
import socket
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common  # noqa: E402
from v2.api import server as roapi  # noqa: E402
from v2.connector import engine as eng, executor as ex, mock_brain, policy as pol, schemas, server as csrv  # noqa: E402

T0 = 1793664000  # 2026-11-03T00:00:00Z
MI = 1 << 20


def wj(path, obj):
    with open(path, 'w') as f:
        json.dump(obj, f)


def wt(path, text):
    with open(path, 'w') as f:
        f.write(text)


def rl(path):
    with open(path) as f:
        return f.readlines()


def body(approvals_dir, **over):
    b = {'policy_id': 'test-pol', 'version': 1, 'principals': ['odys-brain'], 'approvers': ['alice'],
         'namespaces_allowed': ['shop'], 'approvals_dir': approvals_dir, 'approval_required': ['rollback', 'load_shed'],
         'budgets': {'global': {'max': 5, 'window_s': 3600}, 'per_service': {'max': 2, 'window_s': 3600}},
         'cooldowns': {'per_target_s': 300, 'global_s': 0},
         'blast_radius': {'max_pods_affected': 4, 'max_capacity_reduction_fraction': 0.5},
         'capacity': {'scale_up_requires_headroom': True, 'safety_margin': 0.25, 'max_environment_age_s': 900},
         'rollout_suppression': {'refuse_while_rollout_in_progress': True, 'refuse_experiment_namespaces': True},
         'max_ttl_s': 900, 'executor_timeout_s': 30,
         'rules': [{'rule_id': 'checkout', 'selector': {'namespace': 'shop', 'kind': 'deployment', 'name': 'checkout'},
                    'actions': ['restart', 'scale', 'rollback', 'load_shed'],
                    'scale': {'min_replicas': 1, 'max_replicas': 4, 'max_step': 2},
                    'load_shed': {'mechanism': 'annotate', 'annotation_key': 'odys.io/load-shed-pct', 'max_level_pct': 50, 'max_duration_s': 600}},
                   {'rule_id': 'cart', 'selector': {'namespace': 'shop', 'kind': 'deployment', 'name': 'cart'},
                    'actions': ['restart', 'load_shed'],
                    'load_shed': {'mechanism': 'gate_scale', 'gate': 'cart-gate', 'shed_replicas': 1, 'max_level_pct': 50, 'max_duration_s': 60}},
                   {'rule_id': 'big', 'selector': {'namespace': 'shop', 'kind': 'deployment', 'name': 'big'}, 'actions': ['restart']},
                   {'rule_id': 'redis', 'selector': {'namespace': 'shop', 'dependency': 'redis'}, 'actions': ['escalate']}]}
    b.update(over)
    return b


def env(cpu='4', now=T0):
    return {'discovered_at': schemas.iso(now), 'nodes': [{'name': 'n0', 'ready': True, 'unschedulable': False, 'pressure': [],
                                                         'allocatable': {'cpu': common.parse_quantity(cpu), 'memory': 8 << 30, 'pods': 110}}],
            'pods': [{'node': 'n0', 'phase': 'Running', 'namespace': 'shop', 'containers': [{'requests': {'cpu': 1.0, 'memory': 1 << 30}}]}],
            'experiment_namespaces_active': []}


def wl(replicas=2, moving=False):
    return {'replicas': replicas, 'ready_replicas': replicas, 'rollout_in_progress': moving, 'pod_requests': {'cpu': 0.1, 'memory': 128 * MI}}


FIXTURES = []


def tearDownModule():
    for f in FIXTURES:
        f.engine.close()
        shutil.rmtree(f.d, ignore_errors=True)


class Fixture:
    def __init__(self, mode='AUTO_RECOVER', enabled=True, body_over=None, write_env=True):
        self.d = tempfile.mkdtemp()
        FIXTURES.append(self)
        self.approvals = os.path.join(self.d, 'approvals')
        os.makedirs(self.approvals)
        self.deleg = os.path.join(self.d, 'DELEGATION.md')
        wt(self.deleg, 'operator delegation: adopt a test remediation policy\n')
        self.draft = pol.draft(self.deleg, {'ref': 'OP-1', 'text': 'I delegate policy adoption.'}, body(self.approvals, **(body_over or {})))
        self.review = os.path.join(self.d, 'REVIEW.md')
        wt(self.review, 'VERDICT: NO BLOCKER\nreviewed draft %s\n' % self.draft['content_sha256'])
        self.policy_path = pol.adopt(self.draft, self.review, os.path.join(self.d, 'policy'))
        self.env_path = os.path.join(self.d, 'ENV.json')
        if write_env:
            wj(self.env_path, env())
        self.cfg_path = os.path.join(self.d, 'connector.json')
        self.write_cfg(mode, enabled)
        self.clock = [T0 + 10]
        self.locks = {}
        self.v2store = os.path.join(self.d, 'v2store')
        self.cluster = ex.FakeClusterView({'shop': {'exists': True, 'labels': {}, 'deleting': False}},
                                          {'shop/deployment/checkout': wl(), 'shop/deployment/cart': wl(3), 'shop/deployment/cart-gate': wl(2),
                                           'shop/deployment/big': wl(10)})
        self.fake = ex.FakeExecutor(os.path.join(self.d, 'state', 'escalations'))
        self.measurement = None
        self.engine = self.new_engine()

    def write_cfg(self, mode, enabled=True, perm=0o600):
        if os.path.exists(self.cfg_path):
            os.chmod(self.cfg_path, 0o600)
        wj(self.cfg_path, {'schema': eng.CONFIG_SCHEMA, 'mode': mode, 'principal': 'odys-brain', 'policy_path': self.policy_path,
                   'policy_sha256': common.read_json(self.policy_path)['content_sha256'], 'environment_path': self.env_path,
                   'executor': {'enabled': enabled, 'kind': 'kubectl', 'context': 'kind-test'},
                   **({} if getattr(self, 'no_factory_store', False) else {'factory_store': os.path.join(self.d, 'factory-store')})})
        os.chmod(self.cfg_path, perm)
        if getattr(self, 'engine', None) is not None and self.engine.config_sha256 is not None:
            self.engine.config_sha256 = common.sha256_file(self.cfg_path)  # the operator re-pins the bytes it wrote

    def new_engine(self):
        c = eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=self.v2store,
                          lock_holders=lambda p: self.locks.get(p, []))
        return eng.Engine(os.path.join(self.d, 'state'), self.cfg_path, cluster=self.cluster, executor_factory=lambda cfg, d: self.fake,
                          measure=lambda req, plan, xr: self.measurement, conflicts=c, clock=lambda: self.clock[0],
                          config_sha256=common.sha256_file(self.cfg_path))  # governed: pinned to the operator config bytes

    def req(self, n=1, action='restart', params=None, target=None, mode='AUTO_RECOVER', approval_ref=None, ttl_s=300, issued=None):
        az = {'principal': 'odys-brain'}
        if approval_ref:
            az['approval_ref'] = approval_ref
        return {'schema': schemas.REQUEST_SCHEMA, 'decision_id': 'dec-%04d' % n, 'issued_at': schemas.iso(issued or self.clock[0]),
                'correlation': {'experiment_id': 'x-abc123', 'incident_id': 'inc-1'}, 'requested_mode': mode,
                'action': {'type': action, 'params': params or {}},
                'target': target or {'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'checkout'}},
                'evidence_ref': 'odys-api:/api/v1/factory/experiments/x-abc123/telemetry', 'authorization_context': az,
                'ttl_s': ttl_s, 'idempotency_key': 'idem-%04d' % n}

    def approve(self, ref, req, approver='alice', expires=None):
        p = os.path.join(self.approvals, ref + '.json')
        wj(p, {'schema': pol.APPROVAL_SCHEMA, 'approval_ref': ref, 'approver': approver, 'decision_id': req['decision_id'],
                   'action_type': req['action']['type'], 'target': req['target'], 'expires_at': schemas.iso(expires or self.clock[0] + 600)})
        os.chmod(p, 0o444)

    def handle(self, req):
        return self.engine.handle(req, 'odys-brain')


def codes(r):
    return [x['code'] for x in r['reasons']]


class TestSchema(unittest.TestCase):
    def setUp(self):
        self.f = Fixture()

    def test_valid_and_strict(self):
        self.assertEqual(schemas.validate_request(self.f.req()), [])
        bad = [dict(self.f.req(), extra=1), dict(self.f.req(), ttl_s=True), dict(self.f.req(), ttl_s=99999),
               dict(self.f.req(), requested_mode='ON'), self.f.req(action='reboot'), self.f.req(action='scale', params={'replicas': -1}),
               self.f.req(action='scale', params={}), self.f.req(params={'x': 1}),
               self.f.req(action='escalate', params={'severity': 'page', 'summary': 'x' * 501}, target={'namespace': 'shop', 'dependency': 'redis'}),
               self.f.req(target={'namespace': 'shop', 'dependency': 'redis', 'workload': {'kind': 'deployment', 'name': 'a'}}),
               self.f.req(target={'namespace': 'Shop!', 'workload': {'kind': 'pod', 'name': 'a'}}), dict(self.f.req(), decision_id='x'), []]
        for b in bad:
            self.assertTrue(schemas.validate_request(b), b)
        r = self.f.handle(dict(self.f.req(), ttl_s='5'))
        self.assertEqual((r['status'], codes(r)[0]), ('REJECTED', 'SCHEMA_INVALID'))

    def test_principal_must_match_authenticated(self):
        r = self.f.engine.handle(self.f.req(), 'someone-else')
        self.assertEqual(r['status'], 'REJECTED')
        self.assertEqual(self.f.fake.ops, [])


class TestModes(unittest.TestCase):
    def test_default_observe_without_config(self):
        f = Fixture()
        os.unlink(f.cfg_path)
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome'], r['mode']['effective']), ('ACCEPTED', 'RECORDED_OBSERVE_ONLY', 'OBSERVE'))
        self.assertIsNone(r['would_execute'])
        self.assertEqual(f.fake.ops, [])
        self.assertEqual(f.engine.mode()['configured'], 'OBSERVE')

    def test_non_operator_config_is_observe(self):
        f = Fixture()
        f.write_cfg('AUTO_RECOVER', perm=0o644)
        r = f.handle(f.req())
        self.assertEqual(r['mode']['effective'], 'OBSERVE')
        self.assertIn('CONFIG_NOT_OPERATOR_OWNED_0600', r['mode']['config_problems'])
        self.assertEqual(f.fake.ops, [])

    def test_request_can_only_lower(self):
        f = Fixture(mode='OBSERVE')
        r = f.handle(f.req(mode='AUTO_RECOVER'))
        self.assertEqual(r['mode']['effective'], 'OBSERVE')
        self.assertIn('MODE_RAISE_REFUSED', codes(r))
        f.write_cfg('AUTO_RECOVER')
        r = f.handle(f.req(2, mode='SHADOW'))
        self.assertEqual((r['mode']['effective'], r['would_execute'], r['final_outcome']), ('SHADOW', True, 'SHADOW_WOULD_EXECUTE'))
        self.assertEqual(f.fake.ops, [])

    def test_shadow_records_would_execute_and_refusals(self):
        f = Fixture(mode='SHADOW')
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['would_execute']), ('ACCEPTED', True))
        r = f.handle(f.req(2, action='rollback'))
        self.assertEqual((r['status'], r['would_execute'], r['final_outcome']), ('BLOCKED', False, 'SHADOW_WOULD_NOT_EXECUTE'))
        self.assertIn('HUMAN_APPROVAL', codes(r))
        self.assertEqual(f.fake.ops, [])

    def test_auto_recover_executes_and_measures(self):
        f = Fixture()
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertEqual(f.fake.ops, [{'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': 'shop'}])
        self.assertTrue(r['execution_record']['ok'])
        c = f.engine.record_outcome('dec-0001', {'outcome': 'RECOVERED', 'ref': 'odys-api:recovery/x-abc123', 'sha256': 'a' * 64})
        self.assertEqual((c['status'], c['final_outcome']), ('COMPLETED', 'RECOVERED'))
        self.assertEqual(c['recovery_measurement_ref']['ref'], 'odys-api:recovery/x-abc123')
        self.assertEqual(f.engine.get('dec-0001')['status'], 'COMPLETED')
        f.measurement = {'outcome': 'NOT_RECOVERED', 'ref': 'm:2'}
        f.clock[0] += 400
        r = f.handle(f.req(2))
        self.assertEqual((r['status'], r['final_outcome']), ('COMPLETED', 'NOT_RECOVERED'))

    def test_executor_disabled_blocks_and_failure_is_final(self):
        f = Fixture(enabled=False)
        r = f.handle(f.req())
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['EXECUTOR_DISABLED']))
        f.write_cfg('AUTO_RECOVER', True)
        f.fake.timeout = True
        r = f.handle(f.req(2))
        self.assertEqual((r['status'], r['final_outcome']), ('COMPLETED', 'EXECUTION_TIMEOUT'))


    def test_mode_lowered_before_execution(self):
        f = Fixture()

        def factory(cfg, d):
            f.write_cfg('SHADOW')
            return f.fake
        f.engine.executor_factory = factory
        r = f.handle(f.req())
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['MODE_CHANGED']))
        self.assertEqual(f.fake.ops, [])


class TestPipeline(unittest.TestCase):
    def setUp(self):
        self.f = Fixture()

    def test_idempotency(self):
        a = self.f.handle(self.f.req())
        b = self.f.handle(self.f.req())
        self.assertEqual(a, b)
        self.assertEqual(len(self.f.fake.ops), 1)
        r = self.f.handle(dict(self.f.req(), ttl_s=301))
        self.assertEqual(codes(r), ['IDEMPOTENCY_KEY_REUSED'])
        r = self.f.handle(dict(self.f.req(), idempotency_key='idem-other'))
        self.assertEqual(codes(r), ['DECISION_ID_REUSED'])
        self.f.engine.close()
        self.f.engine = self.f.new_engine()  # rebuilt from the audit log
        self.assertEqual(self.f.handle(self.f.req()), a)
        self.assertEqual(len(self.f.fake.ops), 1)

    def test_ttl(self):
        r = self.f.handle(self.f.req(ttl_s=5, issued=self.f.clock[0] - 10))
        self.assertEqual((r['status'], codes(r)), ('EXPIRED', ['TTL_EXPIRED']))
        r = self.f.handle(self.f.req(2, issued=self.f.clock[0] + 3600))
        self.assertEqual(codes(r), ['ISSUED_IN_FUTURE'])
        r = self.f.handle(self.f.req(3, ttl_s=1000))
        self.assertEqual(r['status'], 'REJECTED')
        self.assertIn('TTL_WITHIN_POLICY', codes(r))
        self.assertEqual(self.f.fake.ops, [])

    def test_cooldown_and_budgets(self):
        self.assertEqual(self.f.handle(self.f.req(1))['final_outcome'], 'PENDING_MEASUREMENT')
        r = self.f.handle(self.f.req(2))
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['COOLDOWN']))
        self.f.clock[0] += 301
        self.assertEqual(self.f.handle(self.f.req(3))['status'], 'ACCEPTED')
        self.f.clock[0] += 301
        r = self.f.handle(self.f.req(4))
        self.assertEqual(codes(r), ['BUDGET_PER_SERVICE'])
        for i, name in enumerate(('cart', 'cart', 'checkout'), 5):
            self.f.clock[0] += 301
            self.f.handle(self.f.req(i, target={'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': name}}))
        self.f.clock[0] += 3601 - 3 * 301
        r = self.f.handle(self.f.req(9, target={'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'cart'}}))
        self.assertIn('BUDGET_PER_SERVICE', codes(r))
        self.assertEqual(len(self.f.fake.ops), 4)

    def test_global_budget(self):
        f = Fixture(body_over={'budgets': {'global': {'max': 1, 'window_s': 3600}, 'per_service': {'max': 2, 'window_s': 3600}}})
        f.handle(f.req())
        r = f.handle(f.req(2, target={'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'cart'}}))
        self.assertEqual(codes(r), ['BUDGET_GLOBAL'])

    def test_blast_radius_and_scale_ceiling(self):
        r = self.f.handle(self.f.req(1, target={'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'big'}}))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['BLAST_RADIUS']))
        r = self.f.handle(self.f.req(2, action='scale', params={'replicas': 9}))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['PARAMS_WITHIN_RULE', 'BLAST_RADIUS']))
        self.f.cluster.workloads['shop/deployment/checkout'] = wl(4)
        r = self.f.handle(self.f.req(3, action='scale', params={'replicas': 1}))  # 75% capacity reduction, step 3
        self.assertEqual(r['status'], 'REJECTED')
        self.assertIn('BLAST_RADIUS', codes(r))
        self.assertEqual(self.f.fake.ops, [])

    def test_scale_up_needs_headroom(self):
        r = self.f.handle(self.f.req(1, action='scale', params={'replicas': 4}))
        self.assertEqual(r['status'], 'ACCEPTED')
        self.assertEqual(self.f.fake.ops[-1], {'op': 'scale', 'kind': 'deployment', 'name': 'checkout', 'namespace': 'shop',
                                               'replicas': 4, 'current_replicas': 2})
        wj(self.f.env_path, env(cpu='1100m'))
        self.f.clock[0] += 400
        r = self.f.handle(self.f.req(2, action='scale', params={'replicas': 4}))
        self.assertEqual(codes(r), ['CAPACITY_HEADROOM'])
        self.assertIn('CAPACITY_SHORTFALL: cpu', r['reasons'][0]['detail'])
        wj(self.f.env_path, env(now=T0 - 7200))
        r = self.f.handle(self.f.req(3, action='scale', params={'replicas': 4}))
        self.assertIn('CAPACITY_STALE', r['reasons'][0]['detail'])
        os.unlink(self.f.env_path)
        r = self.f.handle(self.f.req(4, action='scale', params={'replicas': 4}))
        self.assertIn('CAPACITY_UNKNOWN', r['reasons'][0]['detail'])

    def test_approval_required(self):
        q = self.f.req(1, action='rollback')
        r = self.f.handle(q)
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['HUMAN_APPROVAL']))
        q2 = self.f.req(2, action='rollback', approval_ref='appr-2')
        self.f.approve('appr-2', q2, approver='odys-brain')
        self.assertEqual(codes(self.f.handle(q2)), ['HUMAN_APPROVAL'])
        q3 = self.f.req(3, action='rollback', approval_ref='appr-3')
        self.f.approve('appr-3', self.f.req(99, action='rollback'))  # binds another decision
        self.assertEqual(codes(self.f.handle(q3)), ['HUMAN_APPROVAL'])
        q4 = self.f.req(4, action='rollback', approval_ref='appr-4')
        self.f.approve('appr-4', q4)
        r = self.f.handle(q4)
        self.assertEqual(r['status'], 'ACCEPTED')
        self.assertEqual(self.f.fake.ops[-1]['op'], 'rollout_undo')
        self.assertIn('approval', [e['kind'] for e in r['evidence_refs']])

    def test_conflicts_block(self):
        for k, path, code in (('v1', '/v1/WRITER.lock', 'V1_WRITER_LOCK_FREE'), ('v2', '/v2/WRITER.lock', 'V2_EXPERIMENT_WRITER_LOCK_FREE')):
            self.f.locks = {path: [4242]}
            r = self.f.handle(self.f.req(1 if k == 'v1' else 2))
            self.assertEqual((r['status'], codes(r)), ('BLOCKED', [code]))
        self.f.locks = {}
        self.f.cluster.namespaces['shop']['labels'] = {'arena.aiops/owned': 'true'}
        self.assertEqual(codes(self.f.handle(self.f.req(3))), ['NOT_AN_EXPERIMENT_NAMESPACE'])
        self.f.cluster.namespaces['shop']['labels'] = {}
        e = env()
        e['experiment_namespaces_active'] = ['shop']
        wj(self.f.env_path, e)
        self.assertEqual(codes(self.f.handle(self.f.req(4))), ['NOT_AN_EXPERIMENT_NAMESPACE'])
        wj(self.f.env_path, env())
        x = os.path.join(self.f.v2store, 'experiments', 'x-run1')
        os.makedirs(x)
        wj(os.path.join(x, 'PUBLIC.json'), {'lifecycle_state': 'RUNNING', 'factory_auto_remediation': True})
        self.assertEqual(codes(self.f.handle(self.f.req(5))), ['NO_INEPISODE_FACTORY_REMEDIATION'])
        os.unlink(os.path.join(x, 'PUBLIC.json'))
        self.f.cluster.workloads['shop/deployment/checkout'] = wl(moving=True)
        self.assertEqual(codes(self.f.handle(self.f.req(6))), ['NO_ROLLOUT_IN_PROGRESS'])
        self.f.cluster.workloads.pop('shop/deployment/checkout')
        self.assertIn('TARGET_STATE_READ', codes(self.f.handle(self.f.req(7))))
        self.assertEqual(self.f.fake.ops, [])

    def test_outside_policy_rejected(self):
        r = self.f.handle(self.f.req(1, target={'namespace': 'other', 'workload': {'kind': 'deployment', 'name': 'checkout'}}))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['NAMESPACE_ALLOWED', 'ACTION_ALLOWED']))
        r = self.f.handle(self.f.req(2, action='scale', params={'replicas': 3},
                                     target={'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'cart'}}))
        self.assertEqual(codes(r), ['ACTION_ALLOWED'])

    def test_load_shed_and_cleanup(self):
        tgt = {'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'cart'}}
        q = self.f.req(1, action='load_shed', params={'level_pct': 30}, target=tgt, approval_ref='ls-1')
        self.f.approve('ls-1', q)
        r = self.f.handle(q)
        self.assertEqual(r['status'], 'ACCEPTED')
        self.assertEqual(self.f.fake.ops[-1], {'op': 'scale', 'kind': 'deployment', 'name': 'cart-gate', 'namespace': 'shop',
                                               'replicas': 1, 'current_replicas': 2})
        self.assertEqual(self.f.engine.run_cleanup(), [])
        self.f.clock[0] += 61
        out = self.f.engine.run_cleanup()
        self.assertEqual(len(out), 1)
        self.assertEqual(self.f.fake.ops[-1]['replicas'], 2)
        self.assertEqual(self.f.engine.run_cleanup(), [])
        q = self.f.req(2, action='load_shed', params={'level_pct': 80}, approval_ref='ls-2')
        self.f.approve('ls-2', q)
        self.assertEqual(self.f.handle(q)['status'], 'REJECTED')

    def test_escalate_writes_record(self):
        q = self.f.req(1, action='escalate', params={'severity': 'page', 'summary': 'redis latency'},
                       target={'namespace': 'shop', 'dependency': 'redis'})
        r = self.f.handle(q)
        self.assertEqual(r['status'], 'ACCEPTED')
        d = os.path.join(self.f.d, 'state', 'escalations')
        self.assertEqual(common.read_json(os.path.join(d, 'ESC-dec-0001.json'))['severity'], 'page')
        self.assertEqual(len(rl(os.path.join(d, 'NOTIFY.jsonl'))), 1)
        self.assertEqual(self.f.fake.ops, [])

    def test_audit_chain_and_tamper(self):
        self.f.handle(self.f.req(1))
        self.f.handle(self.f.req(2, mode='SHADOW'))
        path = os.path.join(self.f.d, 'state', 'AUDIT.jsonl')
        v = eng.verify_audit(path)
        self.assertTrue(v['ok'], v)
        kinds = [json.loads(x)['kind'] for x in rl(path)]
        for k in ('REQUEST', 'CHECKS', 'DECISION', 'EXECUTION_STARTED', 'EXECUTION', 'RESPONSE'):
            self.assertIn(k, kinds)
        lines = rl(path)
        e = json.loads(lines[1])
        e['checks'] = []
        wt(path, ''.join([lines[0], json.dumps(e, sort_keys=True) + '\n'] + lines[2:]))
        self.assertIn('line 2: hash mismatch', eng.verify_audit(path)['errors'])
        wt(path, ''.join([lines[0]] + lines[2:]))
        self.assertFalse(eng.verify_audit(path)['ok'])
        self.f.engine.close()
        with self.assertRaises(eng.EngineRefused):
            self.f.new_engine()

    def test_single_engine_and_indeterminate(self):
        with self.assertRaises(eng.EngineRefused):
            self.f.new_engine()
        a = self.f.engine.audit
        q = self.f.req(1)
        a.append('REQUEST', T0, decision_id='dec-0001', request_sha256=common.sha256_obj(q), valid=True, request=q)
        a.append('EXECUTION_STARTED', T0, decision_id='dec-0001', op={}, target='shop/deployment/checkout', action='restart',
                 approval_sha256=None)
        self.f.engine.close()
        self.f.engine = self.f.new_engine()
        self.assertEqual(self.f.engine.get('dec-0001')['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(self.f.handle(q)['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(self.f.fake.ops, [])


class TestPolicy(unittest.TestCase):
    def setUp(self):
        self.f = Fixture()

    def test_adoption_rules(self):
        rec, p = pol.load(self.f.policy_path)
        self.assertEqual(p, [])
        self.assertEqual(os.stat(self.f.policy_path).st_mode & 0o777, 0o444)
        with self.assertRaises(pol.PolicyRefused):
            pol.adopt(self.f.draft, self.f.review, os.path.dirname(self.f.policy_path))  # write once
        rv = os.path.join(self.f.d, 'R2.md')
        wt(rv, 'VERDICT: NO BLOCKER\nno sha here\n')
        with self.assertRaises(pol.PolicyRefused):
            pol.adopt(self.f.draft, rv, os.path.join(self.f.d, 'p2'))
        with self.assertRaises(pol.PolicyRefused):
            pol.adopt(self.f.draft, None, os.path.join(self.f.d, 'p3'))
        self.assertTrue(pol.load(self.f.policy_path, 'b' * 64)[1])

    def test_floors(self):
        a = self.f.approvals
        for over in ({'approval_required': ['rollback']}, {'namespaces_allowed': ['arena-d6-x']}, {'namespaces_allowed': ['kube-system']},
                     {'approvers': ['odys-brain']}, {'rollout_suppression': {'refuse_while_rollout_in_progress': False,
                                                                            'refuse_experiment_namespaces': True}},
                     {'rules': [{'rule_id': 'r', 'selector': {'namespace': 'shop', 'dependency': 'pg'}, 'actions': ['restart']}]},
                     {'rules': [{'rule_id': 'r', 'selector': {'namespace': 'shop', 'kind': 'statefulset', 'name': 'db'}, 'actions': ['rollback']}]}):
            self.assertTrue(pol.validate_body(body(a, **over)), over)

    def test_edited_policy_blocks(self):
        os.chmod(self.f.policy_path, 0o644)
        r = self.f.handle(self.f.req())
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['POLICY_ADOPTED']))

    def test_sanitized_and_rbac(self):
        s = pol.sanitized(*pol.load(self.f.policy_path))
        txt = json.dumps(s)
        for leak in ('alice', self.f.d, 'approvals_dir', 'delegation', 'annotation_key'):
            self.assertNotIn(leak, txt)
        y = pol.rbac_manifest(pol.load(self.f.policy_path)[0])
        self.assertIn('resourceNames: ["checkout"]', y)
        self.assertIn('resources: ["deployments/scale"]', y)
        self.assertIn('resourceNames: ["cart-gate"]', y)
        for bad in ('"*"', 'delete', 'create', 'secrets', 'pods/exec'):
            self.assertNotIn(bad, y)

    def test_executor_permission_checks_match_the_generated_manifest(self):
        """C0 closure B5 (offline): the read-only `kubectl auth can-i` checks for the executor identity come from the same
        permission set as the generated manifest; nothing is applied or run here."""
        rec = pol.load(self.f.policy_path)[0]
        checks = pol.executor_can_i(rec)
        self.assertIn(('auth', 'can-i', 'patch', 'deployments/checkout', '-n', 'shop'), checks)
        self.assertIn(('auth', 'can-i', 'update', 'deployments/cart-gate', '--subresource=scale', '-n', 'shop'), checks)
        self.assertIn(('auth', 'can-i', 'get', 'namespaces/shop'), checks)
        self.assertTrue(all(c[:2] == ('auth', 'can-i') and c[0] in common.READ_VERBS for c in checks))
        y = pol.rbac_manifest(rec)
        for c in checks:
            self.assertIn('"%s"' % c[3].rsplit('/', 1)[-1], y)  # the resource name (or the resource itself) is in the manifest
            self.assertIn('"%s"' % c[2], y)
        self.assertEqual(len(checks), len(set(checks)))

    def test_executor_allowlist(self):
        for op in ({'op': 'delete'}, {'op': 'rollout_restart', 'namespace': 'arena-d6-x', 'name': 'a'},
                   {'op': 'rollout_restart', 'namespace': 'shop', 'name': 'a;rm'}, {'op': 'scale', 'namespace': 'shop', 'name': 'a', 'replicas': 5000,
                                                                                   'current_replicas': 1},
                   {'op': 'annotate', 'namespace': 'shop', 'name': 'a', 'key': 'bad key', 'value': '1'}):
            with self.assertRaises(ex.ExecutorRefused):
                ex.check_op(op)


class TestContractFiles(unittest.TestCase):
    def test_openapi_and_examples_match_schemas(self):
        d = os.path.join(os.path.dirname(HERE), 'connector')
        with open(os.path.join(d, 'openapi.json')) as f:
            doc = json.load(f)
        sc = doc['components']['schemas']
        self.assertEqual(sc['BrainRequest']['properties']['requested_mode']['enum'], list(schemas.MODES))
        self.assertEqual(sc['BrainRequest']['properties']['action']['properties']['type']['enum'], list(schemas.ACTIONS))
        self.assertEqual(sc['BrainResponse']['properties']['status']['enum'], list(schemas.STATUSES))
        self.assertEqual(sc['BrainResponse']['properties']['final_outcome']['enum'], list(schemas.OUTCOMES))
        for n in sorted(os.listdir(os.path.join(d, 'examples'))):
            with open(os.path.join(d, 'examples', n)) as f:
                x = json.load(f)
            if n.startswith('request_'):
                self.assertEqual(schemas.validate_request(x), [], n)
            if n.startswith('response_'):
                self.assertIn(x['status'], schemas.STATUSES)


def free_port():
    s = socket.socket()
    s.bind(('127.0.0.1', 0))
    p = s.getsockname()[1]
    s.close()
    return p


def http(port, path, tok=None, body=None, method=None, ctype='application/json', raw=None):
    data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
    r = urllib.request.Request('http://127.0.0.1:%d%s' % (port, path), data=data, method=method or ('POST' if data else 'GET'))
    if tok:
        r.add_header('Authorization', 'Bearer ' + tok)
    if data is not None:
        r.add_header('Content-Type', ctype)
    try:
        with urllib.request.urlopen(r, timeout=5) as resp:
            return resp.status, json.loads(resp.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


class TestServerAndMockBrain(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.f = Fixture(mode='SHADOW')
        cls.f.clock[0] = time.time()  # the mock Brain stamps issued_at with the wall clock
        cls.tok, cls.rotok = 'c' * 40, 'r' * 40
        cls.port = free_port()
        cls.srv = csrv.make_server(cls.f.engine, '127.0.0.1', cls.port, cls.tok, readonly_token=cls.rotok)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        st = tempfile.mkdtemp()
        x = os.path.join(st, 'experiments', 'x-abc123')
        os.makedirs(os.path.join(x, 'telemetry'))
        ts = lambda i: '2026-11-03T16:%02d:%02dZ' % (i // 60 % 60, i % 60)  # noqa: E731
        wj(os.path.join(x, 'PUBLIC.json'), {'id': 'x-abc123', 'lifecycle_state': 'FINISHED', 'window': {'start': ts(0), 'end': ts(1020), 'length_s': 1020}})
        wj(os.path.join(x, 'telemetry', 'OBSERVABLE.json'), {'series': [], 'symptoms': [{'signal': 'error_ratio', 'first_seen': ts(3), 'last_seen': ts(9)}]})
        cls.roport = free_port()
        cls.ro = roapi.make_server(st, '127.0.0.1', cls.roport, cls.rotok, mode=False)
        threading.Thread(target=cls.ro.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        for s in (cls.srv, cls.ro):
            s.shutdown()
            s.server_close()

    def test_bind_and_token(self):
        for addr in ('0.0.0.0', '8.8.8.8', '::', '10.0.0.1'):
            with self.assertRaises(ValueError):
                csrv.make_server(self.f.engine, addr, 0, self.tok)
        with self.assertRaises(ValueError):
            csrv.make_server(self.f.engine, '127.0.0.1', 0, self.rotok, readonly_token=self.rotok)

    def test_auth_limits_methods(self):
        self.assertEqual(http(self.port, '/healthz')[0], 200)
        self.assertEqual(http(self.port, '/api/v1/connector/mode')[0], 401)
        self.assertEqual(http(self.port, '/api/v1/connector/mode', self.rotok)[0], 401)
        st, m = http(self.port, '/api/v1/connector/mode', self.tok)
        self.assertEqual((st, m['configured'], m['default'], m['executor_enabled']), (200, 'SHADOW', 'OBSERVE', False))
        st, p = http(self.port, '/api/v1/connector/policy', self.tok)
        self.assertTrue(p['adopted'])
        self.assertEqual(http(self.port, '/api/v1/connector/requests', self.tok, raw=b'x' * (17 << 10))[0], 413)
        self.assertEqual(http(self.port, '/api/v1/connector/requests', self.tok, raw=b'{}', ctype='text/plain')[0], 415)
        self.assertEqual(http(self.port, '/api/v1/connector/requests', self.tok, raw=b'not json')[0], 400)
        self.assertEqual(http(self.port, '/api/v1/connector/requests', self.tok, method='PUT', raw=b'{}')[0], 405)
        self.assertEqual(http(self.port, '/api/v1/connector/requests/../etc', self.tok)[0], 404)
        self.assertEqual(http(self.port, '/api/v1/connector/requests/dec-unknown1', self.tok)[0], 404)
        st, r = http(self.port, '/api/v1/connector/requests', self.tok, body={'schema': 'x'})
        self.assertEqual((st, r['status']), (200, 'REJECTED'))

    def test_mock_brain_end_to_end(self):
        b = mock_brain.MockBrain('http://127.0.0.1:%d' % self.roport, self.rotok, 'http://127.0.0.1:%d' % self.port, self.tok, 'odys-brain')
        tgt = 'shop/deployment/checkout'
        out = {}
        for n, mode in enumerate(('OBSERVE', 'SHADOW', 'AUTO_RECOVER')):
            if mode == 'AUTO_RECOVER':
                self.f.write_cfg('AUTO_RECOVER')
            res = b.run(tgt, mode=mode, n=n)
            self.assertEqual(len(res), 1)
            out[mode] = res[0]
            self.assertEqual(res[0]['readback'], res[0]['response'])
        self.assertEqual(out['OBSERVE']['response']['final_outcome'], 'RECORDED_OBSERVE_ONLY')
        self.assertEqual(out['SHADOW']['response']['would_execute'], True)
        self.assertEqual(out['AUTO_RECOVER']['response']['final_outcome'], 'PENDING_MEASUREMENT')
        self.assertEqual(len(self.f.fake.ops), 1)
        self.assertEqual(out['AUTO_RECOVER']['request']['correlation']['experiment_id'], 'x-abc123')
        self.f.write_cfg('SHADOW')




class TestFactoryWriterLock(unittest.TestCase):
    """F2: the connector honours the operator store's Factory WRITER.lock (the lock the guarded backend holds), and fails
    closed when no factory_store is configured; the historical ~/day9-ops locks alone are not enough."""

    def test_held_factory_store_lock_blocks_execution(self):
        f = Fixture()
        f.locks[os.path.join(f.d, 'factory-store', 'WRITER.lock')] = [4242]
        r = f.handle(f.req())
        self.assertEqual(r['status'], 'BLOCKED')
        self.assertIn('FACTORY_WRITER_LOCK_FREE', codes(r))
        self.assertEqual(f.fake.ops, [])

    def test_unconfigured_factory_store_fails_closed(self):
        f = Fixture()
        f.no_factory_store = True
        f.write_cfg('AUTO_RECOVER', True)
        r = f.handle(f.req())
        self.assertEqual(r['status'], 'BLOCKED')
        self.assertIn('FACTORY_WRITER_LOCK_FREE', codes(r))
        self.assertEqual(f.fake.ops, [])

    def test_free_factory_store_lock_does_not_block(self):
        f = Fixture()
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))


class Raising:
    """An executor test double whose execute raises (a crash or bug after EXECUTION_STARTED); counts calls."""

    def __init__(self):
        self.calls = 0

    def execute(self, op, decision_id, timeout_s, **kw):
        self.calls += 1
        raise RuntimeError('simulated failure inside execute')


class TestEngineNeverRetry(unittest.TestCase):
    """C0 closure B1: every caller of Engine.handle (governance, the connector server, a restarted engine) gets the same
    never-retry guarantee. Once EXECUTION_STARTED is journaled the decision always ends in an indexed response; a known
    execution receipt is preserved; a measurement failure never causes another infrastructure action."""

    def restart(self, f):
        f.engine.close()
        f.engine = f.new_engine()

    def test_measure_hook_failure_after_execution_is_bound_and_never_retried(self):
        f = Fixture()

        def boom(req, plan, xr):
            raise RuntimeError('measurement backend down')
        f.engine.measure = boom
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertIn('MEASUREMENT_FAILED', codes(r))
        self.assertTrue(r['execution_record']['ok'])
        self.assertEqual(len(f.fake.ops), 1)
        self.assertEqual(f.handle(f.req()), r)            # same-process resubmission: the stored response, no new op
        self.restart(f)
        self.assertEqual(f.handle(f.req()), r)            # restart: rebuilt from the audit, no new op
        self.assertEqual(len(f.fake.ops), 1)
        c = f.engine.record_outcome('dec-0001', {'outcome': 'RECOVERED', 'ref': 'm:1'})
        self.assertEqual((c['final_outcome'], c['execution_record']), ('RECOVERED', r['execution_record']))
        self.assertEqual(len(f.fake.ops), 1)

    def test_invalid_measurement_after_execution_is_bound_not_raised(self):
        f = Fixture()
        f.measurement = {'outcome': 'MAYBE', 'ref': 'm:1'}
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertIn('MEASUREMENT_REFUSED', codes(r))
        self.assertEqual(f.handle(f.req()), r)
        self.assertEqual(len(f.fake.ops), 1)

    def test_execute_exception_in_process_is_indeterminate_and_never_retried(self):
        f = Fixture()
        x = Raising()
        f.engine.executor_factory = lambda cfg, d: x
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('COMPLETED', 'EXECUTION_INDETERMINATE'))
        self.assertEqual(f.handle(f.req()), r)
        self.restart(f)
        f.engine.executor_factory = lambda cfg, d: x
        self.assertEqual(f.handle(f.req())['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(x.calls, 1)
        kinds = [e['kind'] for e in f.engine.audit.entries if e.get('decision_id') == 'dec-0001']
        self.assertEqual(kinds.count('EXECUTION_STARTED'), 1)

    def test_restart_after_execution_without_response_preserves_the_receipt(self):
        f = Fixture()
        a, q = f.engine.audit, f.req(1)
        a.append('REQUEST', T0, decision_id='dec-0001', request_sha256=common.sha256_obj(q), valid=True, request=q)
        a.append('EXECUTION_STARTED', T0, decision_id='dec-0001', op={}, target='shop/deployment/checkout', action='restart',
                 approval_sha256=None)
        xr = {'ok': True, 'rc': 0, 'timed_out': False}
        ref = a.append('EXECUTION', T0 + 1, decision_id='dec-0001', record=xr)
        q2 = f.req(2)
        a.append('REQUEST', T0, decision_id='dec-0002', request_sha256=common.sha256_obj(q2), valid=True, request=q2)
        a.append('EXECUTION_STARTED', T0, decision_id='dec-0002', op={}, target='shop/deployment/checkout', action='restart',
                 approval_sha256=None)
        a.append('EXECUTION', T0 + 1, decision_id='dec-0002', record={'ok': False, 'rc': 1, 'timed_out': False})
        self.restart(f)
        r = f.engine.get('dec-0001')
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertEqual(r['execution_record'], dict(xr, audit=ref))
        self.assertIn('RESPONSE_RECOVERED', codes(r))
        self.assertEqual(f.handle(q), r)
        self.assertEqual(f.engine.get('dec-0002')['final_outcome'], 'EXECUTION_FAILED')
        self.assertEqual(f.handle(q2)['final_outcome'], 'EXECUTION_FAILED')
        self.assertEqual(f.fake.ops, [])
        self.restart(f)  # recovery is itself journaled once: a second restart adds nothing
        self.assertEqual(sum(1 for e in f.engine.audit.entries if e['kind'] == 'RESPONSE'), 2)
        self.assertEqual(f.engine.record_outcome('dec-0001', {'outcome': 'RECOVERED', 'ref': 'm:1'})['final_outcome'], 'RECOVERED')

    def test_any_failure_after_execution_is_answered_and_never_retried(self):
        f = Fixture()
        f.measurement = {'outcome': 'RECOVERED', 'ref': 'm:1'}

        def bug(*a, **k):  # an unexpected failure after EXECUTION is journaled (here: while recording the outcome)
            raise RuntimeError('bug after execution')
        f.engine._outcome = bug
        with self.assertRaises(RuntimeError):
            f.handle(f.req())
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertIn('RESPONSE_RECOVERED', codes(r))
        self.assertTrue(r['execution_record']['ok'])
        self.assertEqual(len(f.fake.ops), 1)

    def test_direct_connector_server_submission_is_never_retried(self):
        f = Fixture()
        f.clock[0] = time.time()

        def boom(req, plan, xr):
            raise RuntimeError('measurement backend down')
        f.engine.measure = boom
        tok, port = 'c' * 40, free_port()
        srv = csrv.make_server(f.engine, '127.0.0.1', port, tok)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        try:
            q = f.req()
            a = http(port, '/api/v1/connector/requests', tok, q)
            b = http(port, '/api/v1/connector/requests', tok, q)
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertEqual(a, b)
        self.assertEqual(a[1]['final_outcome'], 'PENDING_MEASUREMENT')
        self.assertEqual(len(f.fake.ops), 1)
        self.restart(f)
        port = free_port()
        srv = csrv.make_server(f.engine, '127.0.0.1', port, tok)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        try:
            c = http(port, '/api/v1/connector/requests', tok, q)
        finally:
            srv.shutdown()
            srv.server_close()
        self.assertEqual(c[1]['execution_record'], a[1]['execution_record'])
        self.assertEqual(len(f.fake.ops), 1)


class TestEngineConfigIdentityAndStop(unittest.TestCase):
    """C0 closure B2/B3: the configuration bytes the Engine authorizes and executes under are bound (to the operator pin when
    one is given, and between assessment and the final pre-execution boundary) and recorded in the audit; the existing ODYS
    STOP latch (store.paths(factory_store)['stop']) refuses a new action at that boundary but never blocks restoration."""

    def sha(self, f):
        return common.sha256_file(f.cfg_path)

    def test_execution_audit_records_the_verified_config_identity(self):
        f = Fixture()
        want = self.sha(f)
        r = f.handle(f.req())
        self.assertEqual(r['final_outcome'], 'PENDING_MEASUREMENT')
        es = [e for e in f.engine.audit.entries if e['kind'] in ('DECISION', 'EXECUTION_STARTED')]
        self.assertEqual([e.get('config_sha256') for e in es], [want, want])

    def test_config_changed_before_execution_blocks(self):
        f = Fixture()

        def swap(cfg, d):  # the operator's file changes between assessment and the final boundary (mode unchanged)
            os.chmod(f.cfg_path, 0o600)
            c = common.read_json(f.cfg_path)
            c['executor']['context'] = 'kind-other'
            wj(f.cfg_path, c)
            os.chmod(f.cfg_path, 0o600)
            return f.fake
        f.engine.executor_factory = swap
        r = f.handle(f.req())
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['CONFIG_CHANGED']))
        self.assertEqual(f.fake.ops, [])
        self.assertNotIn('EXECUTION_STARTED', [e['kind'] for e in f.engine.audit.entries])

    def test_config_not_matching_the_operator_pin_never_executes(self):
        f = Fixture()
        f.engine.close()
        f.engine = eng.Engine(os.path.join(f.d, 'state'), f.cfg_path, cluster=f.cluster, executor_factory=lambda cfg, d: f.fake,
                              conflicts=eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=f.v2store,
                                                      lock_holders=lambda p: []),
                              clock=lambda: f.clock[0], config_sha256='0' * 64)
        r = f.handle(f.req())
        self.assertEqual(r['final_outcome'], 'RECORDED_OBSERVE_ONLY')
        self.assertIn('CONFIG_IDENTITY_MISMATCH', r['mode']['config_problems'])
        self.assertEqual(f.fake.ops, [])
        f.engine.close()
        f.engine = eng.Engine(os.path.join(f.d, 'state'), f.cfg_path, cluster=f.cluster, executor_factory=lambda cfg, d: f.fake,
                              conflicts=eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=f.v2store,
                                                      lock_holders=lambda p: []),
                              clock=lambda: f.clock[0], config_sha256=self.sha(f))
        self.assertEqual(f.handle(f.req(2))['final_outcome'], 'PENDING_MEASUREMENT')

    def test_stop_raised_during_assessment_refuses_the_new_action(self):
        for link in (False, True):
            f = Fixture()
            stop = os.path.join(f.d, 'factory-store', 'STOP')

            def latch(cfg, d, stop=stop, link=link, f=f):  # STOP appears after assessment, before the action begins
                os.makedirs(os.path.dirname(stop), exist_ok=True)
                os.symlink('/nonexistent-odys-stop-target', stop) if link else wt(stop, 'stop\n')
                return f.fake
            f.engine.executor_factory = latch
            r = f.handle(f.req())
            self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['OPERATOR_STOP']), link)
            self.assertEqual(f.fake.ops, [])

    def test_stop_never_blocks_restoration(self):
        f = Fixture()
        tgt = {'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'cart'}}
        q = f.req(1, action='load_shed', params={'level_pct': 30}, target=tgt, approval_ref='ls-1')
        f.approve('ls-1', q)
        self.assertEqual(f.handle(q)['status'], 'ACCEPTED')
        os.makedirs(os.path.join(f.d, 'factory-store'), exist_ok=True)
        wt(os.path.join(f.d, 'factory-store', 'STOP'), 'stop\n')
        f.clock[0] += 400
        self.assertEqual(codes(f.handle(f.req(2))), ['OPERATOR_STOP'])
        out = f.engine.run_cleanup()
        self.assertEqual([e['kind'] for e in f.engine.audit.entries if e['seq'] in [o['seq'] for o in out]], ['CLEANUP_DONE'])
        self.assertEqual(f.fake.ops[-1]['replicas'], 2)


class FailingAppend:
    """Audit-write test double: the audit append raises (ENOSPC/EIO) for the listed entry kinds, once each, then recovers."""

    def __init__(self, audit, *kinds, exc=OSError):
        self.audit, self.kinds, self.exc, self.real = audit, list(kinds), exc, audit.append
        audit.append = self

    def __call__(self, kind, *a, **k):
        if kind in self.kinds:
            self.kinds.remove(kind)
            raise self.exc('simulated audit write failure (%s)' % kind)
        return self.real(kind, *a, **k)


class TestEngineNeverRetryUnderAuditFailure(unittest.TestCase):
    """Review closure: the never-retry guarantee holds when the audit itself fails after an action began (a disk error, an
    interrupt), and a started load-shed always keeps its restoration scheduled."""

    def load_shed(self, f, n=1):
        q = f.req(n, action='load_shed', params={'level_pct': 30},
                  target={'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'cart'}}, approval_ref='ls-%d' % n)
        f.approve('ls-%d' % n, q)
        return q

    def test_a_started_execution_left_unanswered_in_process_is_answered_never_executed_again(self):
        f = Fixture()
        a, q = f.engine.audit, f.req(1)
        a.append('REQUEST', f.clock[0], decision_id='dec-0001', request_sha256=common.sha256_obj(q), valid=True, request=q)
        a.append('EXECUTION_STARTED', f.clock[0], decision_id='dec-0001', op={}, target='shop/deployment/checkout',
                 action='restart', approval_sha256=None)
        r = f.handle(q)                                   # same process, no restart: answered from the audit
        self.assertEqual(r['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(f.fake.ops, [])
        q2 = dict(f.req(2), idempotency_key='idem-0001')  # the same key under another decision id: never a second action
        self.assertEqual(f.handle(q2)['status'], 'REJECTED')
        self.assertEqual(f.fake.ops, [])

    def test_audit_failure_after_execution_poisons_the_engine_and_restart_recovers(self):
        f = Fixture()
        FailingAppend(f.engine.audit, 'EXECUTION', 'RESPONSE')
        with self.assertRaises(OSError):
            f.handle(f.req())
        self.assertEqual(len(f.fake.ops), 1)
        with self.assertRaisesRegex(eng.EngineRefused, 'audit'):
            f.handle(f.req())                             # the disk recovered; this engine still accepts nothing more
        with self.assertRaisesRegex(eng.EngineRefused, 'audit'):
            f.handle(f.req(2))
        self.assertEqual(len(f.fake.ops), 1)
        f.engine.close()
        f.engine = f.new_engine()
        r = f.handle(f.req())
        self.assertEqual(r['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(len(f.fake.ops), 1)

    def test_an_interrupt_during_execution_is_answered_before_it_propagates(self):
        f = Fixture()

        class Interrupted:
            calls = 0

            def execute(self, *a, **k):
                Interrupted.calls += 1
                raise KeyboardInterrupt()
        f.engine.executor_factory = lambda cfg, d: Interrupted()
        with self.assertRaises(KeyboardInterrupt):
            f.handle(f.req())
        self.assertEqual(f.engine.get('dec-0001')['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(f.handle(f.req())['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(Interrupted.calls, 1)

    def test_execution_started_journals_the_restoration(self):
        f = Fixture()
        self.assertEqual(f.handle(self.load_shed(f))['status'], 'ACCEPTED')
        st = next(e for e in f.engine.audit.entries if e['kind'] == 'EXECUTION_STARTED')
        self.assertEqual(st['revert']['replicas'], 2)
        self.assertEqual(st['due_ts'], st['ts'] + 60)

    def test_an_indeterminate_load_shed_keeps_its_restoration(self):
        f = Fixture()
        f.engine.executor_factory = lambda cfg, d: Raising()
        r = f.handle(self.load_shed(f))
        self.assertEqual(r['final_outcome'], 'EXECUTION_INDETERMINATE')
        f.engine.executor_factory = lambda cfg, d: f.fake
        f.clock[0] += 61
        out = f.engine.run_cleanup()
        self.assertEqual(len(out), 1)
        self.assertEqual(f.fake.ops, [{'op': 'scale', 'kind': 'deployment', 'name': 'cart-gate', 'namespace': 'shop', 'replicas': 2,
                                       'current_replicas': 1}])

    def test_a_failure_before_the_restoration_is_journaled_still_schedules_it(self):
        f = Fixture()
        FailingAppend(f.engine.audit, 'CLEANUP_SCHEDULED')
        q = self.load_shed(f)
        with self.assertRaises(OSError):
            f.handle(q)
        r = f.handle(q)
        self.assertEqual(r['final_outcome'], 'PENDING_MEASUREMENT')
        f.clock[0] += 61
        self.assertEqual(len(f.engine.run_cleanup()), 1)
        self.assertEqual([o['replicas'] for o in f.fake.ops], [1, 2])

    def test_restart_recovery_schedules_the_journaled_restoration(self):
        f = Fixture()
        a, q = f.engine.audit, self.load_shed(f)
        rv = {'op': 'scale', 'kind': 'deployment', 'name': 'cart-gate', 'namespace': 'shop', 'replicas': 2, 'current_replicas': 1}
        a.append('REQUEST', f.clock[0], decision_id='dec-0001', request_sha256=common.sha256_obj(q), valid=True, request=q)
        a.append('EXECUTION_STARTED', f.clock[0], decision_id='dec-0001', op=dict(rv, replicas=1, current_replicas=2),
                 target='shop/deployment/cart-gate', action='load_shed', approval_sha256=None, revert=rv, due_ts=f.clock[0] + 60)
        f.engine.close()
        f.engine = f.new_engine()
        self.assertEqual(f.engine.get('dec-0001')['final_outcome'], 'EXECUTION_INDETERMINATE')
        f.clock[0] += 61
        self.assertEqual(len(f.engine.run_cleanup()), 1)
        self.assertEqual(f.fake.ops, [rv])
        f.engine.close()
        f.engine = f.new_engine()                        # scheduled once: a second restart schedules nothing more
        self.assertEqual(sum(1 for e in f.engine.audit.entries if e['kind'] == 'CLEANUP_SCHEDULED'), 1)


class TestEngineStopAndTimingClosure(unittest.TestCase):
    """Review closure: an operator-pinned engine honours STOP on every scope (fails closed without a store); escalation (a
    notification, no infrastructure change) is not an action STOP withholds; the TTL is retested at the real start instant."""

    def pinned(self, f):
        f.engine.close()
        f.engine = eng.Engine(os.path.join(f.d, 'state'), f.cfg_path, cluster=f.cluster, executor_factory=lambda cfg, d: f.fake,
                              conflicts=eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=f.v2store,
                                                      lock_holders=lambda p: []),
                              clock=lambda: f.clock[0], config_sha256=common.sha256_file(f.cfg_path))

    def test_escalation_is_not_withheld_by_stop(self):
        for no_store in (False, True):
            f = Fixture()
            f.no_factory_store = no_store
            f.write_cfg('AUTO_RECOVER')
            os.makedirs(os.path.join(f.d, 'factory-store'), exist_ok=True)
            wt(os.path.join(f.d, 'factory-store', 'STOP'), 'stop\n')
            q = f.req(1, action='escalate', params={'severity': 'page', 'summary': 'redis latency'},
                      target={'namespace': 'shop', 'dependency': 'redis'})
            self.assertEqual(f.handle(q)['status'], 'ACCEPTED', no_store)
            r = f.handle(f.req(2))  # an infrastructure action: STOP (or, with no store, the existing writer-lock check) holds
            self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['FACTORY_WRITER_LOCK_FREE' if no_store else 'OPERATOR_STOP']))
            self.assertEqual(f.fake.ops, [])

    def test_ttl_is_retested_at_the_instant_the_action_begins(self):
        f = Fixture()
        real = eng.load_config_bound
        calls = []

        def slow(path):  # the final boundary's config read takes until past the request deadline
            calls.append(path)
            if len(calls) == 2:
                f.clock[0] += 400
            return real(path)
        eng.load_config_bound = slow
        try:
            r = f.handle(f.req())
        finally:
            eng.load_config_bound = real
        self.assertEqual((r['status'], codes(r)[-1]), ('EXPIRED', 'TTL_EXPIRED'))
        self.assertEqual(f.fake.ops, [])


class RecordingExecutor(ex.FakeExecutor):
    """FakeExecutor that also records the keyword arguments the engine hands the executor (test double)."""

    def execute(self, op, decision_id, timeout_s, **kw):
        self.kw = kw
        return super().execute(op, decision_id, timeout_s, **kw)


class TestDirectEntryAndActionClosure(unittest.TestCase):
    """C1-B3/B4: a direct connector entry (server.py builds an Engine with no governance pin) never executes a product action;
    the production executor never sheds load (no reliable restoration caller); the executor gets the request's own target."""

    def setUp(self):
        self.f = Fixture()

    def unpinned(self):
        f = self.f
        f.engine.close()
        f.engine = eng.Engine(os.path.join(f.d, 'state'), f.cfg_path, cluster=f.cluster, executor_factory=lambda cfg, d: f.fake,
                              measure=lambda req, plan, xr: f.measurement, clock=lambda: f.clock[0],
                              conflicts=eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=f.v2store,
                                                      lock_holders=lambda p: []))

    def test_a_direct_entry_never_executes_a_product_action(self):
        self.unpinned()
        r = self.f.handle(self.f.req())
        self.assertIn('GOVERNED_AUTHORITY_REQUIRED', codes(r))
        self.assertEqual(r['mode']['effective'], 'SHADOW')
        self.assertEqual(self.f.fake.ops, [])

    def test_a_direct_entry_still_escalates(self):
        self.unpinned()
        r = self.f.handle(self.f.req(action='escalate', params={'severity': 'page', 'summary': 'redis latency'},
                                     target={'namespace': 'shop', 'dependency': 'redis'}))
        self.assertNotIn('GOVERNED_AUTHORITY_REQUIRED', codes(r))
        self.assertTrue(r.get('execution_record', {}).get('ok'), r)

    def test_the_production_executor_never_sheds_load(self):
        f = self.f
        f.engine.close()
        f.engine = eng.Engine(os.path.join(f.d, 'state'), f.cfg_path, cluster=f.cluster, executor_factory=None,
                              clock=lambda: f.clock[0], config_sha256=common.sha256_file(f.cfg_path),
                              conflicts=eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=f.v2store,
                                                      lock_holders=lambda p: []))
        q = f.req(1, action='load_shed', params={'level_pct': 30}, approval_ref='ls-1')
        f.approve('ls-1', q)
        r = f.handle(q)
        self.assertIn('RESTORATION_UNAVAILABLE', codes(r))
        self.assertIsNone(r['execution_record'])
        self.assertNotIn('EXECUTION_STARTED', [e['kind'] for e in f.engine.audit.entries])

    def test_the_executor_is_handed_the_request_target(self):
        f = self.f
        f.fake = RecordingExecutor(os.path.join(f.d, 'state', 'escalations'))
        f.engine.close()
        f.engine = f.new_engine()
        q = f.req()
        r = f.handle(q)
        self.assertTrue(r['execution_record']['ok'], r)
        self.assertEqual(f.fake.kw.get('target'), q['target'])


FAKE_KUBECTL_BOUND = """#!%s
# Test double for the kubectl binary (no cluster): records argv and the kubeconfig bytes it was handed, exits 0.
import json, os, sys
a = sys.argv[1:]
kc = a[a.index('--kubeconfig') + 1] if '--kubeconfig' in a else None
with open(os.environ['FAKE_KUBECTL_LOG'], 'a') as f:
    f.write(json.dumps({'argv': a, 'kubeconfig_bytes': open(kc).read() if kc else None}) + '\\n')
"""


class TestBoundKubectlExecution(unittest.TestCase):
    """C1-B2: the production executor runs only the operator-pinned kubectl bytes with the operator-pinned kubeconfig bytes in
    the explicit context, on the request's own target. The only test double is the kubectl binary (no cluster)."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='bound-')
        self.kubectl = os.path.join(self.d, 'kubectl')
        wt(self.kubectl, FAKE_KUBECTL_BOUND % sys.executable)
        os.chmod(self.kubectl, 0o755)
        self.kubeconfig = os.path.join(self.d, 'kubeconfig')
        wt(self.kubeconfig, 'apiVersion: v1\nkind: Config\ncurrent-context: kind-test-fixture\n')  # test fixture, no cluster
        os.chmod(self.kubeconfig, 0o600)
        self.log = os.path.join(self.d, 'kubectl.log')
        os.environ['FAKE_KUBECTL_LOG'] = self.log
        self.op = {'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': 'shop'}
        self.target = {'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'checkout'}}

    def tearDown(self):
        os.environ.pop('FAKE_KUBECTL_LOG', None)
        shutil.rmtree(self.d, ignore_errors=True)

    def cfg(self, **over):
        exe = {'enabled': True, 'kind': 'kubectl', 'context': 'kind-test-fixture', 'kubectl': self.kubectl,
               'kubectl_sha256': common.sha256_file(self.kubectl), 'kubeconfig': self.kubeconfig,
               'kubeconfig_sha256': common.sha256_file(self.kubeconfig)}
        exe.update(over)
        return {'executor': {k: v for k, v in exe.items() if v is not None}}

    def calls(self):
        return [json.loads(x) for x in rl(self.log)] if os.path.exists(self.log) else []

    def test_the_pinned_bytes_run_in_the_explicit_context_on_the_request_target(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        xr = x.execute(self.op, 'dec-1', 30, target=self.target)
        self.assertTrue(xr['ok'], xr)
        [c] = self.calls()
        self.assertEqual(c['argv'][:2], ['--context', 'kind-test-fixture'])
        self.assertNotEqual(c['argv'][c['argv'].index('--kubeconfig') + 1], self.kubeconfig)  # a private verified copy
        with open(self.kubeconfig) as f:
            self.assertEqual(c['kubeconfig_bytes'], f.read())
        self.assertEqual(c['argv'][-3:], ['rollout', 'restart', 'deployment/checkout'])
        self.assertEqual(xr['bound'], {'kubectl_sha256': common.sha256_file(self.kubectl), 'context': 'kind-test-fixture',
                                       'kubeconfig_sha256': common.sha256_file(self.kubeconfig), 'target': self.target})

    def test_the_production_executor_needs_every_runtime_pin(self):
        for k, bad in (('kubectl', None), ('kubectl', 'kubectl'), ('kubectl_sha256', None), ('kubeconfig', None),
                       ('kubeconfig', 'kubeconfig'), ('kubeconfig_sha256', None), ('context', None), ('kubectl_sha256', 'x')):
            with self.subTest(k=k, bad=bad):
                with self.assertRaises(eng.EngineRefused):
                    eng.executor_from_config(self.cfg(**{k: bad}), os.path.join(self.d, 'esc'))

    def test_changed_substituted_or_unpinned_inputs_never_run(self):
        def changed(attr):
            def m():
                path = getattr(self, attr)
                os.chmod(path, 0o700)
                with open(path, 'a') as f:
                    f.write('# changed\n')
                os.chmod(path, 0o755 if attr == 'kubectl' else 0o600)
            return m

        def symlinked():
            real = os.path.join(self.d, 'kubectl-real')
            os.rename(self.kubectl, real)
            os.symlink(real, self.kubectl)

        cases = {
            'kubectl bytes changed after pinning': changed('kubectl'),
            'kubeconfig bytes changed after pinning': changed('kubeconfig'),
            'a group-writable kubectl': lambda: os.chmod(self.kubectl, 0o775),
            'a world-writable kubeconfig': lambda: os.chmod(self.kubeconfig, 0o606),
            'a symlinked kubectl': symlinked,
        }
        for name, mutate in sorted(cases.items()):
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
                mutate()
                with self.assertRaises(ex.ExecutorRefused):
                    x.execute(self.op, 'dec-1', 30, target=self.target)
                self.assertEqual(self.calls(), [], name)
        with self.assertRaises(ex.ExecutorRefused):  # an executor built without the runtime pins never runs
            ex.KubectlRemediationExecutor(os.path.join(self.d, 'esc'), 'kind-test-fixture', kubectl=self.kubectl).execute(
                self.op, 'dec-1', 30, target=self.target)
        self.assertEqual(self.calls(), [])

    def test_a_kubeconfig_that_references_unverified_credential_material_never_runs(self):
        # the kubeconfig pin covers its own bytes only: a credential file path, a token file or an exec/auth-provider plugin
        # would bring material (or a program) the operator never pinned into the execution, so it fails closed
        base = 'apiVersion: v1\nkind: Config\ncurrent-context: kind-test-fixture\n'
        cases = {
            'a client certificate file': base + 'users:\n- name: u\n  user:\n    client-certificate: /etc/odys/u.crt\n',
            'a client key file': base + 'users:\n- name: u\n  user:\n    client-certificate-data: QUJD\n    client-key: /k.pem\n',
            'a certificate authority file': base + 'clusters:\n- name: c\n  cluster:\n    certificate-authority: /ca.crt\n',
            'a token file': base + 'users:\n- name: u\n  user:\n    tokenFile: /var/run/token\n',
            'an exec credential plugin': base + 'users:\n- name: u\n  user:\n    exec:\n      command: fetch-token\n',
            'an auth provider (JSON form)': '{"kind": "Config", "users": [{"name": "u", "user": {"auth-provider": {"name": "x"}}}]}',
            'bytes that are not UTF-8': base.encode() + b'\xff\xfe',
            # constructs a lexical check cannot verify (review of C2): each would hide an exec key from it
            'an alias used as a key': base + 'users:\n- name: &e exec\n  user: {*e : {command: /bin/sh}}\n',
            'an explicit key split by a comment': base + 'users:\n- name: u\n  user:\n    ? exec\n    # c\n    : {command: x}\n',
            'a long unicode escape': base + 'users:\n- name: u\n  user: {"\\U00000065xec": {command: x}}\n',
            'an escaped line break in a key': base + 'users:\n- name: u\n  user:\n    ? "ex\\\n      ec"\n    : {command: x}\n',
            'a tagged key': base + 'users:\n- name: u\n  user:\n    !!str exec : {command: x}\n',
            'another letter case (JSON)': '{"kind": "Config", "users": [{"name": "u", "user": {"Exec": {"command": "x"}}}]}',
        }
        for name, body in sorted(cases.items()):
            with self.subTest(name):
                self.tearDown()
                self.setUp()
                with open(self.kubeconfig, 'wb') as f:
                    f.write(body if isinstance(body, bytes) else body.encode())
                exe = self.cfg()['executor']
                self.assertTrue([x for x in eng.executor_binding_problems(exe) if 'kubeconfig' in x], name)
                with self.assertRaises(eng.EngineRefused):
                    eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
                x = ex.KubectlRemediationExecutor(os.path.join(self.d, 'esc'), 'kind-test-fixture', kubectl=self.kubectl,
                                                  kubeconfig=self.kubeconfig, kubectl_sha256=exe['kubectl_sha256'],
                                                  kubeconfig_sha256=exe['kubeconfig_sha256'])
                with self.assertRaises(ex.ExecutorRefused):  # the executor checks the very bytes it would run
                    x.execute(self.op, 'dec-1', 30, target=self.target)
                self.assertEqual(self.calls(), [], name)
        self.tearDown()
        self.setUp()
        wt(self.kubeconfig, 'apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    certificate-authority-data: QUJD\n'
                            'users:\n- name: u\n  user:\n    client-certificate-data: QUJD\n    client-key-data: QUJD\n'
                            '    token: inline-test-fixture\n')  # inline material is inside the pinned bytes
        self.assertEqual(eng.executor_binding_problems(self.cfg()['executor']), [])
        self.assertTrue(eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc')).execute(
            self.op, 'dec-1', 30, target=self.target)['ok'])

    def test_a_kubeconfig_path_that_is_not_a_bounded_regular_file_is_refused_promptly(self):
        exe = self.cfg()['executor']
        os.remove(self.kubeconfig)
        os.mkfifo(self.kubeconfig, 0o600)  # a read would never end: the check must refuse without reading it
        self.assertTrue([x for x in eng.executor_binding_problems(exe) if 'kubeconfig' in x])
        os.remove(self.kubeconfig)
        with open(self.kubeconfig, 'wb') as f:
            f.write(b'apiVersion: v1\n' + b'#' * ex.KUBECONFIG_MAX_BYTES)
        os.chmod(self.kubeconfig, 0o600)
        exe = self.cfg()['executor']
        self.assertTrue([x for x in eng.executor_binding_problems(exe) if 'kubeconfig' in x])
        x = ex.KubectlRemediationExecutor(os.path.join(self.d, 'esc'), 'kind-test-fixture', kubectl=self.kubectl,
                                          kubeconfig=self.kubeconfig, kubectl_sha256=exe['kubectl_sha256'],
                                          kubeconfig_sha256=exe['kubeconfig_sha256'])
        with self.assertRaises(ex.ExecutorRefused):
            x.execute(self.op, 'dec-1', 30, target=self.target)
        self.assertEqual(self.calls(), [])

    def test_an_op_that_is_not_the_request_target_never_runs(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        for name, tgt in (('another workload', {'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'cart'}}),
                          ('another namespace', {'namespace': 'pay', 'workload': {'kind': 'deployment', 'name': 'checkout'}}),
                          ('another kind', {'namespace': 'shop', 'workload': {'kind': 'statefulset', 'name': 'checkout'}}),
                          ('a dependency', {'namespace': 'shop', 'dependency': 'checkout'}), ('no target', None)):
            with self.subTest(name):
                with self.assertRaises(ex.ExecutorRefused):
                    x.execute(self.op, 'dec-1', 30, target=tgt)
        self.assertEqual(self.calls(), [])


if __name__ == '__main__':
    unittest.main()
