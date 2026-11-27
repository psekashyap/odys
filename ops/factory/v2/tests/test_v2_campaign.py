"""Campaign runner, offline (SYNTHETIC plan, approval, environment and episode records; no cluster, no process).

prepare/run are fakes that write what factory_episode.prepare / run would (PLAN.json, EPISODE.json); kubectl is a read-only
fake. Covered: nine-family planning matrix, F02/F04 refusal, provider opt-in, approval binding / expiry / ceilings,
sequential multi-episode run, writer contention, STOP before and during, failed / unknown cleanup stops the campaign,
namespace left behind, supervisor interruption + resume, missing episode evidence, retries, report persistence.
"""
import fcntl
import json
import os
import shutil
import sys
import tempfile
import time
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import campaign as cm, common, families, lifecycle  # noqa: E402
import test_v2_admission_modes as am  # noqa: E402
import test_v2_core as core  # noqa: E402

NOW = 1_800_000_000.0   # SYNTHETIC clock
EXPIRES = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(NOW + 86400))
PARAMS = {'F01': ('F-POD-CRASH', {'pod_count': 1}), 'F02': ('F-SERVICE-LATENCY', {'latency_ms': 200}),
          'F03': ('F-ERROR-RATE', {'error_ppm': 200000}), 'F04': ('F-PG-LOCK-CONTENTION', {'hold_ms': 1000, 'lock_rows': 1}),
          'F05': ('F-REDIS-LATENCY', {'latency_ms': 200}), 'F06': ('F-BAD-DEPLOY', {'bad_variant': 1, 'restore_on_recover': 1}),
          'F07': ('F-KAFKA-CONSUMER-SLOWDOWN', {'partition': -1}), 'F08': ('F-RABBIT-CONSUMER-SLOWDOWN', {'delay_ms': 200}),
          'F09': ('F-MINIO-LATENCY', {'latency_ms': 200})}
PROVIDERS = ('F07', 'F08', 'F09')


def wj(p, obj, mode=None):
    os.makedirs(os.path.dirname(p), exist_ok=True)
    if os.path.exists(p):
        os.chmod(p, 0o600)
    with open(p, 'w') as f:
        json.dump(obj, f)
    if mode:
        os.chmod(p, mode)
    return p


def record(result='VALID_EPISODE', manifestation='OBSERVED', cleanup='CLEAN', outcome='COMPLETE', verdict='VALID_EXECUTION',
           recovery='RECOVERED'):
    return {'outcome': outcome, 'episode_result': {'result': result, 'fault_manifestation': manifestation, 'reasons': []},
            'verdict': {'verdict': verdict, 'failures': [], 'missing': [], 'fault_manifestation': manifestation, 'recovery': recovery,
                        'guard_outcome': 'EXPERIMENT_EXITED', 'scientific_qualification': 'NOT_CLAIMED'},
            'cleanup': {'status': cleanup}, 'phases': {}}


class FakeKube:
    def __init__(self):
        self.present, self.calls = set(), []

    def run(self, *args):
        self.calls.append(args)
        assert args[:2] == ('get', 'namespace'), args   # read-only lookups only
        return ('namespace/%s\n' % args[2]) if args[2] in self.present else ''


class Fixture(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp()
        self.store = os.path.join(self.root, 'store')
        os.makedirs(os.path.join(self.store, 'approved'))
        self.e = core.env()
        self.env_path = wj(os.path.join(self.root, 'environment.json'), self.e)
        self.policy = am.adopted_policy(self.e, os.path.join(self.root, 'pstore'))
        self.policy_path = wj(os.path.join(self.root, 'policy.json'), self.policy)
        self.cand = wj(os.path.join(self.root, 'CANDIDATE.json'),
                       {'release_id': 'r1', 'source': {'revision': 'a' * 40}, 'binaries': {'arena-gate': {'sha256': 'b' * 64}}})
        self.kube = FakeKube()
        self.prepared, self.ran = [], []
        self.outcomes = {}       # key -> record or exception
        self.dir = os.path.join(self.root, 'campaign')

    def tearDown(self):
        shutil.rmtree(self.root, ignore_errors=True)

    def item(self, key, fam, svc='svc-001', opt=None, params=None):
        act, prm = PARAMS[fam]
        prm = dict(params or prm)
        spec = core.mk_spec(self.e, core.small_profile(), mode=False,
                            steps=[{'step_id': 'a', 'family': fam, 'target': {'selector': {'name': svc}}, 'params': prm,
                                    'start': {'at_s': 0}, 'duration_s': 240, 'cleanup': {'mandatory': True}}])
        d = os.path.join(self.root, 'inputs', key)
        return {'key': key, 'seed': 100 + len(key), 'spec': wj(os.path.join(d, 'spec.json'), spec),
                'targets': wj(os.path.join(d, 'targets.json'), {
                    'targets': {'x/' + svc: {'bad_deploy': {'good_image': 'r/a@sha256:' + 'c' * 64,
                                                            'variants': {'1': {'image': 'r/a@sha256:' + 'd' * 64}}}}},
                    'episode': {'faults': {act: {'ref': 'x/' + svc, 'service': svc, 'params': prm}}}}),
                'authorization': wj(os.path.join(d, 'auth.json'), am.auth(spec)), 'world_bundle_sha256': 'c' * 64,
                'min_running_containers': 12, **({'provider_opt_in': opt} if opt else {})}

    def write_plan(self, items, approval_kw=None, mode=0o444):
        plan = {'schema': cm.PLAN_SCHEMA, 'campaign_id': 'camp-1', 'store': self.store, 'environment': self.env_path,
                'profile': 'small-sparse', 'policy': self.policy_path, 'kubectl': '/usr/bin/kubectl',
                'prometheus_url': 'http://127.0.0.1:19092',
                'release': {'candidate': self.cand, 'approval_rel': 'approved/GO.json', 'bin_dir': self.root}, 'episodes': items}
        self.plan_path = wj(os.path.join(self.root, 'CAMPAIGN-PLAN.json'), plan)
        ceilings = {act: {k: v for k, v in prm.items()} for act, prm in PARAMS.values()}
        appr = {'schema': cm.APPROVAL_SCHEMA, 'decision': 'APPROVE_CAMPAIGN', 'approver': 'operator.alice',
                'approver_is_human': True, 'campaign_plan_sha256': cm._sha_file(self.plan_path),
                'cluster': {'context': self.e['context'], 'uid': self.e['cluster']['uid']}, 'expires_at': EXPIRES,
                'families': sorted(PARAMS), 'param_ceilings': ceilings, 'max_episode_s': 4000,
                'provider_opt_ins': {PARAMS[f][0]: 'operator.alice' for f in PROVIDERS}, 'max_attempts': 1}
        appr.update(approval_kw or {})
        self.approval_path = wj(os.path.join(self.store, 'approved', 'CAMPAIGN-APPROVAL.json'), appr, mode)

    def prepare_fn(self, store, env, spec, release, policy, targets, ep, seed, world, prom, run_dir, kubectl, minrc, **kw):
        self.prepared.append((ep, seed, kw.get('provider_opt_in')))
        wj(os.path.join(run_dir, 'PLAN.json'), {'status': 'PREPARED', 'run_dir': run_dir, 'expected_episode': {'episode_id': ep}})
        return {}, {'status': 'PREPARED', 'run_dir': run_dir}

    def run_fn(self, store, env, profile, spec, auth, release, policy, plan_path, lc_dir, kubectl=None, go_basis=None):
        key = os.path.basename(os.path.dirname(os.path.dirname(lc_dir)))
        self.ran.append(key)
        self.go_bases = getattr(self, 'go_bases', []) + [go_basis]
        out = self.outcomes.get(key, record())
        if callable(out):
            out = out(lc_dir)
        if isinstance(out, BaseException):
            raise out
        wj(os.path.join(lc_dir, 'EPISODE.json'), out)
        return out

    def campaign(self):
        return cm.Campaign(self.plan_path, self.approval_path, self.dir, prepare_fn=self.prepare_fn, run_fn=self.run_fn,
                           kubectl=self.kube, clock=lambda: NOW)

    def results(self, st):
        return {e['key']: e['result'] for e in st['episodes']}


class PlanningTests(Fixture):
    def test_nine_family_planning_matrix(self):
        items = [self.item('k%s' % f.lower(), f, opt='operator.alice' if f in PROVIDERS else None) for f in sorted(PARAMS)]
        self.write_plan(items)
        r = self.campaign().dry_run()
        self.assertEqual(r['approval_problems'], [])
        rows = {x['key']: x for x in r['episodes']}
        for f in sorted(PARAMS):
            row = rows['k%s' % f.lower()]
            self.assertEqual(row['would_run'], f not in ('F02', 'F04'), (f, row['problems']))
            if row['would_run']:
                self.assertEqual(row['argv'][1:5], ['factory-run', 'E2', row['episode_id'], str(row['seed'])])
                self.assertEqual(row['actuators'], [PARAMS[f][0]])
        self.assertTrue(any('SAFETY_BLOCKED' in p for p in rows['kf02']['problems']))
        self.assertTrue(any('SAFETY_BLOCKED' in p for p in rows['kf04']['problems']))
        self.assertEqual(r['would_run'], 7)
        self.assertEqual(self.prepared, [], 'a dry-run prepares nothing')
        self.assertEqual(self.kube.calls, [], 'a dry-run touches no cluster')

    def test_scope_refusals(self):
        items = [self.item('nopt', 'F07'), self.item('wrongopt', 'F08', opt='operator.bob'),
                 self.item('hot', 'F05', params={'latency_ms': 9999})]
        self.write_plan(items)
        rows = {x['key']: x for x in self.campaign().dry_run()['episodes']}
        self.assertTrue(any('opt-in' in p for p in rows['nopt']['problems']))
        self.assertTrue(any('opt-in' in p for p in rows['wrongopt']['problems']))
        self.assertTrue(any('exceeds the approved ceiling' in p for p in rows['hot']['problems']))

    def test_approval_must_bind_this_plan_and_be_human_readonly_and_current(self):
        self.write_plan([self.item('a', 'F01')])
        self.assertEqual(cm.approval_problems(self.approval_path, self.plan_path, self.store, NOW), [])
        self.assertTrue(cm.approval_problems(self.approval_path, self.plan_path, self.store, NOW + 2 * 86400))
        self.write_plan([self.item('a', 'F01')], mode=0o644)
        self.assertTrue(any('0444' in p for p in cm.approval_problems(self.approval_path, self.plan_path, self.store, NOW)))
        self.write_plan([self.item('a', 'F01')], {'approver_is_human': False})
        self.assertTrue(cm.approval_problems(self.approval_path, self.plan_path, self.store, NOW))
        inv = {'os_user': 'operator', 'command': ['odys', 'factory', 'campaign', '--authorize'], 'lineage': [[1, 'sshd']],
               'separate_human_review': False}
        self.write_plan([self.item('a', 'F01')], {'approver_is_human': False, 'approval_kind': 'LAB_COMMAND_INVOCATION', 'invocation': inv})
        self.assertEqual(cm.approval_problems(self.approval_path, self.plan_path, self.store, NOW), [],
                         'an honest LAB command-invocation approval (approver_is_human false + lineage) is valid on the lab')
        for kw in ({'approver_is_human': False, 'approval_kind': 'LAB_COMMAND_INVOCATION'},                       # no evidence
                   {'approver_is_human': False, 'approval_kind': 'LAB_COMMAND_INVOCATION', 'invocation': dict(inv, separate_human_review=True)},
                   {'approver_is_human': False, 'approval_kind': 'LAB_COMMAND_INVOCATION', 'invocation': dict(inv, lineage=[])},
                   {'approver_is_human': 'yes', 'approval_kind': 'LAB_COMMAND_INVOCATION', 'invocation': inv}):
            with self.subTest(kw):
                self.write_plan([self.item('a', 'F01')], kw)
                self.assertTrue(any('neither a human-filled approval' in p
                                    for p in cm.approval_problems(self.approval_path, self.plan_path, self.store, NOW)))
        self.write_plan([self.item('a', 'F01')], {'campaign_plan_sha256': 'f' * 64})
        self.assertTrue(any('binds plan' in p for p in cm.approval_problems(self.approval_path, self.plan_path, self.store, NOW)))
        self.write_plan([self.item('a', 'F01')], {'cluster': {'context': 'other', 'uid': 'x'}})
        st = self.campaign().run()
        self.assertEqual(self.results(st), {'a': 'BLOCKED'})
        self.assertEqual(self.prepared, [])

    def test_episode_ids_are_fresh_per_attempt_and_deterministic(self):
        a, b = cm.episode_id('c', 'k', 1), cm.episode_id('c', 'k', 2)
        self.assertNotEqual(a, b)
        self.assertEqual(a, cm.episode_id('c', 'k', 1))
        self.assertLessEqual(len('arena-' + a), 63)


class RunTests(Fixture):
    def test_sequential_campaign_and_reports(self):
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03'), self.item('c', 'F05'), self.item('d', 'F02')])
        self.outcomes['b'] = record(manifestation='NOT_OBSERVED')
        st = self.campaign().run()
        self.assertEqual(st['status'], 'COMPLETE')
        self.assertEqual(self.results(st), {'a': 'PASS', 'b': 'FAIL', 'c': 'PASS', 'd': 'BLOCKED'})
        self.assertEqual(self.ran, ['a', 'b', 'c'], 'sequential; the blocked F02 never ran')
        disk = common.read_json(os.path.join(self.dir, 'CAMPAIGN.json'))
        self.assertEqual(self.results(disk), self.results(st))
        att = disk['episodes'][1]['attempts'][0]
        self.assertTrue(any('not a cleanup failure' in r for r in att['reasons']))
        self.assertEqual(att['evidence']['training_eligibility'], 'NOT_TRAINABLE (FACTORY_NOT_QUALIFIED)')
        self.assertEqual(att['namespace'], 'arena-' + att['episode_id'])
        s = common.read_json(os.path.join(self.dir, 'SUMMARY.json'))
        self.assertEqual(s['counts'], {'PASS': 2, 'FAIL': 1, 'BLOCKED': 1, 'INCONCLUSIVE': 0, 'NOT_ATTEMPTED': 0})
        self.assertEqual(s['source']['revision'], 'a' * 40)
        self.assertEqual(s['readiness']['F04'], 'SAFETY_BLOCKED')
        self.assertEqual(len({p[0] for p in self.prepared}), 3, 'a fresh episode id every episode')

    def test_unsafe_or_unknown_cleanup_stops_everything(self):
        for cleanup in ('FAILED_CLEANUP', 'CLEANUP_UNKNOWN'):
            self.setUp()
            self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')])
            self.outcomes['a'] = record(result='INVALID_EPISODE', verdict='INVALID', cleanup=cleanup, outcome='FAILED')
            st = self.campaign().run()
            self.assertEqual(st['status'], 'STOPPED_UNSAFE', cleanup)
            # the unsafe episode carries its own result (2026-11-11 F08 was left None in CAMPAIGN.json and SUITE-SCORECARD)
            self.assertEqual(self.results(st), {'a': 'FAIL', 'b': 'NOT_ATTEMPTED'})
            self.assertIn('a attempt 1: cleanup %s' % cleanup, st['stop_reason'])
            self.assertEqual(self.ran, ['a'])
            with self.assertRaisesRegex(cm.CampaignRefused, 'never resumes'):
                self.campaign().run()

    def test_namespace_left_behind_stops(self):
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')])
        self.outcomes['a'] = lambda lc: (self.kube.present.add('arena-' + cm.episode_id('camp-1', 'a', 1)), record())[1]
        st = self.campaign().run()
        self.assertEqual(st['status'], 'STOPPED_UNSAFE')
        self.assertIn('still present', st['stop_reason'])
        self.assertEqual(self.ran, ['a'])

    def test_stop_before_and_during(self):
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')])
        os.makedirs(self.dir)
        open(os.path.join(self.dir, 'STOP'), 'w').close()
        st = self.campaign().run()
        self.assertEqual((st['status'], self.ran), ('STOPPED', []))
        self.assertEqual(self.results(st), {'a': 'NOT_ATTEMPTED', 'b': 'NOT_ATTEMPTED'})
        self.setUp()
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')])
        self.outcomes['a'] = record(outcome='STOPPED', result='INCONCLUSIVE_EPISODE', verdict='INCONCLUSIVE', cleanup='CLEAN')
        st = self.campaign().run()
        self.assertEqual(st['status'], 'STOPPED')
        self.assertEqual(self.results(st), {'a': 'INCONCLUSIVE', 'b': 'NOT_ATTEMPTED'})

    def test_competing_writer_and_second_supervisor(self):
        self.write_plan([self.item('a', 'F01')])
        fd = os.open(os.path.join(self.store, 'WRITER.lock'), os.O_RDWR | os.O_CREAT, 0o600)
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            st = self.campaign().run()
        finally:
            os.close(fd)
        self.assertIn('COMPETING_WRITER', st['stop_reason'])
        self.assertEqual(self.ran, [])
        self.setUp()
        self.write_plan([self.item('a', 'F01')])
        os.makedirs(self.dir)
        lk = open(os.path.join(self.dir, 'CAMPAIGN.lock'), 'a')
        fcntl.flock(lk, fcntl.LOCK_EX)
        try:
            with self.assertRaisesRegex(cm.CampaignRefused, 'another campaign supervisor'):
                self.campaign().run()
        finally:
            lk.close()

    def test_supervision_lost_and_missing_evidence(self):
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')])
        self.outcomes['a'] = RuntimeError('backend crashed')
        st = self.campaign().run()
        self.assertEqual(st['status'], 'STOPPED_UNSAFE')
        self.assertEqual(st['episodes'][0]['attempts'][0]['result'], 'INCONCLUSIVE')
        self.assertEqual(self.ran, ['a'])
        self.setUp()
        self.write_plan([self.item('a', 'F01')])
        self.outcomes['a'] = record(result='INCONCLUSIVE_EPISODE', verdict='INCONCLUSIVE', manifestation='UNKNOWN')
        self.assertEqual(self.results(self.campaign().run()), {'a': 'INCONCLUSIVE'})

    def test_interrupted_supervisor_resumes_only_from_a_verified_boundary(self):
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')])

        def interrupt(lc):
            wj(os.path.join(lc, 'EPISODE.json'), record())   # the lifecycle finished and wrote its record
            return KeyboardInterrupt()
        self.outcomes['a'] = interrupt
        with self.assertRaises(KeyboardInterrupt):
            self.campaign().run()
        st = common.read_json(os.path.join(self.dir, 'CAMPAIGN.json'))
        self.assertEqual(st['status'], 'STOPPED_UNSAFE', 'an interrupted supervisor never continues on its own')
        # a supervisor killed hard (no handler ran) leaves RUNNING; resume verifies the boundary from the evidence
        st['status'], st['episodes'][0]['state'], st['episodes'][0]['result'] = 'RUNNING', 'RUNNING', None
        st['episodes'][1]['state'], st['episodes'][1]['result'] = 'PENDING', None
        wj(os.path.join(self.dir, 'CAMPAIGN.json'), st)
        self.outcomes.pop('a')
        st = self.campaign().run()
        self.assertEqual(st['status'], 'COMPLETE')
        self.assertEqual(self.results(st), {'a': 'PASS', 'b': 'PASS'})
        self.assertEqual(self.ran, ['a', 'b'], 'a is not re-run')

    def test_resume_refused_without_record_or_with_namespace_present(self):
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')])
        self.outcomes['a'] = lambda lc: KeyboardInterrupt()
        with self.assertRaises(KeyboardInterrupt):
            self.campaign().run()
        st = common.read_json(os.path.join(self.dir, 'CAMPAIGN.json'))
        st['status'], st['episodes'][0]['state'] = 'RUNNING', 'RUNNING'
        wj(os.path.join(self.dir, 'CAMPAIGN.json'), st)
        with self.assertRaisesRegex(cm.CampaignRefused, 'boundary unverified'):
            self.campaign().run()
        self.assertEqual(common.read_json(os.path.join(self.dir, 'CAMPAIGN.json'))['status'], 'BOUNDARY_UNVERIFIED')
        self.assertEqual(self.ran, ['a'])

    def test_retries_are_bounded_and_opt_in(self):
        self.write_plan([self.item('a', 'F01')], {'max_attempts': 3})
        self.outcomes['a'] = record(result='INVALID_EPISODE', verdict='INVALID')
        self.campaign().run()
        self.assertEqual(self.ran, ['a'], 'a failed injection is not retried without retry_failed_injection')
        self.setUp()
        self.write_plan([self.item('a', 'F01')], {'max_attempts': 2, 'retry_failed_injection': True})
        self.outcomes['a'] = record(result='INVALID_EPISODE', verdict='INVALID')
        st = self.campaign().run()
        self.assertEqual(self.ran, ['a', 'a'])
        ids = [x['episode_id'] for x in st['episodes'][0]['attempts']]
        self.assertEqual(len(set(ids)), 2, 'every attempt is a fresh world')
        self.setUp()
        self.write_plan([self.item('a', 'F01')], {'max_attempts': 3, 'retry_failed_injection': True})
        self.outcomes['a'] = record(result='INVALID_EPISODE', verdict='INVALID', cleanup='FAILED_CLEANUP', outcome='FAILED')
        st = self.campaign().run()
        self.assertEqual((st['status'], self.ran), ('STOPPED_UNSAFE', ['a']), 'never retried after an unclean boundary')

    def test_a_guard_safety_abort_stops_the_campaign_even_with_clean_cleanup(self):
        """ep-<withheld> shape: guard ABORTED on a ceiling, cleanup CLEAN, INVALID. With retries opted in it is
        still terminal: no retry and no further episode."""
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')], {'max_attempts': 3, 'retry_failed_injection': True})
        aborted = record(result='INVALID_EPISODE', manifestation='UNKNOWN', verdict='INVALID')
        aborted['verdict'].update(guard_outcome='ABORTED', failures=['runner ABORTED', 'guard ABORTED'])
        self.outcomes['a'] = aborted
        st = self.campaign().run()
        self.assertEqual((st['status'], self.ran), ('STOPPED', ['a']))
        self.assertIn('guard aborted the episode on a safety limit', json.dumps(st))
        self.assertEqual(self.results(st)['b'], 'NOT_ATTEMPTED')

    def _with_log(self, rec, line):
        def out(lc_dir):
            st = os.path.join(os.path.dirname(lc_dir), 'run', 'state')
            os.makedirs(st, exist_ok=True)
            with open(os.path.join(st, 'experiment.log'), 'w') as f:
                f.write(line + '\n')
            return rec
        return out

    def test_an_executor_configuration_refusal_stops_the_campaign_before_the_next_episode(self):
        """2026-11-11 campaign 20261111t190431z: F07's runner GO was written, then the executor refused its live configuration
        ('binding slot "q0" differs from target slot ""') before any fault, with CLEAN cleanup, and the campaign went on to
        start F08. Such a refusal is a suite-to-executor handoff defect: terminal, never retried, the rest NOT_ATTEMPTED."""
        refused = record(result='INVALID_EPISODE', manifestation='UNKNOWN', verdict='INVALID')   # cleanup CLEAN
        line = ('arena-gate: factory-run refused: live configuration: episode fault F-KAFKA-CONSUMER-SLOWDOWN: '
                'binding slot "q0" differs from target slot ""')
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03'), self.item('c', 'F05')],
                        {'max_attempts': 3, 'retry_failed_injection': True})
        self.outcomes['a'] = self._with_log(refused, line)
        st = self.campaign().run()
        self.assertEqual(self.ran, ['a'], 'F08 (here: b) must never start after the executor refused F07')
        self.assertEqual(st['status'], 'STOPPED')
        self.assertIn('the executor refused its configuration before any fault', st['stop_reason'])
        self.assertIn('binding slot', st['stop_reason'])
        self.assertEqual(self.results(st), {'a': 'FAIL', 'b': 'NOT_ATTEMPTED', 'c': 'NOT_ATTEMPTED'})

    def test_a_completed_not_observed_episode_is_not_an_executor_refusal(self):
        self.write_plan([self.item('a', 'F01'), self.item('b', 'F03')])
        self.outcomes['a'] = self._with_log(record(manifestation='NOT_OBSERVED'),
                                            'factory\tADMITTED\tgate=FACTORY_EPISODE\tqualification=NOT_CLAIMED')
        st = self.campaign().run()
        self.assertEqual((st['status'], self.ran), ('COMPLETE', ['a', 'b']), 'a valid episode without the effect continues')
        self.assertIsNone(cm.executor_refusal(os.path.join(self.dir, 'no-such-attempt')))

    def test_pass_requires_independent_recovery(self):
        """2026-11-11 DC-2 (ep-<withheld>): VALID, both faults OBSERVED, evaluator RECOVERY_NOT_OBSERVED for F01,
        lifecycle recovery NOT_RECOVERED, cleanup CLEAN - it was classified PASS. Not a full PASS: INCONCLUSIVE, kept
        separate from execution validity and manifestation."""
        dc2 = record(recovery='NOT_RECOVERED')
        res, why, unsafe = cm.classify(dc2)
        self.assertEqual((res, unsafe), ('INCONCLUSIVE', False))
        self.assertIn('every fault manifested, but recovery is NOT_RECOVERED', ' '.join(why))
        self.assertEqual(cm.classify(record())[0], 'PASS')
        self.assertEqual(cm.classify(record(recovery=None))[0], 'INCONCLUSIVE', 'missing recovery evidence is never a PASS')
        self.assertEqual(cm.classify(record(manifestation='NOT_OBSERVED'))[0], 'FAIL')

    def test_expired_approval_stops_before_the_episode(self):
        self.write_plan([self.item('a', 'F01')])
        c = self.campaign()
        c.clock = lambda: NOW + 2 * 86400
        st = c.run()
        self.assertEqual(st['status'], 'STOPPED')
        self.assertIn('approval', st['stop_reason'])
        self.assertEqual(self.ran, [])

    def test_compound_ids_are_scoped(self):
        self.assertEqual(families.compound_qualified_id('IC-1'), 'V2-IC-1:F03+F06')
        self.assertTrue(families.compound_qualified_id('IC-1', 'go').startswith('GO-CATALOGUE-IC-1'))


if __name__ == '__main__':
    unittest.main()
