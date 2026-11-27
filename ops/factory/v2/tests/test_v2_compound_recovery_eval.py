"""Compound recovery evaluator v1 (odys.factory.v2.compound-recovery.v1), offline.

Fixture provenance (tests/fixtures/compound_recovery_v1/PROVENANCE.json):
- REAL: manifests and journals written by the release candidate dd843a6's own Go harness (episodeharness runner, controller
  and FS journal; manifest built by a copy of arena-gate phaseManifest and written through the release's dataset.Write, which
  validates it). Header/decision fields are assembled as arena-gate assemble() does, with BrainView facts set true.
- DERIVED: a REAL fixture with only the binding identity substituted (the harness fake world's member F-REDIS-LATENCY renamed
  F-ERROR-RATE; provider refs rewritten to the factory-run form target/<svc>); every phase, instant and verdict unchanged.
- SYNTHETIC: a DERIVED fixture with one stated field edited to produce a negative case.
"""
import copy
import glob
import json
import os
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..'))
from v2 import campaign as cm, common, factory_cli as fc  # noqa: E402
from v2.evaluator import compound_recovery as cr, seal as sm  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
FX = os.path.join(HERE, 'fixtures', 'compound_recovery_v1')
DOC = os.path.join(HERE, '..', '..', '..', '..', 'docs', 'factory-v2', 'COMPOUND-RECOVERY-EVAL-V1.md')
IC2, DC2, QW1 = 'V2-IC-2:F03+F01/v2', 'V2-DC-2:F03>F01/v2', 'V2-QW-1:F07>F01/v2'
REFS = {'F-ERROR-RATE': 'target/svc-001', 'F-KAFKA-CONSUMER-SLOWDOWN': 'target/svc-009', 'F-POD-CRASH': 'target/svc-004'}
E3_RENAME = {'F-REDIS-LATENCY': 'F-ERROR-RATE'}


def binding(sid, sealed=None, svc_a='svc-001', svc_b='svc-004', **kw):
    """The expected binding; with `sealed`, the planned episode from the PLAN.json next to its stage (as credit_record does)."""
    sc = cr.CONTRACT['scenarios'][sid]
    b = {'scenario_identity': sid, 'executor_scenario': sc['token'], 'relationship': sc['relationship'],
         'members': [{'actuator': sc['actuators'][0], 'service': svc_a}, {'actuator': cr.POD_CRASH, 'service': svc_b}]}
    if isinstance(sealed, dict) and isinstance(sealed.get('stage_dir'), str):
        pp = os.path.join(os.path.dirname(sealed['stage_dir']), 'PLAN.json')
        if os.path.isfile(pp):
            exp = common.read_json(pp)['expected_episode']
            b.update(episode_id=exp['episode_id'], episode_seed=exp['episode_seed'], planned_faults=exp['faults'],
                     plan_sha256=sm.sha256_file(pp))
    b.update(kw)
    return b


def seal_dir(d):
    lines = []
    for root, _, files in os.walk(d):
        for n in files:
            p = os.path.join(root, n)
            rel = os.path.relpath(p, d)
            if rel != sm.MANIFEST:
                lines.append('%s  %s\n' % (sm.sha256_file(p), rel))
    raw = ''.join(sorted(lines, key=lambda x: x.split('  ', 1)[1].encode())).encode()
    with open(os.path.join(d, sm.MANIFEST), 'wb') as f:
        f.write(raw)
    return {'status': 'OK', 'stage_dir': d, 'sha256': sm.sha256_bytes(raw)}


class Base(unittest.TestCase):
    def setUp(self):
        self.root = tempfile.mkdtemp(prefix='cr-v1-')
        self.addCleanup(shutil.rmtree, self.root, True)
        self.n = 0

    def stage(self, name, rename=None, refs=REFS, mutate=None, seal=True, plan_mutate=None, extra=None):
        """A sealed copy of fixture `name`; rename/refs = the DERIVED identity substitution; mutate(man, journals) = SYNTHETIC.
        Next to the stage: a SYNTHETIC PLAN.json (expected_episode = the fixture's episode, as factory_episode.prepare writes it)
        and, inside the stage, the STAGE-SUMMARY.json plan_sha256 the guarded backend seals. extra: {relpath: obj} added files."""
        self.n += 1
        d = os.path.join(self.root, 'st%d' % self.n, 'state')
        shutil.copytree(os.path.join(FX, name), d)
        mp = glob.glob(os.path.join(d, 'run', 'dataset', 'ep-*.json'))[0]
        man = common.read_json(mp)
        ep = man['episode_id']
        jdir = os.path.join(d, 'run', 'journal', ep)
        journals = {}
        for f in man['phases']['faults']:
            old = f['fault_id']
            new = (rename or {}).get(old, old)
            j = common.read_json(os.path.join(jdir, old + '.json'))
            os.remove(os.path.join(jdir, old + '.json'))
            f['fault_id'], j['fault_id'], j['idempotency_key'] = new, new, '%s/%s' % (ep, new)
            if refs:
                j['provider_ref'] = refs[new]
            journals[new] = j
        planned = [f['fault_id'] for f in man['phases']['faults']]
        if mutate:
            mutate(man, journals)
        for fid, j in journals.items():
            with open(os.path.join(jdir, fid + '.json'), 'w') as f:
                json.dump(j, f)
        with open(mp, 'w') as f:
            json.dump(man, f, indent=1)
        plan = {'expected_episode': {'episode_id': ep, 'episode_seed': man['episode_seed'],
                                     'faults': planned, 'namespace': 'arena-' + ep}}
        if plan_mutate:
            plan_mutate(plan)
        pp = os.path.join(os.path.dirname(d), 'PLAN.json')
        with open(pp, 'w') as f:
            json.dump(plan, f)
        with open(os.path.join(d, 'STAGE-SUMMARY.json'), 'w') as f:
            json.dump({'plan_sha256': sm.sha256_file(pp)}, f)
        for rel, obj in (extra or {}).items():
            os.makedirs(os.path.dirname(os.path.join(d, rel)), exist_ok=True)
            with open(os.path.join(d, rel), 'w') as f:
                json.dump(obj, f)
        return (seal_dir(d) if seal else {'status': 'NOT_SEALED', 'stage_dir': d}), ep

    def e3(self, mutate=None, **kw):
        return self.stage('e3v10_pos', E3_RENAME, mutate=mutate, **kw)

    def e4(self, mutate=None, **kw):
        return self.stage('e4v11_pos', mutate=mutate, **kw)

    def verdict(self, sealed_ep, sid, **kw):
        sealed, ep = sealed_ep
        return cr.evaluate(sealed, binding(sid, sealed, **kw))

    def assertVerdict(self, res, want, check=None, text=None):
        bad = [(c['id'], c['status'], c['detail']) for c in res['checks'] if c['status'] != 'PASS']
        self.assertEqual(res['verdict'], want, bad)
        if check:
            c = {c['id']: c for c in res['checks']}[check]
            self.assertEqual(c['status'], want, c)
            if text:
                self.assertIn(text, c['detail'])


def fault(man, i):
    return man['phases']['faults'][i]


def shift(ts, seconds):
    n = cr.ns(ts) + int(seconds * cr.SECOND)
    import time as _t
    return _t.strftime('%Y-%m-%dT%H:%M:%S', _t.gmtime(n // cr.SECOND)) + '.%09dZ' % (n % cr.SECOND)


class Contract(unittest.TestCase):
    def test_contract_is_frozen_and_canonical(self):
        self.assertEqual(cr.CONTRACT_SHA256, __import__('hashlib').sha256(
            json.dumps(cr.CONTRACT, sort_keys=True, separators=(',', ':')).encode()).hexdigest())
        self.assertEqual(cr.CONTRACT['contract_id'], 'odys.factory.v2.compound-recovery.v1')
        self.assertEqual(sorted(cr.CONTRACT['scenarios']), sorted([IC2, DC2, QW1]))
        self.assertEqual({k: v['token'] for k, v in cr.CONTRACT['scenarios'].items()}, {IC2: 'E3/v10', DC2: 'E4/v11', QW1: 'E4/v11'})
        self.assertEqual(cr.CONTRACT['post_cause_offset_ns'], 20 * cr.SECOND, 'dc1.PostReadOffset')
        self.assertEqual(sorted(cr.KEYS), ['DC-2v2', 'IC-2v2', 'QW-1v2'])

    def test_planner_entries_match_the_contract(self):
        from v2 import planner as pl
        for key, sid in cr.KEYS.items():
            c, sc = pl.COMPOUNDS[key], cr.CONTRACT['scenarios'][sid]
            self.assertEqual((c['id'], c['scenario'], c['relationship']), (sid, sc['token'], sc['relationship']))
            self.assertEqual([pl.FAMILIES[m]['actuator'] for m in c['members']], sc['actuators'])

    def test_docs_record_the_current_shas(self):
        with open(DOC) as f:
            doc = f.read()
        self.assertIn(cr.CONTRACT_SHA256, doc)
        self.assertIn(cr.module_sha256(), doc, 'the doc must record the module sha the adoption binds')
        self.assertIn(cr.seal_module_sha256(), doc, 'the doc must record the seal.py sha the adoption binds')
        for old in cr.CONTRACT['supersedes']:
            self.assertIn(old['contract_sha256'], doc)
            self.assertFalse(old['adopted'])
        self.assertIn('never adopted', doc)

    def test_timestamp_parser_is_nanosecond_exact_and_zero_is_absent(self):
        self.assertEqual(cr.ns('2026-09-01T12:09:16.1891255Z') - cr.ns('2026-09-01T12:08:56.1891255Z'), 20 * cr.SECOND)
        self.assertEqual(cr.ns('2026-09-01T12:00:00.000000001Z') - cr.ns('2026-09-01T12:00:00Z'), 1)
        self.assertEqual(cr.ns('2026-09-01T14:00:00+02:00'), cr.ns('2026-09-01T12:00:00Z'))
        for bad in ('0001-01-01T00:00:00Z', '', None, 'yesterday', 7, '2026-13-01T00:00:00Z'):
            self.assertIsNone(cr.ns(bad), bad)


class RealFixtures(Base):
    """REAL and DERIVED fixtures from the candidate's own Go harness."""

    def test_e3v10_positive_derived_passes(self):
        res = self.verdict(self.e3(), IC2)
        self.assertVerdict(res, 'PASS')
        self.assertEqual([m['recovery_anchor'] for m in res['members']], ['', 'EFFECT_END'])
        self.assertEqual(res['members'][1]['controller_recovery'], 'RECOVERY_NOT_OBSERVED',
                         'the controller verdict stays NOT_OBSERVED; the anchored confirmation upgrades it')
        self.assertEqual(res['scientific_qualification'], 'NOT_CLAIMED')

    def test_e4v11_positive_derived_passes_for_dc2_and_qw1(self):
        self.assertVerdict(self.verdict(self.e4(), DC2), 'PASS')
        res = self.verdict(self.stage('e4v11_pos', {'F-ERROR-RATE': 'F-KAFKA-CONSUMER-SLOWDOWN'}), QW1, svc_a='svc-009')
        self.assertVerdict(res, 'PASS')
        self.assertEqual(res['members'][1]['recovery_anchor'], 'AFTER_CAUSE_REMOVAL')

    def test_verbatim_real_fixtures_do_not_pass_as_the_v2_compounds(self):
        # the harness fake world's refs (kubernetes/svc-orders ...) name no factory-run target: unknown, never PASS
        res = self.verdict(self.stage('e4v11_pos', refs=None), DC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-MEMBERS', 'names no target service')
        # its E3 member F-REDIS-LATENCY is not IC-2v2's F-ERROR-RATE: an explicit identity contradiction
        self.assertVerdict(self.verdict(self.stage('e3v10_pos', refs=None), IC2, planned_faults=['F-ERROR-RATE', 'F-POD-CRASH']),
                           'FAIL', 'CR-IDENTITY', 'F-REDIS-LATENCY')

    def test_real_e3v10_still_broken_is_fail(self):
        res = self.verdict(self.stage('e3v10_neg_still_broken', E3_RENAME), IC2)
        self.assertVerdict(res, 'FAIL', 'CR-RECOVERY-B', 'RECOVERY_NOT_OBSERVED')

    def test_real_e4v11_premature_evidence_is_phase_timeout_fail(self):
        res = self.verdict(self.stage('e4v11_neg_premature'), DC2)
        self.assertVerdict(res, 'FAIL', 'CR-RECOVERY-B', 'PHASE_TIMEOUT')

    def test_real_e4v11_cause_not_removed_is_fail(self):
        res = self.verdict(self.stage('e4v11_neg_cause_not_removed'), DC2)
        self.assertEqual(res['verdict'], 'FAIL')
        checks = {c['id']: c for c in res['checks']}
        self.assertIn('cause not removed', checks['CR-MEMBERS']['detail'])
        self.assertIn('DEFERRED_CAUSE_NOT_REMOVED', checks['CR-RECOVERY-B']['detail'])
        self.assertEqual(res['members'][1]['controller_recovery'], 'RECOVERED',
                         'the controller said RECOVERED: the evaluator still refuses the deferred recovery')

    def test_real_v4_manifests_are_wrong_version_fail(self):
        self.assertVerdict(self.verdict(self.stage('e3v4_defect', E3_RENAME), IC2), 'FAIL', 'CR-IDENTITY', "('E3', 'E3', 4)")
        self.assertVerdict(self.verdict(self.stage('e4v4_defect'), DC2), 'FAIL', 'CR-IDENTITY', "('E4', 'E4', 4)")


class Negatives(Base):
    """SYNTHETIC edits of the DERIVED positives: every case of item 6 is FAIL."""

    def test_missing_recovery(self):
        def m(man, j):
            del fault(man, 1)['recovery']
            del fault(man, 1)['recovery_confirmation']
        self.assertVerdict(self.verdict(self.e4(m), DC2), 'FAIL', 'CR-RECOVERY-B', 'recovery missing')
        self.assertVerdict(self.verdict(self.e3(lambda man, j: fault(man, 0).pop('recovery')), IC2), 'FAIL', 'CR-RECOVERY-A',
                           'recovery missing')

    def test_recovery_not_observed_and_phase_timeout(self):
        def m(man, j):
            r = fault(man, 1)['recovery']
            r.update(criterion='RECOVERY_NOT_OBSERVED', stop_reason='PHASE_TIMEOUT', consecutive=0)
            fault(man, 1)['recovery_confirmation']['confirmed'] = False
        for st in (self.e3(m), self.e4(m)):
            res = self.verdict(st, IC2 if 'e3v10' in st[1] else DC2)
            self.assertVerdict(res, 'FAIL', 'CR-RECOVERY-B', 'RECOVERY_NOT_OBSERVED')
            self.assertIn('PHASE_TIMEOUT', {c['id']: c for c in res['checks']}['CR-RECOVERY-B']['detail'])

    def test_deferral_set(self):
        self.assertVerdict(self.verdict(self.e4(lambda man, j: fault(man, 1).update(recovery_deferral='DEFERRED_CAUSE_NOT_REMOVED')),
                                        DC2), 'FAIL', 'CR-RECOVERY-B', 'deferred')

    def test_premature_recovery_e4(self):
        def m(man, j):   # the read opens 5 s early: 15 s after the cause removal, the confirmation moved with it
            b = fault(man, 1)
            b['recovery']['start'] = shift(b['recovery']['start'], -5)
            b['recovery']['duration_ns'] += 5 * cr.SECOND
            b['recovery_confirmation']['window_start'] = b['recovery']['start']
            b['recovery_confirmation']['attribution']['window_end'] = b['recovery']['start']
        res = self.verdict(self.e4(m), DC2)
        self.assertVerdict(res, 'FAIL', 'CR-RECOVERY-B', 'premature')

    def test_premature_recovery_e3(self):
        def m(man, j):   # recovery opens 10 s before the established effect's end
            b = fault(man, 1)
            b['recovery']['start'] = shift(b['effect']['end'], -10)
            b['recovery']['duration_ns'] = cr.ns(b['recovery']['end']) - cr.ns(b['recovery']['start'])
            b['recovery_confirmation']['window_start'] = b['recovery']['start']
            b['recovery_confirmation']['attribution']['window_end'] = b['recovery']['start']
        self.assertVerdict(self.verdict(self.e3(m), IC2), 'FAIL', 'CR-RECOVERY-B', 'premature')

    def test_late_start_is_not_the_post_cause_anchor(self):
        def m(man, j):   # 5 s late: not cause removal + 20 s exactly (the manifest rule is exact)
            b = fault(man, 1)
            b['recovery']['start'] = shift(b['recovery']['start'], 5)
            b['recovery']['duration_ns'] -= 5 * cr.SECOND
            b['recovery_confirmation']['window_start'] = b['recovery']['start']
            b['recovery_confirmation']['attribution']['window_end'] = b['recovery']['start']
        self.assertVerdict(self.verdict(self.e4(m), DC2), 'FAIL', 'CR-RECOVERY-B', 'not exactly 20 s after')

    def test_wrong_anchor(self):
        for a in ('', 'EFFECT_END', 'AFTER_RESTORE_TAIL'):
            self.assertVerdict(self.verdict(self.e4(lambda man, j: fault(man, 1).update(recovery_anchor=a)), DC2), 'FAIL',
                               'CR-RECOVERY-B', 'recovery anchor %r' % a)
        for a in ('', 'AFTER_CAUSE_REMOVAL'):
            self.assertVerdict(self.verdict(self.e3(lambda man, j: fault(man, 1).update(recovery_anchor=a)), IC2), 'FAIL',
                               'CR-RECOVERY-B', 'recovery anchor %r' % a)
        self.assertVerdict(self.verdict(self.e4(lambda man, j: fault(man, 0).update(recovery_anchor='EFFECT_END')), DC2), 'FAIL',
                           'CR-RECOVERY-A', 'clearance anchor')

    def test_wrong_token_or_version(self):
        for cat, ver in (('E4', 4), ('E4/v9', 9), ('E4/v11', 9), ('E4', 11), ('E3/v10', 11)):
            self.assertVerdict(self.verdict(self.e4(lambda man, j: man.update(catalogue_id=cat, scenario_version=ver)), DC2), 'FAIL',
                               'CR-IDENTITY')
        self.assertVerdict(self.verdict(self.e3(lambda man, j: man.update(scenario_shape='E4')), IC2), 'FAIL', 'CR-IDENTITY')
        # the binding names a v1 identity, the wrong token or the wrong relationship
        sealed, ep = self.e4()
        for b in (dict(binding(DC2, sealed), scenario_identity='V2-DC-2:F03>F01/v1'), dict(binding(DC2, sealed), executor_scenario='E4'),
                  dict(binding(DC2, sealed), executor_scenario='E4/v9'), dict(binding(DC2, sealed), relationship='independent'),
                  dict(binding(IC2, sealed)), dict(binding(QW1, sealed))):
            res = cr.evaluate(sealed, b)
            self.assertEqual(res['verdict'], 'FAIL', (b, res['checks']))
        # an E3/v10 manifest evaluated as DC-2v2
        self.assertVerdict(self.verdict(self.e3(), DC2), 'FAIL', 'CR-IDENTITY')

    def test_one_member_not_manifested(self):
        for i in (0, 1):
            res = self.verdict(self.e4(lambda man, j: fault(man, i)['effect'].update(criterion='NOT_OBSERVED')), DC2)
            self.assertVerdict(res, 'FAIL', 'CR-MEMBERS', 'not manifested')

    def test_cause_not_removed(self):
        def m(man, j):   # neither copy of the cause's removal instant is dated
            j['F-ERROR-RATE']['removed_at'] = '0001-01-01T00:00:00Z'
            fault(man, 0)['cleared_at'] = '0001-01-01T00:00:00Z'
        res = self.verdict(self.e4(m), DC2)
        self.assertVerdict(res, 'FAIL', 'CR-MEMBERS', 'cause not removed')
        self.assertIn('was not removed', {c['id']: c for c in res['checks']}['CR-RECOVERY-B']['detail'])

    def test_wrong_member_order_or_target(self):
        def swap(man, j):
            man['phases']['faults'].reverse()
        self.assertVerdict(self.verdict(self.e4(swap), DC2), 'FAIL', 'CR-IDENTITY')
        self.assertVerdict(self.verdict(self.e4(), DC2, svc_b='svc-013'), 'FAIL', 'CR-MEMBERS', 'expected svc-013')
        self.assertVerdict(self.verdict(self.e4(), DC2, episode_id='ep-other'), 'FAIL', 'CR-IDENTITY')

    def test_effect_applied_after_the_cause_was_removed(self):
        def m(man, j):
            j['F-POD-CRASH']['applied_at'] = shift(j['F-ERROR-RATE']['removed_at'], 1)
            j['F-POD-CRASH']['removed_at'] = shift(j['F-ERROR-RATE']['removed_at'], 3)
        self.assertVerdict(self.verdict(self.e4(m), DC2), 'FAIL', 'CR-RELATION', 'no causal overlap')
        self.assertVerdict(self.verdict(self.e3(lambda man, j: j['F-POD-CRASH'].update(applied_at=j['F-ERROR-RATE']['applied_at'])),
                                        IC2), 'FAIL', 'CR-RELATION', 'not after member a')

    def test_scientific_recovered_without_the_anchored_confirmation(self):
        self.assertVerdict(self.verdict(self.e4(lambda man, j: fault(man, 1).pop('recovery_confirmation')), DC2), 'FAIL',
                           'CR-RECOVERY-B', 'without the anchored confirmation')
        self.assertVerdict(self.verdict(self.e3(lambda man, j: fault(man, 1)['recovery_confirmation'].update(confirmed=False)), IC2),
                           'FAIL', 'CR-RECOVERY-B', 'disagrees with its confirmation')
        self.assertVerdict(self.verdict(self.e3(lambda man, j: fault(man, 1)['recovery_confirmation'].pop('attribution')), IC2),
                           'FAIL', 'CR-RECOVERY-B', 'attribution')
        # the cause member has no anchored upgrade: RECOVERED over a controller NOT_OBSERVED is a contradiction
        self.assertVerdict(self.verdict(self.e4(lambda man, j: j['F-ERROR-RATE'].update(recovery='RECOVERY_NOT_OBSERVED')), DC2),
                           'FAIL', 'CR-RECOVERY-A', 'controller verdict')

    def test_too_few_consecutive_or_short_evidence(self):
        self.assertVerdict(self.verdict(self.e4(lambda man, j: fault(man, 1)['recovery'].update(consecutive=1)), DC2), 'FAIL',
                           'CR-RECOVERY-B', 'consecutive')

    def test_journal_and_manifest_clearance_must_be_exactly_equal(self):
        # r1: one stored instant (runner.go mirrors the journal RemovedAt into ClearedAt); no tolerance: any skew is INCONCLUSIVE
        for d in (1e-9, 0.5, -0.5, -1.5):
            for fid, i in (('F-ERROR-RATE', 0), ('F-POD-CRASH', 1)):
                res = self.verdict(self.e4(lambda man, j: j[fid].update(removed_at=shift(j[fid]['removed_at'], d))), DC2)
                self.assertNotEqual(res['verdict'], 'PASS', (d, fid))
                c = {c['id']: c for c in res['checks']}['CR-MEMBERS']
                self.assertEqual(c['status'], 'INCONCLUSIVE', (d, fid, c))
                self.assertIn('inconsistent records of one instant', c['detail'])
        # only one copy dated: inconsistent as well, never PASS
        res = self.verdict(self.e4(lambda man, j: j['F-ERROR-RATE'].update(removed_at='0001-01-01T00:00:00Z')), DC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-MEMBERS', 'inconsistent records')
        self.assertNotIn('journal_clock_tolerance_ns', cr.CONTRACT)

    def test_aggregate_disagreement_is_fail(self):
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man['decision'].update(recovery_class='RECOVERY_INCOMPLETE')), DC2),
                           'FAIL', 'CR-AGGREGATE', 'recovery_class')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man['decision']['reasons'].append('RECOVERY_INVALID')), DC2),
                           'FAIL', 'CR-AGGREGATE', 'RECOVERY_INVALID')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man.update(diagnostics=[
            'verify: fault F-POD-CRASH recovery RECOVERY_NOT_OBSERVED, want RECOVERED'])), DC2), 'FAIL', 'CR-AGGREGATE')


class Inconclusive(Base):
    """Missing or unknown evidence is INCONCLUSIVE, never PASS."""

    def test_unsealed_tampered_or_unpinned(self):
        self.assertVerdict(self.verdict(self.e4(seal=False), DC2), 'INCONCLUSIVE', 'CR-SEAL')
        sealed, ep = self.e4()
        mp = glob.glob(os.path.join(sealed['stage_dir'], 'run', 'dataset', '*.json'))[0]
        with open(mp, 'a') as f:
            f.write(' ')
        self.assertVerdict(cr.evaluate(sealed, binding(DC2, sealed)), 'INCONCLUSIVE', 'CR-SEAL')
        sealed, ep = self.e4()
        self.assertVerdict(cr.evaluate(dict(sealed, sha256='0' * 64), binding(DC2, sealed)), 'INCONCLUSIVE', 'CR-SEAL')

    def test_missing_journal_or_manifest(self):
        sealed, ep = self.e4()
        os.remove(os.path.join(sealed['stage_dir'], 'run', 'journal', ep, 'F-POD-CRASH.json'))
        os.remove(os.path.join(sealed['stage_dir'], sm.MANIFEST))
        res = cr.evaluate(seal_dir(sealed['stage_dir']), binding(DC2, sealed))
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-MEMBERS', 'not listed in the seal')
        sealed, ep = self.e4()
        for p in glob.glob(os.path.join(sealed['stage_dir'], 'run', 'dataset', '*.json')):
            os.remove(p)
        os.remove(os.path.join(sealed['stage_dir'], sm.MANIFEST))
        self.assertVerdict(cr.evaluate(seal_dir(sealed['stage_dir']), binding(DC2, sealed)), 'INCONCLUSIVE', 'CR-IDENTITY')

    def test_unknown_effect_or_undated_recovery(self):
        self.assertVerdict(self.verdict(self.e4(lambda man, j: fault(man, 0).pop('effect')), DC2), 'INCONCLUSIVE', 'CR-MEMBERS')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: fault(man, 1)['effect'].update(criterion='UNVERIFIABLE')), DC2),
                           'INCONCLUSIVE', 'CR-MEMBERS')

    def test_bad_inputs_never_raise_and_never_pass(self):
        sealed, ep = self.e4()
        for s, b in ((None, None), ('x', binding(DC2)), (sealed, None), (sealed, 'x'), (sealed, {}), ({'status': 'OK'}, binding(DC2)),
                     (sealed, dict(binding(DC2), members=[{'actuator': 'F-ERROR-RATE'}])),
                     (sealed, dict(binding(DC2), members='svc')), ({'status': 'OK', 'stage_dir': '/nonexistent', 'sha256': 'a'}, binding(DC2))):
            res = cr.evaluate(s, b)
            self.assertIn(res['verdict'], ('FAIL', 'INCONCLUSIVE'), (s, b))
        res = self.verdict(self.e4(lambda man, j: man.update(phases='garbage')), DC2)
        self.assertEqual(res['verdict'], 'INCONCLUSIVE')
        res = self.verdict(self.e4(lambda man, j: fault(man, 1).update(recovery=['x'])), DC2)
        self.assertNotEqual(res['verdict'], 'PASS')


ADOPT = {'schema': 'odys.factory.v2.evaluator-adoption.v1', 'decision': 'ADOPT_EVALUATOR',
         'contract_id': 'odys.factory.v2.compound-recovery.v1', 'approver': 'operator.test (SYNTHETIC)', 'approver_is_human': True,
         'adopted_at': '2026-11-12T20:00:00Z', 'scenarios': [IC2, DC2, QW1]}


def adopt(store, **over):
    doc = dict(ADOPT, contract_sha256=cr.CONTRACT_SHA256, module_sha256=cr.module_sha256(), contract_revision=cr.CONTRACT['contract_revision'],
               seal_module_sha256=cr.seal_module_sha256())
    doc.update(over)
    os.makedirs(os.path.join(store, 'approved'), exist_ok=True)
    with open(os.path.join(store, cr.ADOPTION_RELPATH), 'w') as f:
        json.dump(doc, f)


class Adoption(Base):
    def test_fail_closed_without_a_valid_record(self):
        store = os.path.join(self.root, 'store')
        self.assertFalse(cr.adoption_status(None)['adopted'])
        self.assertFalse(cr.adoption_status(store)['adopted'])
        adopt(store)
        self.assertTrue(cr.adoption_status(store)['adopted'], cr.adoption_status(store)['problems'])
        for field, bad in (('approver_is_human', 'true'), ('approver_is_human', False), ('contract_sha256', 'a' * 64),
                           ('module_sha256', 'b' * 64), ('decision', 'APPROVE_CAMPAIGN'), ('schema', 'x'), ('approver', ' '),
                           ('adopted_at', 'soon'), ('scenarios', [DC2]), ('contract_id', 'odys.factory.v2.compound-recovery.v2')):
            os.remove(os.path.join(store, cr.ADOPTION_RELPATH))
            adopt(store, **{field: bad})
            st = cr.adoption_status(store)
            self.assertFalse(st['adopted'], field)
            self.assertTrue(any(field in p for p in st['problems']), st['problems'])
        os.remove(os.path.join(store, cr.ADOPTION_RELPATH))
        os.makedirs(os.path.join(store, cr.ADOPTION_RELPATH))
        self.assertFalse(cr.adoption_status(store)['adopted'])
        os.rmdir(os.path.join(store, cr.ADOPTION_RELPATH))
        real = os.path.join(self.root, 'elsewhere.json')
        with open(real, 'w') as f:
            json.dump(dict(ADOPT, contract_sha256=cr.CONTRACT_SHA256, module_sha256=cr.module_sha256()), f)
        os.symlink(real, os.path.join(store, cr.ADOPTION_RELPATH))
        self.assertFalse(cr.adoption_status(store)['adopted'], 'a symlinked record is refused')
        os.remove(os.path.join(store, cr.ADOPTION_RELPATH))
        with open(os.path.join(store, cr.ADOPTION_RELPATH), 'w') as f:
            f.write('{not json')
        self.assertFalse(cr.adoption_status(store)['adopted'])

    def test_credit_needs_pass_and_adoption(self):
        store = os.path.join(self.root, 'store')
        sealed, ep = self.e4()
        self.assertFalse(cr.credit(sealed, binding(DC2, sealed), store)['recovery_credited'], 'PASS without adoption is no claim')
        adopt(store)
        c = cr.credit(sealed, binding(DC2, sealed), store)
        self.assertTrue(c['recovery_credited'], c['reason'])
        bad, _ = self.e4(lambda man, j: fault(man, 1).update(recovery_deferral='DEFERRED_CAUSE_NOT_REMOVED'))
        self.assertFalse(cr.credit(bad, binding(DC2, bad), store)['recovery_credited'], 'adoption never credits a FAIL')
        unsealed, _ = self.e4(seal=False)
        self.assertFalse(cr.credit(unsealed, binding(DC2, unsealed), store)['recovery_credited'], 'adoption never credits an INCONCLUSIVE')

    def test_the_module_never_writes_an_adoption(self):
        with open(cr.__file__) as f:
            src = f.read()
        self.assertNotIn("open(path, 'w", src)
        self.assertNotIn('write_once', src)


class Wiring(Base):
    """family_status and campaign.classify credit the v2 compounds only on PASS AND adoption; v1, IC-1 and families unchanged."""

    def record(self, key, sealed, ep, steps, recovery='RECOVERED'):
        seed = None
        for p in glob.glob(os.path.join(str(sealed.get('stage_dir') if isinstance(sealed, dict) else ''), 'run', 'dataset', 'ep-*.json')):
            seed = common.read_json(p).get('episode_seed')   # the control plane's seed is the manifest's
        return {'experiment_id': 'odys-factory-5e5e0005-%s-%s-1' % (key.lower(), key.lower()), 'steps': steps, 'seed': seed,
                'episode_result': {'result': 'VALID_EPISODE', 'fault_manifestation': 'OBSERVED', 'reasons': []},
                'cleanup': {'status': 'CLEAN'}, 'outcome': 'COMPLETED', 'evidence': {'sealed': sealed},
                'verdict': {'guard_outcome': 'EXPERIMENT_EXITED', 'recovery': recovery, 'episode_id': ep}}

    def steps(self, fam_a, svc_a='svc-001', svc_b='svc-004'):
        return [{'family': fam_a, 'step_id': 'a', 'target': {'selector': {'name': svc_a}}},
                {'family': 'F01', 'step_id': 'b', 'target': {'selector': {'name': svc_b}}}]

    def store_run(self, store, key, ep, sealed_src, steps, recovery='RECOVERED'):
        """A store run (runs/<ep>/state + runs/<ep>-lifecycle/EPISODE.json) whose stage is the sealed fixture plus an archive."""
        rd = os.path.join(store, 'runs', ep)
        os.makedirs(rd)
        st = os.path.join(rd, 'state')
        shutil.copytree(sealed_src['stage_dir'], st)
        shutil.copy(os.path.join(os.path.dirname(sealed_src['stage_dir']), 'PLAN.json'), os.path.join(rd, 'PLAN.json'))
        os.remove(os.path.join(st, sm.MANIFEST))
        arc = os.path.join(st, 'run', 'archive', 'episodes', ep)
        os.makedirs(arc)
        with open(os.path.join(arc, 'archive.tar.zst'), 'wb') as f:
            f.write(b'archive')
        with open(os.path.join(arc, 'archive.sha256'), 'w') as f:
            f.write(common.sha256_file(os.path.join(arc, 'archive.tar.zst')) + '  archive.tar.zst\n')
        sealed = seal_dir(st)
        os.makedirs(rd + '-lifecycle')
        common.write_once(os.path.join(rd + '-lifecycle', 'EPISODE.json'), self.record(key, sealed, ep, steps, recovery))
        return sealed

    def test_family_status_v2_needs_pass_and_adoption_and_v1_is_unchanged(self):
        store = os.path.join(self.root, 'store')
        dc2, ep_dc2 = self.e4()
        ic2, ep_ic2 = self.e3()
        bad, ep_bad = self.e4(lambda man, j: fault(man, 1).update(recovery_deferral='DEFERRED_CAUSE_NOT_REMOVED'))
        self.store_run(store, 'DC-2v2', ep_dc2, dc2, self.steps('F03'))
        self.store_run(store, 'IC-2v2', ep_ic2, ic2, self.steps('F03'))
        # a v2 record with the bare executor RECOVERED but a deferred (FAIL) F01 recovery
        self.store_run(store, 'DC-2v2', 'ep-dc2v2-bad', bad, self.steps('F03'))
        # v1 compounds, IC-1 and a single family credited exactly as before (bare aggregate recovery, no evaluator)
        self.store_run(store, 'DC-2', 'ep-dc2v1', dc2, self.steps('F03'))
        self.store_run(store, 'IC-1', 'ep-ic1', dc2, self.steps('F03'))
        fams = ('DC-2v2', 'IC-2v2', 'QW-1v2', 'DC-2', 'IC-1')
        st = fc.family_status(store, fams)
        self.assertEqual((st['DC-2v2']['live_episodes'], st['IC-2v2']['live_episodes']), ([], []), 'no adoption: nothing credited')
        self.assertEqual(sorted(st['DC-2v2']['manifestation_only_episodes']), sorted([ep_dc2, 'ep-dc2v2-bad']))
        self.assertEqual(st['DC-2v2']['compound_recovery']['episodes'][ep_dc2]['verdict'], 'PASS')
        self.assertFalse(st['DC-2v2']['compound_recovery']['adopted'])
        self.assertEqual(st['DC-2']['live_episodes'], ['ep-dc2v1'], 'v1 crediting is unchanged')
        self.assertEqual(st['IC-1']['live_episodes'], ['ep-ic1'], 'IC-1 crediting is unchanged')
        self.assertNotIn('compound_recovery', st['DC-2'])
        adopt(store)
        st = fc.family_status(store, fams)
        self.assertEqual(st['DC-2v2']['live_episodes'], [ep_dc2])
        self.assertEqual(st['IC-2v2']['live_episodes'], [ep_ic2])
        self.assertEqual(st['DC-2v2']['manifestation_only_episodes'], ['ep-dc2v2-bad'], 'FAIL is never credited, adopted or not')
        self.assertEqual(st['DC-2v2']['compound_recovery']['episodes']['ep-dc2v2-bad']['verdict'], 'FAIL')
        self.assertEqual(st['QW-1v2']['live_episodes'], [])
        self.assertEqual((st['DC-2']['live_episodes'], st['IC-1']['live_episodes']), (['ep-dc2v1'], ['ep-ic1']))

    def test_campaign_classify_v2_needs_credit_and_v1_is_unchanged(self):
        store = os.path.join(self.root, 'store')
        sealed, ep = self.e4()
        rec = self.record('DC-2v2', sealed, ep, self.steps('F03'))
        res, why, _ = cm.classify(rec, store)
        self.assertEqual(res, 'INCONCLUSIVE')
        self.assertIn('not adopted', ' '.join(why))
        self.assertEqual(cm.classify(rec)[0], 'INCONCLUSIVE', 'no store: adoption fails closed')
        adopt(store)
        self.assertEqual(cm.classify(rec, store)[0], 'PASS')
        bad, ep_b = self.e4(lambda man, j: fault(man, 1).update(recovery_anchor='EFFECT_END'))
        self.assertEqual(cm.classify(self.record('DC-2v2', bad, ep_b, self.steps('F03')), store)[0], 'INCONCLUSIVE')
        # v1 / IC-1 / single family: the bare criterion decides, with or without a store, exactly as before
        for key in ('DC-2', 'IC-1', 'IC-2', 'QW-1'):
            v1 = self.record(key, {'status': 'NOT_SEALED'}, 'ep-x', self.steps('F03'))
            self.assertEqual(cm.classify(v1)[0], 'PASS', key)
            self.assertEqual(cm.classify(v1, store)[0], 'PASS', key)
            self.assertEqual(cm.classify(dict(v1, verdict=dict(v1['verdict'], recovery='NOT_RECOVERED')))[0], 'INCONCLUSIVE', key)
        single = {'experiment_id': 'odys-factory-5e5e0005-f01-f01-1', 'steps': [{'family': 'F01'}], 'cleanup': {'status': 'CLEAN'},
                  'episode_result': {'result': 'VALID_EPISODE', 'fault_manifestation': 'OBSERVED'}, 'verdict': {'recovery': 'RECOVERED'}}
        self.assertEqual(cm.classify(single)[0], 'PASS')
        self.assertEqual(cm.classify(copy.deepcopy(single), store)[0], 'PASS')

    def test_scorecard_reports_the_v2_recovery_claim_only_on_pass_and_adoption(self):
        store = os.path.join(self.root, 'store')
        sealed, ep = self.e4()
        rec = self.record('DC-2v2', sealed, ep, self.steps('F03'))

        def card(key, n):
            out = os.path.join(self.root, 'card%d' % n)
            os.makedirs(out)
            # the prepared plan is the stage's own PLAN.json (factory_cli passes prepared['plan_path'] as the planned episode)
            prepared = {'plan_path': os.path.join(os.path.dirname(sealed['stage_dir']), 'PLAN.json'), 'episode_id': ep,
                        'plan_sha256': 'p' * 64,
                        'selection': {'family': key, 'key': key.lower() + '.1', 'seed': 9, 'service_count': 17, 'explanation': 'x'}}
            c = fc.scorecard(prepared, rec, out, store_root=store)
            with open(os.path.join(out, 'SCORECARD.md')) as f:
                return c, f.read()
        c, md = card('DC-2v2', 1)
        self.assertEqual((c['compound_recovery']['verdict'], c['compound_recovery']['recovery_credited']), ('PASS', False))
        self.assertIn('recovery credited NO', md)
        adopt(store)
        c, md = card('DC-2v2', 2)
        self.assertTrue(c['compound_recovery']['recovery_credited'], c['compound_recovery']['reason'])
        self.assertIn('recovery credited YES', md)
        c, md = card('DC-2', 3)
        self.assertNotIn('compound_recovery', c, 'v1 scorecards are unchanged')
        self.assertNotIn('Compound recovery', md)


class Review1(Base):
    """Independent review 1 findings (r1). Each test except the two coverage additions (short evidence, no writer) fails on r0
    (8566e165...) and passes on r1."""
    record, steps, store_run = Wiring.record, Wiring.steps, Wiring.store_run
    EP4 = 'ep-cre-e4v11-pos-0001'

    # finding 1: family_status needs the bare aggregate recovery AND the credit, as classify does
    def test_family_status_needs_bare_recovery_and_credit(self):
        store = os.path.join(self.root, 'store')
        dc2, ep = self.e4()
        self.store_run(store, 'DC-2v2', ep, dc2, self.steps('F03'), recovery='NOT_RECOVERED')
        adopt(store)
        st = fc.family_status(store, ('DC-2v2',))
        self.assertEqual(st['DC-2v2']['compound_recovery']['episodes'][ep]['recovery_credited'], True)
        self.assertEqual(st['DC-2v2']['live_episodes'], [], 'credited by the evaluator but the bare aggregate is NOT_RECOVERED')
        self.assertEqual(st['DC-2v2']['manifestation_only_episodes'], [ep])

    # finding 2: total functions
    def test_malformed_inputs_never_raise(self):
        store = os.path.join(self.root, 'store')
        for scen in ([1, 'a'], {k: 1 for k in (IC2, DC2, QW1)}, [IC2, DC2, QW1, DC2], [IC2, DC2, 3], 'V2', None, [[IC2], DC2, QW1]):
            if os.path.lexists(os.path.join(store, cr.ADOPTION_RELPATH)):
                os.remove(os.path.join(store, cr.ADOPTION_RELPATH))
            adopt(store, scenarios=scen)
            st = cr.adoption_status(store)
            self.assertFalse(st['adopted'], scen)
        for root in (7, ['x'], {'a': 1}, b'/tmp', ''):
            self.assertFalse(cr.adoption_status(root)['adopted'])
        for rec in (None, 'x', [], {'steps': 'x'}, {'steps': [None, 'x', {'family': ['F01'], 'target': 'x'}]},
                    {'steps': [{'family': 'F03', 'target': {'selector': 'svc'}}]}, {'evidence': 'x'}, {'evidence': {'sealed': 'x'}},
                    {'evidence': {'sealed': ['x']}}, {'evidence': {'sealed': {'status': 'OK', 'stage_dir': 7, 'sha256': 1}}}):
            b = cr.binding_from_record('DC-2v2', rec)
            self.assertIsInstance(b, dict)
            for key in ('DC-2v2', 'nope', None, 7):
                c = cr.credit_record(key, rec, store)
                self.assertFalse(c['recovery_credited'], (key, rec))
            for plan in (7, os.path.join(self.root, 'nope.json')):
                self.assertFalse(cr.credit_record('DC-2v2', rec, store, plan_path=plan)['recovery_credited'])
        bad = os.path.join(self.root, 'badplan.json')
        for body in ('{not json', '[]', '{"expected_episode": "x"}', '{"expected_episode": {"episode_id": 7}}'):
            with open(bad, 'w') as f:
                f.write(body)
            self.assertIsInstance(cr.binding_from_record('DC-2v2', {}, bad), dict)
        rec = self.record('DC-2v2', 'x', 'ep-x', self.steps('F03'))
        self.assertEqual(cm.classify(rec, store)[0], 'INCONCLUSIVE')
        self.assertEqual(cm.classify(dict(rec, steps='x'), store)[0], 'INCONCLUSIVE')

    # finding 4: exactly the two member journals
    def test_extra_or_foreign_journals_fail(self):
        for rel in ('run/journal/%s/F-NET-PARTITION.json' % self.EP4, 'run/journal/ep-other/F-POD-CRASH.json',
                    'run/journal/%s/nested/F-POD-CRASH.json' % self.EP4, 'run/journal/stray.json'):
            res = self.verdict(self.e4(extra={rel: {'episode_id': self.EP4, 'fault_id': 'F-NET-PARTITION'}}), DC2)
            self.assertVerdict(res, 'FAIL', 'CR-MEMBERS', 'journals other than the two members')

    # finding 5: pinned policy, recomputed digest, phase bounds
    def test_policy_is_pinned_and_its_digest_recomputes(self):
        self.assertEqual(cr.CONTRACT['phase_policy']['digest'], 'f87978343d3fdc853e7b462cd6604c7d685419c1db74143608cfe43973a5a8fd',
                         'adaptive.go DefaultPhasePolicy digest, as the sealed live IC-2 ep-<withheld> records it')
        for p in glob.glob(os.path.join(FX, '*', 'run', 'dataset', '*.json')):
            ph = common.read_json(p)['phases']
            self.assertEqual(cr.policy_digest(ph['policy_version'], ph['policy']), ph['policy_digest'], p)
        weak = dict(cr.CONTRACT['phase_policy']['values'], recovery_consecutive=1, recovery_min_evidence_ns=1)

        def consistent(man, j):
            man['phases']['policy'] = weak
            man['phases']['policy_digest'] = cr.policy_digest('arena.phase-policy.v1', weak)
        self.assertVerdict(self.verdict(self.e4(consistent), DC2), 'FAIL', 'CR-POLICY', 'differs from the release default')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man['phases']['policy'].update(recovery_consecutive=1)), DC2),
                           'FAIL', 'CR-POLICY', 'does not recompute')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man['phases'].update(policy_digest='0' * 64)), DC2), 'FAIL', 'CR-POLICY')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man['phases'].update(policy_version='arena.phase-policy.v2')), DC2),
                           'FAIL', 'CR-POLICY')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man['phases']['policy'].pop('recovery_poll_ns')), DC2), 'FAIL', 'CR-POLICY')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man['phases']['policy'].update(recovery_consecutive='3')), DC2),
                           'FAIL', 'CR-POLICY')

    def test_phase_bounds(self):
        def eff_after_end(man, j):
            e = fault(man, 0)['effect']
            e['end'] = shift(man['phases']['episode_end'], 1)
            e['duration_ns'] = cr.ns(e['end']) - cr.ns(e['start'])
        self.assertVerdict(self.verdict(self.e4(eff_after_end), DC2), 'FAIL', 'CR-POLICY', 'outside')

        def eff_before_obs(man, j):
            e = fault(man, 0)['effect']
            e['start'] = shift(man['phases']['observation']['start'], -1)
            fault(man, 0)['applied_at'] = e['start']
            e['duration_ns'] = cr.ns(e['end']) - cr.ns(e['start'])
        self.assertVerdict(self.verdict(self.e4(eff_before_obs), DC2), 'FAIL', 'CR-POLICY', 'outside')
        self.assertVerdict(self.verdict(self.e4(lambda man, j: man['phases'].update(episode_duration_ns=1)), DC2), 'FAIL', 'CR-POLICY',
                           'inconsistent')

        def rec_before_obs(man, j):
            r = fault(man, 1)['recovery']
            r['start'] = shift(man['phases']['observation']['start'], -5)
            r['duration_ns'] = cr.ns(r['end']) - cr.ns(r['start'])
        self.assertVerdict(self.verdict(self.e4(rec_before_obs), DC2), 'FAIL', 'CR-POLICY', 'outside')

        def beyond(man, j):   # the candidate's recovery-beyond-window edge: valid Go, not credited here
            r = fault(man, 0)['recovery']
            r['end'] = shift(man['phases']['episode_end'], 30)
            r['duration_ns'] = cr.ns(r['end']) - cr.ns(r['start'])
        res = self.verdict(self.e4(beyond), DC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-POLICY', 'OUT_OF_CONTRACT')
        self.assertTrue(res['out_of_contract'])

    def test_short_recovery_evidence_fails(self):
        def short(man, j):   # established on 3 consecutive in 10 s, under the pinned 20 s minimum evidence
            r = fault(man, 0)['recovery']
            r['end'] = shift(r['start'], 10)
            r['duration_ns'] = 10 * cr.SECOND
        self.assertVerdict(self.verdict(self.e4(short), DC2), 'FAIL', 'CR-RECOVERY-A', 'minimum evidence')

    # finding 6: the planned episode, independent of the manifest
    def test_planned_episode_is_bound_through_the_sealed_plan_sha(self):
        sealed, ep = self.e4()
        self.assertVerdict(cr.evaluate(sealed, binding(DC2, sealed, episode_id='ep-other')), 'FAIL', 'CR-IDENTITY', 'planned episode')
        self.assertVerdict(cr.evaluate(sealed, binding(DC2, sealed, plan_sha256='a' * 64)), 'FAIL', 'CR-IDENTITY', 'executed plan')
        self.assertVerdict(cr.evaluate(sealed, binding(DC2, sealed, episode_seed=1)), 'FAIL', 'CR-IDENTITY', 'seed')
        for k in ('plan_sha256', 'episode_id'):
            b = binding(DC2, sealed)
            del b[k]
            self.assertVerdict(cr.evaluate(sealed, b), 'INCONCLUSIVE', 'CR-BINDING')
        self.assertVerdict(cr.evaluate(sealed, binding(DC2, sealed, planned_faults=['F-POD-CRASH', 'F-ERROR-RATE'])), 'FAIL', 'CR-BINDING')
        # no sealed stage summary: the planned plan cannot be bound
        os.remove(os.path.join(sealed['stage_dir'], 'STAGE-SUMMARY.json'))
        os.remove(os.path.join(sealed['stage_dir'], sm.MANIFEST))
        s2 = seal_dir(sealed['stage_dir'])
        self.assertVerdict(cr.evaluate(s2, binding(DC2, s2)), 'INCONCLUSIVE', 'CR-IDENTITY', 'stage summary')
        # binding_from_record takes the id from PLAN.json, never from verdict.episode_id (the manifest's own id)
        sealed, ep = self.e4()
        pp = os.path.join(os.path.dirname(sealed['stage_dir']), 'PLAN.json')
        rec = self.record('DC-2v2', sealed, 'ep-whatever', self.steps('F03'))
        b = cr.binding_from_record('DC-2v2', rec, pp)
        self.assertEqual(b['episode_id'], ep)
        self.assertEqual(b['plan_sha256'], sm.sha256_file(pp))
        other, _ = self.e4(plan_mutate=lambda pl: pl['expected_episode'].update(episode_id='ep-planned-elsewhere'))
        c = cr.credit_record('DC-2v2', self.record('DC-2v2', other, ep, self.steps('F03')), os.path.join(self.root, 'store'))
        self.assertEqual(c['evaluation']['verdict'], 'FAIL', 'the stage holds another episode than the one planned')
        self.assertIsNone(cr.binding_from_record('DC-2v2', rec)['episode_id'], 'no plan: no planned episode')

    # finding 7: the two stricter-than-candidate shapes are OUT_OF_CONTRACT (INCONCLUSIVE), never credited, never FAIL
    def test_e3_f01_cleared_after_its_established_effect_is_out_of_contract(self):
        def m(man, j):
            b = fault(man, 1)
            late = shift(b['effect']['end'], 5)
            b['cleared_at'] = late
            j['F-POD-CRASH']['removed_at'] = late
            j['F-POD-CRASH']['recovery'] = 'RECOVERED'
            b['recovery_anchor'] = ''
            b.pop('recovery_mode')
            b.pop('recovery_confirmation')
            b['recovery']['start'] = late
            b['recovery']['duration_ns'] = cr.ns(b['recovery']['end']) - cr.ns(late)
        res = self.verdict(self.e3(m), IC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-RECOVERY-B', 'E3_F01_CLEARED_AFTER_ESTABLISHED_EFFECT')
        self.assertTrue(res['out_of_contract'])
        store = os.path.join(self.root, 'store')
        adopt(store)
        st = self.e3(m)[0]
        self.assertFalse(cr.credit(st, binding(IC2, st), store)['recovery_credited'])

    def test_e4_effect_start_after_the_post_cause_instant_is_out_of_contract(self):
        def m(man, j):
            a, b = fault(man, 0), fault(man, 1)
            early = shift(j['F-POD-CRASH']['applied_at'], 31)   # the cause is removed 31 s after the effect applied
            a['effect']['end'] = early
            a['effect']['duration_ns'] = cr.ns(early) - cr.ns(a['effect']['start'])
            a['cleared_at'] = early
            j['F-ERROR-RATE']['removed_at'] = early
            a['recovery']['start'] = early
            a['recovery']['end'] = shift(early, 40)
            a['recovery']['duration_ns'] = 40 * cr.SECOND
            # the member keeps its own clearance anchor: its clearance is later than cause removal + 20 s
            b['recovery_anchor'] = ''
            b.pop('recovery_mode')
            b.pop('recovery_confirmation')
            j['F-POD-CRASH']['recovery'] = 'RECOVERED'
            b['recovery']['start'] = b['cleared_at']
            b['recovery']['duration_ns'] = cr.ns(b['recovery']['end']) - cr.ns(b['cleared_at'])
        res = self.verdict(self.e4(m), DC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-RECOVERY-B', 'E4_EFFECT_START_AFTER_POST_CAUSE_INSTANT')
        self.assertTrue(res['out_of_contract'])

    # finding 9: strict timestamps
    def test_strict_timestamp_ranges(self):
        for bad in ('2026-02-30T00:00:00Z', '2026-09-01T24:00:00Z', '2026-09-01T12:60:00Z', '2026-09-01T12:00:60Z',
                    '2026-09-01T12:00:00+24:00', '2026-09-01T12:00:00+05:60', '2026-00-01T00:00:00Z', '2026-09-00T00:00:00Z',
                    '0000-01-01T00:00:00Z', '2026-09-01t12:00:00Z', '2026-09-01T12:00:00.1234567890Z'):
            self.assertIsNone(cr.ns(bad), bad)
        self.assertIsNotNone(cr.ns('2024-02-29T23:59:59.999999999+14:00'))
        res = self.verdict(self.e4(lambda man, j: fault(man, 1)['recovery'].update(end='2026-09-01T12:09:61Z')), DC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-TIMESTAMPS', 'recovery.end')
        res = self.verdict(self.e4(lambda man, j: j['F-ERROR-RATE'].update(removed_at='2026-13-01T00:00:00Z')), DC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-TIMESTAMPS', 'removed_at')
        res = self.verdict(self.e4(lambda man, j: j['F-ERROR-RATE'].update(removed_at=12345)), DC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-TIMESTAMPS')

    # findings 8 / 10: adoption path, seal binding, remediation pairing, distinct IC-2v2 services, no writer
    def test_symlinked_approved_dir_and_seal_binding(self):
        store = os.path.join(self.root, 'store')
        adopt(os.path.join(self.root, 'other'))
        os.makedirs(store)
        os.symlink(os.path.join(self.root, 'other', 'approved'), os.path.join(store, 'approved'))
        st = cr.adoption_status(store)
        self.assertFalse(st['adopted'])
        self.assertIn('symlinks are refused', ' '.join(st['problems']))
        store2 = os.path.join(self.root, 'store2')
        for over in ({'seal_module_sha256': 'c' * 64}, {'contract_revision': 'r0'},
                     {'contract_sha256': '8566e165daa7d39a2fc00941f65677d913700f9be7248f24a3d96524d12934d9'}):
            if os.path.lexists(os.path.join(store2, cr.ADOPTION_RELPATH)):
                os.remove(os.path.join(store2, cr.ADOPTION_RELPATH))
            adopt(store2, **over)
            self.assertFalse(cr.adoption_status(store2)['adopted'], over)

    def test_remediation_is_paired_by_fault_id(self):
        def rem(order):
            return {'faults': [{'fault_id': f, 'decision': {'target': t}} for f, t in order]}
        ok = self.verdict(self.e4(lambda man, j: man.update(remediation=rem([('F-POD-CRASH', 'svc-004'), ('F-ERROR-RATE', 'svc-001')]))), DC2)
        self.assertVerdict(ok, 'PASS')
        bad = self.verdict(self.e4(lambda man, j: man.update(remediation=rem([('F-POD-CRASH', 'svc-001'), ('F-ERROR-RATE', 'svc-004')]))), DC2)
        self.assertVerdict(bad, 'FAIL', 'CR-MEMBERS', 'remediation record targets')
        foreign = self.verdict(self.e4(lambda man, j: man.update(remediation=rem([('F-NET-PARTITION', 'svc-001')]))), DC2)
        self.assertVerdict(foreign, 'FAIL', 'CR-MEMBERS', 'not a member')

    def test_ic2v2_needs_two_distinct_services(self):
        self.assertVerdict(self.verdict(self.e3(), IC2, svc_a='svc-004', svc_b='svc-004'), 'FAIL', 'CR-BINDING', 'distinct services')
        # a causal chain may sit on one service (QW-1v2: F07 > F01 on svc-009)
        res = self.verdict(self.stage('e4v11_pos', {'F-ERROR-RATE': 'F-KAFKA-CONSUMER-SLOWDOWN'},
                                      refs=dict(REFS, **{'F-POD-CRASH': 'target/svc-009/b'})), QW1, svc_a='svc-009', svc_b='svc-009')
        self.assertVerdict(res, 'PASS')

    def test_no_code_path_writes_the_adoption_record(self):
        import ast
        repo = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..'))
        name = os.path.basename(cr.ADOPTION_RELPATH)
        refs = []
        for root, dirs, files in os.walk(os.path.join(repo, 'ops')):
            dirs[:] = [d for d in dirs if d not in ('.git', '__pycache__')]
            for n in files:
                if n.endswith('.py') and not n.startswith('test_'):
                    p = os.path.join(root, n)
                    with open(p, encoding='utf-8', errors='replace') as f:
                        src = f.read()
                    if name in src or 'ADOPTION_RELPATH' in src:
                        refs.append(os.path.relpath(p, repo))
        self.assertEqual(refs, ['ops/factory/v2/evaluator/compound_recovery.py'], 'only the evaluator names the adoption record')
        with open(cr.__file__) as f:
            tree = ast.parse(f.read())
        for node in ast.walk(tree):
            if isinstance(node, ast.Call):
                fn = node.func
                fname = fn.attr if isinstance(fn, ast.Attribute) else getattr(fn, 'id', None)
                self.assertNotIn(fname, ('write', 'write_once', 'dump', 'makedirs', 'rename', 'replace', 'symlink', 'link',
                                         'mkdir', 'remove', 'unlink', 'chmod'), ast.dump(node)[:120])
                if fname == 'open':
                    modes = [a.value for a in node.args[1:2] if isinstance(a, ast.Constant)] + \
                            [k.value.value for k in node.keywords if k.arg == 'mode' and isinstance(k.value, ast.Constant)]
                    self.assertEqual(modes, ['rb'], 'every open() in the evaluator is read-only binary')
                    self.assertFalse(isinstance(fn, ast.Attribute) and getattr(fn.value, 'id', None) == 'os', 'os.open in the evaluator')


class Review2(Base):
    """Independent review 2 (delta on r1) findings N1 and N3 (r2)."""
    record, steps, store_run = Wiring.record, Wiring.steps, Wiring.store_run

    @staticmethod
    def early_cause(man, j):
        """SYNTHETIC: the cause is removed 31 s after the effect applied, so the F01 member's own start is later than cause + 20 s."""
        a = fault(man, 0)
        early = shift(j['F-POD-CRASH']['applied_at'], 31)
        a['effect']['end'] = early
        a['effect']['duration_ns'] = cr.ns(early) - cr.ns(a['effect']['start'])
        a['cleared_at'] = early
        j['F-ERROR-RATE']['removed_at'] = early
        a['recovery']['start'] = early
        a['recovery']['end'] = shift(early, 40)
        a['recovery']['duration_ns'] = 40 * cr.SECOND

    def kept_effect_end(self, man, j, reviewer_case):
        """The F01 member keeps anchor EFFECT_END (its recovery starts at its effect end, later than cause + 20 s)."""
        self.early_cause(man, j)
        b = fault(man, 1)
        b['recovery_anchor'] = 'EFFECT_END'          # recovery_mode CONTROLLER_RECONCILE kept
        b.pop('recovery_confirmation')
        j['F-POD-CRASH']['recovery'] = 'RECOVERED'
        if reviewer_case:
            # review 2 N1: clearance after the effect end and an effect that only ended TARGET_CLEARED
            b['effect']['stop_reason'] = 'TARGET_CLEARED'
            b['effect']['criterion'] = 'OBSERVED'
            b['effect']['samples'], b['effect']['consecutive'] = 0, 0
        else:
            # legitimate: the controller cleared the crash inside the established effect phase
            c = shift(b['effect']['end'], -5)
            b['cleared_at'] = c
            j['F-POD-CRASH']['removed_at'] = c
        b['recovery']['start'] = b['effect']['end']
        b['recovery']['duration_ns'] = cr.ns(b['recovery']['end']) - cr.ns(b['recovery']['start'])

    def test_n1_kept_effect_end_with_contradicted_preconditions_fails(self):
        res = self.verdict(self.e4(lambda man, j: self.kept_effect_end(man, j, True)), DC2)
        self.assertVerdict(res, 'FAIL', 'CR-RECOVERY-B', 'needs an established effect')
        self.assertIn('not cleared by its controller during its effect phase',
                      {c['id']: c for c in res['checks']}['CR-RECOVERY-B']['detail'])

    def test_n1_kept_effect_end_with_its_preconditions_stays_out_of_contract(self):
        res = self.verdict(self.e4(lambda man, j: self.kept_effect_end(man, j, False)), DC2)
        self.assertVerdict(res, 'INCONCLUSIVE', 'CR-RECOVERY-B', 'E4_EFFECT_START_AFTER_POST_CAUSE_INSTANT')
        self.assertTrue(res['out_of_contract'])
        store = os.path.join(self.root, 'store')
        adopt(store)
        st = self.e4(lambda man, j: self.kept_effect_end(man, j, False))[0]
        self.assertFalse(cr.credit(st, binding(DC2, st), store)['recovery_credited'], 'OUT_OF_CONTRACT is never credited')

    def test_n1_kept_effect_end_short_effect_fails(self):
        def m(man, j):
            self.kept_effect_end(man, j, False)
            e = fault(man, 1)['effect']
            e['duration_ns'] = 59 * cr.SECOND
            e['end'] = shift(e['start'], 59)
            fault(man, 1)['cleared_at'] = j['F-POD-CRASH']['removed_at'] = shift(e['end'], -5)
            r = fault(man, 1)['recovery']
            r['start'] = e['end']
            r['duration_ns'] = cr.ns(r['end']) - cr.ns(r['start'])
        self.assertVerdict(self.verdict(self.e4(m), DC2), 'FAIL', 'CR-RECOVERY-B', 'minimum effect evidence')

    def test_n3_seal_writes_the_stage_summary_exclusively(self):
        """The planned-episode binding trusts STAGE-SUMMARY.json because arena_episode.seal() creates it with mode 'x':
        a pre-existing summary (one the run could have planted) is never overwritten and nothing is sealed."""
        from unittest import mock
        from v2 import arena_episode as ae
        for planted in (True, False):
            d = os.path.join(self.root, 'seal-%s' % planted, 'state')
            os.makedirs(d)
            with open(os.path.join(d, 'GUARD-RESULT.json'), 'w') as f:
                f.write('{}')
            if planted:
                with open(os.path.join(d, 'STAGE-SUMMARY.json'), 'w') as f:
                    json.dump({'plan_sha256': 'f' * 64}, f)
            be = ae.GuardedArenaBackend.__new__(ae.GuardedArenaBackend)
            be.proc = mock.Mock(poll=mock.Mock(return_value=0))
            be.state_dir, be.plan_sha256, be.boundary, be.events = d, 'a' * 64, {}, []
            be.stage = {'summary': {}, 'facts': {}}
            be._descendants = lambda: []
            if planted:
                with self.assertRaises(FileExistsError):
                    be.seal({})
                self.assertEqual(common.read_json(os.path.join(d, 'STAGE-SUMMARY.json'))['plan_sha256'], 'f' * 64)
                self.assertFalse(os.path.exists(os.path.join(d, sm.MANIFEST)), 'nothing is sealed over a planted summary')
            else:
                out = be.seal({})
                self.assertEqual(out['status'], 'OK', out)
                self.assertEqual(common.read_json(os.path.join(d, 'STAGE-SUMMARY.json'))['plan_sha256'], 'a' * 64)
                self.assertIn('STAGE-SUMMARY.json', sm.parse_manifest(open(os.path.join(d, sm.MANIFEST), 'rb').read()))


class FixtureProvenance(unittest.TestCase):
    def test_fixture_bytes_are_the_recorded_harness_output(self):
        prov = common.read_json(os.path.join(FX, 'PROVENANCE.json'))
        self.assertEqual(prov['generator']['source_revision'], 'dd843a6a63bba2dec26fe3a87ca237f022736644')
        for rel, sha in prov['files'].items():
            self.assertEqual(sm.sha256_file(os.path.join(FX, rel)), sha, rel)
        listed = set(prov['files'])
        on_disk = {os.path.relpath(p, FX) for p in glob.glob(os.path.join(FX, '*', 'run', '**', '*.json'), recursive=True)}
        self.assertEqual(listed, on_disk)


if __name__ == '__main__':
    unittest.main()
