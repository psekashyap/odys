"""F02 bootstrap-lane run control F02-BOOTSTRAP-LANE-RUN-1 (rules/f02_lane.py, PROPOSED and inert) and its three hooks:
admission.check_held_family, factory_episode.run, campaign.scope_problems / readiness, plus the planner's L1 input.
Offline, stdlib unittest; writes only under temporary directories. Every adoption below is an OFFLINE TEST FIXTURE in a scratch
store (as test_v2_f02_path_b does): it is never a decision, a review or an approval.

  cd ops/factory && python3 -B v2/tests/test_v2_f02_lane.py
"""
import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
sys.path.insert(0, FACTORY)

from v2 import admission, campaign as cm, common, factory_episode as fe, planner as pl  # noqa: E402
from v2.rules import f02_bootstrap as B, f02_lane as L, f02_mta1 as F02, f02_path_b as P, lift  # noqa: E402

UID = '5e5e0005-0000-4000-8000-000000000001'
FIXTURE = 'OFFLINE TEST FIXTURE - not a decision, review or approval'


def put(path, text, mode=None):
    os.makedirs(os.path.dirname(path), exist_ok=True)
    with open(path, 'w') as f:
        f.write(text)
    if mode is not None:
        os.chmod(path, mode)
    return path


def adopt(d, lane=True, lane_line=True, review_lane=True, condition=None):
    """OFFLINE TEST FIXTURE adoption in the scratch store d (d/approved): F02-MTA-1 + amendment + Path B (+ the lane control)."""
    lines = [B.DECISION_LINE, P.DECISION_LINE] + ([L.DECISION_LINE] if lane and lane_line else [])
    dossier = put(d + '/in/DOSSIER.md', '# %s\n' % FIXTURE)
    decision = put(d + '/in/DECISION.md', '%s\n%s\n' % (FIXTURE, '\n'.join(lines)))
    conds = [B.condition(), P.condition()] + ([condition or L.condition()] if lane else [])
    dr = lift.draft(F02.LIFT_ID, 'F02', F02.RULE_ID, F02.RULE_SHA256, os.path.abspath(F02.__file__), dossier, decision, conditions=conds)
    review = put(d + '/in/REVIEW.md', 'VERDICT: NO BLOCKER\n%s\ndraft %s\ndossier %s\nrule %s\namendment %s\npath-b %s\n%s\n' % (
        FIXTURE, dr['content_sha256'], dr['dossier']['sha256'], F02.RULE_SHA256, B.RULE_SHA256, P.CONTRACT_SHA256,
        ('lane ' + L.CONTROL_SHA256) if review_lane else ''))
    return lift.adopt(dr, review, d + '/approved')


def authorize(d, uid=UID, operator=True, mode=0o444, line=None):
    """OFFLINE TEST FIXTURE of the operator's separate bootstrap-campaign authorization."""
    text = '%s\n%s\n%s\n' % (FIXTURE, line or L.auth_line(d + '/approved', uid), 'Operator: offline-test-fixture' if operator else '')
    return put(os.path.join(d, 'approved', L.AUTH_FILE), text, mode)


def guard_chain(rows, episode_id):
    """The guard v4 ledger encoding (record(): seq, previous_sha256 of the previous raw line, the step name)."""
    import hashlib
    out, prev = [], ''
    rows = list(rows) + [None]   # guard v4 :474-476: GUARD-RESULT names the head, then GUARD_FINISHED repeats it
    for i, r in enumerate(rows, 1):
        if r is None:
            r = {'at': rows[-2]['at'], 'stage': 'GUARD_FINISHED', 'data': {'ledger_head_sha256': prev}}
            guard_chain.head = prev
        raw = json.dumps(dict(r, seq=i, previous_sha256=prev, step='%s-EPISODE' % episode_id.upper(),
                              schema='day8-live02.guard-ledger.v1'), separators=(',', ':'), sort_keys=True) + '\n'
        prev = hashlib.sha256(raw.encode()).hexdigest()
        out.append(raw)
    return ''.join(out)


def ts(t):
    import datetime
    return datetime.datetime.fromtimestamp(t, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%S+00:00')


class Lab(unittest.TestCase):
    """A scratch store with the fixture adoption, an episode plan and a sealed synthetic V2 stage per episode."""
    T0 = 1_800_000_000.0

    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.d = self.tmp.name
        self.approved = self.d + '/approved'
        self.n = 0

    def tearDown(self):
        self.tmp.cleanup()

    def full(self):
        adopt(self.d)
        authorize(self.d)

    def spec(self, n=1, internal=40.0, steps=None):
        return {'experiment_id': 'odys-factory-5e5e0005-f02v8-f02v8-%d' % n, 'scenario_identity': P.SCENARIO_IDENTITY,
                'steps': steps or [{'step_id': 'a', 'family': 'F02', 'params': {'latency_ms': 100},
                                    'target': {'selector': {'name': 'svc-001'},
                                               'traffic_prediction': {'internal_peak_rps': internal, 'cumulative_http': 20000,
                                                                      'trace_spans': 60000}}}]}

    def plan(self, regime='small_sparse', params=None, options=True):
        self.n += 1
        ep = 'ep-lane%016d' % self.n
        rd = os.path.join(self.d, 'runs', ep)
        targets = {'episode': {'faults': {'F-SERVICE-LATENCY': {'params': params or {'latency_ms': 100}, 'ref': 'target/svc-001'}},
                               'world': {'regime': regime, 'seed': self.n}}}
        tp = put(os.path.join(rd, 'inputs', 'targets.json'), json.dumps(targets))
        files = {'targets.json': {'path': tp, 'sha256': common.sha256_file(tp)}}
        if options:
            o = P.compile_options(self.d, self.approved, os.path.join(rd, 'inputs'))
            files[P.OPTIONS_FILE] = {'path': o['path'], 'sha256': o['sha256']}
        plan = {'experiment': {'files': files}, 'expected_episode': {'episode_id': ep, 'episode_seed': self.n}, 'run_dir': rd}
        put(os.path.join(rd, 'PLAN.json'), json.dumps(plan))   # prepare writes it; the launch binds its sha (review-1 finding 4)
        return plan

    def stage(self, plan, base=10.0, peak=20.0, applied=True, breach=False, seal=True, ticks_before=8):
        """A sealed synthetic V2 stage: guard ledger (15 s ticks) + the F02 fault journal, listed in state/SHA256SUMS."""
        rd, ep = plan['run_dir'], plan['expected_episode']['episode_id']
        st = os.path.join(rd, 'state')
        a, r = self.T0 + 300, self.T0 + 540
        rows = [{'at': ts(self.T0), 'stage': 'GUARD_STARTED', 'data': {'interval_s': 15}}]
        t = a - 15 * ticks_before
        while t <= r + 60:
            v = peak if a <= t <= r else base
            rows.append({'at': ts(t), 'stage': 'TICK', 'data': {'phase': 'RUNNING', 'breaching': {'internal': 1} if breach and t == a - 30 else {},
                                                                'observed': {'metrics': {'internal_http_rps': v}}}})
            t += 15
        put(os.path.join(st, 'GUARD-LEDGER.jsonl'), guard_chain(rows, ep))
        put(os.path.join(st, 'GUARD-RESULT.json'), json.dumps({'ledger_head_sha256': guard_chain.head}))
        put(os.path.join(st, 'STAGE-SUMMARY.json'), json.dumps({'plan_sha256': common.sha256_file(os.path.join(rd, 'PLAN.json'))}))
        names = ['GUARD-LEDGER.jsonl', 'GUARD-RESULT.json', 'STAGE-SUMMARY.json']
        if applied:
            jr = os.path.join('run', 'journal', ep, 'F-SERVICE-LATENCY.json')
            put(os.path.join(st, jr), json.dumps({'applied_at': ts(a).replace('+00:00', 'Z'), 'removed_at': ts(r).replace('+00:00', 'Z')}))
            names.append(jr)
        sums = ''.join('%s  %s\n' % (common.sha256_file(os.path.join(st, n)), n) for n in names)
        put(os.path.join(st, 'SHA256SUMS'), sums)
        if not seal:
            with open(os.path.join(st, 'GUARD-LEDGER.jsonl'), 'a') as f:
                f.write('\n')
        return rd

    def inputs(self, spec, plan):
        return L.admission_inputs(self.d, spec, plan, {'cluster': {'uid': UID}})

    def causes(self, spec, plan):
        return L.admission_causes({'step_id': 'a', 'family': 'F02'}, self.inputs(spec, plan), approved_root=self.approved)

    def run_one(self, **kw):
        p = self.plan()
        L.begin(self.d, self.approved, self.spec(self.n), p, {'cluster': {'uid': UID}})
        return L.close(self.d, self.approved, p['expected_episode']['episode_id'], self.stage(p, **kw))


class TestInertUntilAdopted(Lab):
    def test_activation_needs_every_condition(self):
        self.assertTrue(any('no adoption record' in x for x in L.activation(self.approved)))
        adopt(self.d, lane=False)
        self.assertEqual(P.activation(self.approved), [])
        self.assertTrue(any('did not adopt it' in x for x in L.activation(self.approved)), 'Path B + amendment alone: inert')

    def test_decision_line_review_condition_and_module_bytes(self):
        for kw, frag in ((dict(lane_line=False), 'exact line'), (dict(review_lane=False), 'review does not name'),
                         (dict(condition=dict(L.condition(), control_sha256='0' * 64)), 'new review and decision')):
            with tempfile.TemporaryDirectory() as d:
                adopt(d, **kw)
                self.assertTrue(any(frag in x for x in L.activation(d + '/approved')), (kw, L.activation(d + '/approved')))
        adopt(self.d)
        self.assertEqual(L.activation(self.approved), [])
        other = put(self.d + '/edited.py', '# edited\n')
        self.assertTrue(any('not the reviewed bytes' in x for x in L.activation(self.approved, module_path=other)))

    def test_admission_keeps_the_f02_mta1_path_until_the_lane_is_adopted(self):
        adopt(self.d, lane=False)
        step = {'step_id': 'a', 'family': 'F02'}
        cs = admission.check_held_family(step, {'F02': []}, None, {'F02': {'store': self.d}}, self.approved)
        self.assertIn('a.F02-MTA-1.inputs', [c['check'] for c in cs], 'unchanged: the lane inputs are not F02-MTA-1 inputs')

    def test_hooks_are_inert_without_adoption(self):
        p = self.plan(options=False)
        with self.assertRaises(L.LaneRunRefused):
            L.begin(self.d, self.approved, self.spec(), p, {'cluster': {'uid': UID}})
        self.assertEqual(cm.episode_readiness('F02', self.spec(), self.d, {'cluster': {'uid': UID}}), 'SAFETY_BLOCKED')


class TestCircularity(Lab):
    def test_the_ordinary_rule_refuses_with_zero_observations_and_the_lane_waives_only_that(self):
        self.full()
        p = self.plan()
        inp = {'regime': 'small_sparse', 'evidence': [], 'prediction': L.prediction(self.spec()),
               'l2_pre_injection_hook': {'available': True}}
        base = F02.admission_causes({'step_id': 'a'}, inp, store=self.d, approved_root=self.approved)
        self.assertTrue(any('n = 0 < 5' in d for _, _, d in base), 'the circularity: derive needs 5 MEASURED observations')
        self.assertEqual(self.causes(self.spec(), p), [], 'the adopted lane admits its first episode')
        cs = admission.check_held_family({'step_id': 'a', 'family': 'F02'}, {'F02': []}, None, {'F02': self.inputs(self.spec(), p)},
                                         self.approved, mode='FACTORY')
        self.assertEqual(cs, [], 'admission.check_held_family routes F02 to the lane once it is adopted (FACTORY)')
        k, probs = L.constants(self.d, self.approved)
        self.assertEqual((probs, k['A']['value'], k['stress']['value']), ([], 6.43, 1.25))

    def test_every_other_refusal_stands(self):
        self.full()
        p = self.plan()
        bad = self.causes(self.spec(internal=100.0), p)
        self.assertTrue(any(c == 'a.F02-MTA-1.L1' and 'CANNOT_MEET' in d for _, c, d in bad), 'L1: 100 x 1.25 x 2.81 >= 300')
        s = self.spec()
        del s['steps'][0]['target']['traffic_prediction']
        self.assertIn('a.F02-MTA-1.L1', [c for _, c, _ in self.causes(s, p)], 'no prediction: fail closed')
        two = self.spec(steps=[dict(self.spec()['steps'][0]), {'step_id': 'b', 'family': 'F01', 'params': {}, 'target': {}}])
        self.assertIn('a.F02-LANE.spec', [c for _, c, _ in self.causes(two, p)], 'a DC-1-like compound never runs in the lane')
        self.assertIn('a.F02-LANE.targets', [c for _, c, _ in self.causes(self.spec(), self.plan(regime='small_dense'))])
        self.assertIn('a.F02-LANE.targets', [c for _, c, _ in self.causes(self.spec(), self.plan(params={'latency_ms': 200}))])
        tampered = self.plan()
        tampered['experiment']['files'][P.OPTIONS_FILE]['sha256'] = '0' * 64
        self.assertIn('CAPABILITY_MISSING', [k for k, _, _ in self.causes(self.spec(), tampered)], 'L2 hook: sealed options must verify')
        self.assertIn('INADMISSIBLE', [k for k, _, _ in L.admission_causes({'step_id': 'a'}, self.inputs(self.spec(), p),
                                                                             approved_root=self.d + '/elsewhere')])

    def test_campaign_authorization_is_required(self):
        adopt(self.d)
        p = self.plan()
        self.assertIn('AUTHORIZATION_REQUIRED', [k for k, _, _ in self.causes(self.spec(), p)])
        for kw in (dict(uid='other-cluster'), dict(operator=False), dict(mode=0o644)):
            with tempfile.TemporaryDirectory() as d:
                adopt(d)
                authorize(d, **kw)
                self.assertTrue(L.authorization_problems(d + '/approved', UID), kw)
        authorize(self.d)
        self.assertEqual(L.authorization_problems(self.approved, UID), [])


class TestBoundedSequentialLane(Lab):
    def test_observation_is_computed_from_the_sealed_stage_only(self):
        self.full()
        c = self.run_one(base=10.0, peak=21.0)
        self.assertEqual((c['outcome'], c['phase']), ('RECORDED', 'LANE'))
        o = c['observation']
        self.assertEqual((o['B']['value'], o['B']['provenance'], o['amp']['provenance']), (10.0, 'MEASURED', 'MEASURED'))
        self.assertAlmostEqual(o['amp']['value'], 2.1)
        self.assertEqual((o['regime'], o['breaching_ticks'], o['scenario_identity']), ('small_sparse', 0, P.SCENARIO_IDENTITY))
        self.assertEqual(B.status(self.d, self.approved)['used'], 1)
        self.assertEqual(os.stat(os.path.join(L._dir(self.d), 'CLOSE-01.json')).st_mode & 0o777, 0o444)

    def test_sequential_and_bounded_to_five_then_one_ordinary_run(self):
        self.full()
        p = self.plan()
        L.begin(self.d, self.approved, self.spec(), p, {'cluster': {'uid': UID}})
        with self.assertRaisesRegex(L.LaneRunRefused, 'sequential'):
            L.begin(self.d, self.approved, self.spec(2), self.plan(), {'cluster': {'uid': UID}})
        self.assertTrue(any('sequential' in d for _, _, d in self.causes(self.spec(), self.plan())))
        self.assertEqual(L.close(self.d, self.approved, p['expected_episode']['episode_id'], self.stage(p, applied=False))['outcome'],
                         'NO_INJECTION')
        for _ in range(4):
            self.assertEqual(self.run_one()['outcome'], 'RECORDED')
        st = B.status(self.d, self.approved)
        self.assertEqual((st['state'], st['used']), ('OPEN', 4), 'an episode that injected nothing used one launch')
        phase, why = L.launch_problems(self.d, self.approved, UID)
        self.assertTrue(any('LANE launch budget is used (5 of 5' in x for x in why), why)
        with self.assertRaises(L.LaneRunRefused):
            L.begin(self.d, self.approved, self.spec(9), self.plan(), {'cluster': {'uid': UID}})

    def test_after_the_lane_closes_exactly_one_ordinary_run(self):
        self.full()
        for _ in range(5):
            self.assertEqual(self.run_one()['outcome'], 'RECORDED')
        self.assertEqual(B.status(self.d, self.approved)['state'], 'CLOSED')
        self.assertEqual(L.launch_problems(self.d, self.approved, UID), ('ORDINARY', []))
        s, basis, _ = P.effective(self.d, self.approved)
        self.assertIn('DERIVED n=5', basis)
        c = self.run_one()
        self.assertEqual((c['phase'], c['outcome']), ('ORDINARY', 'RECORDED'))
        _, why = L.launch_problems(self.d, self.approved, UID)
        self.assertTrue(any('ORDINARY launch budget is used (1 of 1' in x for x in why), why)

    def test_amplification_above_a_voids_the_lane_and_reimposes_the_hold(self):
        self.full()
        c = self.run_one(base=10.0, peak=70.0)
        self.assertEqual(c['outcome'], 'VOID')
        self.assertTrue(c['void_record'] and os.path.isfile(c['void_record']))
        self.assertIn('AUTHORIZATION_REQUIRED', [k for k, _, _ in self.causes(self.spec(2), self.plan(options=False))])
        self.assertTrue(L.launch_problems(self.d, self.approved, UID)[1])

    def test_missing_or_unsealed_evidence_halts_never_upgrades(self):
        self.full()
        c = self.run_one(seal=False)
        self.assertEqual((c['outcome'], c['observation']), ('EVIDENCE_INCOMPLETE', None))
        self.assertEqual(B.status(self.d, self.approved)['used'], 0, 'nothing recorded')
        self.assertTrue(any('halted' in x for x in L.launch_problems(self.d, self.approved, UID)[1]))
        with tempfile.TemporaryDirectory() as d:
            self.d, self.approved = d, d + '/approved'
            self.full()
            self.assertEqual(self.run_one(ticks_before=3)['outcome'], 'EVIDENCE_INCOMPLETE', 'too few pre-injection ticks')
        with tempfile.TemporaryDirectory() as d:
            self.d, self.approved = d, d + '/approved'
            self.full()
            self.assertEqual(self.run_one(applied=False, breach=True)['outcome'], 'GUARD_BREACH_WITHOUT_OBSERVATION')
            self.assertTrue(any('halted' in x for x in L.launch_problems(self.d, self.approved, UID)[1]))

    def test_ledger_tampering_fails_closed(self):
        self.full()
        self.run_one()
        f = os.path.join(L._dir(self.d), sorted(os.listdir(L._dir(self.d)))[-1])
        os.chmod(f, 0o644)
        r = common.read_json(f)
        r['outcome'] = 'NO_INJECTION'
        put(f, json.dumps(r))
        self.assertTrue(any('not an intact record' in x for x in L.launch_problems(self.d, self.approved, UID)[1]))


class TestHooks(Lab):
    def test_campaign_scope_allows_only_the_launchable_lane_spec(self):
        env = {'cluster': {'uid': UID}}
        self.assertEqual(cm.episode_readiness('F02', self.spec(), self.d, env), 'SAFETY_BLOCKED')
        self.full()
        self.assertEqual(cm.episode_readiness('F02', self.spec(), self.d, env), cm.F02_LANE_READINESS)
        self.assertEqual(cm.episode_readiness('F02', self.spec(), None, env), 'SAFETY_BLOCKED', 'no store: unchanged')
        two = self.spec(steps=[self.spec()['steps'][0], {'step_id': 'b', 'family': 'F01'}])
        self.assertEqual(cm.episode_readiness('F02', two, self.d, env), 'SAFETY_BLOCKED', 'DC-1 stays blocked')
        self.assertEqual(cm.episode_readiness('F04', self.spec(), self.d, env), 'SAFETY_BLOCKED')
        self.assertEqual(cm.READINESS['F02'], 'SAFETY_BLOCKED', 'the table itself is unchanged')
        p = self.plan()
        L.begin(self.d, self.approved, self.spec(), p, env)
        self.assertEqual(cm.episode_readiness('F02', self.spec(2), self.d, env), 'SAFETY_BLOCKED', 'sequential: an open launch blocks')

    def test_planner_binds_the_l1_prediction_into_the_spec(self):
        adopt(self.d)
        sel = {'schema': pl.SCHEMA, 'family': 'F02', 'campaign_id': 'odys-factory/5e5e0005/F02V8', 'key': 'f02v8.5', 'seed': 77,
               'world_bundle_sha256': 'a' * 64, 'service_count': 16, 'preview_only': False, 'held_by': None,
               'choice': {'fact': {'service': 'svc-001', 'slot': ''}, 'actuator': 'F-SERVICE-LATENCY', 'provider_kind': 'workload_control',
                          'params': {'latency_ms': 100}, 'services': 16, 'front_door_rps': 1.0,
                          'traffic': {'internal_peak_rps': 48.8, 'cumulative_http': 33550, 'trace_spans': 121451}}}
        out = pl.write_inputs(sel, {'regime': 'small_sparse', 'seed': 0}, {'cluster': {'uid': UID}, 'context': 'kind-x',
                                                                           'content_sha256': 'e' * 64}, self.d + '/in1', store_root=self.d)
        spec = common.read_json(out['spec'])
        tp = spec['steps'][0]['target']['traffic_prediction']
        self.assertEqual((tp['internal_peak_rps'], tp['provenance']), (48.8, 'ESTIMATE'))
        self.assertEqual(L.prediction(spec)['slots'][0]['stages']['E2']['internal']['predicted'], 48.8)

    def test_factory_episode_run_brackets_the_episode_with_launch_and_close(self):
        calls, saved = [], {}

        class Run:
            def __init__(self, *a, **k):
                pass

            def execute(self, env, adm):
                calls.append('execute')
                return {'outcome': 'COMPLETE'}

        plan = {'expected_episode': {'episode_id': 'ep-x'}, 'run_dir': self.d + '/runs/ep-x', 'experiment': {'files': {}}}
        pp = put(self.d + '/runs/ep-x/PLAN.json', json.dumps(plan))
        patches = {'node_image_problems': lambda k, imgs: [], 'required_node_images': lambda p: [],
                   'authorize_runner': lambda *a, **k: calls.append('GO')}
        mods = {(fe, k): v for k, v in patches.items()}
        mods[(fe.admission, 'admit')] = lambda *a, **k: (saved.update(fi=k.get('family_inputs')), {
            'mode_decision': {'execution_admission': 'ADMISSIBLE'}})[1]
        # the pre-GO lifecycle projection (F04-LIVE-2026-11-13-BLOCKED fix) is stubbed like admit above
        mods[(fe.admission, 'lifecycle_projection')] = lambda *a, **k: ({}, {'execution_admission': 'ADMISSIBLE', 'blocking_causes': []})
        mods[(fe.f02_lane, 'begin')] = lambda *a: (calls.append('LAUNCH'), {'episode_id': 'ep-x'})[1]
        mods[(fe.f02_lane, 'close')] = lambda store, ap, ep, rd, path=None: calls.append('CLOSE %s %s' % (ep, rd == plan['run_dir']))
        mods[(fe.lifecycle, 'Run')] = Run
        mods[(fe.arena_episode, 'GuardedArenaBackend')] = lambda *a, **k: None
        mods[(fe.arena_episode, 'verdict_for')] = lambda e: None
        old = {k: getattr(*k) for k in mods}
        try:
            for (m, n), v in mods.items():
                setattr(m, n, v)
            fe.run(self.d, {'cluster': {'uid': UID}}, {}, self.spec(), {}, {}, {}, pp, self.d + '/lc', kubectl=object(),
                   preflight_fn=lambda *a: {'verdict': 'VERIFIED', 'checks': []})
            self.assertEqual(calls, ['LAUNCH', 'GO', 'execute', 'CLOSE ep-x True'])
            self.assertEqual(sorted(saved['fi']), ['F02'])
            calls.clear()
            setattr(fe.f02_lane, 'begin', lambda *a: (_ for _ in ()).throw(L.LaneRunRefused('sequential')))
            with self.assertRaisesRegex(fe.FactoryEpisodeRefused, 'nothing started'):
                fe.run(self.d, {'cluster': {'uid': UID}}, {}, self.spec(), {}, {}, {}, pp, self.d + '/lc2', kubectl=object(),
                       preflight_fn=lambda *a: {'verdict': 'VERIFIED', 'checks': []})
            self.assertEqual(calls, [], 'no GO when the lane refuses')
            other = {'steps': [{'step_id': 'a', 'family': 'F01'}]}
            fe.run(self.d, {'cluster': {'uid': UID}}, {}, other, {}, {}, {}, pp, self.d + '/lc3', kubectl=object(),
                   preflight_fn=lambda *a: {'verdict': 'VERIFIED', 'checks': []})
            self.assertEqual((calls, saved['fi']), (['GO', 'execute'], None), 'other families: no lane call, no family inputs')
        finally:
            for (m, n), v in old.items():
                setattr(m, n, v)


if __name__ == '__main__':
    unittest.main()
