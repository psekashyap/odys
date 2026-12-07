"""Tests for the remediation connector: the engine under the one tiered policy and the one executor (stdlib unittest; no cluster).

  python3 -B -m unittest factory/tests/test_connector.py
Every executor here is FakeExecutor (or a fake kubectl binary); every cluster read is FakeClusterView; lock holders are faked.
"""
import base64
import copy
import json
import os
import shutil
import socket
import sys
import tempfile
import threading
import time
import unittest
from unittest import mock
import urllib.error
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common, store as store_mod  # noqa: E402
from factory.connector import approvals as appr, engine as eng, executor as ex, policy as pol, schemas  # noqa: E402

T0 = 1793664000  # 2026-11-03T00:00:00Z
MI = 1 << 20
NS = 'arena-ep1'
OWNED = {'exists': True, 'deleting': False, 'labels': dict(pol.OWNER_LABELS)}


class WorldsView(ex.FakeClusterView):
    """Every request names its own episode, and the engine acts only in that episode's namespace arena-<episode>
    (EPISODE_NAMESPACE): an arena-* namespace the test did not set is the fixture world NS under another name (same
    labels, same workloads), so per-episode requests share one world definition."""

    def namespace(self, ns):
        if ns not in self.namespaces and pol.WORLD_NS_RE.fullmatch(ns):
            return self.namespaces.get(NS, {'exists': False, 'labels': {}, 'deleting': False})
        return super().namespace(ns)

    def workload(self, ns, kind, name):
        if ns not in self.namespaces and pol.WORLD_NS_RE.fullmatch(ns):
            ns = NS
        return super().workload(ns, kind, name)


def wj(path, obj):
    with open(path, 'w') as f:
        json.dump(obj, f)


def wt(path, text):
    with open(path, 'w') as f:
        f.write(text)


def rl(path):
    with open(path) as f:
        return f.readlines()


def fake_jwt(iat, lifetime=3600, sub='system:serviceaccount:odys-connector:odys-remediation-connector'):
    """A test double of a service-account token: an unsigned JWT with iat and exp (nothing here verifies a signature)."""
    seg = lambda o: base64.urlsafe_b64encode(json.dumps(o).encode()).decode().rstrip('=')  # noqa: E731
    return '%s.%s.%s' % (seg({'alg': 'none'}), seg({'sub': sub, 'iat': int(iat), 'exp': int(iat + lifetime)}), 'test-signature')


def token_kubeconfig(iat=None, lifetime=3600, user=None, context='kind-test-fixture'):
    """The executor kubeconfig as local_env writes it (JSON, one service-account token, no client certificate); a test fixture
    for no cluster. `user` replaces the user's credentials."""
    iat = int(time.time()) - 60 if iat is None else iat
    return json.dumps({'apiVersion': 'v1', 'kind': 'Config', 'current-context': context,
                       'clusters': [{'name': 'c', 'cluster': {'server': 'https://127.0.0.1:6443', 'certificate-authority-data': 'Q0E='}}],
                       'users': [{'name': 'u', 'user': user if user is not None else {'token': fake_jwt(iat, lifetime)}}],
                       'contexts': [{'name': context, 'context': {'cluster': 'c', 'user': 'u'}}]})


def env(cpu='4', now=T0):
    return {'discovered_at': schemas.iso(now), 'nodes': [{'name': 'n0', 'ready': True, 'unschedulable': False, 'pressure': [],
                                                         'allocatable': {'cpu': common.parse_quantity(cpu), 'memory': 8 << 30, 'pods': 110}}],
            'pods': [{'node': 'n0', 'phase': 'Running', 'namespace': NS, 'containers': [{'requests': {'cpu': 1.0, 'memory': 1 << 30}}]}],
            'experiment_namespaces_active': []}


def wl(replicas=2, moving=False):
    return {'replicas': replicas, 'ready_replicas': replicas, 'rollout_in_progress': moving, 'pod_requests': {'cpu': 0.1, 'memory': 128 * MI}}


FIXTURES = []


def tearDownModule():
    for f in FIXTURES:
        f.engine.close()
        shutil.rmtree(f.d, ignore_errors=True)


class Fixture:
    def __init__(self, mode='auto', policy=None, write_env=True, governed=True):
        self.d = tempfile.mkdtemp()
        FIXTURES.append(self)
        self.approvals_dir = os.path.join(self.d, 'approvals')
        self.policy_path = os.path.join(self.d, 'remediation-policy.json')
        self.doc = copy.deepcopy(pol.load(pol.DEFAULT_PATH))
        if policy:
            policy(self.doc)
        self.set_mode(mode)
        self.env_path = os.path.join(self.d, 'ENV.json')
        if write_env:
            wj(self.env_path, env())
        self.worlds = os.path.join(self.d, 'worlds')
        os.makedirs(self.worlds)
        wj(os.path.join(self.worlds, NS + '.json'), {'schema': eng.WORLD_SCHEMA, 'namespace': NS, 'postgres': {
            'dependency': 'postgres-001', 'pod': 'postgres-001-6b7c9-x2x9z', 'container': 'postgres', 'user': 'arena', 'database': 'arena'}})
        self.cfg_path = os.path.join(self.d, 'connector.json')
        self.write_cfg()
        self.clock = [T0 + 10]
        self.locks = {}
        self.v2store = os.path.join(self.d, 'v2store')
        self.cluster = WorldsView({NS: copy.deepcopy(OWNED), 'shop': {'exists': True, 'labels': {}, 'deleting': False}},
                                          {NS + '/deployment/checkout': wl(), NS + '/deployment/cart': wl(3), NS + '/deployment/big': wl(10)})
        self.fake = ex.FakeExecutor(os.path.join(self.d, 'state', 'escalations'))
        self.measurement = None
        self.governed = governed
        self.engine = self.new_engine()

    def set_mode(self, mode):
        self.doc['mode'] = mode
        wj(self.policy_path, self.doc)

    def write_cfg(self, perm=0o600, **over):
        if os.path.exists(self.cfg_path):
            os.chmod(self.cfg_path, 0o600)
        c = {'schema': eng.CONFIG_SCHEMA, 'principal': 'odys-brain', 'policy_path': self.policy_path, 'environment_path': self.env_path,
             'worlds_dir': self.worlds, 'executor': {'kind': 'kubectl', 'context': 'kind-test'},
             **({} if getattr(self, 'no_factory_store', False) else {'factory_store': os.path.join(self.d, 'factory-store')})}
        c.update(over)
        if c.get('factory_store'):
            os.makedirs(c['factory_store'], mode=0o700, exist_ok=True)   # a real store exists: its ACTION.lock lives there
        wj(self.cfg_path, c)
        os.chmod(self.cfg_path, perm)
        if getattr(self, 'engine', None) is not None and self.engine.config_sha256 is not None:
            self.engine.config_sha256 = common.sha256_file(self.cfg_path)  # governance binds the bytes it reads

    def conflicts(self):
        return eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=self.v2store,
                             lock_holders=lambda p: self.locks.get(p, []))

    def new_engine(self, **kw):
        a = dict(cluster=self.cluster, executor_factory=lambda cfg, d: self.fake, measure=lambda req, plan, xr: self.measurement,
                 conflicts=self.conflicts(), clock=lambda: self.clock[0], governed=self.governed,
                 env={appr.ROOT_ENV: self.approvals_dir},  # the one approvals root
                 config_sha256=common.sha256_file(self.cfg_path) if self.governed else None)
        a.update(kw)
        return eng.Engine(os.path.join(self.d, 'state'), self.cfg_path, **a)

    def reopen(self, **kw):
        self.engine.close()
        self.engine = self.new_engine(**kw)

    def req(self, n=1, action='restart', params=None, target=None, mode='AUTO_RECOVER', ttl_s=300, issued=None, episode=None,
            effect_age=120):
        episode = episode or 'ep%d' % n
        target = copy.deepcopy(target or {'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'checkout'}})
        if target.get('namespace') == NS:   # the fixture world, in this request's own episode namespace
            target['namespace'] = 'arena-' + episode
        r = {'schema': schemas.REQUEST_SCHEMA, 'decision_id': 'dec-%04d' % n, 'issued_at': schemas.iso(issued or self.clock[0]),
             'correlation': {'experiment_id': episode, 'incident_id': 'inc-1'}, 'requested_mode': mode,
             'action': {'type': action, 'params': params or {}},
             'target': target,
             'evidence_ref': 'odys.decision.v2:sha256:%s' % ('a' * 64), 'authorization_context': {'principal': 'odys-brain'},
             'ttl_s': ttl_s, 'idempotency_key': 'idem-%04d' % n}
        if effect_age is not None:
            r['effect_observed_at'] = schemas.iso(self.clock[0] - effect_age)
        return r

    def approve(self, req, kind='local_user', source=None):
        a = appr.Approvals(self.approvals_dir)
        h = appr.decision_hash(req)
        a.request(h, {'decision_id': req['decision_id']}, pol.action(self.doc, req['action']['type'])['ttl_s'], self.clock[0])
        return a.decide(h, 'APPROVED', kind, self.clock[0], source=source)

    def handle(self, req):
        return self.engine.handle(req, 'odys-brain')


def codes(r):
    return [x['code'] for x in r['reasons']]


def pg_target():
    return {'namespace': NS, 'dependency': 'postgres-001'}


class TestSchema(unittest.TestCase):
    def setUp(self):
        self.f = Fixture()

    def test_valid_and_strict(self):
        self.assertEqual(schemas.validate_request(self.f.req()), [])
        self.assertEqual(schemas.validate_request(self.f.req(action='terminate_db_connections', target=pg_target())), [])
        bad = [dict(self.f.req(), extra=1), dict(self.f.req(), ttl_s=True), dict(self.f.req(), ttl_s=99999),
               dict(self.f.req(), requested_mode='ON'), self.f.req(action='reboot'), self.f.req(action='scale', params={'replicas': -1}),
               self.f.req(action='scale', params={}), self.f.req(params={'x': 1}), dict(self.f.req(), effect_observed_at='yesterday'),
               self.f.req(action='escalate', params={'severity': 'page', 'summary': 'x' * 501}, target={'namespace': NS, 'dependency': 'redis'}),
               self.f.req(target={'namespace': NS, 'dependency': 'redis', 'workload': {'kind': 'deployment', 'name': 'a'}}),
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
    def test_observe_never_executes(self):
        f = Fixture(mode='observe')
        for n, q in enumerate((f.req(1), f.req(2, action='scale', params={'replicas': 3})), 1):
            r = f.handle(q)
            self.assertEqual((r['status'], r['final_outcome'], r['mode']['effective']), ('ACCEPTED', 'RECORDED_OBSERVE_ONLY', 'OBSERVE'))
            self.assertIn('MODE_RAISE_REFUSED', codes(r))
        self.assertEqual(f.fake.ops, [])
        self.assertNotIn('EXECUTION_STARTED', [e['kind'] for e in f.engine.audit.entries])
        self.assertEqual(f.engine.mode()['configured'], 'OBSERVE')

    def test_the_mode_override_switches_for_one_run(self):
        f = Fixture()
        f.reopen(env={'ODYS_REMEDIATION_MODE': 'observe'})
        self.assertEqual(f.handle(f.req())['final_outcome'], 'RECORDED_OBSERVE_ONLY')
        f.reopen(env={'ODYS_REMEDIATION_MODE': 'nonsense'})
        self.assertEqual(f.handle(f.req(2))['final_outcome'], 'RECORDED_OBSERVE_ONLY')  # an unusable switch is observe
        self.assertEqual(f.fake.ops, [])

    def test_an_unusable_policy_is_observe(self):
        f = Fixture()
        wt(f.policy_path, '{')
        r = f.handle(f.req())
        self.assertEqual(r['mode']['effective'], 'OBSERVE')
        self.assertEqual(f.fake.ops, [])

    def test_a_config_others_can_write_never_executes(self):
        f = Fixture()
        f.write_cfg(perm=0o644)
        r = f.handle(f.req())
        self.assertIn('CONFIG_NOT_OWNED_0600', r['mode']['config_problems'])
        self.assertEqual(f.fake.ops, [])

    def test_a_config_mode_is_refused_one_switch_only(self):
        f = Fixture()
        f.write_cfg(mode='AUTO_RECOVER')
        r = f.handle(f.req())
        self.assertIn('CONFIG_MODE_MOVED_TO_POLICY', r['mode']['config_problems'])
        self.assertEqual(f.fake.ops, [])

    def test_a_config_approvals_dir_is_refused_one_approvals_root_only(self):
        f = Fixture()
        f.write_cfg(approvals_dir=os.path.join(f.d, 'elsewhere'))
        r = f.handle(f.req())
        self.assertIn('CONFIG_APPROVALS_DIR_IS_THE_ONE_ROOT', r['mode']['config_problems'])
        self.assertEqual(f.fake.ops, [])

    def test_request_can_only_lower(self):
        f = Fixture()
        r = f.handle(f.req(2, mode='SHADOW'))
        self.assertEqual((r['mode']['effective'], r['would_execute'], r['final_outcome']), ('SHADOW', True, 'SHADOW_WOULD_EXECUTE'))
        r = f.handle(f.req(3, mode='SHADOW', action='rollback'))
        self.assertEqual((r['status'], r['would_execute'], r['final_outcome']), ('BLOCKED', False, 'SHADOW_WOULD_NOT_EXECUTE'))
        self.assertIn('APPROVAL', codes(r))
        self.assertEqual(f.fake.ops, [])

    def test_auto_executes_and_measures(self):
        f = Fixture()
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertEqual(f.fake.ops, [{'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': NS}])
        self.assertTrue(r['execution_record']['ok'])
        self.assertEqual(r['policy']['tier'], 'LOW')
        c = f.engine.record_outcome('dec-0001', {'outcome': 'RECOVERED', 'ref': 'odys-api:recovery/ep1', 'sha256': 'a' * 64})
        self.assertEqual((c['status'], c['final_outcome']), ('COMPLETED', 'RECOVERED'))
        f.measurement = {'outcome': 'NOT_RECOVERED', 'ref': 'm:2'}
        r = f.handle(f.req(2))
        self.assertEqual((r['status'], r['final_outcome']), ('COMPLETED', 'NOT_RECOVERED'))

    def test_failure_is_final(self):
        f = Fixture()
        f.fake.timeout = True
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('COMPLETED', 'EXECUTION_TIMEOUT'))

    def test_mode_switched_to_observe_before_execution(self):
        f = Fixture()

        def factory(cfg, d):
            f.set_mode('observe')
            return f.fake
        f.engine.executor_factory = factory
        r = f.handle(f.req())
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['MODE_CHANGED']))
        self.assertEqual(f.fake.ops, [])


class TestPortedSafety(unittest.TestCase):
    """The four behaviours ported from arena/internal/remediation: effect observed, one action per episode, namespace
    ownership and the durable intervention audit."""

    def test_effect_must_be_observed_for_the_minimum(self):
        f = Fixture()
        r = f.handle(f.req(1, effect_age=None))
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['EFFECT_OBSERVED']))
        r = f.handle(f.req(2, effect_age=5))
        self.assertEqual(codes(r), ['EFFECT_OBSERVED'])
        r = f.handle(f.req(4, effect_age=60))   # observed, but not yet for min_effect_observed_s (90 s)
        self.assertEqual(codes(r), ['EFFECT_OBSERVED'])
        self.assertEqual(f.handle(f.req(3, effect_age=90))['final_outcome'], 'PENDING_MEASUREMENT')
        self.assertEqual(len(f.fake.ops), 1)

    def test_one_action_per_episode(self):
        f = Fixture()
        self.assertEqual(f.handle(f.req(1, episode='ep-x'))['final_outcome'], 'PENDING_MEASUREMENT')
        r = f.handle(f.req(2, episode='ep-x', target={'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'cart'}}))
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['ONE_ACTION_PER_EPISODE']))
        esc = f.req(3, episode='ep-x', action='escalate', params={'severity': 'page', 'summary': 'still bad'},
                    target={'namespace': NS, 'dependency': 'redis'})
        self.assertEqual(f.handle(esc)['status'], 'ACCEPTED')  # a notification is not an action on the world
        self.assertEqual(f.handle(f.req(4, episode='ep-y'))['final_outcome'], 'PENDING_MEASUREMENT')
        self.assertEqual(len(f.fake.ops), 2)

    def test_the_cap_is_rechecked_right_before_the_action(self):
        f = Fixture()
        q1, q2 = f.req(1, episode='ep-x'), f.req(2, episode='ep-x', target={'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'cart'}})

        def factory(cfg, d):  # another submission of the same episode executes between assessment and the action
            if not f.fake.ops:
                f.engine.audit.append('EXECUTION_STARTED', f.clock[0], decision_id='other', op={}, target='x', action='restart',
                                      episode='ep-x')
            return f.fake
        f.engine.executor_factory = factory
        r = f.handle(q1)
        self.assertEqual(codes(r), ['ONE_ACTION_PER_EPISODE'])
        self.assertEqual(f.fake.ops, [])
        del q2

    def test_only_an_owned_world_namespace(self):
        f = Fixture()
        r = f.handle(f.req(1, target={'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'checkout'}}))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['WORLD_NAMESPACE']))
        f.cluster.namespaces[NS]['labels'] = {'arena.aiops/owned': 'true'}
        r = f.handle(f.req(2))
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['NAMESPACE_OWNED']))
        f.cluster.namespaces[NS] = dict(OWNED, deleting=True)
        self.assertEqual(codes(f.handle(f.req(3))), ['NAMESPACE_OWNED'])
        self.assertEqual(f.fake.ops, [])

    def test_the_executor_rechecks_ownership_right_before_the_action(self):
        f = Fixture()

        def factory(cfg, d):  # the namespace loses its ownership label after assessment
            f.cluster.namespaces[NS]['labels'] = {}
            return f.fake
        f.engine.executor_factory = factory
        r = f.handle(f.req())
        self.assertEqual(r['final_outcome'], 'EXECUTION_FAILED')
        self.assertIn('ownership label', r['execution_record']['refused'])
        self.assertEqual(f.fake.ops, [])

    def test_the_intervention_audit_is_written_before_and_after(self):
        f = Fixture()
        r = f.handle(f.req())
        d = os.path.join(f.d, 'state', 'interventions', 'dec-0001')
        pre, out = (os.path.join(d, n) for n in (ex.PRE_INTERVENTION, ex.INTERVENTION_OUTCOME))
        self.assertEqual(os.stat(pre).st_mode & 0o777, 0o444)
        self.assertEqual(common.read_json(pre)['op']['name'], 'checkout')
        o = common.read_json(out)
        self.assertEqual((o['outcome'], o['pre_intervention_sha256']), ('SUCCEEDED', common.sha256_file(pre)))
        self.assertEqual(r['execution_record']['intervention_audit']['pre_intervention_sha256'], common.sha256_file(pre))

    def test_an_unwritable_audit_refuses_the_action(self):
        f = Fixture()
        root = os.path.join(f.d, 'audit')
        os.makedirs(root, mode=0o700)
        os.mkdir(os.path.join(root, 'dec-0001'), 0o700)  # the decision's directory exists already: never reused
        f.write_cfg(intervention_audit_dir=root)
        r = f.handle(f.req())
        self.assertEqual(r['final_outcome'], 'EXECUTION_FAILED')
        self.assertIn(ex.AUDIT_UNWRITABLE, r['execution_record']['refused'])
        self.assertEqual(f.fake.ops, [])

    def test_the_audit_must_be_apart_from_what_the_brain_reads(self):
        d = tempfile.mkdtemp()
        try:
            with self.assertRaises(ex.ExecutorRefused):
                ex.InterventionAudit(os.path.join(d, 'lane', 'audit'), apart=[os.path.join(d, 'lane')])
            os.chmod(d, 0o777)
            with self.assertRaises(ex.ExecutorRefused):
                ex.InterventionAudit(d)
        finally:
            os.chmod(d, 0o700)
            shutil.rmtree(d)

    def test_the_effect_is_weighed_before_anything_else(self):
        # arena remediation.Decide: MODE_DISABLED (observe) first, then EFFECT_NOT_OBSERVED, then the catalogue
        f = Fixture()
        shop = {'namespace': 'shop', 'workload': {'kind': 'deployment', 'name': 'checkout'}}
        for n, kw in enumerate(({'target': shop}, {'ttl_s': 3600}, {'episode': 'ep-x', 'target': {
                'namespace': 'arena-ep9', 'workload': {'kind': 'deployment', 'name': 'checkout'}}}), 1):
            r = f.handle(f.req(n, effect_age=5, **kw))
            self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['EFFECT_OBSERVED']), kw)
        r = f.handle(f.req(4, effect_age=-60))   # an effect "observed" after the request was issued
        self.assertEqual(codes(r), ['EFFECT_OBSERVED'])
        self.assertIn('after the request was issued', r['reasons'][0]['detail'])
        f.set_mode('observe')
        self.assertEqual(f.handle(f.req(5, effect_age=None, target=shop))['final_outcome'], 'RECORDED_OBSERVE_ONLY')
        self.assertEqual(f.fake.ops, [])

    def test_only_the_episode_own_namespace(self):
        f = Fixture()
        r = f.handle(f.req(1, episode='ep-x', target={'namespace': 'arena-ep9', 'workload': {'kind': 'deployment',
                                                                                             'name': 'checkout'}}))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['EPISODE_NAMESPACE']))
        self.assertEqual(f.handle(f.req(2, episode='ep9'))['final_outcome'], 'PENDING_MEASUREMENT')   # arena-ep9 is ep9's
        self.assertEqual([o['namespace'] for o in f.fake.ops], ['arena-ep9'])

    def test_a_slow_pre_record_refuses_the_action(self):
        f = Fixture()
        release, real = threading.Event(), ex.InterventionAudit._write

        def slow(d, name, obj):
            release.wait(5)
            return real(d, name, obj)
        try:
            with mock.patch.object(ex, 'AUDIT_WRITE_TIMEOUT_S', 0.2), \
                    mock.patch.object(ex.InterventionAudit, '_write', staticmethod(slow)):
                r = f.handle(f.req())
        finally:
            release.set()
        self.assertEqual(r['final_outcome'], 'EXECUTION_FAILED')
        self.assertIn(ex.AUDIT_UNWRITABLE + ': TimeoutError', r['execution_record']['refused'])
        self.assertEqual(f.fake.ops, [])

    def test_stop_after_the_pre_record_is_no_action_interrupted(self):
        f = Fixture()
        stop, real = os.path.join(f.d, 'factory-store', 'STOP'), ex.InterventionAudit.before

        def before(audit, decision_id, record, timeout_s=None):   # STOP arrives right after the record is durable
            sha = real(audit, decision_id, record, timeout_s)
            os.makedirs(os.path.dirname(stop), exist_ok=True)
            wt(stop, 'stop\n')
            return sha
        with mock.patch.object(ex.InterventionAudit, 'before', before):
            r = f.handle(f.req())
        self.assertIn('NO_ACTION', r['execution_record']['refused'])
        self.assertEqual(f.fake.ops, [])
        o = common.read_json(os.path.join(f.d, 'state', 'interventions', 'dec-0001', ex.INTERVENTION_OUTCOME))
        self.assertEqual((o['outcome'], o['interrupted']), ('NO_ACTION', True))
        self.assertEqual(f.engine._intervention_audit(common.read_json(f.cfg_path)).result('dec-0001'), 'NO_ACTION')

    def test_an_unwritable_outcome_record_is_recorded_and_never_fails_the_answer(self):
        f = Fixture()
        with mock.patch.object(ex.InterventionAudit, 'after', side_effect=OSError('disk full')):
            r = f.handle(f.req())
        self.assertEqual(r['final_outcome'], 'PENDING_MEASUREMENT')   # the action ran once; its receipt stands
        ia = r['execution_record']['intervention_audit']
        self.assertEqual((ia['outcome_sha256'], ia['outcome_error']), (None, 'OSError: disk full'))
        audit = f.engine._intervention_audit(common.read_json(f.cfg_path))
        self.assertEqual((audit.result('dec-0001'), audit.result('dec-0099')), (ex.RESULT_UNKNOWN, ex.NO_RECORD))
        self.assertEqual(len(f.fake.ops), 1)

    def test_a_failed_action_still_gets_its_restoration(self):
        f = Fixture()
        f.fake.fail = True
        q = f.req(1, action='load_shed', params={'level_pct': 30})
        f.approve(q)
        r = f.handle(q)
        self.assertEqual(r['final_outcome'], 'EXECUTION_FAILED')
        self.assertIn('cleanup_scheduled', r['audit'])
        f.fake.fail, f.clock[0] = False, f.clock[0] + 601
        self.assertEqual(len(f.engine.run_cleanup()), 1)
        self.assertIsNone(f.fake.ops[-1]['value'])

    def test_a_failed_restoration_is_retried_each_attempt_in_its_own_record(self):
        f = Fixture()
        q = f.req(1, action='load_shed', params={'level_pct': 30})
        f.approve(q)
        self.assertEqual(f.handle(q)['status'], 'ACCEPTED')
        kinds = lambda out: [f.engine.audit.entries[o['seq'] - 1]['kind'] for o in out]  # noqa: E731
        f.fake.fail, f.clock[0] = True, f.clock[0] + 601
        self.assertEqual(kinds(f.engine.run_cleanup()), ['CLEANUP_FAILED'])
        f.fake.fail = False
        self.assertEqual(kinds(f.engine.run_cleanup()), ['CLEANUP_DONE'], 'a failed restoration is retried')
        self.assertIsNone(f.fake.ops[-1]['value'])
        self.assertEqual(f.engine.run_cleanup(), [], 'and done once')
        audit = f.engine._intervention_audit(common.read_json(f.cfg_path))
        self.assertEqual([audit.result('dec-0001-restore-%d' % n) for n in (1, 2, 3)], ['FAILED', 'SUCCEEDED', ex.NO_RECORD],
                         'one intervention record per attempt, never reused')

    def test_a_cluster_op_without_ownership_check_or_audit_never_runs(self):
        x = ex.FakeExecutor('/nonexistent-esc')
        op = {'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': NS}
        with self.assertRaises(ex.ExecutorRefused):
            x.execute(op, 'dec-1', 30)
        self.assertEqual(x.ops, [])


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
        self.f.reopen()  # rebuilt from the audit log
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

    def test_blast_radius_and_scale_bounds(self):
        r = self.f.handle(self.f.req(1, target={'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'big'}}))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['BLAST_RADIUS']))
        r = self.f.handle(self.f.req(2, action='scale', params={'replicas': 9}))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['PARAMS_WITHIN_POLICY', 'BLAST_RADIUS']))
        self.assertEqual(self.f.fake.ops, [])

    def test_scale_up_needs_headroom(self):
        r = self.f.handle(self.f.req(1, action='scale', params={'replicas': 4}))
        self.assertEqual(r['status'], 'ACCEPTED')
        self.assertEqual(self.f.fake.ops[-1], {'op': 'scale', 'kind': 'deployment', 'name': 'checkout', 'namespace': NS,
                                               'replicas': 4, 'current_replicas': 2})
        wj(self.f.env_path, env(cpu='1100m'))
        r = self.f.handle(self.f.req(2, action='scale', params={'replicas': 4}))
        self.assertEqual(codes(r), ['CAPACITY_HEADROOM'])
        self.assertIn('CAPACITY_SHORTFALL: cpu', r['reasons'][0]['detail'])
        wj(self.f.env_path, env(now=T0 - 7200))
        self.assertIn('CAPACITY_STALE', self.f.handle(self.f.req(3, action='scale', params={'replicas': 4}))['reasons'][0]['detail'])
        os.unlink(self.f.env_path)
        self.assertIn('CAPACITY_UNKNOWN', self.f.handle(self.f.req(4, action='scale', params={'replicas': 4}))['reasons'][0]['detail'])

    def test_high_action_needs_an_approval_bound_to_its_decision_hash(self):
        q = self.f.req(1, action='rollback')
        r = self.f.handle(q)
        self.assertEqual((r['status'], codes(r), r['policy']['tier']), ('BLOCKED', ['APPROVAL'], 'HIGH'))
        self.assertEqual(r['decision_hash'], appr.decision_hash(q))
        q2 = self.f.req(2, action='rollback')
        self.f.approve(self.f.req(99, action='rollback', episode='other-episode'))  # another hash
        self.assertEqual(codes(self.f.handle(q2)), ['APPROVAL'])
        q3 = self.f.req(3, action='rollback')
        ap = self.f.approve(q3)
        r = self.f.handle(q3)
        self.assertEqual(r['status'], 'ACCEPTED')
        self.assertEqual(self.f.fake.ops[-1]['op'], 'rollout_undo')
        self.assertIn({'kind': 'approval', 'decision_hash': appr.decision_hash(q3), 'sha256': r['evidence_refs'][-1]['sha256']},
                      r['evidence_refs'])
        st = next(e for e in self.f.engine.audit.entries if e['kind'] == 'EXECUTION_STARTED')
        self.assertEqual(st['decision_hash'], appr.decision_hash(q3))
        pre = common.read_json(os.path.join(self.f.d, 'state', 'interventions', 'dec-0003', ex.PRE_INTERVENTION))
        self.assertEqual(pre['authority']['approval']['approver'], ap['approver'])

    def test_an_approval_is_used_once_and_expires(self):
        q = self.f.req(1, action='rollback', episode='ep-a')
        self.f.approve(q)
        self.assertEqual(self.f.handle(q)['status'], 'ACCEPTED')
        q2 = dict(self.f.req(2, action='rollback', episode='ep-a'), correlation=q['correlation'])
        q2['correlation'] = dict(q['correlation'])
        q2['decision_id'], q2['idempotency_key'] = 'dec-0002', 'idem-0002'
        r = self.f.handle(q2)  # same proposal, same hash: the approval was used by the first execution (and the episode's one action)
        self.assertIn('already used', ' '.join(x['detail'] for x in r['reasons']))
        self.assertIn('ONE_ACTION_PER_EPISODE', codes(r))
        q3 = self.f.req(3, action='rollback', episode='ep-b')
        self.f.approve(q3)
        self.f.clock[0] += 901
        q3 = dict(q3, issued_at=schemas.iso(self.f.clock[0]), effect_observed_at=schemas.iso(self.f.clock[0] - 120))
        self.assertIn('expired', self.f.handle(q3)['reasons'][0]['detail'])
        self.assertEqual(len(self.f.fake.ops), 1)

    def test_one_approval_one_execution_across_engine_state_directories(self):
        # a second Engine with its own state directory (its own journal) shares the one approvals root: the approval consumed
        # by the first, recorded in the root under the lock before the action, is refused to the second
        q = self.f.req(1, action='rollback')
        self.f.approve(q)
        self.assertEqual(self.f.handle(q)['status'], 'ACCEPTED')
        h = appr.decision_hash(q)
        used = common.read_json(os.path.join(self.f.approvals_dir, h, 'USED-0001.json'))
        self.assertEqual((used['decision_id'], used['decision_hash']), ('dec-0001', h))
        state2 = os.path.join(self.f.d, 'state-2')
        e2 = eng.Engine(state2, self.f.cfg_path, cluster=self.f.cluster, executor_factory=lambda cfg, d: self.f.fake,
                        measure=lambda req, plan, xr: None, conflicts=self.f.conflicts(), clock=lambda: self.f.clock[0], governed=True,
                        env={appr.ROOT_ENV: self.f.approvals_dir}, config_sha256=common.sha256_file(self.f.cfg_path))
        try:
            r = e2.handle(q, 'odys-brain')
        finally:
            e2.close()
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['APPROVAL']), r['reasons'])
        self.assertIn('already used', r['reasons'][0]['detail'])
        self.assertEqual(len(self.f.fake.ops), 1)

    def test_an_approval_consumed_between_the_check_and_the_action_never_runs(self):
        q = self.f.req(1, action='rollback')
        self.f.approve(q)
        h = appr.decision_hash(q)

        def factory(cfg, d):   # another Engine consumes the approval after this one assessed it
            box = appr.Approvals(self.f.approvals_dir)
            box.consume(h, box.check(h, self.f.clock[0])[1]['sha256'], self.f.clock[0], decision_id='elsewhere')
            return self.f.fake
        self.f.reopen(executor_factory=factory)
        r = self.f.handle(q)
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['APPROVAL']), r['reasons'])
        self.assertEqual(self.f.fake.ops, [])
        self.assertNotIn('EXECUTION_STARTED', [e['kind'] for e in self.f.engine.audit.entries])

    def test_an_unavailable_approvals_root_blocks_and_is_never_read_as_empty(self):
        q = self.f.req(1, action='rollback')
        self.f.approve(q)
        os.chmod(self.f.approvals_dir, 0o777)
        try:
            r = self.f.handle(q)
        finally:
            os.chmod(self.f.approvals_dir, 0o700)
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['APPROVAL']), r['reasons'])
        self.assertIn(appr.UNAVAILABLE, r['reasons'][0]['detail'])
        self.assertEqual(self.f.fake.ops, [])

    def test_the_approval_is_checked_again_at_the_execution_boundary(self):
        # between the assessment and the action the approval expires, or another execution consumes it: nothing runs
        def expire(f, q, sha):
            f.clock[0] += 20                                                   # past the approval, inside the request TTL

        def consume(f, q, sha):
            f.engine.audit.append('EXECUTION_STARTED', f.clock[0], decision_id='other', op={}, target='x', action='rollback',
                                  episode='other', decision_hash=appr.decision_hash(q), approval_sha256=sha)
        for name, between in (('expired', expire), ('consumed', consume)):
            with self.subTest(name):
                f = Fixture()
                q = f.req(1, action='rollback')
                t = f.clock[0]
                f.clock[0] = t - pol.action(f.doc, 'rollback')['ttl_s'] + 10   # approved long ago: it expires 10 s from t
                ap = f.approve(q)
                f.clock[0] = t
                sha = appr.Approvals(f.approvals_dir).check(appr.decision_hash(q), t)[1]['sha256']
                self.assertEqual(ap['expires_at'], schemas.iso(t + 10))

                def factory(cfg, d, f=f, q=q, sha=sha, between=between):
                    between(f, q, sha)
                    return f.fake
                f.reopen(executor_factory=factory)
                r = f.handle(q)
                self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['APPROVAL']), r['reasons'])
                self.assertIn('no longer holds at execution', r['reasons'][0]['detail'])
                self.assertEqual(f.fake.ops, [])
                self.assertNotIn(sha, [e.get('approval_sha256') for e in f.engine.audit.entries
                                       if e['kind'] == 'EXECUTION_STARTED' and e['decision_id'] == q['decision_id']])

    def test_terminate_db_connections_on_the_world_postgres_only(self):
        for n in (2, 3):   # each episode's world record (the fixture world under its episode namespace)
            rec = common.read_json(os.path.join(self.f.worlds, NS + '.json'))
            wj(os.path.join(self.f.worlds, 'arena-ep%d.json' % n), dict(rec, namespace='arena-ep%d' % n))
        q = self.f.req(1, action='terminate_db_connections', target=pg_target())
        self.assertEqual(codes(self.f.handle(q)), ['APPROVAL'])
        q = self.f.req(2, action='terminate_db_connections', target=pg_target())
        self.f.approve(q)
        r = self.f.handle(q)
        self.assertEqual(r['status'], 'ACCEPTED', r['reasons'])
        self.assertEqual(self.f.fake.ops[-1], {'op': 'pg_terminate', 'namespace': 'arena-ep2', 'dependency': 'postgres-001',
                                               'pod': 'postgres-001-6b7c9-x2x9z', 'container': 'postgres', 'user': 'arena',
                                               'database': 'arena'})
        q = self.f.req(3, action='terminate_db_connections', target={'namespace': NS, 'dependency': 'postgres-002'})
        self.f.approve(q)
        self.assertEqual(codes(self.f.handle(q)), ['WORLD_POSTGRES_BOUND'])

    def test_terminate_db_connections_on_dependency_postgres_is_the_world_one_postgres(self):
        """The Brain-safe view never names the resource: dependency/postgres means the world's one PostgreSQL, whose pod
        the world record (generated with the world's RBAC) binds."""
        rec = common.read_json(os.path.join(self.f.worlds, NS + '.json'))
        wj(os.path.join(self.f.worlds, 'arena-ep2.json'), dict(rec, namespace='arena-ep2'))
        q = self.f.req(2, action='terminate_db_connections', target={'namespace': 'arena-ep2', 'dependency': 'postgres'})
        self.f.approve(q)
        r = self.f.handle(q)
        self.assertEqual(r['status'], 'ACCEPTED', r['reasons'])
        self.assertEqual(self.f.fake.ops[-1], {'op': 'pg_terminate', 'namespace': 'arena-ep2', 'dependency': 'postgres',
                                               'pod': 'postgres-001-6b7c9-x2x9z', 'container': 'postgres', 'user': 'arena',
                                               'database': 'arena'})

    def test_a_writer_that_appears_after_assessment_refuses_the_action_before_kubectl(self):
        """The writer-lock gap TLC found: a run takes WRITER.lock after the Engine's assessment. The executor re-reads the
        writer under the STOP/action lock right before its kubectl call (the backend takes that lock to acquire WRITER.lock),
        so the action is REFUSED and nothing runs."""
        calls = {'n': 0}
        wl_path = os.path.join(self.f.d, 'factory-store', 'WRITER.lock')

        def holders(p):
            if p == wl_path:
                calls['n'] += 1
                return [] if calls['n'] == 1 else [4243]     # free at assessment, held by another run at the call
            return []
        self.f.engine.conflicts.lock_holders = holders
        r = self.f.handle(self.f.req(2))
        self.assertEqual(self.f.fake.ops, [], 'no action ran under a foreign writer')
        self.assertIn('FACTORY_WRITER_CHANGED', json.dumps(r))
        self.assertGreaterEqual(calls['n'], 2, 'the writer was read again before the call')

    def test_conflicts_block(self):
        for n, (path, code) in enumerate((('/v1/WRITER.lock', 'V1_WRITER_LOCK_FREE'),
                                          ('/v2/WRITER.lock', 'V2_EXPERIMENT_WRITER_LOCK_FREE')), 1):
            self.f.locks = {path: [4242]}
            r = self.f.handle(self.f.req(n))
            self.assertEqual((r['status'], codes(r)), ('BLOCKED', [code]))
        self.f.locks = {}
        x = os.path.join(self.f.v2store, 'experiments', 'x-run1')
        os.makedirs(x)
        wj(os.path.join(x, 'PUBLIC.json'), {'lifecycle_state': 'RUNNING', 'factory_auto_remediation': True})
        self.assertEqual(codes(self.f.handle(self.f.req(5))), ['NO_INEPISODE_FACTORY_REMEDIATION'])
        os.unlink(os.path.join(x, 'PUBLIC.json'))
        self.f.cluster.workloads[NS + '/deployment/checkout'] = wl(moving=True)
        self.assertEqual(codes(self.f.handle(self.f.req(6))), ['NO_ROLLOUT_IN_PROGRESS'])
        self.f.cluster.workloads.pop(NS + '/deployment/checkout')
        self.assertIn('TARGET_STATE_READ', codes(self.f.handle(self.f.req(7))))
        self.assertEqual(self.f.fake.ops, [])

    def test_a_blocked_answer_stays_its_key_s_and_a_new_attempt_key_is_assessed_afresh(self):
        # governance releases a BLOCKED verdict and submits the action again as attempt n (decision_id + ':a<n>',
        # idempotency_key + '-a<n>'): the Engine answers the old key from its stored answer and assesses the new one in
        # full, with its one-action cap and every check its own
        self.f.cluster.workloads[NS + '/deployment/checkout'] = wl(moving=True)
        r1 = self.f.req(1)
        a = self.f.handle(r1)
        self.assertEqual((a['status'], codes(a)), ('BLOCKED', ['NO_ROLLOUT_IN_PROGRESS']))
        self.f.cluster.workloads[NS + '/deployment/checkout'] = wl()
        self.assertEqual(self.f.handle(r1), a, 'the same key: the stored answer, nothing assessed again')
        self.assertEqual(self.f.fake.ops, [])
        r2 = dict(r1, decision_id=r1['decision_id'] + ':a2', idempotency_key=r1['idempotency_key'] + '-a2')
        self.assertEqual(appr.decision_hash(r2), appr.decision_hash(r1), 'one action identity: the approval stays bound')
        b = self.f.handle(r2)
        self.assertEqual((b['status'], b['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertEqual(len(self.f.fake.ops), 1)
        r3 = dict(r1, decision_id=r1['decision_id'] + ':a3', idempotency_key=r1['idempotency_key'] + '-a3')
        c = self.f.handle(r3)
        self.assertEqual((c['status'], codes(c)), ('BLOCKED', ['ONE_ACTION_PER_EPISODE']))
        self.assertEqual(len(self.f.fake.ops), 1)

    def test_outside_policy_rejected(self):
        f = Fixture(policy=lambda d: d['actions'].pop('scale'))
        r = f.handle(f.req(1, action='scale', params={'replicas': 3}))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['ACTION_ALLOWED']))

    def test_load_shed_and_cleanup(self):
        q = self.f.req(1, action='load_shed', params={'level_pct': 30})
        self.f.approve(q)
        r = self.f.handle(q)
        self.assertEqual(r['status'], 'ACCEPTED')
        self.assertEqual(self.f.fake.ops[-1], {'op': 'annotate', 'kind': 'deployment', 'name': 'checkout', 'namespace': NS,
                                               'key': 'odys.io/load-shed-pct', 'value': '30'})
        self.assertEqual(self.f.engine.run_cleanup(), [])
        self.f.clock[0] += 601
        self.assertEqual(len(self.f.engine.run_cleanup()), 1)
        self.assertIsNone(self.f.fake.ops[-1]['value'])
        self.assertEqual(self.f.engine.run_cleanup(), [])
        q = self.f.req(2, action='load_shed', params={'level_pct': 80})
        self.f.approve(q)
        self.assertEqual(self.f.handle(q)['status'], 'REJECTED')

    def test_escalate_writes_record(self):
        q = self.f.req(1, action='escalate', params={'severity': 'page', 'summary': 'redis latency'},
                       target={'namespace': NS, 'dependency': 'redis'})
        self.assertEqual(self.f.handle(q)['status'], 'ACCEPTED')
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
        self.f.engine.close()
        with self.assertRaises(eng.EngineRefused):
            self.f.new_engine()

    def test_single_engine_and_indeterminate(self):
        with self.assertRaises(eng.EngineRefused):
            self.f.new_engine()
        a = self.f.engine.audit
        q = self.f.req(1)
        a.append('REQUEST', T0, decision_id='dec-0001', request_sha256=common.sha256_obj(q), valid=True, request=q)
        a.append('EXECUTION_STARTED', T0, decision_id='dec-0001', op={}, target=NS + '/deployment/checkout', action='restart')
        self.f.reopen()
        self.assertEqual(self.f.engine.get('dec-0001')['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(self.f.handle(q)['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(self.f.fake.ops, [])

    def test_executor_allowlist(self):
        for op in ({'op': 'delete'}, {'op': 'rollout_restart', 'namespace': 'shop', 'name': 'a'},
                   {'op': 'rollout_restart', 'namespace': NS, 'name': 'a;rm'},
                   {'op': 'scale', 'namespace': NS, 'name': 'a', 'replicas': 5000, 'current_replicas': 1},
                   {'op': 'annotate', 'namespace': NS, 'name': 'a', 'key': 'bad key', 'value': '1'},
                   {'op': 'pg_terminate', 'namespace': NS, 'pod': 'pg', 'container': 'postgres', 'user': 'arena',
                    'database': "arena'; DROP TABLE x; --"},
                   {'op': 'pg_terminate', 'namespace': 'default', 'pod': 'pg', 'container': 'postgres', 'user': 'arena', 'database': 'arena'}):
            with self.assertRaises(ex.ExecutorRefused):
                ex.check_op(op)


class TestContractFiles(unittest.TestCase):
    def test_examples_match_schemas(self):
        d = os.path.join(os.path.dirname(HERE), 'connector')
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
    rq = urllib.request.Request('http://127.0.0.1:%d%s' % (port, path), data=data, method=method)
    if tok:
        rq.add_header('Authorization', 'Bearer ' + tok)
    if data is not None:
        rq.add_header('Content-Type', ctype)
    try:
        with urllib.request.urlopen(rq, timeout=10) as r:
            return r.status, json.loads(r.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read() or b'{}')




class TestFactoryWriterLock(unittest.TestCase):
    """The connector honours the store's Factory WRITER.lock and fails closed when no factory_store is configured."""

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
        f.write_cfg()
        r = f.handle(f.req())
        self.assertIn('FACTORY_WRITER_LOCK_FREE', codes(r))
        self.assertEqual(f.fake.ops, [])


class TestWriterLockEpisodeException(unittest.TestCase):
    """INTERFACES §3: the one scoped exception to FACTORY_WRITER_LOCK_FREE. The guarded backend holding <store>/WRITER.lock
    for THIS request's episode (WRITER-HOLDER.json: pid, episode_id, namespace) does not block it; anything else does."""
    PID = 4242

    def setUp(self):
        self.f = Fixture()
        self.f.engine.conflicts = self.conflicts(alive={self.PID})
        self.store = os.path.join(self.f.d, 'factory-store')
        self.lock = os.path.join(self.store, 'WRITER.lock')

    def conflicts(self, alive):
        return eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=self.f.v2store,
                             lock_holders=lambda p: self.f.locks.get(p, []), pid_alive=lambda pid: pid in alive)

    def holder(self, **over):
        doc = {'schema': eng.WRITER_HOLDER_SCHEMA, 'pid': self.PID, 'episode_id': 'ep1', 'namespace': 'arena-ep1',
               'run_dir': os.path.join(self.store, 'runs', 'ep1'), 'acquired_at': '2026-11-03T00:00:00Z'}
        doc.update(over)
        path = os.path.join(self.store, eng.WRITER_HOLDER)
        wj(path, doc)
        os.chmod(path, 0o600)
        return doc

    def check(self, req):
        c = {x['check']: x for x in self.f.engine.conflicts.checks(self.store, req)}
        return c['FACTORY_WRITER_LOCK_FREE']

    def test_this_episodes_own_run_does_not_block(self):
        self.f.locks[self.lock] = [self.PID]
        self.holder()
        c = self.check(self.f.req())
        self.assertTrue(c['ok'], c)
        self.assertEqual(c['detail'], "held by this episode's own run (pid %d, ep1)" % self.PID)
        r = self.f.handle(self.f.req())
        self.assertNotIn('FACTORY_WRITER_LOCK_FREE', codes(r))
        self.assertEqual(len(self.f.fake.ops), 1, r)

    def test_episode_id_compares_lower_case(self):
        self.f.locks[self.lock] = [self.PID]
        self.holder(episode_id='EP1')
        self.assertTrue(self.check(self.f.req())['ok'])

    def test_free_lock_still_passes(self):
        c = self.check(self.f.req())
        self.assertTrue(c['ok'])
        self.assertEqual(c['detail'], 'free')

    def assert_blocks(self, req=None):
        c = self.check(req or self.f.req())
        self.assertFalse(c['ok'], c)
        self.assertEqual(c['class'], 'BLOCK')
        r = self.f.handle(req or self.f.req())
        self.assertEqual(r['status'], 'BLOCKED')
        self.assertIn('FACTORY_WRITER_LOCK_FREE', codes(r))
        self.assertEqual(self.f.fake.ops, [])

    def test_no_holder_record_blocks(self):
        self.f.locks[self.lock] = [self.PID]
        self.assert_blocks()

    def test_another_episode_blocks(self):
        self.f.locks[self.lock] = [self.PID]
        self.holder(episode_id='ep2', namespace='arena-ep2')
        self.assert_blocks()

    def test_another_namespace_blocks(self):
        self.f.locks[self.lock] = [self.PID]
        self.holder(namespace='arena-ep2')
        self.assert_blocks()

    def test_lock_held_by_another_process_blocks(self):
        self.f.locks[self.lock] = [self.PID + 1]
        self.holder()
        self.assert_blocks()

    def test_a_second_holder_blocks(self):
        self.f.locks[self.lock] = [self.PID, self.PID + 1]
        self.holder()
        self.assert_blocks()

    def test_dead_holder_pid_blocks(self):
        self.f.locks[self.lock] = [self.PID]
        self.holder()
        self.f.engine.conflicts = self.conflicts(alive=set())
        self.assert_blocks()

    def test_malformed_or_foreign_holder_blocks(self):
        self.f.locks[self.lock] = [self.PID]
        for bad in ({'schema': 'other'}, {'pid': str(self.PID)}, {'pid': True}, {'episode_id': None}, {'namespace': 7}):
            self.holder(**bad)
            self.assertFalse(self.check(self.f.req())['ok'], bad)
        self.holder()
        os.chmod(os.path.join(self.store, eng.WRITER_HOLDER), 0o666)   # writable by others: not trusted
        self.assertFalse(self.check(self.f.req())['ok'])

    def test_without_a_request_a_held_lock_blocks(self):
        self.f.locks[self.lock] = [self.PID]
        self.holder()
        c = {x['check']: x for x in self.f.engine.conflicts.checks(self.store)}
        self.assertFalse(c['FACTORY_WRITER_LOCK_FREE']['ok'])

    def test_a_real_flock_and_this_process_as_the_holder(self):
        """End to end on this host: /proc/locks names the flock holder's pid and that pid is alive."""
        import fcntl
        c = eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=self.f.v2store)   # real probes
        fd = os.open(self.lock, os.O_RDWR | os.O_CREAT, 0o600)
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            self.holder(pid=os.getpid())
            got = {x['check']: x for x in c.checks(self.store, self.f.req())}['FACTORY_WRITER_LOCK_FREE']
            self.assertTrue(got['ok'], got)
            other = {x['check']: x for x in c.checks(self.store, self.f.req(episode='ep2'))}['FACTORY_WRITER_LOCK_FREE']
            self.assertFalse(other['ok'], other)
        finally:
            os.close(fd)

    def test_holder_file_name_matches_the_backend(self):
        from factory import arena_episode as ae
        self.assertEqual((eng.WRITER_HOLDER, eng.WRITER_HOLDER_SCHEMA), (ae.WRITER_HOLDER, ae.WRITER_HOLDER_SCHEMA))


class Raising:
    """An executor test double whose execute raises (a crash or bug after EXECUTION_STARTED); counts calls."""

    def __init__(self):
        self.calls = 0

    def execute(self, op, decision_id, timeout_s, **kw):
        self.calls += 1
        raise RuntimeError('simulated failure inside execute')


class TestEngineNeverRetry(unittest.TestCase):
    """Once EXECUTION_STARTED is journaled the decision always ends in an indexed response; a known execution receipt is
    preserved; a measurement failure never causes another infrastructure action."""

    def test_measure_hook_failure_after_execution_is_bound_and_never_retried(self):
        f = Fixture()

        def boom(req, plan, xr):
            raise RuntimeError('measurement backend down')
        f.engine.measure = boom
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertIn('MEASUREMENT_FAILED', codes(r))
        self.assertEqual(f.handle(f.req()), r)
        f.reopen()
        self.assertEqual(f.handle(f.req()), r)
        self.assertEqual(len(f.fake.ops), 1)
        c = f.engine.record_outcome('dec-0001', {'outcome': 'RECOVERED', 'ref': 'm:1'})
        self.assertEqual((c['final_outcome'], c['execution_record']), ('RECOVERED', r['execution_record']))

    def test_invalid_measurement_after_execution_is_bound_not_raised(self):
        f = Fixture()
        f.measurement = {'outcome': 'MAYBE', 'ref': 'm:1'}
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertIn('MEASUREMENT_REFUSED', codes(r))
        self.assertEqual(len(f.fake.ops), 1)

    def test_execute_exception_in_process_is_indeterminate_and_never_retried(self):
        f = Fixture()
        x = Raising()
        f.engine.executor_factory = lambda cfg, d: x
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome']), ('COMPLETED', 'EXECUTION_INDETERMINATE'))
        self.assertEqual(f.handle(f.req()), r)
        f.reopen(executor_factory=lambda cfg, d: x)
        self.assertEqual(f.handle(f.req())['final_outcome'], 'EXECUTION_INDETERMINATE')
        self.assertEqual(x.calls, 1)

    def test_restart_after_execution_without_response_preserves_the_receipt(self):
        f = Fixture()
        a, q = f.engine.audit, f.req(1)
        a.append('REQUEST', T0, decision_id='dec-0001', request_sha256=common.sha256_obj(q), valid=True, request=q)
        a.append('EXECUTION_STARTED', T0, decision_id='dec-0001', op={}, target='t', action='restart')
        xr = {'ok': True, 'rc': 0, 'timed_out': False}
        ref = a.append('EXECUTION', T0 + 1, decision_id='dec-0001', record=xr)
        f.reopen()
        r = f.engine.get('dec-0001')
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'))
        self.assertEqual(r['execution_record'], dict(xr, audit=ref))
        self.assertEqual(f.handle(q), r)
        self.assertEqual(f.fake.ops, [])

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


class TestEngineConfigIdentityAndStop(unittest.TestCase):
    def test_config_changed_before_execution_blocks(self):
        f = Fixture()

        def swap(cfg, d):
            f.write_cfg(executor={'kind': 'kubectl', 'context': 'kind-other'})
            f.engine.config_sha256 = None  # even without a governance binding the bytes must not change mid-decision
            return f.fake
        f.engine.executor_factory = swap
        r = f.handle(f.req())
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['CONFIG_CHANGED']))
        self.assertEqual(f.fake.ops, [])

    def test_config_not_matching_the_bound_identity_never_executes(self):
        f = Fixture()
        f.reopen(config_sha256='0' * 64)
        r = f.handle(f.req())
        self.assertIn('CONFIG_IDENTITY_MISMATCH', r['mode']['config_problems'])
        self.assertEqual(f.fake.ops, [])

    def test_stop_raised_during_assessment_refuses_the_new_action(self):
        for link in (False, True):
            f = Fixture()
            stop = os.path.join(f.d, 'factory-store', 'STOP')

            def latch(cfg, d, stop=stop, link=link, f=f):
                os.makedirs(os.path.dirname(stop), exist_ok=True)
                os.symlink('/nonexistent-odys-stop-target', stop) if link else wt(stop, 'stop\n')
                return f.fake
            f.engine.executor_factory = latch
            r = f.handle(f.req())
            self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['OPERATOR_STOP']), link)
            self.assertEqual(f.fake.ops, [])

    def test_escalation_is_not_withheld_by_stop(self):
        f = Fixture()
        os.makedirs(os.path.join(f.d, 'factory-store'), exist_ok=True)
        wt(os.path.join(f.d, 'factory-store', 'STOP'), 'stop\n')
        q = f.req(1, action='escalate', params={'severity': 'page', 'summary': 'redis latency'}, target={'namespace': NS, 'dependency': 'redis'})
        self.assertEqual(f.handle(q)['status'], 'ACCEPTED')
        self.assertEqual(codes(f.handle(f.req(2))), ['OPERATOR_STOP'])
        self.assertEqual(f.fake.ops, [])

    def test_ttl_is_retested_at_the_instant_the_action_begins(self):
        f = Fixture()
        real = eng.load_config_bound
        calls = []

        def slow(path):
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


class TestDirectEntry(unittest.TestCase):
    def test_a_direct_entry_never_executes_and_still_escalates(self):
        f = Fixture(governed=False)
        r = f.handle(f.req())
        self.assertIn('GOVERNED_AUTHORITY_REQUIRED', codes(r))
        self.assertEqual((r['mode']['effective'], f.fake.ops), ('SHADOW', []))
        r = f.handle(f.req(2, action='escalate', params={'severity': 'page', 'summary': 'redis latency'},
                           target={'namespace': NS, 'dependency': 'redis'}))
        self.assertTrue((r.get('execution_record') or {}).get('ok'), r)

    def test_the_production_executor_never_sheds_load(self):
        f = Fixture()
        f.reopen(executor_factory=None)
        q = f.req(1, action='load_shed', params={'level_pct': 30})
        f.approve(q)
        r = f.handle(q)
        self.assertIn('RESTORATION_UNAVAILABLE', codes(r))
        self.assertNotIn('EXECUTION_STARTED', [e['kind'] for e in f.engine.audit.entries])


FAKE_KUBECTL_BOUND = """#!%s
# Test double for the kubectl binary (no cluster): records argv and the kubeconfig bytes it was handed, exits 0; `auth can-i`
# answers FAKE_CAN_I (default no, exit 1, as kubectl does), or FAKE_CAN_I_NS_SECRETS for `get secrets -n <ns>`; `auth whoami
# -o json` answers the user FAKE_WHOAMI (default the executor ServiceAccount).
import json, os, sys
a = sys.argv[1:]
kc = a[a.index('--kubeconfig') + 1] if '--kubeconfig' in a else None
with open(os.environ['FAKE_KUBECTL_LOG'], 'a') as f:
    f.write(json.dumps({'argv': a, 'kubeconfig_bytes': open(kc).read() if kc else None}) + '\\n')
if 'whoami' in a:
    print(json.dumps({'kind': 'SelfSubjectReview', 'status': {'userInfo': {'username': os.environ.get(
        'FAKE_WHOAMI', 'system:serviceaccount:odys-connector:odys-remediation-connector')}}}))
    sys.exit(0)
if 'can-i' in a:
    answer = os.environ.get('FAKE_CAN_I', 'no')
    if a[a.index('can-i') + 1:a.index('can-i') + 3] == ['get', 'secrets'] and '-n' in a:
        answer = os.environ.get('FAKE_CAN_I_NS_SECRETS', answer)
    print(answer)
    sys.exit(0 if answer == 'yes' else 1)
"""


class TestBoundKubectlExecution(unittest.TestCase):
    """The production executor runs only the pinned kubectl bytes with the pinned kubeconfig bytes in the explicit context, on
    the request's own target, after the live ownership check and the pre-intervention record. Only kubectl is faked."""

    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='bound-')
        self.kubectl = os.path.join(self.d, 'kubectl')
        wt(self.kubectl, FAKE_KUBECTL_BOUND % sys.executable)
        os.chmod(self.kubectl, 0o755)
        self.kubeconfig = os.path.join(self.d, 'kubeconfig')
        wt(self.kubeconfig, token_kubeconfig())  # test fixture, no cluster
        os.chmod(self.kubeconfig, 0o600)
        self.log = os.path.join(self.d, 'kubectl.log')
        os.environ['FAKE_KUBECTL_LOG'] = self.log
        self.op = {'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': NS}
        self.target = {'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'checkout'}}
        self.n = 0

    def tearDown(self):
        os.environ.pop('FAKE_KUBECTL_LOG', None)
        for k in ('FAKE_CAN_I', 'FAKE_CAN_I_NS_SECRETS', 'FAKE_WHOAMI'):
            os.environ.pop(k, None)
        shutil.rmtree(self.d, ignore_errors=True)

    def cfg(self, **over):
        exe = {'kind': 'kubectl', 'context': 'kind-test-fixture', 'kubectl': self.kubectl,
               'kubectl_sha256': common.sha256_file(self.kubectl), 'kubeconfig': self.kubeconfig,
               'kubeconfig_sha256': common.sha256_file(self.kubeconfig)}
        exe.update(over)
        return {'executor': {k: v for k, v in exe.items() if v is not None}}

    def run_op(self, x, op=None, target=None):
        self.n += 1
        return x.execute(op or self.op, 'dec-%d' % self.n, 30, target=target or self.target, namespace_view=lambda ns: OWNED,
                         audit=ex.InterventionAudit(os.path.join(self.d, 'audit')), action_lock=lambda: store_mod.action_lock(self.d))

    def all_calls(self):
        return [json.loads(x) for x in rl(self.log)] if os.path.exists(self.log) else []

    def calls(self):
        """The ops run (not the identity checks before each)."""
        return [c for c in self.all_calls() if 'auth' not in c['argv']]

    def test_before_every_op_the_identity_is_checked_not_to_be_cluster_admin_or_read_secrets(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        self.assertTrue(self.run_op(x)['ok'])
        asked = [c['argv'] for c in self.all_calls()]
        self.assertEqual([a[a.index('auth'):] for a in asked[:-1]],
                         [['auth', 'whoami', '-o', 'json'],
                          ['auth', 'can-i', '*', '*', '--all-namespaces'], ['auth', 'can-i', 'list', 'secrets', '--all-namespaces'],
                          ['auth', 'can-i', 'get', 'secrets', '-n', NS], ['auth', 'can-i', '*', '*', '-n', NS]])
        for a in asked:
            self.assertEqual(a[:2], ['--context', 'kind-test-fixture'])
        for answer in ('yes', 'maybe'):
            with self.subTest(answer):
                os.unlink(self.log)
                os.environ['FAKE_CAN_I'] = answer
                with self.assertRaises(ex.ExecutorRefused) as cm:
                    self.run_op(x)
                self.assertIn('cluster-admin' if answer == 'yes' else 'could not be checked', str(cm.exception))
                self.assertEqual(self.calls(), [], 'an identity with cluster-admin (or one that cannot be checked) runs nothing')

    def test_only_the_executor_service_account_runs(self):
        # another ServiceAccount's bounded token (one that may read secrets in the world namespace, say) is not the executor
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        for who in ('system:serviceaccount:%s:default' % NS, 'system:serviceaccount:odys-connector:other', 'kubernetes-admin', ''):
            with self.subTest(who):
                os.environ['FAKE_WHOAMI'] = who
                with self.assertRaises(ex.ExecutorRefused) as cm:
                    self.run_op(x)
                self.assertIn('not the executor ServiceAccount', str(cm.exception))
                self.assertEqual(self.calls(), [])

    def test_a_refusal_before_kubectl_runs_is_recorded_refused_with_its_code_not_interrupted(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        audit = ex.InterventionAudit(os.path.join(self.d, 'audit'))
        for name, setup, code in (('another identity', lambda: os.environ.__setitem__('FAKE_WHOAMI', 'kubernetes-admin'),
                                   'EXECUTOR_IDENTITY'),
                                  ('another target', lambda: None, 'NOT_THE_REQUEST_TARGET')):
            with self.subTest(name):
                setup()
                did = 'dec-refused-%s' % code
                tgt = self.target if code != 'NOT_THE_REQUEST_TARGET' else {'namespace': NS, 'workload': {'kind': 'deployment',
                                                                                                         'name': 'cart'}}
                with self.assertRaises(ex.ExecutorRefused) as cm:
                    x.execute(self.op, did, 30, target=tgt, namespace_view=lambda ns: OWNED, audit=audit,
                              action_lock=lambda: store_mod.action_lock(self.d))
                self.assertEqual(cm.exception.code, code)
                self.assertEqual(audit.result(did), 'REFUSED')
                out = common.read_json(os.path.join(audit.root, did, ex.INTERVENTION_OUTCOME))
                self.assertEqual((out['interrupted'], out['record']['refused']), (False, code))
                os.environ.pop('FAKE_WHOAMI', None)
        self.assertEqual(self.calls(), [])

    def test_an_identity_that_may_read_secrets_or_do_anything_in_the_world_namespace_never_runs(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        os.environ['FAKE_CAN_I_NS_SECRETS'] = 'yes'      # the executor's own token, given secrets in the world namespace
        with self.assertRaises(ex.ExecutorRefused) as cm:
            self.run_op(x)
        self.assertIn('get secrets -n %s' % NS, str(cm.exception))
        self.assertEqual(self.calls(), [])

    def test_a_client_certificate_kubeconfig_never_runs(self):
        # kind's admin kubeconfig: a client certificate identity (cluster-admin), never the executor's
        for name, user in (('client certificate', {'client-certificate-data': 'Q0VSVA==', 'client-key-data': 'S0VZ'}),
                           ('certificate and token', {'token': fake_jwt(time.time()), 'client-certificate-data': 'Q0VSVA=='}),
                           ('basic auth', {'username': 'admin', 'password': 'x'}), ('no credential', {})):
            with self.subTest(name):
                os.chmod(self.kubeconfig, 0o600)
                wt(self.kubeconfig, token_kubeconfig(user=user))
                self.assertTrue([p for p in eng.executor_binding_problems(self.cfg()['executor']) if 'own bounded identity' in p])
                with self.assertRaises(eng.EngineRefused):
                    eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        self.assertEqual(self.all_calls(), [])

    def test_only_a_bounded_unexpired_token_runs(self):
        self.assertEqual(ex.kubeconfig_identity_problems(token_kubeconfig(iat=T0).encode()), [])
        self.assertTrue(ex.kubeconfig_identity_problems(token_kubeconfig(iat=T0, lifetime=ex.TOKEN_MAX_LIFETIME_S + 1).encode()))
        self.assertTrue(ex.kubeconfig_identity_problems(token_kubeconfig(user={'token': 'not-a-jwt'}).encode()))
        self.assertTrue(ex.kubeconfig_identity_problems(b'apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user:\n    token: x\n'),
                        'YAML: the identity cannot be read, refused')
        self.assertTrue(ex.kubeconfig_identity_problems(b'{"users": [], "users": [{"user": {"token": "x"}}]}'), 'duplicate keys')
        self.assertIn('expired', ' '.join(ex.kubeconfig_identity_problems(token_kubeconfig(iat=T0).encode(), now=T0 + 3600)))
        os.chmod(self.kubeconfig, 0o600)
        wt(self.kubeconfig, token_kubeconfig(iat=int(time.time()) - 7200))      # expired an hour ago
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))   # its shape binds; its expiry is checked where it runs
        with self.assertRaises(ex.ExecutorRefused) as cm:
            self.run_op(x)
        self.assertIn('expired', str(cm.exception))
        self.assertEqual(self.all_calls(), [])

    def test_the_pinned_bytes_run_in_the_explicit_context_on_the_request_target(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        xr = self.run_op(x)
        self.assertTrue(xr['ok'], xr)
        [c] = self.calls()
        self.assertEqual(c['argv'][:2], ['--context', 'kind-test-fixture'])
        self.assertNotEqual(c['argv'][c['argv'].index('--kubeconfig') + 1], self.kubeconfig)  # a private verified copy
        self.assertEqual(c['argv'][-3:], ['rollout', 'restart', 'deployment/checkout'])
        self.assertEqual(xr['bound']['target'], self.target)

    def test_terminate_db_connections_runs_one_statement_that_spares_its_own_session(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        op = {'op': 'pg_terminate', 'namespace': NS, 'dependency': 'postgres-001', 'pod': 'postgres-001-6b7c9-x2x9z',
              'container': 'postgres', 'user': 'arena', 'database': 'arena'}
        self.assertTrue(self.run_op(x, op, {'namespace': NS, 'dependency': 'postgres-001'})['ok'])
        [c] = self.calls()
        i = c['argv'].index('exec')
        self.assertEqual(c['argv'][i:i + 8], ['exec', 'postgres-001-6b7c9-x2x9z', '-c', 'postgres', '--', 'psql', '-U', 'arena'])
        self.assertEqual(c['argv'][-1], "SELECT count(pg_terminate_backend(pid)) FROM pg_stat_activity WHERE datname = 'arena' "
                                        "AND pid <> pg_backend_pid()")
        self.assertEqual(c['argv'][c['argv'].index('-n') + 1], NS)

    def test_the_production_executor_needs_every_runtime_pin(self):
        for k, bad in (('kubectl', None), ('kubectl', 'kubectl'), ('kubectl_sha256', None), ('kubeconfig', None),
                       ('kubeconfig', 'kubeconfig'), ('kubeconfig_sha256', None), ('context', None), ('kubectl_sha256', 'x')):
            with self.subTest(k=k, bad=bad):
                with self.assertRaises(eng.EngineRefused):
                    eng.executor_from_config(self.cfg(**{k: bad}), os.path.join(self.d, 'esc'))

    def test_changed_inputs_never_run(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        os.chmod(self.kubectl, 0o700)
        with open(self.kubectl, 'a') as f:
            f.write('# changed\n')
        with self.assertRaises(ex.ExecutorRefused):
            self.run_op(x)
        self.assertEqual(self.calls(), [])

    def test_a_kubeconfig_that_references_external_credentials_never_runs(self):
        wt(self.kubeconfig, 'apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user:\n    exec:\n      command: fetch-token\n')
        self.assertTrue([p for p in eng.executor_binding_problems(self.cfg()['executor']) if 'kubeconfig' in p])
        with self.assertRaises(eng.EngineRefused):
            eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))

    def test_an_op_that_is_not_the_request_target_never_runs(self):
        x = eng.executor_from_config(self.cfg(), os.path.join(self.d, 'esc'))
        for name, tgt in (('another workload', {'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'cart'}}),
                          ('another namespace', {'namespace': 'arena-ep2', 'workload': {'kind': 'deployment', 'name': 'checkout'}}),
                          ('another kind', {'namespace': NS, 'workload': {'kind': 'statefulset', 'name': 'checkout'}}),
                          ('a dependency', {'namespace': NS, 'dependency': 'checkout'})):
            with self.subTest(name):
                with self.assertRaises(ex.ExecutorRefused):
                    self.run_op(x, target=tgt)
        self.assertEqual(self.calls(), [])



class TestStopActionLock(unittest.TestCase):
    """The executor's last STOP and ownership check and its kubectl call are one critical section under the store's
    STOP/action lock (store.action_lock); setting STOP takes the same lock (store.set_stop). The race the formal model found
    (STOP set between the last check and the kubectl call) cannot happen."""

    class Probe(ex.FakeExecutor):
        """_run stands for the kubectl call: it records whether the STOP latch existed at that instant, and may run a hook."""
        def __init__(self, d, stop_path, hook=None):
            super().__init__(os.path.join(d, 'esc'))
            self.stop_path, self.hook, self.stop_at_call = stop_path, hook, []

        def _run(self, op, timeout_s, target=None):
            if self.hook:
                self.hook()
            self.stop_at_call.append(os.path.lexists(self.stop_path))
            return super()._run(op, timeout_s, target)

    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.store = os.path.join(self.d, 'store')
        os.makedirs(self.store)
        self.stop = store_mod.paths(self.store)['stop']
        self.op = {'op': 'rollout_restart', 'kind': 'deployment', 'name': 'checkout', 'namespace': NS}
        self.audit = ex.InterventionAudit(os.path.join(self.d, 'audit'))

    def tearDown(self):
        shutil.rmtree(self.d, ignore_errors=True)

    def execute(self, x, did, **kw):
        kw.setdefault('action_lock', lambda: store_mod.action_lock(self.store))
        return x.execute(self.op, did, 30, namespace_view=lambda ns: OWNED, audit=self.audit,
                         stop=lambda: os.path.lexists(self.stop), **kw)

    def test_stop_set_inside_the_window_waits_for_the_action_and_no_action_runs_after_it(self):
        """STOP is requested after the executor's last STOP check, before its kubectl call: set_stop blocks on the lock, so
        the latch never exists at the kubectl call; once set, the next action is NO_ACTION and nothing runs."""
        setter, done = [], threading.Event()

        def stop_in_window():
            t = threading.Thread(target=lambda: (setter.append(store_mod.set_stop(self.store, 'test STOP')), done.set()))
            t.start()
            setter.append(t)
            self.assertFalse(done.wait(0.5), 'set_stop must not finish while the executor holds the action lock')
        x = self.Probe(self.d, self.stop, hook=stop_in_window)
        rec = self.execute(x, 'dec-window')
        self.assertTrue(rec['ok'])
        self.assertTrue(done.wait(10), 'set_stop finishes once the action is over')
        setter[0].join(10)
        self.assertEqual(x.stop_at_call, [False], 'STOP never exists at the instant of the kubectl call')
        self.assertEqual(setter[1], (self.stop, True), 'the latch was set under the lock')
        self.assertTrue(os.path.lexists(self.stop))
        x.hook = None
        with self.assertRaises(ex.ExecutorRefused) as cm:
            self.execute(x, 'dec-after')
        self.assertIn('NO_ACTION', str(cm.exception))
        self.assertEqual(len(x.ops), 1, 'no action runs once STOP is set')
        self.assertEqual(self.audit.result('dec-after'), 'NO_ACTION')

    def test_stop_being_set_when_the_executor_arrives_means_no_action_runs(self):
        """The setter holds the lock (STOP is being set) while an action arrives: the executor waits, then its last check sees
        the latch and nothing runs."""
        x = self.Probe(self.d, self.stop)
        out, err = [], []
        with store_mod.action_lock(self.store):
            def act():
                try:
                    out.append(self.execute(x, 'dec-racer'))
                except ex.ExecutorRefused as e:
                    err.append(e)
            t = threading.Thread(target=act)
            t.start()
            time.sleep(0.3)
            self.assertEqual(x.ops, [], 'the executor waits for the lock before its last check')
            with open(self.stop, 'w') as f:    # what set_stop does under the lock
                f.write('STOP\n')
        t.join(10)
        self.assertEqual((out, x.ops, x.stop_at_call), ([], [], []), 'no action ran')
        self.assertEqual(len(err), 1)
        self.assertEqual(self.audit.result('dec-racer'), 'NO_ACTION')

    def test_a_cluster_op_without_the_lock_or_with_a_busy_lock_never_runs(self):
        x = self.Probe(self.d, self.stop)
        with self.assertRaises(ex.ExecutorRefused):
            self.execute(x, 'dec-nolock', action_lock=None)
        with store_mod.action_lock(self.store):
            with self.assertRaises(ex.ExecutorRefused) as cm:
                self.execute(x, 'dec-busy', action_lock=lambda: store_mod.action_lock(self.store, wait_s=0.2))
        self.assertEqual(cm.exception.code, 'ACTION_LOCK_BUSY')
        self.assertEqual((x.ops, self.audit.result('dec-nolock'), self.audit.result('dec-busy')), ([], ex.NO_RECORD, ex.NO_RECORD))
        self.assertFalse(os.path.lexists(self.stop))

    def test_a_failing_writer_check_under_the_lock_refuses_before_kubectl(self):
        x = self.Probe(self.d, self.stop)
        with self.assertRaises(ex.ExecutorRefused) as cm:
            self.execute(x, 'dec-writer', writer_check=lambda: 'FACTORY_WRITER_LOCK_FREE: held by 1 process(es)')
        self.assertEqual((cm.exception.code, x.ops, self.audit.result('dec-writer')), ('FACTORY_WRITER_CHANGED', [], 'REFUSED'))
        self.assertEqual(self.execute(x, 'dec-writer-ok', writer_check=lambda: None)['ok'], True)

    def test_set_stop_never_withholds_the_latch(self):
        """A holder past every bound: the latch is still created, without the lock, and says so."""
        with store_mod.action_lock(self.store):
            self.assertEqual(store_mod.set_stop(self.store, 'late', wait_s=0.2), (self.stop, False))
        self.assertTrue(os.path.lexists(self.stop))
        self.assertEqual(store_mod.set_stop(self.store, 'again'), (self.stop, True), 'an existing latch is left as it is')
        with open(self.stop) as f:
            self.assertEqual(f.read(), 'late\n')


if __name__ == '__main__':
    unittest.main()
