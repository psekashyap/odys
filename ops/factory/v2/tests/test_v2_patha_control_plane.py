"""Path A control plane (release candidate af2ad14, docs/factory-v2/PATHA-CONTROL-PLANE.md): release-token gating of the run-level
pre-injection gate, the identities V2-F02:E2/v1 and V2-DC-1:F02>F01/v2, the sealed gate-file compiler, the planner's mirror of
the release's failure-retry bound K (compared with the Go function on fixtures generated from af2ad14), the Path A bootstrap
lane, the gate-verified F02 credit and the uncredited DC-1 v2 recovery. Offline, stdlib unittest; writes only under temporary
directories. Every adoption below is an OFFLINE TEST FIXTURE (scratch store): never a decision, a review or an approval.

  cd ops/factory && python3 -B v2/tests/test_v2_patha_control_plane.py
"""
import gzip
import hashlib
import json
import os
import sys
import tempfile
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
FACTORY = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
sys.path.insert(0, FACTORY)

from v2 import admission, campaign as cm, common, executor_config as ec, factory_cli as fc, family_inputs as fi, planner as pl  # noqa: E402
from v2.rules import f02_bootstrap as B, f02_lane as L, f02_mta1 as F02, f02_path_a as A, f02_path_b as P, lift  # noqa: E402
import test_v2_f02_lane as tl  # noqa: E402

DD = 'dd843a6a63bba2dec26fe3a87ca237f022736644'
# The Path A bound release: rebound 72427b7 -> f38adc38 (CATALOG-F02-DC1V2-REBIND-F38ADC38.md); 72427b7 stays a gate release only
# for verifying its sealed evidence (R72). E4/v11 on f38adc38 is bound by the catalog in production; these lane / gate tests
# stand that binding in by patching the token table for f38adc38 (CATALOG_TOKENS, applied in Base.setUp).
# Port factory-port-3f5b8d5f: new launches are bound to the consolidated candidate 3f5b8d5f; its build facts are PENDING_BUILD
# until the post-build commit, so these tests stand in a SYNTHETIC filled build record (BUILT, applied in setUp).
AF = '3f5b8d5f0dac3e0bcc50f6dc0e6782c4db4e6a53'
R72 = '72427b77eb70b2c86df32ba21b2e254eab12db0c'
CATALOG_TOKENS = {AF: ('E3/v10', 'E4/v11')}
BUILT = {'release_id': 'SYNTHETIC-3f5b8d5-BUILD', 'candidate_sha256': 'c' * 64, 'runtime_image_digest': 'sha256:' + 'd' * 64}
UID = tl.UID
FIXTURE = tl.FIXTURE
K_FIXTURE = os.path.join(HERE, 'fixtures', 'patha_k', 'go_failure_retry_bound.jsonl.gz')
FLOOR = {'amplification': 6.43, 'stress': 1.25, 'ceiling_rps': 300.0}


def adopt_a(d, dc1=False, d1=True, lane=True, path_a=True):
    """OFFLINE TEST FIXTURE adoption in the scratch store d: F02-MTA-1 + amendment + Path A (+ its lane control, + DC-1 v2)."""
    lines = [B.DECISION_LINE] + ([A.DECISION_LINE] if path_a else []) + ([A.D1_DECISION_LINE] if d1 else []) + \
        ([L.DECISION_LINE_A] if lane else []) + ([A.DC1_DECISION_LINE, A.D2_DECISION_LINE] if dc1 else [])
    dossier = tl.put(d + '/in/DOSSIER.md', '# %s\n' % FIXTURE)
    decision = tl.put(d + '/in/DECISION.md', '%s\n%s\n' % (FIXTURE, '\n'.join(lines)))
    conds = [B.condition()] + ([A.condition()] if path_a else []) + ([L.condition(path='A')] if lane else []) + \
        ([A.dc1_condition()] if dc1 else [])
    dr = lift.draft(F02.LIFT_ID, 'F02', F02.RULE_ID, F02.RULE_SHA256, os.path.abspath(F02.__file__), dossier, decision, conditions=conds)
    review = tl.put(d + '/in/REVIEW.md', 'VERDICT: NO BLOCKER\n%s\ndraft %s\ndossier %s\nrule %s\namendment %s\npath-a %s\nlane-a %s\n'
                    'dc1 %s\n' % (FIXTURE, dr['content_sha256'], dr['dossier']['sha256'], F02.RULE_SHA256, B.RULE_SHA256,
                                  A.CONTRACT_SHA256, L.CONTROL_A_SHA256, A.DC1_CONTRACT_SHA256))
    return lift.adopt(dr, review, d + '/approved')


def authorize_a(d, uid=UID):
    text = '%s\n%s\nOperator: offline-test-fixture\n' % (FIXTURE, L.auth_line(d + '/approved', uid, path='A'))
    return tl.put(os.path.join(d, 'approved', L.AUTH_FILE_A), text, 0o444)


def install(d, rev):
    """A scratch store releases/CANDIDATE.json naming the installed release revision (planner.installed_release_revision)."""
    return tl.put(os.path.join(d, 'releases', 'CANDIDATE.json'), json.dumps({'source': {'revision': rev}}))


class Base(unittest.TestCase):
    def setUp(self):
        for p in (mock.patch.dict(fi.RELEASE_SCENARIO_TOKENS, CATALOG_TOKENS), mock.patch.dict(fi.CONSOLIDATED_BUILD, BUILT)):
            p.start()
            self.addCleanup(p.stop)
        self.tmp = tempfile.TemporaryDirectory()
        self.d = self.tmp.name
        self.approved = self.d + '/approved'
        os.makedirs(self.approved)

    def tearDown(self):
        self.tmp.cleanup()


# ------------------------------------------------------------------ 1. release-token gating
class ReleaseGating(Base):
    def test_gate_tokens_only_on_the_candidate(self):
        for tok in ('E2', 'E4/v11'):
            self.assertTrue(fi.release_gate_problem(tok, DD).startswith('RELEASE_NOT_INSTALLED'), tok)
            self.assertIsNone(fi.release_gate_problem(tok, AF), tok)
        for tok in ('E3/v10', 'E3', 'E4', 'E5', 'E1'):
            self.assertTrue(fi.release_gate_problem(tok, AF), tok)
        self.assertEqual(fi.RELEASE_GATE_TOKENS[AF], {'schema': ec.GATE_SCHEMA, 'tokens': ('E2', 'E4/v11')})
        self.assertIsNone(fi.release_token_problem('E4/v11', AF), 'the catalog binding (patched here) gives 3f5b8d5f E4/v11')
        self.assertIsNone(fi.release_gate_problem('E2', R72), '72427b7 stays a gate release (sealed evidence)')

    def test_new_launch_on_the_evidence_only_release_is_refused(self):
        # review delta r1 item 1: 72427b7 implements the gate, but a NEW Path A / DC-1 v2 launch needs the bound release
        why = L._gate_hook_problems(self.d, self.d + '/approved', None, R72, 'E2')
        self.assertIn('needs the bound release', ' '.join(why))
        why = L._gate_hook_problems(self.d, self.d + '/approved', None, R72, 'E4/v11', dc1=True)
        self.assertIn('needs the bound release', ' '.join(why))

    def test_dc1v2_refused_release_not_installed_on_dd843a6(self):
        w = pl.offer_problem('DC-1v2', store_root=self.d, lab_identity={'revision': DD})
        self.assertIn('RELEASE_NOT_INSTALLED', w)
        self.assertIn('pre-injection gate', w)
        self.assertIn('DC-1v2', fc.COMPOUND_PREFERENCE)

    def test_path_a_adopted_still_refused_on_dd843a6(self):
        adopt_a(self.d)
        install(self.d, DD)
        self.assertEqual(pl.f02_route(self.d), 'A')
        self.assertIn('RELEASE_NOT_INSTALLED', pl.offer_problem('F02', store_root=self.d))
        install(self.d, AF)
        self.assertIsNone(pl.offer_problem('F02', store_root=self.d), 'adopted + gate release: offered (lane OPEN)')

    def test_nothing_adopted_keeps_the_historical_route(self):
        self.assertEqual(pl.f02_route(self.d), 'B')
        self.assertEqual(pl.key_family('F02'), P.KEY_FAMILY)
        self.assertEqual(pl.scenario_identity('F02')['scenario_identity'], P.SCENARIO_IDENTITY)


# ------------------------------------------------------------------ 3. the sealed gate compiler
class GateCompiler(Base):
    def test_canonical_write_once_and_pinned(self):
        g = A.compile_gate(B.check_screen(dict(FLOOR), 6.43), self.d + '/in')
        raw = open(g['path'], 'rb').read()
        self.assertEqual(raw, b'{"amplification":6.43,"ceiling_rps":300.0,"metric":"internal_http_rps",'
                              b'"schema":"arena.factory.pre-injection-screen.v1","stress":1.25}')
        self.assertEqual(g['sha256'], hashlib.sha256(raw).hexdigest())
        self.assertEqual(os.stat(g['path']).st_mode & 0o777, 0o444)
        self.assertEqual(ec.verify_gate_file(g['path'], g['sha256']), (g['gate'], []))
        with self.assertRaises(A.PathARefused):
            A.compile_gate(dict(FLOOR), self.d + '/in')   # write once

    def test_bounds_and_floors_refuse(self):
        for bad in (dict(FLOOR, amplification=6.42), dict(FLOOR, stress=1.24), dict(FLOOR, ceiling_rps=300.5),
                    dict(FLOOR, ceiling_rps=0), dict(FLOOR, metric='ingress_rps'), dict(FLOOR, extra=1),
                    {'amplification': 7.0, 'stress': 1.25}, dict(FLOOR, schema='x')):
            with self.assertRaises(ec.ExecutorConfigError, msg=bad):
                ec.pre_injection_gate(bad)

    def test_readers_need_canonical_bytes_equality(self):
        """Release review 1 MINOR-3: Go matches keys case-insensitively and takes the last duplicate; every control-plane
        reader accepts only the one canonical byte form of the sha-pinned file."""
        good = ec.encode(ec.pre_injection_gate(FLOOR))
        variants = {
            'duplicate': good[:-1] + b',"amplification":9.0}',
            'case': good.replace(b'"amplification"', b'"Amplification"'),
            'spaced': json.dumps(json.loads(good), indent=1).encode(),
            'unsorted': json.dumps(json.loads(good), sort_keys=False, separators=(',', ':')).encode()
            if list(json.loads(good)) != sorted(json.loads(good)) else b'{"stress":1.25,' + good[1:].replace(b',"stress":1.25', b''),
            'trailing': good + b'\n'}
        for name, raw in variants.items():
            p = tl.put(self.d + '/v-%s.json' % name, raw.decode())
            doc, why = ec.verify_gate_file(p, hashlib.sha256(raw).hexdigest())
            self.assertIsNone(doc, name)
            self.assertTrue(why, name)
        p = tl.put(self.d + '/good.json', good.decode())
        self.assertTrue(ec.verify_gate_file(p, '0' * 64)[1], 'sha mismatch')
        self.assertEqual(ec.verify_gate_file(p, hashlib.sha256(good).hexdigest())[1], [])


# ------------------------------------------------------------------ 3b. family_inputs passes the gate for exactly the admitted shapes
class LaunchGate(Base):
    def launch(self, tok, rev, acts, gate=True, opts=None, prom='http://127.0.0.1:9', sha=None, name='run'):
        tp = os.path.join(self.d, name + '-targets.json')
        with open(tp, 'w') as f:
            json.dump({'episode': {'faults': {a: {'params': {'p': 1}} for a in acts}}, 'targets': {}}, f)
        g = None
        if gate:
            g = A.compile_gate(dict(FLOOR), os.path.join(self.d, name + '-in'))
        with mock.patch.object(fi.safety_policy, 'effective_limits', lambda p: {'limits': {'wallclock.episode_max_s': 3599}}):
            return fi.factory_episode_launch(os.path.join(self.d, name), {'source': {'revision': rev},
                                             'binaries': {'arena-gate': {'sha256': 'e' * 64}}}, {}, list(acts), tok, 'ep-x', 9, tp,
                                             'a' * 64, 'uid-1', 'kind-x', prom, experiment_options=opts,
                                             pre_injection_gate=g['path'] if g else None,
                                             pre_injection_gate_sha256=(sha or g['sha256']) if g else None)

    def test_admitted_shapes_carry_the_gate_env(self):
        e2 = self.launch('E2', AF, ['F-SERVICE-LATENCY'], name='a')
        env = e2['experiment']['env']
        self.assertEqual(env['ARENA_FACTORY_PRE_INJECTION_GATE'], '{file:pre-injection-gate.json}')
        self.assertRegex(env['ARENA_FACTORY_PRE_INJECTION_GATE_SHA256'], '^[0-9a-f]{64}$')
        self.assertEqual((env['ARENA_V2_EXPERIMENT_OPTIONS'], env['ARENA_V2_EXPERIMENT_OPTIONS_SHA256']), ('', ''))
        self.assertIn('pre-injection-gate.json', e2['experiment']['files'])
        dc1 = self.launch('E4/v11', AF, ['F-SERVICE-LATENCY', 'F-POD-CRASH'], name='b')
        self.assertEqual(dc1['experiment']['argv'][1:3], ['factory-run', 'E4/v11'])
        self.assertIn('ARENA_FACTORY_PRE_INJECTION_GATE', dc1['experiment']['env'])

    def test_every_mismatch_refuses(self):
        cases = [('E2', DD, ['F-SERVICE-LATENCY'], {}, 'RELEASE_NOT_INSTALLED'),
                 ('E4/v11', DD, ['F-SERVICE-LATENCY', 'F-POD-CRASH'], {}, 'RELEASE_NOT_INSTALLED'),
                 ('E2', AF, ['F-POD-CRASH'], {}, 'applies only to'),
                 ('E4/v11', AF, ['F-ERROR-RATE', 'F-POD-CRASH'], {}, 'applies only to'),
                 ('E3/v10', AF, ['F-SERVICE-LATENCY', 'F-POD-CRASH'], {}, 'applies only to'),
                 ('E5', AF, ['F-SERVICE-LATENCY'], {}, 'applies only to'),
                 ('E2', AF, ['F-SERVICE-LATENCY'], {'prom': ''}, 'ARENA_PROMETHEUS_URL'),
                 ('E2', AF, ['F-SERVICE-LATENCY'], {'sha': 'f' * 64}, 're-hashes'),
                 ('E2', AF, ['F-SERVICE-LATENCY'], {'opts': '/nonexistent-options.json'}, 'exclusive')]
        for i, (tok, rev, acts, kw, frag) in enumerate(cases):
            with self.assertRaisesRegex(fi.FamilyInputsRefused, frag, msg=(tok, rev, acts, kw)):
                self.launch(tok, rev, acts, name='r%d' % i, **kw)

    def test_without_a_gate_nothing_changes(self):
        with self.assertRaisesRegex(fi.FamilyInputsRefused, 'runs only behind the measured pre-injection traffic screen'):
            self.launch('E2', AF, ['F-SERVICE-LATENCY'], gate=False, name='n1')
        env = self.launch('E2', DD, ['F-POD-CRASH'], gate=False, name='n2')['experiment']['env']
        self.assertFalse([k for k in env if 'PRE_INJECTION_GATE' in k], 'no gate key on an ungated launch (byte-identical env)')


# ------------------------------------------------------------------ 2. identities and credit
class Identities(Base):
    def test_distinct_keys_and_identities(self):
        self.assertEqual(pl.key_family('F02', 'A'), 'F02A')
        self.assertEqual(pl.scenario_identity('F02', 'A'), {'scenario_identity': 'V2-F02:E2/v1', 'non_comparable_with': ['V2-F02:E2v8/v1']})
        c = pl.COMPOUNDS['DC-1v2']
        self.assertEqual((c['id'], c['scenario'], c['members'], c['supersedes']),
                         ('V2-DC-1:F02>F01/v2', 'E4/v11', ('F02', 'F01'), 'V2-DC-1:F02>F01/v1'))
        self.assertEqual(pl.scenario_identity('DC-1v2')['executor_scenario'], 'E4/v11')
        self.assertEqual(pl.COMPOUNDS['DC-1']['id'], 'V2-DC-1:F02>F01/v1', 'v1 unchanged')
        eid = pl.experiment_id('odys-factory/5e5e0005/F02A', 'f02a.3')
        self.assertEqual(fc.scenario_identity({'experiment_id': eid, 'steps': [{}]}), A.SCENARIO_IDENTITY)
        eid = pl.experiment_id('odys-factory/5e5e0005/DC-1v2', 'dc-1v2.3')
        self.assertEqual(fc.scenario_identity({'experiment_id': eid, 'steps': [{}, {}]}), 'DC-1v2')
        eid = pl.experiment_id('odys-factory/5e5e0005/F02V8', 'f02v8.3')
        self.assertEqual(fc.scenario_identity({'experiment_id': eid, 'steps': [{}]}), P.SCENARIO_IDENTITY)
        self.assertNotIn('DC-1v2', __import__('v2.evaluator.compound_recovery', fromlist=['KEYS']).KEYS,
                         'the adopted evaluator r2 does not cover DC-1 v2')


def sealed_run(store, ep, family_steps, experiment_id, rev=AF, gate_record=True, gate=True, k=0, verdict='SCREEN_ADMITTED',
               ceiling=300.0):
    """A lifecycle record + sealed stage of one VALID / OBSERVED / CLEAN / RECOVERED run, with (optionally) the gate."""
    rd = os.path.join(store, 'runs', ep)
    st = os.path.join(rd, 'state')
    files = {'targets.json': {'path': 'x', 'sha256': '0' * 64}}
    gsha = None
    if gate:
        g = A.compile_gate(dict(FLOOR), os.path.join(rd, 'inputs'))
        gsha = g['sha256']
        files['pre-injection-gate.json'] = {'path': g['path'], 'sha256': gsha}
    tl.put(os.path.join(rd, 'PLAN.json'), json.dumps({'release': {'revision': rev}, 'experiment': {'files': files},
                                                      'expected_episode': {'episode_id': ep}}))
    man = {'scenario_shape': 'E2'}
    if gate_record:
        man['pre_injection_gate'] = {'schema': ec.GATE_SCHEMA, 'sha256': gsha, 'retry_bound': k,
                                     'record': {'verdict': verdict, 'projected_rps': 100.0, 'ceiling_rps': ceiling, 'retry_bound': k,
                                                'amplification': 6.43, 'stress': 1.25}}
    tl.put(os.path.join(st, 'run', 'dataset', ep + '.json'), json.dumps(man))
    tl.put(os.path.join(st, 'STAGE-SUMMARY.json'), json.dumps({'plan_sha256': common.sha256_file(os.path.join(rd, 'PLAN.json'))}))
    tl.put(os.path.join(st, 'run', 'archive', 'episodes', ep, 'archive.tar.zst'), 'archive')
    tl.put(os.path.join(st, 'run', 'archive', 'episodes', ep, 'archive.sha256'),
           common.sha256_file(os.path.join(st, 'run', 'archive', 'episodes', ep, 'archive.tar.zst')) + '  archive.tar.zst\n')
    names = ['STAGE-SUMMARY.json', 'run/dataset/%s.json' % ep]
    tl.put(os.path.join(st, 'SHA256SUMS'), ''.join('%s  %s\n' % (common.sha256_file(os.path.join(st, n)), n) for n in names))
    rec = {'experiment_id': experiment_id, 'steps': [{'family': f} for f in family_steps],
           'episode_result': {'result': 'VALID_EPISODE', 'fault_manifestation': 'OBSERVED'}, 'cleanup': {'status': 'CLEAN'},
           'verdict': {'episode_id': ep, 'guard_outcome': 'COMPLETED', 'recovery': 'RECOVERED'}, 'outcome': 'COMPLETE'}
    tl.put(os.path.join(store, 'runs', ep + '-lifecycle', 'EPISODE.json'), json.dumps(rec))
    return rec


class Credit(Base):
    E2A = pl.experiment_id('odys-factory/5e5e0005/F02A', 'f02a.1')

    def status(self, f):
        return fc.family_status(self.d, (f,))[f]

    def test_f02_credited_only_with_a_verified_gate_on_a_gate_release(self):
        sealed_run(self.d, 'ep-a00000000000000000001', ['F02'], self.E2A, rev=DD)
        sealed_run(self.d, 'ep-a00000000000000000002', ['F02'], self.E2A, gate_record=False)
        sealed_run(self.d, 'ep-a00000000000000000003', ['F02'], self.E2A, verdict='SCREEN_REFUSED')
        sealed_run(self.d, 'ep-a00000000000000000004', ['F02'], pl.experiment_id('odys-factory/5e5e0005/F02V8', 'f02v8.1'))
        sealed_run(self.d, 'ep-a00000000000000000005', ['F02'], None)
        s = self.status('F02')
        self.assertEqual(s['LIVE_VERIFIED'], 'NO', s)
        self.assertEqual(sorted(s['gate_verification']), ['ep-a00000000000000000001', 'ep-a00000000000000000002',
                                                          'ep-a00000000000000000003'])
        self.assertTrue(all(not v['verified'] for v in s['gate_verification'].values()))
        self.assertEqual(s['diagnostic_contract']['episodes'], ['ep-a00000000000000000004'], 'Path B: diagnostic, never credited')
        sealed_run(self.d, 'ep-a00000000000000000006', ['F02'], self.E2A)
        s = self.status('F02')
        self.assertEqual((s['LIVE_VERIFIED'], s['live_episodes']), ('YES', ['ep-a00000000000000000006']))

    def test_sealed_72427b7_evidence_still_verifies_after_the_rebind(self):
        # review delta r1 item 1: a NEW launch on 72427b7 is refused (_gate_hook_problems), but its sealed evidence verifies
        sealed_run(self.d, 'ep-a00000000000000000007', ['F02'], self.E2A, rev=R72)
        s = self.status('F02')
        self.assertTrue(s['gate_verification']['ep-a00000000000000000007']['verified'], s['gate_verification'])
        self.assertEqual((s['LIVE_VERIFIED'], s['live_episodes']), ('YES', ['ep-a00000000000000000007']))

    def test_dc1v2_recovery_never_credited(self):
        eid = pl.experiment_id('odys-factory/5e5e0005/DC-1v2', 'dc-1v2.1')
        rec = sealed_run(self.d, 'ep-d00000000000000000001', ['F02', 'F01'], eid, k=3)
        s = self.status('DC-1v2')
        self.assertEqual((s['LIVE_VERIFIED'], s['manifestation_only_episodes']), ('NO', ['ep-d00000000000000000001']))
        self.assertIn('does not list', s['recovery_credit'])
        r, why, _ = cm.classify(rec, self.d)
        self.assertEqual(r, 'INCONCLUSIVE')
        self.assertTrue(any('not credited' in w for w in why))


# ------------------------------------------------------------------ 4. K mirror (Go fixtures) and the D-2 selection
class KMirror(unittest.TestCase):
    def test_mirror_equals_the_release_function_on_generated_worlds(self):
        """fixtures/patha_k: 26 worlds (small_sparse, small_dense, medium_mixed) generated at af2ad14 with the release's own
        worldgen.FailureRetryBound per sync edge and per service (generator: fixtures/patha_k/zz_k_fixture_test.go.txt)."""
        n = 0
        with gzip.open(K_FIXTURE, 'rt') as f:
            for ln in f:
                r = json.loads(ln)
                if r.get('error'):
                    continue
                rec = {'amplification': r['amplification']}
                for p in r['go_pairs']:
                    self.assertNotIn('error', p)
                    self.assertEqual(pl.failure_retry_bound(rec, p['cause'], p['effect']), p['k'], (r['seed'], p))
                    n += 1
                for s, k in r['go_singles'].items():
                    self.assertEqual(pl.failure_retry_bound(rec, s), k, (r['seed'], s))
                    n += 1
        self.assertGreater(n, 1000)

    def _rec(self, edges, links=(), entries=('a',), routes=()):
        return {'amplification': {'world_edges': [{'from': f, 'to': t, 'kind': k, 'retry_count': r} for f, t, k, r in edges],
                                  'calls': [{'caller': c, 'target': t, 'route': True} for c, t in routes],
                                  'queue_links': [{'queue': q, 'producer': p, 'consumer': c} for q, p, c in links],
                                  'traffic_entries': list(entries), 'http_multiplicity': {}}}

    def test_arithmetic(self):
        chain = self._rec([('a', 'b', 'sync', 2), ('b', 'c', 'sync', 3)])
        self.assertEqual(pl.failure_retry_bound(chain, 'c'), 6, 'sync retries add: 1 + 2 + 3')
        self.assertEqual(pl.failure_retry_bound(chain, 'a'), 1)
        self.assertEqual(pl.failure_retry_bound(self._rec([('a', 'b', 'sync', 101)]), 'b'), 1, 'runtime clamp')
        self.assertEqual(pl.failure_retry_bound(self._rec([('a', 'b', 'sync', 0)], routes=[('a', 'b')]), 'b'), 1, 'routes never retry')
        asy = self._rec([('a', 'b', 'sync', 2), ('b', 'c', 'async', 0), ('c', 'd', 'sync', 1)], links=[('q', 'b', 'c')])
        self.assertEqual(pl.failure_retry_bound(asy, 'd'), 3 * 3, 'across a queue the segments multiply: (1+2) x (1+1+1)')
        for bad, frag in ((self._rec([('a', 'b', 'sync', 1), ('b', 'a', 'sync', 1)], entries=()), 'cycle'),
                          (self._rec([('a', 'b', 'grpc', 1)]), 'not modelled'),
                          (self._rec([('a', 'b', 'async', 0)]), 'queue links'),
                          (chain, 'not a service')):
            with self.assertRaisesRegex(pl.RetryBoundError, frag):
                pl.failure_retry_bound(bad, 'zz' if frag == 'not a service' else 'b')

    def test_d2_presign_and_queue_consumer_effects(self):
        rec = self._rec([('a', 'b', 'sync', 1), ('b', 'c', 'sync', 1), ('b', 'd', 'async', 0)], links=[('q', 'b', 'd')])
        # c is a cache-aside origin of b at hit ratio 1 in the record (sync inflow 0 of b's 1 execution): expected 2.0 HTTP per
        # request, cache-bounded 2.0 + DC1_CACHE_MISS_MARGIN x 1 (DC1V2-PRESIGN-CACHE-BOUND.md)
        rec['amplification'].update(http_per_request=2.0, http_multiplicity={'a': 1.0, 'b': 1.0, 'c': 0.0},
                                    calls=[{'caller': 'a', 'target': 'b', 'route': False}, {'caller': 'b', 'target': 'c', 'route': False}])
        ps, why = pl.dc1_presign(rec, 1.0, 'b', 'c', None)
        self.assertIsNone(why)
        b = 2.0 + pl.DC1_CACHE_MISS_MARGIN
        self.assertEqual((ps['retry_bound'], ps['amplification'], ps['expected_internal_rps']), (3, 6.43, 2.0))
        self.assertAlmostEqual(ps['baseline_internal_rps'], b)
        self.assertAlmostEqual(ps['projected_rps'], b * 6.43 * 3 * 1.25)
        _, why = pl.dc1_presign(rec, 10.0, 'b', 'c', None)
        self.assertIn('>= ceiling', why, 'B 20 x 6.43 x 3 x 1.25 = 482 >= 300')
        _, why = pl.dc1_presign(rec, 0.1, 'b', 'd', None)
        self.assertIn('consumes queue(s) q', why, 'release review 1 MAJOR-1: a queue-consumer effect is never selected')
        self.assertIn('effect_consumer', A.DC1_CONTRACT['rule_d2'])


# ------------------------------------------------------------------ 5. the Path A lane
class PathALane(tl.Lab):
    def setUp(self):
        super().setUp()
        for p in (mock.patch.dict(fi.RELEASE_SCENARIO_TOKENS, CATALOG_TOKENS), mock.patch.dict(fi.CONSOLIDATED_BUILD, BUILT)):
            p.start()   # the token binding and a SYNTHETIC post-build record for the consolidated candidate (see AF)
            self.addCleanup(p.stop)

    def full(self):
        adopt_a(self.d)
        authorize_a(self.d)
        install(self.d, AF)

    def spec(self, n=1, internal=40.0, steps=None):
        s = tl.Lab.spec(self, n, internal, steps)
        return dict(s, experiment_id='odys-factory-5e5e0005-f02a-f02a-%d' % n, scenario_identity=A.SCENARIO_IDENTITY)

    def plan(self, regime='small_sparse', params=None, options=False, gate=True, rev=AF):
        p = tl.Lab.plan(self, regime, params, options=False)
        if gate:
            s, _, why = L.effective(self.d, self.approved, 'A')
            self.assertEqual(why, [])
            g = A.compile_gate(s, os.path.join(p['run_dir'], 'inputs'))
            p['experiment']['files'][A.GATE_FILE] = {'path': g['path'], 'sha256': g['sha256']}
        p['release'] = {'revision': rev}
        os.chmod(os.path.join(p['run_dir'], 'PLAN.json'), 0o644)
        tl.put(os.path.join(p['run_dir'], 'PLAN.json'), json.dumps(p))
        return p

    def stage(self, plan, gate_record=True, **kw):
        rd = tl.Lab.stage(self, plan, **kw)
        st, ep = os.path.join(rd, 'state'), plan['expected_episode']['episode_id']
        if gate_record:
            g = plan['experiment']['files'][A.GATE_FILE]['sha256']
            tl.put(os.path.join(st, 'run', 'dataset', ep + '.json'), json.dumps({'pre_injection_gate': {
                'schema': ec.GATE_SCHEMA, 'sha256': g, 'record': {'verdict': 'SCREEN_ADMITTED', 'projected_rps': 80.4,
                                                                  'ceiling_rps': 300.0, 'amplification': 6.43, 'stress': 1.25}}}))
            sums = open(os.path.join(st, 'SHA256SUMS')).read()
            sums += '%s  run/dataset/%s.json\n' % (common.sha256_file(os.path.join(st, 'run', 'dataset', ep + '.json')), ep)
            os.chmod(os.path.join(st, 'SHA256SUMS'), 0o644)
            tl.put(os.path.join(st, 'SHA256SUMS'), sums)
        return rd

    def causes(self, spec, plan, mode='FACTORY'):
        return admission.check_held_family({'step_id': 'a', 'family': 'F02'}, {'F02': []}, None,
                                           {'F02': L.admission_inputs(self.d, spec, plan, {'cluster': {'uid': UID}})}, self.approved, mode=mode)

    def run_one(self, gate_record=True, **kw):
        p = self.plan()
        L.begin(self.d, self.approved, self.spec(self.n), p, {'cluster': {'uid': UID}})
        return L.close(self.d, self.approved, p['expected_episode']['episode_id'], self.stage(p, gate_record=gate_record, **kw), path='A')

    def test_activation_needs_path_a_d1_and_the_lane_condition(self):
        self.assertTrue(L.activation(self.approved, path='A'))
        for kw, frag in ((dict(d1=False), 'DECIDE-D-1'), (dict(lane=False), 'did not adopt it'), (dict(path_a=False), 'did not adopt Path A')):
            with tempfile.TemporaryDirectory() as d:
                adopt_a(d, **kw)
                self.assertTrue(any(frag in x for x in L.activation(d + '/approved', path='A')), (kw, L.activation(d + '/approved', path='A')))
        adopt_a(self.d)
        self.assertEqual(L.activation(self.approved, path='A'), [])
        self.assertTrue(L.activation(self.approved, path='B'), 'Path A adoption does not adopt Path B')

    def test_bounded_lane_with_the_gate_as_l2_hook(self):
        self.full()
        p = self.plan()
        self.assertEqual(self.causes(self.spec(), p), [])
        self.assertIn('a.F02-MTA-1.L2', [c['check'] for c in self.causes(self.spec(), self.plan(gate=False))])
        self.assertIn('RELEASE_NOT_INSTALLED', ' '.join(c['detail'] for c in self.causes(self.spec(), self.plan(rev=DD))))
        for _ in range(5):
            self.assertEqual(self.run_one()['outcome'], 'RECORDED')
        self.assertEqual(L.lane_status(self.d, self.approved, 'A')['state'], 'CLOSED')
        self.assertEqual(B.status(self.d, self.approved)['used'], 0, 'Path A never records into Path B\'s observations')
        self.assertEqual(L.launch_problems(self.d, self.approved, UID, 'A'), ('ORDINARY', []))
        self.assertIn('DERIVED n=5', L.effective(self.d, self.approved, 'A')[1])
        self.assertEqual(self.run_one()['phase'], 'ORDINARY')
        self.assertTrue(L.launch_problems(self.d, self.approved, UID, 'A')[1], '5 + 1, then nothing')

    def test_an_applied_fault_without_a_verified_gate_record_halts(self):
        self.full()
        c = self.run_one(gate_record=False)
        self.assertEqual(c['outcome'], 'EVIDENCE_INCOMPLETE')
        self.assertIn('without a verified gate', c['reasons'][0])
        self.assertTrue(any('halted' in x for x in L.launch_problems(self.d, self.approved, UID, 'A')[1]))

    def test_path_b_observations_do_not_transfer_and_voids_are_global(self):
        self.full()
        c = self.run_one(base=10.0, peak=70.0)
        self.assertEqual(c['outcome'], 'VOID')
        self.assertTrue(F02.voids(self.d), 'the void is in the store\'s global void directory')
        pb = L.admission_causes({'step_id': 'a'}, {'store': self.d, 'path': 'B'}, approved_root=self.approved)
        self.assertEqual((pb[0][0], pb[0][1]), ('AUTHORIZATION_REQUIRED', 'a.F02-MTA-1.void'), 'a Path A void holds Path B too')
        self.assertIn('AUTHORIZATION_REQUIRED', [c['class'] for c in self.causes(self.spec(2), self.plan(gate=False))])

    def test_lane_is_factory_only(self):
        self.full()
        p = self.plan()
        self.assertEqual(self.causes(self.spec(), p), [])
        q = self.causes(self.spec(), p, mode='QUALIFY')
        self.assertTrue(q and not [c for c in q if 'F02-LANE' in c['check']], 'QUALIFY never takes the lane (or its waiver)')
        self.assertIn('a.F02-MTA-1.derive', [c['check'] for c in q], 'the ordinary rule: n = 0 < 5 refuses')

    def test_campaign_readiness(self):
        env = {'cluster': {'uid': UID}}
        self.assertEqual(cm.episode_readiness('F02', self.spec(), self.d, env), 'SAFETY_BLOCKED')
        self.full()
        self.assertEqual(cm.episode_readiness('F02', self.spec(), self.d, env), cm.F02_LANE_READINESS)


class DC1Gate(PathALane):
    def test_dc1_needs_d2_and_a_closed_lane(self):
        adopt_a(self.d, dc1=True)
        authorize_a(self.d)
        install(self.d, AF)
        self.assertEqual(A.dc1_activation(self.approved), [])
        self.assertTrue(any('CLOSED' in x for x in L.dc1_effective(self.d, self.approved)[2]), 'never the bootstrap floor')
        self.assertIn('CLOSED', pl.offer_problem('DC-1v2', store_root=self.d))
        for _ in range(5):
            self.run_one()
        s, basis, why = L.dc1_effective(self.d, self.approved)
        self.assertEqual(why, [])
        self.assertIn('DERIVED n=5', basis)
        with tempfile.TemporaryDirectory() as d:
            adopt_a(d)
            self.assertTrue(any('D-2 not adopted' in x for x in A.dc1_activation(d + '/approved')))


if __name__ == '__main__':
    unittest.main()
