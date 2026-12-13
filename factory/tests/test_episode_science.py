"""Tests for tools/episode_science.py (Q1 episode validity, Q2 scientific use). Synthetic inputs only, labelled SYNTHETIC; plus a
read-only real-store smoke over one sealed episode when the lab store and a provider snapshot are present.

  python3 -I -B factory/tests/test_episode_science.py
"""
import copy
import glob
import hashlib
import json
import os
import shutil
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from factory import common  # noqa: E402
from factory.tools import episode_science as es  # noqa: E402
sys.path.append(os.path.join(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))), 'tools', 'check'))
from lab_data import lab  # noqa: E402  (what needs unpublished data skips, and pytest deselects it, where the data is absent)

H = 'a' * 64
EID = 'ep-' + '0' * 20
START = '2026-12-01T10:00:00Z'
SEED = 4242


def lifecycle():
    """SYNTHETIC lifecycle EPISODE.json with every Q1 field positive."""
    return {'fixture': 'SYNTHETIC', 'seed': SEED, 'execution_mode': 'FACTORY', 'spec_sha256': H,
            'steps': [{'family': 'F05', 'step_id': 'a'}],
            'admission_gate': {'status': 'ADMISSIBLE'}, 'cleanup': {'status': 'CLEAN'},
            'environment': {'cluster_uid': 'synthetic-cluster'},
            'evidence': {'sealed': {'status': 'OK'}},
            'episode_result': {'result': 'VALID_EPISODE', 'fault_manifestation': 'OBSERVED'},
            'verdict': {'episode_id': EID, 'execution_validity': 'VALID', 'baseline': 'MEASURED',
                        'barrier_states': ['WAITING', 'READY', 'EXEC_ATTEMPTED'], 'injection': 'INJECTED',
                        'fault_manifestation': 'OBSERVED', 'fault_removed': True, 'recovery': 'RECOVERED', 'missing': []}}


def provider(lc_rel='factory/R/campaign/episodes/f05/a1/lifecycle/EPISODE.json'):
    """SYNTHETIC dataset-provider record with every criterion PASS and QUALIFIED (unreachable in the lab today)."""
    ids = ('provenance', 'healthy_reference_validity', 'fault_application', 'observable_manifestation', 'causal_attribution',
           'recovery', 'telemetry_completeness', 'gate_a_departure', 'statistical_uncertainty', 'split_independence',
           'unseen_world_evaluation', 'reproducibility', 'governance')
    return {'fixture': 'SYNTHETIC', 'lifecycle': lc_rel,
            'identity': {'episode_id': EID, 'world_bundle_sha256': H, 'release': {'release_id': 'SYNTHETIC-REL', 'revision': 'f' * 40},
                         'seals': {'truth_seal': 'sha256:' + H}},
            'labels': {'scenario': 'F05'},
            'verification': {'seal_ok': True, 'archive_present': True, 'archive_ok': True, 'archive_entries_ok': True,
                             'telemetry_sealed': ['run/telemetry/episodes/x.json']},
            'quality': {'telemetry_quality': 'CLEAN'},
            'features': {'windows': {'healthy': [0, 1], 'fault': [1, 2], 'recovery': [2, 3]}},
            'admission': {'structural': 'ADMITTED', 'reasons': []},
            'qualify': {'verdict': 'QUALIFIED', 'missing_requirements': [], 'criteria': [{'id': i, 'status': 'PASS'} for i in ids]},
            'training_eligibility': 'ELIGIBLE', 'partition': 'train'}


def post_seal():
    return {'blinding': 'BLIND_CANDIDATE', 'evaluation_mode': 'PROSPECTIVE', 'data_state': 'LIVE', 'side_channel': 'ABSENT',
            'leakage': 'PASS'}


def registration():
    return {'schema': es.REG_SCHEMA, 'registration_id': 'SYNTHETIC-REG-1', 'scenario': 'F05', 'seed_range': [4000, 5000],
            'randomization_commitment': 'b' * 64, 'preregistration_sha256': 'c' * 64,
            'preregistration_sealed_at': '2026-11-30T09:00:00Z',
            'witness': {'kind': 'PUSHED_TAG', 'ref': 'synthetic-tag', 'at': '2026-11-30T09:05:00.123456789Z'},
            'adoption': {'decided_by': 'synthetic-operator', 'decided_at': '2026-11-30T10:00:00Z'}}


def reg_check(regs=None, scenario='F05', seed=SEED, start=START):
    return es.registration_check([('reg.json', r) for r in (regs if regs is not None else [registration()])], scenario, seed, start)


def evaluate(lc=None, pr=None, ps='default', reg=None):
    lc = lc or lifecycle()
    r1 = es.q1(lc, pr if pr is not None else provider())
    r2 = es.q2(r1, pr if pr is not None else provider(), post_seal() if ps == 'default' else ps, reg or reg_check())
    return r1, r2


def crit(res, cid):
    return next(c for c in res['criteria'] if c['id'] == cid)


class TestSyntheticAdmit(unittest.TestCase):
    def test_fully_satisfied_synthetic_fixture_is_valid_and_admit(self):
        r1, r2 = evaluate()
        self.assertEqual(r1['verdict'], 'VALID', r1['reasons'])
        self.assertEqual(r2['verdict'], 'ADMIT', r2['reasons'])
        self.assertTrue(all(c['status'] == 'PASS' for c in r1['criteria'] + r2['criteria']))

    def test_admit_needs_every_q2_criterion(self):
        """Knock out each Q2 input in turn: every single knock-out refuses."""
        knock = {
            'side_channel': lambda pr, ps: ps.update(side_channel='PRESENT'),
            'causal': lambda pr, ps: crit(pr['qualify'], 'causal_attribution').update(status='INSUFFICIENT_EVIDENCE'),
            'structural': lambda pr, ps: pr['admission'].update(structural='INSUFFICIENT_EVIDENCE'),
            'leak': lambda pr, ps: ps.update(leakage='FAIL'),
            'gate_a': lambda pr, ps: crit(pr['qualify'], 'gate_a_departure').update(status='INSUFFICIENT_EVIDENCE'),
            'repro': lambda pr, ps: crit(pr['qualify'], 'reproducibility').update(status='INSUFFICIENT_EVIDENCE'),
            'prov': lambda pr, ps: crit(pr['qualify'], 'provenance').update(status='FAIL'),
            'split': lambda pr, ps: pr.update(partition=None),
            'blind': lambda pr, ps: ps.update(blinding='NON_BLIND'),
            'qualify': lambda pr, ps: pr['qualify'].update(verdict='INSUFFICIENT_EVIDENCE'),
            'eligible': lambda pr, ps: pr.update(training_eligibility='NOT_TRAINABLE'),
        }
        for name, f in knock.items():
            pr, ps = provider(), post_seal()
            f(pr, ps)
            _, r2 = evaluate(pr=pr, ps=ps)
            self.assertEqual(r2['verdict'], 'REFUSE', name)


class TestQ1NegativeControls(unittest.TestCase):
    def test_effect_not_observed_is_invalid(self):
        lc = lifecycle()
        lc['episode_result']['fault_manifestation'] = 'NOT_OBSERVED'
        r1, r2 = evaluate(lc=lc)
        self.assertEqual(r1['verdict'], 'INVALID')
        self.assertIn('FAULT_EFFECT_NOT_OBSERVED', r1['reasons'])
        self.assertEqual(r2['verdict'], 'REFUSE')
        self.assertIn('Q1_INVALID', r2['reasons'])

    def test_effect_unknown_is_never_valid(self):
        lc = lifecycle()
        lc['episode_result']['fault_manifestation'] = 'UNKNOWN'
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INDETERMINATE')

    def test_missing_telemetry_is_indeterminate_not_valid(self):
        for tq in ('MISSING', 'UNCERTAIN', None, 'BROKEN_CRITICAL'):
            pr = provider()
            pr['quality']['telemetry_quality'] = tq
            r1, r2 = evaluate(pr=pr)
            self.assertEqual(r1['verdict'], 'INDETERMINATE', tq)
            self.assertEqual(r2['verdict'], 'REFUSE')
        lc = lifecycle()
        lc['verdict']['missing'] = ['telemetry/episodes']
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INDETERMINATE')

    def test_cleanup_unknown_is_not_valid(self):
        lc = lifecycle()
        lc['cleanup']['status'] = 'CLEANUP_UNKNOWN'
        r1, _ = evaluate(lc=lc)
        self.assertEqual(r1['verdict'], 'INDETERMINATE')
        self.assertIn('CLEANUP_UNKNOWN', r1['reasons'])
        lc['cleanup'] = {}
        self.assertNotEqual(evaluate(lc=lc)[0]['verdict'], 'VALID')

    def test_cleanup_failed_or_seal_mismatch_is_invalid(self):
        lc = lifecycle()
        lc['cleanup']['status'] = 'FAILED_CLEANUP'
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INVALID')
        pr = provider()
        pr['verification']['seal_ok'] = False
        r1, _ = evaluate(pr=pr)
        self.assertEqual(r1['verdict'], 'INVALID')
        self.assertIn('SEAL_MISMATCH', r1['reasons'])

    def test_factory_invalid_or_inconclusive_is_never_upgraded(self):
        lc = lifecycle()
        lc['episode_result']['result'] = 'INVALID_EPISODE'
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INVALID')
        lc['episode_result']['result'] = 'INCONCLUSIVE_EPISODE'
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INDETERMINATE')

    def test_fault_not_injected_or_not_removed_is_invalid(self):
        lc = lifecycle()
        lc['verdict']['injection'] = 'NOT_INJECTED'
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INVALID')
        lc = lifecycle()
        lc['verdict']['fault_removed'] = False
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INVALID')

    def test_missing_windows_or_provider_record_is_indeterminate(self):
        pr = provider()
        pr['features']['windows']['recovery'] = None
        self.assertEqual(evaluate(pr=pr)[0]['verdict'], 'INDETERMINATE')
        r1 = es.q1(lifecycle(), None)
        self.assertEqual(r1['verdict'], 'INDETERMINATE')

    def test_baseline_unknown_uses_only_the_provider_rederivation(self):
        lc = lifecycle()
        lc['verdict']['baseline'] = 'UNKNOWN'
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INDETERMINATE')
        pr = provider()
        pr['readiness'] = {'checks': {'baseline_window': True}}
        self.assertEqual(evaluate(lc=lc, pr=pr)[0]['verdict'], 'VALID')
        pr['readiness']['checks']['baseline_window'] = False
        self.assertEqual(evaluate(lc=lc, pr=pr)[0]['verdict'], 'INDETERMINATE')

    def test_archive_absent_is_missing_not_a_seal_mismatch(self):
        pr = provider()
        pr['verification'].update(archive_present=False, archive_ok=False, archive_entries_ok=None)
        r1, _ = evaluate(pr=pr)
        self.assertEqual(r1['verdict'], 'INDETERMINATE')
        self.assertIn('ARCHIVE_ABSENT', r1['reasons'])
        self.assertNotIn('SEAL_MISMATCH', r1['reasons'])

    def test_fault_application_explicit_negative_vs_unconfirmed(self):
        pr = provider()
        pr['labels']['evaluator_outcome'] = {'faults': [{'actuation': 'REFUSED'}]}
        r1, _ = evaluate(pr=pr)
        self.assertIn('FAULT_NOT_APPLIED', r1['reasons'])
        pr = provider()
        crit(pr['qualify'], 'fault_application')['status'] = 'FAIL'      # provider FAIL with no actuation evidence at all
        r1, _ = evaluate(pr=pr)
        self.assertEqual(r1['verdict'], 'INDETERMINATE')
        self.assertIn('FAULT_APPLICATION_UNCONFIRMED', r1['reasons'])

    def test_not_recovered_is_a_classified_outcome(self):
        lc = lifecycle()
        lc['verdict']['recovery'] = 'NOT_RECOVERED'
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'VALID')
        lc['verdict']['recovery'] = 'UNKNOWN'
        self.assertEqual(evaluate(lc=lc)[0]['verdict'], 'INDETERMINATE')


class TestQ2NegativeControls(unittest.TestCase):
    def test_non_blind_retrospective_refuses(self):
        ps = dict(post_seal(), blinding='NON_BLIND', evaluation_mode='RETROSPECTIVE', data_state='REPLAY')
        r1, r2 = evaluate(ps=ps)
        self.assertEqual(r1['verdict'], 'VALID')
        self.assertEqual(r2['verdict'], 'REFUSE')
        self.assertIn('BLINDING_NON_BLIND_RETROSPECTIVE_DATA_STATE_REPLAY', r2['reasons'])
        _, r2 = evaluate(ps=dict(post_seal(), evaluation_mode='RETROSPECTIVE'))
        self.assertEqual(r2['verdict'], 'REFUSE')

    def test_no_post_seal_record_refuses(self):
        _, r2 = evaluate(ps=None)
        self.assertEqual(r2['verdict'], 'REFUSE')
        for r in ('BLINDING_UNRECORDED', 'LEAKAGE_UNVERIFIED', 'CAUSAL_TIMING_UNVERIFIED'):
            self.assertIn(r, r2['reasons'])

    def test_missing_healthy_control_refuses(self):
        pr = provider()
        crit(pr['qualify'], 'gate_a_departure')['status'] = 'INSUFFICIENT_EVIDENCE'
        _, r2 = evaluate(pr=pr)
        self.assertEqual(r2['verdict'], 'REFUSE')
        self.assertIn('HEALTHY_CONTROL_UNAVAILABLE', r2['reasons'])

    def test_leakage_hit_refuses(self):
        _, r2 = evaluate(ps=dict(post_seal(), leakage='FAIL'))
        self.assertEqual(r2['verdict'], 'REFUSE')
        self.assertIn('LEAKAGE_HIT', r2['reasons'])
        _, r2 = evaluate(ps=dict(post_seal(), leakage='CONFLICTING'))
        self.assertIn('LEAKAGE_CONFLICTING', r2['reasons'])

    def test_timing_side_channel_refuses(self):
        _, r2 = evaluate(ps=dict(post_seal(), side_channel='PRESENT'))
        self.assertIn('TIMING_SIDE_CHANNEL_PRESENT', r2['reasons'])

    def test_missing_prospective_registration_refuses(self):
        _, r2 = evaluate(reg=reg_check(regs=[]))
        self.assertEqual(r2['verdict'], 'REFUSE')
        self.assertIn('PROSPECTIVE_REGISTRATION_MISSING', r2['reasons'])
        self.assertIn('RANDOMIZATION_NOT_REGISTERED', r2['reasons'])

    def test_registration_after_launch_or_unadopted_refuses(self):
        late = dict(registration(), preregistration_sealed_at='2026-12-01T10:00:01Z')
        st, why, _ = reg_check(regs=[late])
        self.assertEqual(st, 'FAIL')
        self.assertIn('REGISTRATION_NOT_BEFORE_LAUNCH', why)
        for mut, code in ((lambda r: r.pop('adoption'), 'REGISTRATION_NOT_ADOPTED'),
                          (lambda r: r.update(witness={}), 'PREREGISTRATION_NOT_WITNESSED'),
                          (lambda r: r.update(seed_range=[1, 2]), 'SEED_NOT_IN_REGISTERED_RANGE'),
                          (lambda r: r.update(seed_range=['4000', '5000']), 'SEED_NOT_IN_REGISTERED_RANGE'),
                          (lambda r: r.update(seed_range=[None, 5000.5]), 'SEED_NOT_IN_REGISTERED_RANGE'),
                          (lambda r: r.update(seed_range=[True, 5000]), 'SEED_NOT_IN_REGISTERED_RANGE'),
                          (lambda r: r.update(randomization_commitment='x'), 'RANDOMIZATION_COMMITMENT_MISSING')):
            r = registration()
            mut(r)
            st, why, _ = reg_check(regs=[r])
            self.assertEqual(st, 'FAIL')
            self.assertIn(code, why)
        self.assertEqual(reg_check(start=None)[0], 'FAIL')                       # unknown launch instant is never "before"
        self.assertEqual(reg_check(scenario='F01')[0], 'MISSING')                 # another scenario's registration does not count

    def test_factory_not_qualified_refuses(self):
        pr = provider()
        pr['qualify']['verdict'] = 'INSUFFICIENT_EVIDENCE'
        pr['training_eligibility'] = 'NOT_TRAINABLE'
        _, r2 = evaluate(pr=pr)
        self.assertIn('QUALIFY_INSUFFICIENT_EVIDENCE', r2['reasons'])

    def test_invalid_q1_refuses_even_if_all_else_passes(self):
        lc = lifecycle()
        lc['cleanup']['status'] = 'CLEANUP_UNKNOWN'
        r1, r2 = evaluate(lc=lc)
        self.assertEqual(r2['verdict'], 'REFUSE')
        self.assertIn('Q1_INDETERMINATE', r2['reasons'])


class TestPostSealView(unittest.TestCase):
    def test_reads_the_evaluator_record_and_flags_conflicting_leakage(self):
        tmp = tempfile.mkdtemp()
        try:
            a, b = os.path.join(tmp, 'a.json'), os.path.join(tmp, 'b.json')
            for x in (a, b):
                with open(x, 'w') as f:
                    json.dump({}, f)
            old = {'episode_id': EID, 'schema': 'odys.decision-sequence-eval.v1', 'blinding': 'NON_BLIND'}
            cur = {'episode_id': EID, 'schema': 'odys.decision-sequence-eval.5s.v1', 'evaluator_version': 'decision_eval-1',
                   'blinding': 'NON_BLIND', 'evaluation_mode': 'RETROSPECTIVE', 'data_state': 'REPLAY',
                   'side_channel': {'status': 'PRESENT'}, 'leakage': {'status': 'PASS'}}
            v = es.post_seal_view({'seq': [(b, cur), (a, old)], 'leak': [(a, {'status': 'PASS'})]})
            self.assertEqual((v['evaluator_version'], v['side_channel'], v['leakage']), ('decision_eval-1', 'PRESENT', 'PASS'))
            v = es.post_seal_view({'seq': [(b, cur)], 'leak': [(a, {'status': 'FAIL'})]})
            self.assertEqual(v['leakage'], 'CONFLICTING')
            self.assertIsNone(es.post_seal_view(None))
        finally:
            shutil.rmtree(tmp)

    def test_reads_only_the_evaluator_s_record_names(self):
        tmp = tempfile.mkdtemp()
        try:
            os.makedirs(os.path.join(tmp, EID))
            with open(os.path.join(tmp, EID, 'DECISION-EVAL-SEQ-2.json'), 'w') as f:
                json.dump({'episode_id': EID, 'blinding': 'BLIND_CANDIDATE'}, f)
            self.assertEqual(es.post_seal_index([tmp]), {})
            self.assertEqual(es.POST_SEAL_NAMES, ('SEQUENCE-EVALUATION.json', 'POST-SEAL-LEAKAGE.v2.json'))
        finally:
            shutil.rmtree(tmp)


class TestEndToEndSynthetic(unittest.TestCase):
    def test_run_over_synthetic_store_and_snapshot(self):
        tmp = tempfile.mkdtemp()
        try:
            store, snap, ps_root, regd = (os.path.join(tmp, x) for x in ('store', 'snap', 'ps', 'reg'))
            ldir = os.path.join(store, 'factory', 'R', 'campaign', 'episodes', 'f05', 'a1', 'lifecycle')
            os.makedirs(ldir)
            with open(os.path.join(ldir, 'EPISODE.json'), 'w') as f:
                json.dump(lifecycle(), f)
            with open(os.path.join(ldir, 'EVENTS.jsonl'), 'w') as f:
                f.write(json.dumps({'kind': 'RUN_START', 'at': START}) + '\n')
            os.makedirs(os.path.join(snap, 'records'))
            raw = json.dumps(provider()).encode()
            with open(os.path.join(snap, 'records', EID + '.json'), 'wb') as f:
                f.write(raw)
            with open(os.path.join(snap, 'SHA256SUMS'), 'w') as f:
                f.write('%s  records/%s.json\n' % (hashlib.sha256(raw).hexdigest(), EID))
            with open(os.path.join(snap, 'MANIFEST.json'), 'w') as f:
                json.dump({'content_sha256': H}, f)
            os.makedirs(os.path.join(ps_root, EID, 'eval-seq'))
            with open(os.path.join(ps_root, EID, 'eval-seq', 'SEQUENCE-EVALUATION.json'), 'w') as f:
                json.dump({'episode_id': EID, 'evaluator_version': 'decision_eval-1', 'blinding': 'BLIND_CANDIDATE',
                           'evaluation_mode': 'PROSPECTIVE', 'data_state': 'LIVE', 'side_channel': {'status': 'ABSENT'},
                           'leakage': {'status': 'PASS'}}, f)
            recs, meta = es.run(store, snap, [ps_root], None)
            self.assertEqual([(r['q1']['verdict'], r['q2']['verdict']) for r in recs], [('VALID', 'REFUSE')])
            self.assertEqual(recs[0]['q2']['reasons'], ['RANDOMIZATION_NOT_REGISTERED', 'PROSPECTIVE_REGISTRATION_MISSING'])
            os.makedirs(regd)
            with open(os.path.join(regd, 'r.json'), 'w') as f:
                json.dump(registration(), f)
            recs, meta = es.run(store, snap, [ps_root], regd)
            self.assertEqual(recs[0]['q2']['verdict'], 'ADMIT')
            self.assertEqual(recs[0]['q2']['criteria'][-1]['value']['registration_id'], 'SYNTHETIC-REG-1')
            self.assertEqual(recs[0]['content_sha256'], common.stamp({k: v for k, v in recs[0].items() if k != 'content_sha256'})['content_sha256'])
            with open(os.path.join(snap, 'records', EID + '.json'), 'ab') as f:   # a tampered provider record is refused
                f.write(b' ')
            with self.assertRaises(SystemExit):
                es.run(store, snap, [ps_root], regd)
            out_in_store = os.path.join(store, 'out')
            with self.assertRaises(SystemExit):
                es.main(['--store', store, '--snapshot', snap, '--out', out_in_store])
        finally:
            shutil.rmtree(tmp)


SNAP = sorted(glob.glob(os.path.expanduser('~/odys-work/p2/c-eval/dataset-provider/snapshot-*')))
REAL = os.path.expanduser('~/factory-store/factory/20261117T191709Z/campaign/episodes/f01/a1/lifecycle/EPISODE.json')


@lab(bool(SNAP) and os.path.isfile(REAL))
class TestRealSealedEpisodeReadOnly(unittest.TestCase):
    def test_real_f01_not_observed_is_invalid_and_refused(self):
        store = os.path.expanduser('~/factory-store')
        prov, _ = es.load_snapshot(SNAP[-1])
        before = common.sha256_file(REAL)
        r = es.record(REAL, store, prov.get(os.path.relpath(REAL, store)), {}, [])
        self.assertEqual(common.sha256_file(REAL), before)
        self.assertEqual(r['q1']['verdict'], 'INVALID')
        self.assertIn('FAULT_EFFECT_NOT_OBSERVED', r['q1']['reasons'])
        self.assertEqual(r['q2']['verdict'], 'REFUSE')


if __name__ == '__main__':
    unittest.main(verbosity=1)
