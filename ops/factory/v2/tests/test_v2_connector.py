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

    def new_engine(self):
        c = eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=self.v2store,
                          lock_holders=lambda p: self.locks.get(p, []))
        return eng.Engine(os.path.join(self.d, 'state'), self.cfg_path, cluster=self.cluster, executor_factory=lambda cfg, d: self.fake,
                          measure=lambda req, plan, xr: self.measurement, conflicts=c, clock=lambda: self.clock[0])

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

if __name__ == '__main__':
    unittest.main()
