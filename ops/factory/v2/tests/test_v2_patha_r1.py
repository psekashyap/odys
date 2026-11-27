"""Path A control plane r1: the fixes for docs/factory-v2/reviews/PATHA-CONTROL-PLANE-INDEPENDENT-REVIEW-1.md (MINOR-1..4,
NIT-2, NIT-3, NIT-4). Each test fails on 86b2497 (the reviewed a8987f8 as merged). Offline, stdlib unittest; temporary
directories only; every adoption is an OFFLINE TEST FIXTURE.

  cd ops/factory && python3 -B v2/tests/test_v2_patha_r1.py
"""
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import admission, common, family_inputs as fi, planner as pl  # noqa: E402
from v2.rules import f02_lane as L, f02_mta1 as F02, f02_path_a as A, f02_path_b as P, lift  # noqa: E402
import test_v2_f02_lane as tl  # noqa: E402
import test_v2_patha_control_plane as tp  # noqa: E402

UID, AF, DD = tp.UID, tp.AF, tp.DD
ENV = {'cluster': {'uid': UID}}
BUNDLE = 'b' * 64


def world(consumer_effect=False):
    """A tiny factory-plan amplification record: svc-000 -> svc-001 -> svc-002 (sync, 1 retry each); optionally svc-002 also
    consumes queue-001 from svc-001."""
    edges = [{'from': 'svc-000', 'to': 'svc-001', 'kind': 'sync', 'retry_count': 1},
             {'from': 'svc-001', 'to': 'svc-002', 'kind': 'sync', 'retry_count': 1}]
    links = []
    if consumer_effect:
        edges.append({'from': 'svc-001', 'to': 'svc-002', 'kind': 'async', 'retry_count': 0})
        links.append({'queue': 'queue-001', 'producer': 'svc-001', 'consumer': 'svc-002'})
    return {'world_bundle_sha256': BUNDLE, 'amplification': {
        'world_edges': edges, 'calls': [], 'queue_links': links, 'traffic_entries': ['svc-000'],
        'http_multiplicity': {'svc-000': 1.0, 'svc-001': 1.0, 'svc-002': 1.0}, 'http_per_request': 3.0}}


def presign(rec, k=None, baseline=1.0, screen=None, bundle=BUNDLE):
    s = screen or tp.FLOOR
    wr = L.dc1_world_record(rec)
    k = pl.failure_retry_bound(rec, 'svc-001', 'svc-002') if k is None else k
    ps, _ = L.dc1_presign(baseline, k, s)
    return dict(ps, cause='svc-001', effect='svc-002', world_record=wr, world_record_sha256=common.sha256_obj(wr),
                world_bundle_sha256=bundle)


class DC1(tl.Lab):
    """A scratch store with Path A + DC-1 v2 adopted, the Path A lane CLOSED (5 recorded episodes), af2ad14 installed."""
    stage_a = tp.PathALane.stage
    spec_a = tp.PathALane.spec
    plan_a = tp.PathALane.plan

    def setUp(self):
        super().setUp()
        tp.adopt_a(self.d, dc1=True)
        tp.authorize_a(self.d)
        tp.install(self.d, AF)
        for _ in range(5):
            p = self.plan_a()
            L.begin(self.d, self.approved, self.spec_a(self.n), p, ENV)
            L.close(self.d, self.approved, p['expected_episode']['episode_id'], self.stage_a(p), path='A')
        self.screen = L.dc1_effective(self.d, self.approved)[0]
        self.assertIsNotNone(self.screen)

    def dc1_spec(self, d2):
        return {'experiment_id': 'odys-factory-5e5e0005-dc-1v2-dc-1v2-1', 'scenario_identity': A.DC1_ID, 'executor_scenario': 'E4/v11',
                'steps': [{'step_id': 'a', 'family': 'F02', 'params': {'latency_ms': 100},
                           'target': {'traffic_prediction': {'internal_peak_rps': 20.0, 'cumulative_http': 20000, 'trace_spans': 60000},
                                      **({'dc1_presign': d2} if d2 is not None else {})}},
                          {'step_id': 'b', 'family': 'F01', 'params': {'pod_count': 1}, 'target': {}}]}

    def dc1_plan(self, gate=True, rev=AF, bundle=BUNDLE):
        self.n += 1
        ep = 'ep-dc1r%016d' % self.n
        rd = os.path.join(self.d, 'runs', ep)
        tg = {'episode': {'faults': {'F-SERVICE-LATENCY': {'params': {'latency_ms': 100}, 'service': 'svc-001'},
                                     'F-POD-CRASH': {'params': {'pod_count': 1}, 'service': 'svc-002'}},
                          'world': {'regime': 'small_sparse', 'seed': self.n}}}
        t = tl.put(os.path.join(rd, 'inputs', 'targets.json'), json.dumps(tg))
        files = {'targets.json': {'path': t, 'sha256': common.sha256_file(t)}}
        if gate:
            g = A.compile_gate(self.screen, os.path.join(rd, 'inputs'))
            files[A.GATE_FILE] = {'path': g['path'], 'sha256': g['sha256']}
        tl.put(os.path.join(rd, 'config', 'RUNNER.json'), json.dumps({'experiment_env': {'ARENA_FACTORY_EXPECT_WORLD_BUNDLE_SHA256': bundle}}))
        p = {'experiment': {'files': files}, 'expected_episode': {'episode_id': ep, 'episode_seed': self.n}, 'run_dir': rd,
             'release': {'revision': rev}}
        tl.put(os.path.join(rd, 'PLAN.json'), json.dumps(p))
        return p

    def causes(self, spec, plan, mode='FACTORY'):
        return admission.check_held_family({'step_id': 'a', 'family': 'F02'}, {'F02': []}, None,
                                           {'F02': L.admission_inputs(self.d, spec, plan, ENV)}, self.approved, mode=mode)

    def dc1_stage(self, plan, k, base=10.0, peak=20.0):
        rd = tl.Lab.stage(self, plan, base=base, peak=peak)
        st, ep = os.path.join(rd, 'state'), plan['expected_episode']['episode_id']
        g = plan['experiment']['files'][A.GATE_FILE]['sha256']
        tl.put(os.path.join(st, 'run', 'dataset', ep + '.json'), json.dumps({'pre_injection_gate': {
            'schema': A.ec.GATE_SCHEMA, 'sha256': g, 'retry_bound': k,
            'record': {'verdict': 'SCREEN_ADMITTED', 'projected_rps': 100.0, 'ceiling_rps': self.screen['ceiling_rps'],
                       'amplification': self.screen['amplification'], 'stress': self.screen['stress'], 'retry_bound': k}}}))
        tl.put(os.path.join(st, 'run', 'journal', ep, 'F-POD-CRASH.json'), json.dumps({'applied_at': '2027-01-15T08:05:00Z'}))
        names = [ln.split(None, 1)[1].strip() for ln in open(os.path.join(st, 'SHA256SUMS')) if ln.strip()]
        names += ['run/dataset/%s.json' % ep, 'run/journal/%s/F-POD-CRASH.json' % ep]
        os.chmod(os.path.join(st, 'SHA256SUMS'), 0o644)
        tl.put(os.path.join(st, 'SHA256SUMS'), ''.join('%s  %s\n' % (common.sha256_file(os.path.join(st, n)), n) for n in names))
        return rd


class Minor1WorldRederivation(DC1):
    def test_a_hand_made_spec_with_a_consumer_effect_is_refused(self):
        ok = presign(world(), screen=self.screen)
        self.assertEqual(self.causes(self.dc1_spec(ok), self.dc1_plan()), [], 'the planner-shaped pre-sign is admitted')
        bad = presign(world(consumer_effect=True), screen=self.screen)
        cs = self.causes(self.dc1_spec(bad), self.dc1_plan())
        self.assertIn('a.DC-1v2.world', [c['check'] for c in cs])
        self.assertTrue(any('consumes queue' in c['detail'] for c in cs))

    def test_record_sha_bundle_and_k_are_rechecked(self):
        d = presign(world(), screen=self.screen)
        for bad, frag in ((dict(d, world_record_sha256='0' * 64), 'matching its sha256'),
                          ({k: v for k, v in d.items() if k != 'world_record'}, 'matching its sha256'),
                          (dict(d, world_bundle_sha256='c' * 64), 'expected world bundle'),
                          (dict(d, effect='svc-001'), 'the targets bind'),
                          (presign(world(), k=1, screen=self.screen), 'K re-derived')):
            cs = self.causes(self.dc1_spec(bad), self.dc1_plan())
            self.assertTrue(any(c['check'] == 'a.DC-1v2.world' and frag in c['detail'] for c in cs), (frag, cs))

    def test_the_planner_binds_the_record(self):
        rec = world()
        ps, why = pl.dc1_presign(rec, 1.0, 'svc-001', 'svc-002', self.d)
        self.assertIsNone(why)
        self.assertEqual((ps['world_record_sha256'], ps['world_bundle_sha256']), (common.sha256_obj(L.dc1_world_record(rec)), BUNDLE))
        self.assertEqual(L.dc1_world_problems(ps, self.dc1_plan()['experiment']['files']['targets.json']['path'], BUNDLE), [])


class Minor2LaunchBoundAndVoid(DC1):
    def test_one_dc1_launch_per_d2_adoption(self):
        spec = self.dc1_spec(presign(world(), screen=self.screen))
        p = self.dc1_plan()
        rec = L.begin(self.d, self.approved, spec, p, ENV)
        self.assertEqual((rec['path'], rec['seq'], rec['retry_bound']), ('DC1', 1, 3))
        self.assertTrue(any(c['check'] == 'a.DC-1v2.launch' for c in self.causes(spec, self.dc1_plan())), 'open launch')
        c = L.close(self.d, self.approved, rec['episode_id'], self.dc1_stage(p, 3), path='DC1')
        self.assertEqual(c['outcome'], 'RECORDED', c['reasons'])
        cs = self.causes(spec, self.dc1_plan())
        self.assertTrue(any(c['check'] == 'a.DC-1v2.launch' and 'budget' in c['detail'] for c in cs), cs)
        with self.assertRaises(L.LaneRunRefused):
            L.begin(self.d, self.approved, spec, self.dc1_plan(), ENV)

    def test_an_amplification_above_a_times_k_reimposes_the_hold(self):
        spec = self.dc1_spec(presign(world(), screen=self.screen))
        p = self.dc1_plan()
        rec = L.begin(self.d, self.approved, spec, p, ENV)
        a_k = self.screen['amplification'] * 3
        c = L.close(self.d, self.approved, rec['episode_id'], self.dc1_stage(p, 3, base=10.0, peak=10.0 * (a_k + 1)), path='DC1')
        self.assertEqual(c['outcome'], 'VOID')
        self.assertTrue(F02.voids(self.d), 'a global void: the hold returns for every F02 path')
        pa = L.admission_causes({'step_id': 'a'}, {'store': self.d, 'path': 'A'}, approved_root=self.approved)
        self.assertEqual(pa[0][:2], ('AUTHORIZATION_REQUIRED', 'a.F02-MTA-1.void'))
        self.assertIn('max_launches=1 void_if_amp>A*K', A.D2_DECISION_LINE)


class Minor3GuardHead(tl.Lab):
    def _close_with(self, mutate):
        self.full()
        p = self.plan()
        L.begin(self.d, self.approved, self.spec(1), p, ENV)
        rd = self.stage(p)
        st = os.path.join(rd, 'state')
        mutate(st)
        names = [ln.split(None, 1)[1].strip() for ln in open(os.path.join(st, 'SHA256SUMS')) if ln.strip()]
        names = [n for n in names if os.path.isfile(os.path.join(st, n))]
        os.chmod(os.path.join(st, 'SHA256SUMS'), 0o644)
        tl.put(os.path.join(st, 'SHA256SUMS'), ''.join('%s  %s\n' % (common.sha256_file(os.path.join(st, n)), n) for n in names))
        return L.close(self.d, self.approved, p['expected_episode']['episode_id'], rd)

    def test_the_head_must_be_the_last_line_before_guard_finished(self):
        import hashlib

        def first_line_head(st):
            first = open(os.path.join(st, 'GUARD-LEDGER.jsonl'), 'rb').readline()
            os.chmod(os.path.join(st, 'GUARD-RESULT.json'), 0o644)
            tl.put(os.path.join(st, 'GUARD-RESULT.json'), json.dumps({'ledger_head_sha256': hashlib.sha256(first).hexdigest()}))
        c = self._close_with(first_line_head)
        self.assertEqual(c['outcome'], 'EVIDENCE_INCOMPLETE')
        self.assertIn('last ledger line', c['reasons'][0])

    def test_an_unsealed_guard_result_refuses(self):
        c = self._close_with(lambda st: os.remove(os.path.join(st, 'GUARD-RESULT.json')))
        self.assertEqual(c['outcome'], 'EVIDENCE_INCOMPLETE')
        self.assertIn('GUARD-RESULT.json is not in the stage seal', c['reasons'][0])


class Minor4AndNits(unittest.TestCase):
    def setUp(self):
        p = mock.patch.dict(fi.CONSOLIDATED_BUILD, tp.BUILT)   # a SYNTHETIC post-build record for the bound release (tp.AF)
        p.start()
        self.addCleanup(p.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.d = self.tmp.name
        self.approved = self.d + '/approved'

    def tearDown(self):
        self.tmp.cleanup()

    def test_minor4_path_a_without_its_lane_control_is_never_offered(self):
        tp.adopt_a(self.d, lane=False)
        tp.install(self.d, AF)
        self.assertEqual(A.activation(self.approved), [])
        self.assertIsNotNone(pl.offer_problem('F02', store_root=self.d))
        self.assertIn('Path A lane', pl.offer_problem('F02', store_root=self.d))
        self.assertTrue(L.effective(self.d, self.approved, 'A')[2])
        self.assertEqual(L.lane_status(self.d, self.approved, 'A')['state'], 'INERT')

    def test_nit2_a_lift_adopting_both_lanes_activates_neither(self):
        B = tp.B
        lines = [B.DECISION_LINE, A.DECISION_LINE, A.D1_DECISION_LINE, L.DECISION_LINE_A, P.DECISION_LINE, L.DECISION_LINE]
        dossier = tl.put(self.d + '/in/D.md', '# %s\n' % tl.FIXTURE)
        dec = tl.put(self.d + '/in/DEC.md', '%s\n%s\n' % (tl.FIXTURE, '\n'.join(lines)))
        conds = [B.condition(), A.condition(), L.condition(path='A'), P.condition(), L.condition()]
        dr = lift.draft(F02.LIFT_ID, 'F02', F02.RULE_ID, F02.RULE_SHA256, os.path.abspath(F02.__file__), dossier, dec, conditions=conds)
        rv = tl.put(self.d + '/in/R.md', 'VERDICT: NO BLOCKER\n%s\n' % ' '.join((dr['content_sha256'], dr['dossier']['sha256'], F02.RULE_SHA256,
                                                                                 B.RULE_SHA256, A.CONTRACT_SHA256, L.CONTROL_A_SHA256,
                                                                                 P.CONTRACT_SHA256, L.CONTROL_SHA256)))
        lift.adopt(dr, rv, self.approved)
        for path in ('A', 'B'):
            self.assertTrue(any('only one lane path' in x for x in L.activation(self.approved, path=path)), path)
        self.assertEqual(pl.f02_route(self.d), 'B')

    def test_nit3_the_record_must_have_screened_with_the_staged_gate(self):
        eid = pl.experiment_id('odys-factory/5e5e0005/F02A', 'f02a.1')
        tp.sealed_run(self.d, 'ep-a00000000000000000007', ['F02'], eid, ceiling=250.0)
        g, why = L.gate_evidence(os.path.join(self.d, 'runs', 'ep-a00000000000000000007'), 'ep-a00000000000000000007')
        self.assertIsNone(g)
        self.assertTrue(any('the staged gate is' in w for w in why), why)
        tp.sealed_run(self.d, 'ep-a00000000000000000008', ['F02'], eid)
        self.assertEqual(L.gate_evidence(os.path.join(self.d, 'runs', 'ep-a00000000000000000008'), 'ep-a00000000000000000008')[1], [])


class Nit4EndToEndDC1Admission(DC1):
    def test_factory_admits_qualify_refuses(self):
        spec = self.dc1_spec(presign(world(), screen=self.screen))
        self.assertEqual(self.causes(spec, self.dc1_plan()), [])
        q = self.causes(spec, self.dc1_plan(), mode='QUALIFY')
        self.assertTrue(q and not [c for c in q if 'DC-1v2' in c['check']], 'QUALIFY never takes the DC-1 v2 path')

    def test_d2_recheck_no_gate_and_dd843a6(self):
        hot = self.dc1_spec(presign(world(), baseline=30.0, screen=self.screen))
        self.assertTrue(any(c['check'] == 'a.DC-1v2.D-2' for c in self.causes(hot, self.dc1_plan())), 'B 30 x 6.43 x 3 x 1.25 >= 300')
        spec = self.dc1_spec(presign(world(), screen=self.screen))
        self.assertIn('a.F02-MTA-1.L2', [c['check'] for c in self.causes(spec, self.dc1_plan(gate=False))])
        cs = self.causes(spec, self.dc1_plan(rev=DD))
        self.assertTrue(any(c['check'] == 'a.F02-MTA-1.L2' and 'RELEASE_NOT_INSTALLED' in c['detail'] for c in cs))
        self.assertIn('a.DC-1v2.world', [c['check'] for c in self.causes(self.dc1_spec(None), self.dc1_plan())], 'no pre-sign')


if __name__ == '__main__':
    unittest.main()
