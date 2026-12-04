"""E1-E3: experiment-remediation-grant.v1, per-episode budgets, evidence-identity audit links and mock-Brain end-to-end tests.

  nice -n 19 python3 -I -B -m unittest discover -s ops/factory/v2/tests -p 'test_v2_connector_grant.py'
Offline only: every executor is FakeExecutor, every cluster read FakeClusterView, every experiment state FakeExperimentView or a
temp lifecycle event log; lock holders are faked. No kubectl, no cluster, no live store.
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

from v2 import common, lifecycle  # noqa: E402
from v2.api import server as roapi  # noqa: E402
from v2.iface import connector as i8, contract as i4, identity as i9  # noqa: E402
from v2.connector import engine as eng, executor as ex, grant as gr, mock_brain, schemas, server as csrv  # noqa: E402

T0 = 1793664000  # 2026-11-03T00:00:00Z
MI = 1 << 20
REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
NS = 'arena-ep-0001'
XID = 'x-ep0001'
CHECKOUT = {'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'checkout'}}
CART = {'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'cart'}}
FIXTURES = []


def wj(path, obj, mode=None):
    if os.path.exists(path):
        os.chmod(path, 0o600)
    with open(path, 'w') as f:
        json.dump(obj, f)
    if mode is not None:
        os.chmod(path, mode)


def wt(path, text, mode=0o644):
    if os.path.exists(path):
        os.chmod(path, 0o600)
    with open(path, 'w') as f:
        f.write(text)
    os.chmod(path, mode)  # trusted inputs: owner-only writable (the test umask 002 would make them group-writable)


def mkd(path):
    os.makedirs(path, mode=0o700, exist_ok=True)
    os.chmod(path, 0o700)
    return path


def audit_failed(f, did):
    """Failed check names in the operator CHECKS audit entry of a decision (the unmasked truth)."""
    e = [x for x in f.audit() if x['kind'] == 'CHECKS' and x['decision_id'] == did][-1]
    return [c['check'] for c in e['checks'] if not c['ok']]


def codes(r):
    return [x['code'] for x in r['reasons']]


def failed(r):
    return [c['check'] for c in r['checks'] if not c['ok']]


def wl(replicas=1, moving=False):
    return {'replicas': replicas, 'ready_replicas': replicas, 'rollout_in_progress': moving, 'pod_requests': {'cpu': 0.1, 'memory': 128 * MI}}


def tearDownModule():
    for f in FIXTURES:
        f.engine.close()
        shutil.rmtree(f.d, ignore_errors=True)


SERVICES = [{'kind': 'deployment', 'name': 'cart'}, {'kind': 'deployment', 'name': 'checkout'}]


def grant_policy(**over):
    c = {'principals': ['odys-brain'], 'catalogue': {'version': gr.CATALOGUE_VERSION, 'sha256': gr.catalogue_v2()['sha256']},
         'blast_radius': {'max_pods_affected': 4}, 'max_request_ttl_s': 600, 'executor_timeout_s': 30, 'approval_required': [],
         'workload_cover': 'episode_superset', 'min_cover_workloads': 2}
    c.update(over)
    return c


def grant_body(contract_sha, t0, episode='ep-0001', experiment=XID, policy=None, **over):
    """(I8 grant, connector policy). Workloads: the target checkout plus the episode's non-target service cart (superset)."""
    kw = dict(grant_id='g-%s' % episode, experiment_id=experiment, episode=episode, target={'kind': 'deployment', 'name': 'checkout'},
              episode_workloads=SERVICES, verbs=['rollback', 'restart'], contract_sha256=contract_sha, issued_at=t0, ttl_s=3600,
              budget={'max_actions': 3, 'per_workload_max': 2}, cooldown_s=300)
    kw.update(over)
    return gr.build_grant(**kw), grant_policy(**(policy or {}))


class Fixture:
    """A connector engine with an adopted grant for experiment x-ep0001 / episode ep-0001 (namespace arena-ep-0001)."""

    def __init__(self, mode='AUTO_RECOVER', enabled=True, t0=T0, body_over=None, inepisode=False, grant=True, policy_over=None):
        self.d = tempfile.mkdtemp()
        FIXTURES.append(self)
        self.t0 = t0
        self.grants_dir = mkd(os.path.join(self.d, 'grants'))
        self.ledger = mkd(os.path.join(self.d, 'episode-ledger'))
        self.pins, self.cfg_path, self.cfg_args = [], os.path.join(self.d, 'connector.json'), None
        self.deleg = os.path.join(self.d, 'DELEGATION.md')
        wt(self.deleg, 'operator delegation: adopt experiment remediation grants for the test campaign\n')
        self.contract = os.path.join(self.d, 'EXPERIMENT-CONTRACT.json')
        c = i4.example()
        wt(self.contract, json.dumps(c))
        self.contract_sha = c['scientific_sha256']
        if grant:
            self.adopt(*grant_body(self.contract_sha, t0, policy=dict({'contract_path': self.contract}, **(policy_over or {})),
                                   **(body_over or {})))
        self.evidence = {'seed': 424242, 'case_id': 'case-ep-0001', 'contract_sha256': self.contract_sha, 'episode_id': 'ep-0001',
                         'domain_sha256': 'd' * 64, 'executor_config_sha256': 'e' * 64}
        self.view = gr.FakeExperimentView({XID: {'lifecycle_state': 'OBSERVATION', 'factory_auto_remediation': bool(inepisode),
                                                 'evidence_identity': dict(self.evidence), 'services': list(SERVICES)}})
        self.write_cfg(mode, enabled)
        self.clock = [t0 + 10]
        self.locks = {}
        self.v2store = os.path.join(self.d, 'v2store')
        self.cluster = ex.FakeClusterView({NS: {'exists': True, 'labels': {'arena.aiops/owned': 'true'}, 'deleting': False},
                                           'arena-ep-0002': {'exists': True, 'labels': {}, 'deleting': False}},
                                          {NS + '/deployment/checkout': wl(moving=True), NS + '/deployment/cart': wl(2),
                                           NS + '/deployment/other': wl(), 'arena-ep-0002/deployment/checkout': wl()})
        self.fake = ex.FakeExecutor(os.path.join(self.d, 'state', 'escalations'), clock=lambda: self.clock[0])
        self.measurement = None
        self.engine = self.new_engine()

    def adopt(self, g, c, tag='1', pin=True):
        draft = gr.draft(self.deleg, {'ref': 'OP-G%s' % tag, 'text': 'I delegate experiment grant adoption.'}, g, c)
        review = os.path.join(self.d, 'REVIEW-%s.md' % g['content_sha256'][:16])
        wt(review, 'VERDICT: NO BLOCKER\nreviewed grant draft %s\n' % draft['content_sha256'])
        path = gr.adopt(draft, review, self.grants_dir)
        if pin:  # the operator pins the adopted grant's I8 content_sha256 in the 0600 config
            self.pins.append(g['content_sha256'])
            if self.cfg_args:
                self.write_cfg(*self.cfg_args[0], **self.cfg_args[1])
        return path

    def write_cfg(self, mode, enabled=True, **extra):
        self.cfg_args = ((mode, enabled), extra)
        cfg = {'schema': eng.CONFIG_SCHEMA, 'mode': mode, 'principal': 'odys-brain', 'grants_dir': self.grants_dir,
               'grant_sha256s': list(self.pins), 'episode_ledger_dir': self.ledger,
               'executor': {'enabled': enabled, 'kind': 'kubectl', 'context': 'kind-test'},
               'factory_store': os.path.join(self.d, 'factory-store')}  # the STOP latch every executing entry needs
        cfg.update(extra)
        cfg = {k: v for k, v in cfg.items() if v is not None}
        wj(self.cfg_path, cfg, 0o600)

    def new_engine(self, experiments='fake', state='state'):
        c = eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=self.v2store,
                          lock_holders=lambda p: self.locks.get(p, []))
        return eng.Engine(os.path.join(self.d, state), self.cfg_path, cluster=self.cluster, executor_factory=lambda cfg, d: self.fake,
                          measure=lambda req, plan, xr: self.measurement, conflicts=c, clock=lambda: self.clock[0],
                          experiments=self.view if experiments == 'fake' else experiments)

    def req(self, n=1, action='rollback', params=None, target=None, mode='AUTO_RECOVER', ttl_s=300, issued=None, xid=XID,
            approval_ref=None):
        az = {'principal': 'odys-brain'}
        if approval_ref:
            az['approval_ref'] = approval_ref
        return {'schema': schemas.REQUEST_SCHEMA, 'decision_id': 'gdec-%04d' % n, 'issued_at': schemas.iso(issued or self.clock[0]),
                'correlation': {'experiment_id': xid, 'incident_id': 'inc-1'}, 'requested_mode': mode,
                'action': {'type': action, 'params': params or {}}, 'target': target or CHECKOUT,
                'evidence_ref': 'odys-api:/api/v1/factory/experiments/%s/telemetry' % xid, 'authorization_context': az,
                'ttl_s': ttl_s, 'idempotency_key': 'gidem-%04d' % n}

    def handle(self, req):
        return self.engine.handle(req, 'odys-brain')

    def set_state(self, **kw):
        self.view.states[XID].update(kw)

    def audit(self):
        with open(os.path.join(self.d, 'state', 'AUDIT.jsonl')) as f:
            return [json.loads(x) for x in f]


def brain_text(r):
    """Everything a Brain sees in a response."""
    return json.dumps(r, sort_keys=True)


def grant_path(f):
    return os.path.join(f.grants_dir, sorted(n for n in os.listdir(f.grants_dir) if n.startswith('GRANT-'))[0])


class TestGrantRecord(unittest.TestCase):
    def setUp(self):
        self.f = Fixture()
        self.g, self.c = grant_body(self.f.contract_sha, T0)

    def test_conforms_to_i8(self):
        self.assertEqual(gr.SCHEMA, i8.SCHEMA)
        self.assertEqual((i8.validate(self.g), gr.problems(self.g, self.c)), ([], []))
        self.assertTrue(common.verify_stamp(self.g))
        self.assertEqual(self.g['expires_at'], schemas.iso(T0 + 3600))
        self.assertEqual(gr.validate_grant(i8.example()), [])  # the frozen I8 example passes the connector floor
        self.assertIs(i8.validate_request, schemas.validate_request)
        rec = gr.load(grant_path(self.f))[0]
        self.assertEqual(i8.validate(rec['grant']), [])  # the adopted file carries the I8 record verbatim
        with open(os.path.join(os.path.dirname(HERE), 'connector', 'examples', 'experiment_remediation_grant.json')) as fh:
            x = json.load(fh)
        self.assertEqual((x['schema'], i8.validate(x['grant']), gr.validate_policy(x['policy'], x['grant'])),
                         (gr.ADOPTION_SCHEMA, [], []))

    def test_floors(self):
        g, c = self.g, self.c

        def restamp(**over):
            return common.stamp(dict({k: v for k, v in g.items() if k != 'content_sha256'}, **over))
        bad_grants = [restamp(namespace='kube-system'), restamp(namespace='default'), restamp(namespace='arena-d6-x'),
                      restamp(allowed_lifecycle_states=['BASELINE']), restamp(allowed_lifecycle_states=['CLEANUP']),
                      restamp(ttl_s=7201, expires_at=schemas.iso(T0 + 7201)), restamp(expires_at=schemas.iso(T0 + 10)),
                      restamp(verbs=['scale']), restamp(verbs=['load_shed']), restamp(in_episode_auto_remediation=True),
                      restamp(contract_sha256='abc'), restamp(extra=1), dict(g, cooldown_s=1)]  # last: stamp broken
        for b in bad_grants:
            self.assertTrue(gr.problems(b, c), b)
        bad_policies = [{'principals': []}, {'catalogue': {'version': gr.CATALOGUE_VERSION, 'sha256': '0' * 64}},
                        {'catalogue': {'version': 'odys.factory.v2.remediation-catalogue.v1', 'sha256': gr.catalogue_v2()['sha256']}},
                        {'approval_required': ['rollback'], 'approvers': ['odys-brain'], 'approvals_dir': '/x'},
                        {'approval_required': ['rollback']}, {'approval_required': ['scale']}, {'contract_path': 'rel.json'},
                        {'workload_cover': 'none'}, {'min_cover_workloads': 1}, {'extra': 1}]
        for over in bad_policies:
            self.assertTrue(gr.validate_policy(dict(c, **over), g), over)
        self.assertEqual(gr.validate_policy(dict(c, approval_required=['rollback'], approvers=['alice'], approvals_dir='/x'), g), [])
        with self.assertRaises(gr.GrantRefused):
            gr.draft(self.f.deleg, {'ref': 'X', 'text': 'x'}, restamp(namespace='kube-system'), c)
        with self.assertRaises(gr.GrantRefused):
            gr.draft(self.f.deleg, {'ref': '', 'text': ''}, g, c)

    def test_superset_hides_the_target(self):
        """Mitigation for target disclosure: the granted set is the target plus the episode's non-target services, sorted."""
        svcs = [{'kind': 'deployment', 'name': n} for n in ('payments', 'cart', 'search')]
        g = gr.build_grant('g-x', XID, 'ep-0001', {'kind': 'deployment', 'name': 'orders'}, svcs, ['rollback'], 'a' * 64, T0, 600)
        self.assertEqual([w['name'] for w in g['workloads']], ['cart', 'orders', 'payments', 'search'])
        g2 = gr.build_grant('g-x', XID, 'ep-0001', {'kind': 'deployment', 'name': 'cart'}, svcs + [{'kind': 'deployment', 'name': 'orders'}],
                            ['rollback'], 'a' * 64, T0, 600)
        self.assertEqual(g2['workloads'], g['workloads'])  # a different target yields the same granted set
        self.assertEqual(gr.validate_policy(grant_policy(min_cover_workloads=4), g), [])
        self.assertTrue(gr.validate_policy(grant_policy(min_cover_workloads=5), g))
        exact = gr.build_grant('g-x', XID, 'ep-0001', {'kind': 'deployment', 'name': 'orders'}, svcs, ['rollback'], 'a' * 64, T0, 600,
                               cover='exact')
        self.assertEqual(len(exact['workloads']), 1)
        self.assertTrue(gr.validate_policy(grant_policy(), exact))  # superset flag: a target-only grant is refused
        exact_policy = dict({k: v for k, v in grant_policy().items() if k != 'min_cover_workloads'}, workload_cover='exact')
        self.assertEqual(gr.validate_policy(exact_policy, exact), [])
        unsorted = common.stamp(dict({k: v for k, v in g.items() if k != 'content_sha256'}, workloads=list(reversed(g['workloads']))))
        self.assertTrue(gr.validate_policy(grant_policy(), unsorted))

    def test_adoption_load_and_tamper(self):
        path = grant_path(self.f)
        rec, p = gr.load(path)
        self.assertEqual((p, os.stat(path).st_mode & 0o777), ([], 0o444))
        with self.assertRaises(gr.GrantRefused):
            self.f.adopt(*grant_body(self.f.contract_sha, T0, policy={'contract_path': self.f.contract}))  # write once
        d = gr.draft(self.f.deleg, {'ref': 'OP', 'text': 'x'}, *grant_body(self.f.contract_sha, T0 + 1))
        rv = os.path.join(self.f.d, 'R-nosha.md')
        wt(rv, 'VERDICT: NO BLOCKER\nno sha here\n')
        for review in (rv, None, self.f.deleg):
            with self.assertRaises(gr.GrantRefused):
                gr.adopt(d, review, os.path.join(self.f.d, 'other'))
        os.chmod(path, 0o644)
        self.assertIn('grant file is not a regular 0444 file', gr.load(path)[1])
        os.chmod(path, 0o600)
        x = common.read_json(path)
        x['grant']['workloads'][0]['name'] = 'everything'
        wj(path, x, 0o444)
        self.assertTrue(gr.load(path)[1])

    def test_catalogue_v2_mirror(self):
        self.assertEqual(gr.GRANT_VERBS, {'rollback': {'catalogue_action': 'rollout_undo', 'executes': True, 'cluster': True},
                                          'restart': {'catalogue_action': 'restart_workload', 'executes': False, 'cluster': True},
                                          'escalate': {'catalogue_action': None, 'executes': True, 'cluster': False}})
        with open(os.path.join(REPO, 'arena', 'internal', 'remediation', 'remediation.go')) as fh:
            go = fh.read()
        for pin in ('ActionRolloutUndo Action = "rollout_undo"', 'ActionRestartWorkload Action = "restart_workload"',
                    'out[i].ObserveOnly = out[i].Action == ActionRestartWorkload', 'CatalogueVersionV2 = "arena.remediation-catalogue.v2"',
                    '{ActuatorID: "F-BAD-DEPLOY", Action: ActionRolloutUndo}'):
            self.assertIn(pin, go)
        self.assertEqual(gr.catalogue_v2()['arena_catalogue'], 'arena.remediation-catalogue.v2')

    def test_rbac_generated_scoped(self):
        rec = gr.load(grant_path(self.f))[0]
        y = gr.rbac_manifest(rec)
        self.assertIn('namespace: arena-ep-0001', y)
        self.assertIn('resourceNames: ["checkout"]', y)
        self.assertIn('resourceNames: ["cart"]', y)
        self.assertIn('verbs: ["get", "patch"]', y)
        self.assertIn('resources: ["replicasets"]', y)
        self.assertIn('expires-at: "%s"' % schemas.iso(T0 + 3600), y)
        self.assertIn(rec['grant']['content_sha256'], y)
        for bad in ('"*"', 'delete', 'create', 'secrets', 'pods/exec', 'ClusterRole', 'kube-system', 'deployments/scale'):
            self.assertNotIn(bad, y)
        g, c = grant_body(self.f.contract_sha, T0 + 2, verbs=['restart'])
        y2 = gr.rbac_manifest(gr.load(self.f.adopt(g, c, 'obs'))[0])
        self.assertNotIn('patch', y2)  # observe_only verbs get read only
        self.assertNotIn('replicasets', y2)


class TestModes(unittest.TestCase):
    def test_safe_default_observe(self):
        f = Fixture()
        os.unlink(f.cfg_path)
        r = f.handle(f.req())
        self.assertEqual((r['status'], r['final_outcome'], r['mode']['effective']), ('ACCEPTED', 'RECORDED_OBSERVE_ONLY', 'OBSERVE'))
        f.write_cfg('AUTO_RECOVER', grants_dir='relative/grants')
        r = f.handle(f.req(2))
        self.assertEqual((r['mode']['effective'], r['mode']['config_problems']), ('OBSERVE', ['CONFIG_GRANTS_DIR']))
        f.write_cfg('AUTO_RECOVER')
        os.chmod(f.cfg_path, 0o644)
        self.assertEqual(f.handle(f.req(3))['mode']['effective'], 'OBSERVE')
        self.assertEqual(f.fake.ops, [])

    def test_observe_shadow_auto_recover(self):
        f = Fixture(mode='OBSERVE')
        r = f.handle(f.req(1))
        self.assertEqual((r['final_outcome'], r['would_execute'], r['checks']), ('RECORDED_OBSERVE_ONLY', None, []))
        f.write_cfg('SHADOW')
        r = f.handle(f.req(2))
        self.assertEqual((r['status'], r['would_execute'], r['final_outcome']), ('ACCEPTED', True, 'SHADOW_WOULD_EXECUTE'))
        self.assertEqual(r['grant']['grant_id'], 'g-ep-0001')
        self.assertIsNone(r['policy'])
        self.assertIn('EXPERIMENT_GRANT', [c['check'] for c in r['checks']])
        self.assertNotIn('NOT_AN_EXPERIMENT_NAMESPACE', [c['check'] for c in r['checks']])
        self.assertEqual(f.fake.ops, [])
        f.write_cfg('AUTO_RECOVER')
        r = f.handle(f.req(3))
        self.assertEqual((r['status'], r['final_outcome']), ('ACCEPTED', 'PENDING_MEASUREMENT'), r['reasons'])
        self.assertEqual(f.fake.ops, [{'op': 'rollout_undo', 'name': 'checkout', 'namespace': NS, 'to_revision': None}])
        self.assertEqual(r['evidence_identity_sha256'], common.sha256_obj(f.evidence))
        ev = {'outcome': 'RECOVERED', 'ref': 'odys-eval:x-ep0001/result', 'sha256': 'a' * 64, 'evaluator': {'id': 'v2-eval', 'version': '1'},
              'evaluation_result_sha256': 'b' * 64, 'disposition': 'TRAINABLE', 'time_to_recovery_s': 42.5,
              'evaluated_at': schemas.iso(T0 + 900)}
        c = f.engine.record_outcome('gdec-0003', ev)
        self.assertEqual((c['status'], c['final_outcome']), ('COMPLETED', 'RECOVERED'))
        oe = c['outcome_evaluation']
        self.assertEqual((oe['disposition'], oe['time_to_recovery_s'], oe['evaluation_result_sha256'], oe['evidence_identity_sha256']),
                         ('TRAINABLE', 42.5, 'b' * 64, r['evidence_identity_sha256']))
        self.assertEqual(c['grant'], r['grant'])
        self.assertIn('evaluation_result', [e['kind'] for e in c['evidence_refs']])
        for bad in ({'outcome': 'RECOVERED', 'ref': 'r', 'disposition': 'PASS'}, {'outcome': 'RECOVERED', 'ref': 'r', 'x': 1},
                    {'outcome': 'RECOVERED', 'ref': 'r', 'time_to_recovery_s': -1}, {'outcome': 'MAYBE', 'ref': 'r'}):
            self.assertTrue(schemas.validate_measurement(bad), bad)

    def test_executor_disabled_blocks(self):
        f = Fixture(enabled=False)
        r = f.handle(f.req())
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['EXECUTOR_DISABLED']))
        self.assertEqual(f.fake.ops, [])


class TestIdempotency(unittest.TestCase):
    def test_dedupe_and_rebuild(self):
        f = Fixture()
        a = f.handle(f.req())
        self.assertEqual(f.handle(f.req()), a)
        self.assertEqual(len(f.fake.ops), 1)
        self.assertEqual(codes(f.handle(dict(f.req(), ttl_s=301))), ['IDEMPOTENCY_KEY_REUSED'])
        self.assertEqual(codes(f.handle(dict(f.req(), idempotency_key='gidem-other'))), ['DECISION_ID_REUSED'])
        f.engine.close()
        f.engine = f.new_engine()
        self.assertEqual(f.handle(f.req()), a)
        self.assertEqual(len(f.fake.ops), 1)
        self.assertIn('DEDUPE', [e['kind'] for e in f.audit()])


class TestRefusals(unittest.TestCase):
    """Every refusal executes nothing, and no Brain-visible text names the seed, the phase or the contract path."""

    MASKED = ('EXPERIMENT_STATE_READ', 'GRANT_EPISODE', 'GRANT_CONTRACT_SHA', 'LIFECYCLE_STATE', 'GRANT_COVER', 'EPISODE_LEDGER',
              'TARGET_STATE_READ', 'BLAST_RADIUS')

    def assertRefused(self, f, r, status, code):
        if code in self.MASKED:  # the Brain sees one generic NOT_PERMITTED (BLOCKED); the audit keeps the real check
            self.assertEqual((r['status'], codes(r)[0]), ('BLOCKED', 'NOT_PERMITTED'), r['reasons'])
            self.assertNotIn(code, codes(r) + [c['check'] for c in r['checks']])
            self.assertIn(code, audit_failed(f, r['decision_id']))
        else:
            self.assertEqual(r['status'], status, r['reasons'])
            self.assertIn(code, codes(r))
        self.assertEqual(f.fake.ops, [])
        t = brain_text(r)
        for leak in ('424242', 'case-ep-0001', 'OBSERVATION', 'BASELINE', 'pods', 'replicas', f.contract, f.d):
            self.assertNotIn(leak, t)

    def test_without_grant(self):
        f = Fixture(grant=False)
        self.assertRefused(f, f.handle(f.req()), 'REJECTED', 'NOT_AN_EXPERIMENT_NAMESPACE')
        f.write_cfg('AUTO_RECOVER')
        cfg = common.read_json(f.cfg_path)
        cfg.pop('grants_dir')
        wj(f.cfg_path, cfg, 0o600)
        self.assertRefused(f, f.handle(f.req(2)), 'REJECTED', 'NOT_AN_EXPERIMENT_NAMESPACE')
        self.assertIn('NO_GRANTS_DIR_CONFIGURED', [p for e in f.audit() if e['kind'] == 'GRANT_PROBLEMS' for p in e['problems']])
        g = Fixture()
        for n, t in enumerate(({'namespace': 'arena-d6-x', 'workload': {'kind': 'deployment', 'name': 'checkout'}},
                               {'namespace': 'arena-ep-0002', 'workload': {'kind': 'deployment', 'name': 'checkout'}}), 1):
            self.assertRefused(g, g.handle(g.req(n, target=t)), 'REJECTED', 'NOT_AN_EXPERIMENT_NAMESPACE')
        self.assertRefused(g, g.handle(g.req(3, xid='x-other')), 'REJECTED', 'NOT_AN_EXPERIMENT_NAMESPACE')

    def test_tampered_grant_binds_nothing(self):
        f = Fixture()
        os.chmod(grant_path(f), 0o644)
        self.assertRefused(f, f.handle(f.req()), 'REJECTED', 'NOT_AN_EXPERIMENT_NAMESPACE')

    def test_expired_and_not_yet_valid(self):
        f = Fixture()
        f.clock[0] = T0 + 3600
        self.assertRefused(f, f.handle(f.req(1)), 'REJECTED', 'GRANT_UNEXPIRED')
        f.clock[0] = T0 - 100
        self.assertRefused(f, f.handle(f.req(2)), 'REJECTED', 'GRANT_UNEXPIRED')
        f.clock[0] = T0 + 3500
        self.assertRefused(f, f.handle(f.req(3, ttl_s=300)), 'REJECTED', 'GRANT_UNEXPIRED')  # the request outlives the grant
        self.assertRefused(f, f.handle(f.req(4, ttl_s=900)), 'REJECTED', 'TTL_WITHIN_GRANT')

    def test_wrong_contract_sha(self):
        f = Fixture()
        f.set_state(evidence_identity=dict(f.evidence, contract_sha256='c' * 64))
        self.assertRefused(f, f.handle(f.req(1)), 'REJECTED', 'GRANT_CONTRACT_SHA')
        f.set_state(evidence_identity=dict(f.evidence))
        os.chmod(f.contract, 0o600)
        wt(f.contract, '{"edited": true}')
        self.assertRefused(f, f.handle(f.req(2)), 'REJECTED', 'GRANT_CONTRACT_SHA')
        self.assertTrue([e for e in f.audit() if e['kind'] == 'CHECKS' and 'GRANT_CONTRACT_SHA' in (e.get('grant_assessment') or {})])

    def test_wrong_episode_and_principal(self):
        f = Fixture()
        f.set_state(evidence_identity=dict(f.evidence, episode_id='ep-0009'))
        self.assertRefused(f, f.handle(f.req(1)), 'REJECTED', 'GRANT_EPISODE')
        g = Fixture(policy_over={'principals': ['another-brain']})
        self.assertRefused(g, g.handle(g.req(1)), 'REJECTED', 'GRANT_PRINCIPAL')

    def test_wrong_workload_or_verb(self):
        f = Fixture()
        self.assertRefused(f, f.handle(f.req(1, target={'namespace': NS, 'workload': {'kind': 'deployment', 'name': 'other'}})),
                           'REJECTED', 'ACTION_ALLOWED')
        self.assertRefused(f, f.handle(f.req(3, action='scale', params={'replicas': 2})), 'REJECTED', 'ACTION_ALLOWED')
        self.assertRefused(f, f.handle(f.req(4, action='escalate', params={'severity': 'page', 'summary': 's'},
                                             target={'namespace': NS, 'dependency': 'redis'})), 'REJECTED', 'ACTION_ALLOWED')
        self.assertRefused(f, f.handle(f.req(5, target={'namespace': NS, 'workload': {'kind': 'statefulset', 'name': 'checkout'}})),
                           'REJECTED', 'ACTION_ALLOWED')
        self.assertRefused(f, f.handle(f.req(6, params={'to_revision': 3})), 'REJECTED', 'PARAMS_WITHIN_GRANT')

    def test_disallowed_lifecycle_state(self):
        f = Fixture()
        for n, st in enumerate(('BASELINE', 'FAULT_INJECTION', 'RECOVERY_EVALUATION', 'CLEANUP', 'COMPLETE'), 1):
            f.set_state(lifecycle_state=st)
            r = f.handle(f.req(n))
            self.assertRefused(f, r, 'BLOCKED', 'LIFECYCLE_STATE')
        f.set_state(lifecycle_state='REMEDIATION')
        self.assertEqual(f.handle(f.req(9))['final_outcome'], 'PENDING_MEASUREMENT')

    def test_state_unreadable_and_blast_radius(self):
        f = Fixture()
        f.view.states.pop(XID)
        self.assertRefused(f, f.handle(f.req(1)), 'BLOCKED', 'EXPERIMENT_STATE_READ')
        g = Fixture()
        g.set_state(evidence_identity={'seed': 'x'})
        self.assertRefused(g, g.handle(g.req(1)), 'BLOCKED', 'EXPERIMENT_STATE_READ')
        h = Fixture(policy_over={'blast_radius': {'max_pods_affected': 1}})
        self.assertRefused(h, h.handle(h.req(1, target=CART)), 'REJECTED', 'BLAST_RADIUS')
        h.locks = {'/v1/WRITER.lock': [7]}
        self.assertRefused(h, h.handle(h.req(2)), 'BLOCKED', 'V1_WRITER_LOCK_FREE')


class TestBudgetsAndArbitration(unittest.TestCase):
    def test_cooldown_and_budget_exhaustion(self):
        f = Fixture()
        self.assertEqual(f.handle(f.req(1))['final_outcome'], 'PENDING_MEASUREMENT')
        r = f.handle(f.req(2))
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['COOLDOWN']))
        f.clock[0] += 301
        self.assertEqual(f.handle(f.req(3))['final_outcome'], 'PENDING_MEASUREMENT')
        f.clock[0] += 301
        self.assertEqual(codes(f.handle(f.req(4))), ['BUDGET_WORKLOAD'])
        self.assertEqual(f.handle(f.req(5, target=CART))['final_outcome'], 'PENDING_MEASUREMENT')
        f.clock[0] += 301
        self.assertEqual(codes(f.handle(f.req(6, target=CART))), ['BUDGET_EPISODE'])
        self.assertEqual(len(f.fake.ops), 3)

    def test_budget_resets_per_episode(self):
        f = Fixture(body_over={'budget': {'max_actions': 1, 'per_workload_max': 1}})
        self.assertEqual(f.handle(f.req(1))['final_outcome'], 'PENDING_MEASUREMENT')
        f.clock[0] += 301
        self.assertEqual(codes(f.handle(f.req(2, target=CART))), ['BUDGET_EPISODE'])
        # a second grant version for the SAME episode does not reset the budget
        g2, c2 = grant_body(f.contract_sha, T0 + 5, budget={'max_actions': 5, 'per_workload_max': 1},
                            policy={'contract_path': f.contract})
        f.adopt(g2, c2, 'v2')
        f.clock[0] += 301
        r = f.handle(f.req(3))
        # NIT: a looser re-grant (max_actions 5) never raises the episode cap: the effective limit stays the tighter 1
        self.assertEqual((r['grant']['grant_sha256'], codes(r)), (g2['content_sha256'], ['BUDGET_EPISODE', 'BUDGET_WORKLOAD']))
        st = [e for e in f.audit() if e['kind'] == 'CHECKS' and e['decision_id'] == 'gdec-0003'][-1]
        self.assertEqual(st['grant_assessment']['REGRANT_TIGHTEN_ONLY']['effective'],
                         {'max_actions': 1, 'per_workload_max': 1, 'cooldown_s': 300})
        # the next episode (new experiment, namespace, grant, evidence identity) starts with a fresh budget and cooldown
        f.adopt(*grant_body(f.contract_sha, T0, episode='ep-0002', experiment='x-ep0002', budget={'max_actions': 1, 'per_workload_max': 1}),
                tag='ep2')
        f.view.states['x-ep0002'] = {'lifecycle_state': 'REMEDIATION', 'factory_auto_remediation': False, 'services': list(SERVICES),
                                     'evidence_identity': dict(f.evidence, episode_id='ep-0002', case_id='case-ep-0002', seed=7)}
        t2 = {'namespace': 'arena-ep-0002', 'workload': {'kind': 'deployment', 'name': 'checkout'}}
        r = f.handle(f.req(4, target=t2, xid='x-ep0002'))
        self.assertEqual(r['final_outcome'], 'PENDING_MEASUREMENT', r['reasons'])
        self.assertEqual(f.fake.ops[-1]['namespace'], 'arena-ep-0002')
        starts = [e for e in f.audit() if e['kind'] == 'EXECUTION_STARTED']
        self.assertEqual([e['episode_id'] for e in starts], ['ep-0001', 'ep-0002'])

    def test_inepisode_mode_true_is_shadow_only(self):
        f = Fixture(inepisode=True)
        r = f.handle(f.req(1))
        self.assertEqual((r['status'], r['mode']['effective'], r['would_execute'], r['final_outcome']),
                         ('ACCEPTED', 'SHADOW', True, 'SHADOW_WOULD_EXECUTE'))
        self.assertEqual(r['mode']['capped_by'], ['NOT_PERMITTED'])  # m4: the arbitration cause is not shown to the Brain
        self.assertIn('NOT_PERMITTED', codes(r))
        self.assertNotIn('INEPISODE', brain_text(r))
        dec = [e for e in f.audit() if e['kind'] == 'DECISION' and e['decision_id'] == 'gdec-0001'][-1]
        self.assertEqual(dec['mode_caps'], ['INEPISODE_REMEDIATION_SHADOW_ONLY'])
        f.set_state(factory_auto_remediation=None)  # unknown mode = treated as true
        self.assertEqual(f.handle(f.req(2))['mode']['effective'], 'SHADOW')
        f.set_state(factory_auto_remediation=False)
        x = os.path.join(f.v2store, 'experiments', 'x-other')
        os.makedirs(x)
        wj(os.path.join(x, 'PUBLIC.json'), {'lifecycle_state': 'RUNNING', 'factory_auto_remediation': True})
        self.assertEqual(f.handle(f.req(3))['mode']['effective'], 'SHADOW')
        os.unlink(os.path.join(x, 'PUBLIC.json'))
        self.assertEqual(f.fake.ops, [])
        self.assertEqual(f.handle(f.req(4))['final_outcome'], 'PENDING_MEASUREMENT')

    def test_grant_max_mode_bounds(self):
        f = Fixture(body_over={'max_mode': 'SHADOW', 'in_episode_auto_remediation': True})
        r = f.handle(f.req(1))
        self.assertEqual((r['mode']['effective'], r['final_outcome']), ('SHADOW', 'SHADOW_WOULD_EXECUTE'))
        self.assertIn('NOT_PERMITTED', codes(r))
        g = Fixture(body_over={'max_mode': 'OBSERVE'})
        r = g.handle(g.req(1))
        self.assertEqual((r['mode']['effective'], r['final_outcome'], r['mode']['capped_by']),
                         ('OBSERVE', 'RECORDED_OBSERVE_ONLY', ['GRANT_MAX_MODE']))
        self.assertTrue(r['checks'])
        self.assertEqual(f.fake.ops + g.fake.ops, [])

    def test_restart_is_observe_only_and_no_oracle(self):
        """M2: an observe_only verb never reads or reports live target state, so sweeping the cover learns nothing."""
        f = Fixture()
        a = f.handle(f.req(1, action='restart'))                # checkout: its rollout is in progress
        b = f.handle(f.req(2, action='restart', target=CART))   # cart: healthy
        for r in (a, b):
            self.assertEqual((r['status'], r['mode']['effective'], r['final_outcome']), ('ACCEPTED', 'SHADOW', 'SHADOW_WOULD_EXECUTE'))
            self.assertIn('OBSERVE_ONLY_EVIDENCE_PRESERVING', codes(r))
        self.assertEqual((a['checks'], codes(a)), (b['checks'], codes(b)))
        self.assertNotIn('NO_ROLLOUT_IN_PROGRESS', brain_text(a) + json.dumps(f.audit()))

        class Exploding(ex.ClusterView):
            def namespace(self, ns):
                raise AssertionError('observe_only must not read the cluster')
            workload = namespace
        f.engine.cluster = Exploding()
        self.assertEqual(f.handle(f.req(3, action='restart'))['final_outcome'], 'SHADOW_WOULD_EXECUTE')
        self.assertEqual(f.fake.ops, [])
        # rollback (executable) reads state, but replica counts / read failures reach the Brain only as NOT_PERMITTED
        g = Fixture(policy_over={'blast_radius': {'max_pods_affected': 1}})
        r1, r2 = g.handle(g.req(1, target=CART)), g.handle(g.req(2, target={'namespace': NS, 'workload': {'kind': 'deployment',
                                                                                                       'name': 'checkout'}}, mode='SHADOW'))
        self.assertEqual((r1['status'], codes(r1)[0]), ('BLOCKED', 'NOT_PERMITTED'))
        self.assertNotIn('2 pods', brain_text(r1))

    def test_recheck_before_execution(self):
        f = Fixture()

        def factory(cfg, d):
            f.set_state(lifecycle_state='RECOVERY_EVALUATION')
            return f.fake
        f.engine.executor_factory = factory
        r = f.handle(f.req())
        self.assertEqual((r['status'], codes(r)), ('BLOCKED', ['NOT_PERMITTED']))
        self.assertEqual(f.fake.ops, [])
        self.assertIn('GRANT_RECHECK_FAILED', [e['kind'] for e in f.audit()])

    def test_approval_under_grant(self):
        g = Fixture(grant=False)
        appr = os.path.join(g.d, 'approvals')
        os.makedirs(appr)
        g.adopt(*grant_body(g.contract_sha, T0, policy={'approval_required': ['rollback'], 'approvers': ['alice'], 'approvals_dir': appr}))
        g.engine.close()
        g.engine = g.new_engine()
        q = g.req(1)
        self.assertEqual(codes(g.handle(q)), ['HUMAN_APPROVAL'])
        q2 = g.req(2, approval_ref='appr-2')
        wj(os.path.join(appr, 'appr-2.json'), {'schema': 'odys.factory.v2.remediation-approval.v1', 'approval_ref': 'appr-2',
                                               'approver': 'alice', 'decision_id': q2['decision_id'], 'action_type': 'rollback',
                                               'target': q2['target'], 'expires_at': schemas.iso(g.clock[0] + 600)}, 0o444)
        self.assertEqual(g.handle(q2)['final_outcome'], 'PENDING_MEASUREMENT')


class TestAuditAndExecutor(unittest.TestCase):
    def test_audit_links_evidence_identity_and_verifies(self):
        f = Fixture()
        r = f.handle(f.req(1))
        f.engine.record_outcome('gdec-0001', {'outcome': 'NOT_RECOVERED', 'ref': 'm:1', 'disposition': 'INCONCLUSIVE'})
        f.handle(f.req(2, mode='SHADOW', target=CART))
        path = os.path.join(f.d, 'state', 'AUDIT.jsonl')
        v = eng.verify_audit(path)
        self.assertTrue(v['ok'], v)
        es = f.audit()
        eis = common.sha256_obj(f.evidence)
        for kind in ('CHECKS', 'DECISION', 'EXECUTION_STARTED', 'EXECUTION', 'OUTCOME'):
            e = next(x for x in es if x['kind'] == kind and x['decision_id'] == 'gdec-0001')
            self.assertEqual((e['evidence_identity_sha256'], e['grant']['grant_id']), (eis, 'g-ep-0001'), kind)
            for k in ('seed', 'case_id', 'contract_sha256', 'episode_id'):
                self.assertEqual(e['evidence_identity'][k], f.evidence[k], (kind, k))
        st = next(x for x in es if x['kind'] == 'EXECUTION_STARTED')
        self.assertEqual((st['scope'], st['episode_id']), ('grant', 'ep-0001'))
        oc = next(x for x in es if x['kind'] == 'OUTCOME')
        self.assertEqual(oc['evaluation']['disposition'], 'INCONCLUSIVE')
        self.assertNotIn('424242', brain_text(r))
        self.assertNotIn('424242', brain_text(f.engine.get('gdec-0001')))
        with open(path) as fh:
            lines = fh.readlines()
        e = json.loads(lines[3])
        e['evidence_identity'] = None
        wt(path, ''.join(lines[:3] + [json.dumps(e, sort_keys=True) + '\n'] + lines[4:]))
        self.assertIn('line 4: hash mismatch', eng.verify_audit(path)['errors'])
        f.engine.close()
        with self.assertRaises(eng.EngineRefused):
            f.new_engine()

    def test_executor_defense_in_depth(self):
        f = Fixture()
        rec = gr.load(grant_path(f))[0]
        now, ok_state = T0 + 10, 'OBSERVATION'
        undo = {'op': 'rollout_undo', 'name': 'checkout', 'namespace': NS}
        with self.assertRaises(ex.ExecutorRefused):
            ex.check_op(undo)  # arena namespace without a grant
        ex.check_op(undo, rec, now, ok_state)
        k = ex.KubectlRemediationExecutor('/nonexistent', 'kind-test', clock=lambda: now)
        self.assertEqual(k.argv(undo, 30, rec, ok_state)[1:], ['--context', 'kind-test', '--request-timeout=30s', '-n', NS, 'rollout',
                                                               'undo', 'deployment/checkout'])
        ex.check_op(dict(undo, name='cart'), rec, now, ok_state)  # the non-target superset member is granted too
        bad_rec = dict(rec, grant=dict(rec['grant'], namespace='arena-ep-0002'))
        for op, g in ((dict(undo, op='rollout_restart'), rec), (dict(undo, name='other'), rec), (dict(undo, namespace='arena-ep-0002'), rec),
                      (dict(undo, namespace='kube-system'), rec), (dict(undo, op='scale', replicas=1, current_replicas=1), rec),
                      (undo, bad_rec), (undo, {'schema': gr.SCHEMA})):
            with self.assertRaises(ex.ExecutorRefused, msg=op):
                ex.check_op(op, g, now, ok_state)
        # m2: the executor checks the grant window and the lifecycle state on its own
        for t, state in ((T0 + 3600, ok_state), (T0 - 1, ok_state), (now, None), (now, 'BASELINE'), (now, 'RECOVERY_EVALUATION')):
            with self.assertRaises(ex.ExecutorRefused, msg=(t, state)):
                ex.check_op(undo, rec, t, state)
        with self.assertRaises(ex.ExecutorRefused):
            ex.KubectlRemediationExecutor('/nonexistent', 'kind-test').argv(undo, 30, rec, ok_state)  # wall clock: expired
        with self.assertRaises(ex.ExecutorRefused):
            ex.FakeExecutor(f.d, clock=lambda: now).execute(dict(undo, op='rollout_restart'), 'd-1', 5, grant=rec,
                                                            lifecycle_state=ok_state)


class TestTrustRoot(unittest.TestCase):
    """M1 / m1 / m3 / m5: operator pins, owner and mode checks, non-blocking bounded reads, cover = episode services, one
    state_dir per episode."""

    def test_unpinned_grant_binds_nothing(self):
        f = Fixture()
        f.pins.clear()
        f.write_cfg('AUTO_RECOVER')
        r = f.handle(f.req(1))
        self.assertEqual((r['status'], codes(r)), ('REJECTED', ['NOT_AN_EXPERIMENT_NAMESPACE']))
        self.assertTrue(any('NO_GRANT_PINS' in p for e in f.audit() if e['kind'] == 'GRANT_PROBLEMS' for p in e['problems']))
        f.write_cfg('AUTO_RECOVER', grant_sha256s=['f' * 64])
        self.assertEqual(codes(f.handle(f.req(2))), ['NOT_AN_EXPERIMENT_NAMESPACE'])
        self.assertTrue(any('not operator-pinned' in p for e in f.audit() if e['kind'] == 'GRANT_PROBLEMS' for p in e['problems']))
        f.write_cfg('AUTO_RECOVER', grant_sha256s=['not-a-sha'])
        self.assertIn('CONFIG_GRANT_SHA256S', f.handle(f.req(3))['mode']['config_problems'])
        self.assertEqual(f.fake.ops, [])

    def test_owner_and_mode_checks(self):
        f = Fixture()
        os.chmod(f.grants_dir, 0o777)
        self.assertEqual(codes(f.handle(f.req(1))), ['NOT_AN_EXPERIMENT_NAMESPACE'])
        os.chmod(f.grants_dir, 0o700)
        os.chmod(f.deleg, 0o664)  # a group-writable delegation is not operator-authored
        self.assertEqual(codes(f.handle(f.req(2))), ['NOT_AN_EXPERIMENT_NAMESPACE'])
        os.chmod(f.deleg, 0o644)
        real = f.deleg + '.real'
        os.rename(f.deleg, real)
        os.symlink(real, f.deleg)  # a symlinked delegation is refused (O_NOFOLLOW)
        self.assertEqual(codes(f.handle(f.req(3))), ['NOT_AN_EXPERIMENT_NAMESPACE'])
        os.unlink(f.deleg)
        os.rename(real, f.deleg)
        os.chmod(f.contract, 0o666)
        r = f.handle(f.req(4))
        self.assertEqual(codes(r)[0], 'NOT_PERMITTED')
        self.assertIn('GRANT_CONTRACT_SHA', audit_failed(f, 'gdec-0004'))
        os.chmod(f.contract, 0o644)
        os.chmod(f.ledger, 0o770)
        self.assertIn('EPISODE_LEDGER', audit_failed(f, f.handle(f.req(5))['decision_id']))
        os.chmod(f.ledger, 0o700)
        self.assertEqual(f.handle(f.req(6))['final_outcome'], 'PENDING_MEASUREMENT')
        self.assertTrue(gr.trust.dir_problems('relative', 'x'))

    def test_fifo_and_oversize_never_hang(self):
        f = Fixture()
        os.mkfifo(os.path.join(f.grants_dir, 'GRANT-0000000000000000.json'))
        os.mkfifo(os.path.join(f.d, 'contract.fifo'))
        x = os.path.join(f.v2store, 'experiments', 'x-fifo')
        os.makedirs(x)
        os.mkfifo(os.path.join(x, 'PUBLIC.json'))
        done = []
        th = threading.Thread(target=lambda: done.append(f.handle(f.req(1))), daemon=True)
        th.start()
        th.join(10)
        self.assertTrue(done, 'handle() blocked on a FIFO')
        self.assertEqual(done[0]['final_outcome'], 'PENDING_MEASUREMENT')
        with self.assertRaises(gr.trust.Untrusted):
            gr.trust.read_bytes(os.path.join(f.d, 'contract.fifo'), 10, 'fifo')
        big = os.path.join(f.d, 'big.json')
        wt(big, ' ' * 2048)
        with self.assertRaises(gr.trust.Untrusted):
            gr.trust.read_bytes(big, 1024, 'big')

    def test_cover_must_be_episode_services(self):
        f = Fixture()
        f.set_state(services=[{'kind': 'deployment', 'name': 'checkout'}])  # cart is not a service of this episode
        r = f.handle(f.req(1))
        self.assertEqual(codes(r)[0], 'NOT_PERMITTED')
        self.assertIn('GRANT_COVER', audit_failed(f, 'gdec-0001'))
        f.set_state(services=None)
        self.assertIn('GRANT_COVER', audit_failed(f, f.handle(f.req(2))['decision_id']))
        f.set_state(services=list(SERVICES) + [{'kind': 'deployment', 'name': 'other'}])  # cover may be a strict subset
        self.assertEqual(f.handle(f.req(3))['final_outcome'], 'PENDING_MEASUREMENT')
        self.assertEqual(gr.cover_problems({'workloads': [{'kind': 'deployment', 'name': 'zzz'}]}, SERVICES),
                         ['1 granted workload(s) are not services of the episode'])

    def test_one_state_dir_per_episode(self):
        f = Fixture()
        self.assertEqual(f.handle(f.req(1))['final_outcome'], 'PENDING_MEASUREMENT')
        claim = os.path.join(f.ledger, 'EPISODE-ep-0001.json')
        self.assertEqual(common.read_json(claim)['state_dir'], os.path.realpath(os.path.join(f.d, 'state')))
        other = f.new_engine(state='state-2')  # a second connector state_dir on the same episode
        try:
            r = other.handle(f.req(2, target=CART), 'odys-brain')
            self.assertEqual(codes(r)[0], 'NOT_PERMITTED')
            with open(os.path.join(f.d, 'state-2', 'AUDIT.jsonl')) as fh:
                es = [json.loads(x) for x in fh]
            self.assertIn('EPISODE_LEDGER', [c['check'] for e in es if e['kind'] == 'CHECKS' for c in e['checks'] if not c['ok']])
        finally:
            other.close()
        f.engine.close()
        f.engine = f.new_engine()  # the same state_dir after a restart keeps the episode
        f.clock[0] += 301
        self.assertEqual(f.handle(f.req(3, target=CART))['final_outcome'], 'PENDING_MEASUREMENT')
        self.assertEqual(len(f.fake.ops), 2)

    def test_regrant_only_tightens(self):
        f = Fixture(body_over={'budget': {'max_actions': 2, 'per_workload_max': 1}, 'cooldown_s': 600})
        self.assertEqual(f.handle(f.req(1))['final_outcome'], 'PENDING_MEASUREMENT')
        f.adopt(*grant_body(f.contract_sha, T0 + 5, budget={'max_actions': 9, 'per_workload_max': 9}, cooldown_s=0,
                            policy={'contract_path': f.contract}), 'loose')
        f.clock[0] += 301
        r = f.handle(f.req(2, target=CART))
        self.assertEqual(codes(r), ['COOLDOWN'])  # the looser cooldown 0 does not shorten the adopted 600 s
        f.clock[0] += 300
        self.assertEqual(f.handle(f.req(3, target=CART))['final_outcome'], 'PENDING_MEASUREMENT')
        f.clock[0] += 601
        self.assertEqual(codes(f.handle(f.req(4, target=CART))), ['BUDGET_EPISODE', 'BUDGET_WORKLOAD'])

    def test_recovery_evaluation_not_grantable(self):
        g, _ = grant_body('a' * 64, T0, allowed_lifecycle_states=['OBSERVATION', 'RECOVERY_EVALUATION'])
        self.assertTrue(i8.validate(g))  # refused by the I8 rev 1.1 interface itself
        self.assertIs(gr.GRANTABLE_STATES, i8.GRANT_STATES)
        self.assertEqual(i8.GRANT_STATES, ('OBSERVATION', 'REMEDIATION'))


class TestRunDirExperimentView(unittest.TestCase):
    def test_event_log_identity_and_services(self):
        from v2.iface import world as i1
        f = Fixture(grant=False)
        root = mkd(os.path.join(f.d, 'runs'))
        rd = mkd(os.path.join(root, XID))
        ev = os.path.join(rd, 'EVENTS.jsonl')
        log = lifecycle.EventLog(ev)
        log.append('RUN_START', spec_sha256='s' * 64, factory_auto_remediation=False)
        os.chmod(ev, 0o644)
        for ph in ('DISCOVERY', 'ADMISSION', 'BASELINE', 'FAULT_INJECTION', 'OBSERVATION'):
            log.append('PHASE_ENTER', phase=ph)
        ei = {k: v for k, v in i9.example().items() if k != 'content_sha256'}
        ei.update(episode_id='ep-0001', contract_sha256=f.contract_sha)
        wt(os.path.join(rd, 'EVIDENCE-IDENTITY.json'), json.dumps(common.stamp(ei)))
        prof = i1.example_profile()
        wt(os.path.join(rd, 'WORLD-PROFILE.json'), json.dumps(prof))
        svcs = [{'kind': x['kind'], 'name': x['name']} for x in prof['services']]
        v = gr.RunDirExperimentView(root)
        st = v.state(XID)
        self.assertEqual((st['lifecycle_state'], st['factory_auto_remediation'], st['evidence_identity']['seed'], st['services']),
                         ('OBSERVATION', False, 4711, svcs))
        with open(ev, 'a') as fh:
            fh.write('{"partial": ')  # a live writer mid-line: ignored, not a failure
        self.assertEqual(v.state(XID)['lifecycle_state'], 'OBSERVATION')
        with open(ev, 'a') as fh:
            fh.write('1}\n')
        with self.assertRaises(LookupError):
            v.state(XID)
        bad = mkd(os.path.join(mkd(os.path.join(f.d, 'runs2')), XID))
        shutil.copy(os.path.join(f.d, 'runs', XID, 'WORLD-PROFILE.json'), bad)
        wt(os.path.join(bad, 'EVIDENCE-IDENTITY.json'), json.dumps(dict(ei, seed=1)))  # not stamped: not a valid I9 record
        with self.assertRaises(LookupError):
            gr.RunDirExperimentView(os.path.dirname(bad)).state(XID)
        os.chmod(rd, 0o775)
        with self.assertRaises(LookupError):
            v.state(XID)
        os.chmod(rd, 0o700)
        with self.assertRaises(LookupError):
            v.state('../etc')

    def test_engine_uses_configured_run_dir(self):
        from v2.iface import world as i1
        f = Fixture(grant=False)
        root = mkd(os.path.join(f.d, 'runs'))
        rd = mkd(os.path.join(root, XID))
        ev = os.path.join(rd, 'EVENTS.jsonl')
        log = lifecycle.EventLog(ev)
        log.append('RUN_START', spec_sha256='s' * 64, factory_auto_remediation=False)
        os.chmod(ev, 0o644)
        log.append('PHASE_ENTER', phase='OBSERVATION')
        ei = {k: v for k, v in i9.example().items() if k != 'content_sha256'}
        ei.update(episode_id='ep-0001', contract_sha256=f.contract_sha)
        wt(os.path.join(rd, 'EVIDENCE-IDENTITY.json'), json.dumps(common.stamp(ei)))
        prof = i1.example_profile()
        wt(os.path.join(rd, 'WORLD-PROFILE.json'), json.dumps(prof))
        svcs = [{'kind': x['kind'], 'name': x['name']} for x in prof['services']]
        target = next(x for x in svcs if x['kind'] == 'deployment' and x['name'] != 'frontdoor')
        f.cluster.workloads['%s/deployment/%s' % (NS, target['name'])] = wl()
        f.adopt(*grant_body(f.contract_sha, T0, target=target, episode_workloads=svcs, policy={'min_cover_workloads': len(svcs)}))
        f.write_cfg('AUTO_RECOVER', experiment_runs_dir=root)
        f.engine.close()
        f.engine = f.new_engine(experiments=None)
        tgt = {'namespace': NS, 'workload': target}
        self.assertEqual(f.handle(f.req(1, target=tgt))['final_outcome'], 'PENDING_MEASUREMENT')
        log.append('PHASE_ENTER', phase='RECOVERY_EVALUATION')
        f.clock[0] += 400
        r = f.handle(f.req(2, target=tgt))
        self.assertEqual(codes(r)[0], 'NOT_PERMITTED')
        self.assertIn('LIFECYCLE_STATE', audit_failed(f, 'gdec-0002'))
        self.assertNotIn('RECOVERY_EVALUATION', brain_text(r))
        self.assertEqual(len(f.fake.ops), 1)


def free_port():
    s = socket.socket()
    s.bind(('127.0.0.1', 0))
    p = s.getsockname()[1]
    s.close()
    return p


class TestMockBrainEndToEnd(unittest.TestCase):
    """mock_brain.py over HTTP: read-only API -> symptom -> connector request against the granted experiment world."""

    @classmethod
    def setUpClass(cls):
        now = int(time.time())
        cls.f = Fixture(mode='OBSERVE', t0=now - 60)  # the mock Brain stamps issued_at with the wall clock
        cls.f.clock[0] = now
        cls.tok, cls.rotok = 'c' * 40, 'r' * 40
        cls.port = free_port()
        cls.srv = csrv.make_server(cls.f.engine, '127.0.0.1', cls.port, cls.tok, readonly_token=cls.rotok)
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()
        cls.st = tempfile.mkdtemp()
        x = os.path.join(cls.st, 'experiments', XID)
        os.makedirs(os.path.join(x, 'telemetry'))
        ts = lambda i: '2026-11-03T16:%02d:%02dZ' % (i // 60 % 60, i % 60)  # noqa: E731
        wj(os.path.join(x, 'PUBLIC.json'), {'id': XID, 'lifecycle_state': 'RUNNING', 'factory_auto_remediation': False,
                                            'window': {'start': ts(0), 'end': ts(1020), 'length_s': 1020}})
        wj(os.path.join(x, 'telemetry', 'OBSERVABLE.json'), {'series': [], 'symptoms': [{'signal': 'error_ratio', 'first_seen': ts(3),
                                                                                        'last_seen': ts(9)}]})
        cls.roport = free_port()
        cls.ro = roapi.make_server(cls.st, '127.0.0.1', cls.roport, cls.rotok, mode=False)
        threading.Thread(target=cls.ro.serve_forever, daemon=True).start()
        cls.brain = mock_brain.MockBrain('http://127.0.0.1:%d' % cls.roport, cls.rotok, 'http://127.0.0.1:%d' % cls.port, cls.tok,
                                         'odys-brain')

    @classmethod
    def tearDownClass(cls):
        for s in (cls.srv, cls.ro):
            s.shutdown()
            s.server_close()
        shutil.rmtree(cls.st, ignore_errors=True)

    def test_modes_and_refusal_over_http(self):
        f, out = self.f, {}
        for n, (cfg_mode, mode) in enumerate((('OBSERVE', 'AUTO_RECOVER'), ('SHADOW', 'SHADOW'), ('AUTO_RECOVER', 'AUTO_RECOVER'))):
            f.write_cfg(cfg_mode)
            res = self.brain.run('%s/deployment/checkout' % NS, action='rollback', mode=mode, n=n)
            self.assertEqual(len(res), 1)
            self.assertEqual(res[0]['readback'], res[0]['response'])
            out[cfg_mode] = res[0]['response']
        self.assertEqual(out['OBSERVE']['final_outcome'], 'RECORDED_OBSERVE_ONLY')
        self.assertEqual((out['SHADOW']['would_execute'], out['SHADOW']['grant']['grant_id']), (True, 'g-ep-0001'))
        self.assertEqual(out['AUTO_RECOVER']['final_outcome'], 'PENDING_MEASUREMENT', out['AUTO_RECOVER']['reasons'])
        self.assertEqual(f.fake.ops, [{'op': 'rollout_undo', 'name': 'checkout', 'namespace': NS, 'to_revision': None}])
        res = self.brain.run('%s/deployment/other' % NS, action='rollback', n=9)
        self.assertEqual((res[0]['response']['status'], codes(res[0]['response'])), ('REJECTED', ['ACTION_ALLOWED']))
        self.assertEqual(len(f.fake.ops), 1)
        self.assertNotIn('424242', json.dumps(res))
        f.write_cfg('OBSERVE')


class TestContractFiles(unittest.TestCase):
    def test_openapi_documents_grant_fields(self):
        with open(os.path.join(os.path.dirname(HERE), 'connector', 'openapi.json')) as f:
            doc = json.load(f)
        sc = doc['components']['schemas']
        for k in ('grant', 'evidence_identity_sha256', 'outcome_evaluation'):
            self.assertIn(k, sc['BrainResponse']['properties'])
        self.assertEqual(sorted(sc['BrainResponse']['properties']['grant']['properties']), ['adoption_sha256', 'grant_id', 'grant_sha256'])
        self.assertEqual(sc['OutcomeEvaluation']['properties']['disposition']['enum'], list(schemas.DISPOSITIONS) + [None])
        a = sc['ExperimentRemediationGrantAdoption']['properties']
        self.assertEqual((a['schema']['const'], a['grant']['properties']['schema']['const']), (gr.ADOPTION_SCHEMA, i8.SCHEMA))
        self.assertEqual(a['policy']['properties']['workload_cover']['enum'], list(gr.COVERS))
        self.assertEqual(a['grant']['properties']['verbs']['items']['enum'], sorted(gr.GRANT_VERBS))
        self.assertEqual(a['grant']['properties']['allowed_lifecycle_states']['items']['enum'], list(gr.GRANTABLE_STATES))

class TestStopOnTheGrantPath(unittest.TestCase):
    """Review closure: the existing ODYS STOP latch is honoured on the experiment-grant path, and an operator-pinned engine (the
    governed live path) fails closed on every scope when no factory_store names the latch."""

    def test_stop_refuses_a_new_grant_action(self):
        f = Fixture()
        store = os.path.join(f.d, 'factory-store')
        f.write_cfg('AUTO_RECOVER', factory_store=store)
        os.makedirs(store)
        wt(os.path.join(store, 'STOP'), 'operator stop\n')
        r = f.handle(f.req())
        self.assertEqual([x['code'] for x in r['reasons']][-1:], ['OPERATOR_STOP'])
        self.assertEqual(f.fake.ops, [])

    def test_an_operator_pinned_engine_without_a_store_never_acts_on_the_grant_path(self):
        f = Fixture()
        f.write_cfg('AUTO_RECOVER', factory_store=None)
        f.engine.close()
        f.engine = eng.Engine(os.path.join(f.d, 'state'), f.cfg_path, cluster=f.cluster, executor_factory=lambda cfg, d: f.fake,
                              conflicts=eng.Conflicts(v1_lock='/v1/WRITER.lock', v2_lock='/v2/WRITER.lock', v2_store=f.v2store,
                                                      lock_holders=lambda p: []),
                              clock=lambda: f.clock[0], experiments=f.view, config_sha256=common.sha256_file(f.cfg_path))
        r = f.handle(f.req())
        self.assertEqual([x['code'] for x in r['reasons']][-1:], ['OPERATOR_STOP'])
        self.assertEqual(f.fake.ops, [])

    def test_an_unpinned_engine_without_a_store_never_acts_on_the_grant_path_either(self):
        f = Fixture()  # the direct connector entry (server.py builds an unpinned Engine): no store names the latch -> fail closed
        f.write_cfg('AUTO_RECOVER', factory_store=None)
        r = f.handle(f.req())
        self.assertEqual([x['code'] for x in r['reasons']][-1:], ['OPERATOR_STOP'])
        self.assertEqual(f.fake.ops, [])


if __name__ == '__main__':
    unittest.main()
