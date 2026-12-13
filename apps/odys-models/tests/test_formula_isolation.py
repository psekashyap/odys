"""Formula streams (M5) stay SHADOW: no M5 score can move a decision (stdlib + the shared contracts; no private artifact
needed).

Whatever gate result the runner holds for an M5 stream (the pinned golden parity record, an unpinned golden-style PASS, the
computational evidence class, a refusal), the record it produces is one of: NOT_SCOREABLE; SCORED under the pinned golden
parity record (parity.m5_golden_record), with no threshold, verdict NO_THRESHOLD, from a stream the Brain never fuses
(contracts FUSED_STREAMS), so it is cited for nothing; or SCORED under an experimental evidence class that the single
admission gate (contracts/odys_contracts.py score_admission, mirrored by Mission Control odysrec) refuses as decision
evidence. M1-M4 are not affected.

  python3 -I -B apps/odys-models/tests/test_formula_isolation.py
"""
import copy
import json
import os
import sys
import types
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from odys_models import common, parity, runner  # noqa: E402

EXAMPLES = os.path.join(common.REPO, 'contracts', 'examples')
VIEW_SHA = 'a' * 64
EPISODE = 'ep-isolation-test'
TO = '2026-11-14T10:02:00Z'


def example(name):
    with open(os.path.join(EXAMPLES, name)) as fh:
        return json.load(fh)


def feature_record():
    fr = example('features.json')
    fr['source'].update(sha256=VIEW_SHA, episode_ref=EPISODE, observed_through=TO)
    fr['subject'] = {'kind': 'SERVICE', 'id': 'svc-a'}
    return fr


def spec(stream_id, kind, thr):
    return types.SimpleNamespace(stream_id=stream_id, candidate_name='TEST-' + stream_id, kind=kind,
                                 direction='HIGHER_IS_MORE_ANOMALOUS', threshold=thr)


def context(sid):
    art = example('score.scored-synthetic.json')['artifact']
    bundle = types.SimpleNamespace(artifact=copy.deepcopy(art), packages={},
                                   scorer=types.SimpleNamespace(contribution_method='FORMULA_TERMS'))
    return types.SimpleNamespace(bundles={sid: bundle}, parity={})


GATES = {
    'the pinned golden parity record': (True, None, parity.M5_GOLDEN_PASS_PREFIX + 'PASS n=10 max_abs_diff=0.0 tol=abs 1e-12'),
    'a golden-style PASS': (True, None, 'PASS n=10 max_abs_diff=0.0 tol=abs 1e-12'),
    'the computational evidence class': (True, None, parity.M5_SC_PASS_PREFIX + ' test)'),
    'an unverified gate': (False, 'GOLDEN_VECTOR_PARITY_UNVERIFIED', 'no record'),
    'any other passing gate': (True, None, 'anything'),
}


class Isolation(unittest.TestCase):
    def record(self, sid, kind, gate, thr):
        ctx = context(sid)
        ctx.parity[sid] = gate
        fr = feature_record()
        out = runner.score_record(ctx, spec(sid, kind, thr), fr, 7, 'REPLAY', 'SCORED', 0.5, None,
                                  [('http_latency_mean_s', 0.5)], TO, 1.0, TO)
        self.assertEqual(common.check(out), [], out)
        return out

    def admission(self, rec):
        return common.contracts().score_admission(rec, VIEW_SHA, EPISODE, 'REPLAY', TO)

    def test_no_m5_score_can_move_a_decision(self):
        none = {'defined': False, 'value': None, 'source': 'none fitted (M5 streams have no threshold)'}
        for sid in sorted(parity.M5_SC_STREAMS):
            self.assertNotIn(sid, common.contracts().FUSED_STREAMS)
            for name, gate in GATES.items():
                with self.subTest(sid, gate=name):
                    rec = self.record(sid, 'FITTED_FORMULA', gate, none)
                    if rec['status'] == 'SCORED' and 'parity_evidence' in rec:
                        self.assertEqual(rec['parity_evidence']['class'], parity.M5_SC_CLASS)
                        self.assertEqual(self.admission(rec)[0], 'EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE')
                    elif rec['status'] == 'SCORED':
                        self.assertEqual(name, 'the pinned golden parity record')
                        self.assertEqual((rec['mode'], rec['verdict'], rec['threshold']['defined']), ('SHADOW', 'NO_THRESHOLD', False))
                    else:
                        self.assertEqual((rec['score'], rec['not_scoreable']['reason']), (None, 'GOLDEN_VECTOR_PARITY_UNVERIFIED'))
                        self.assertNotIn('parity_evidence', rec)
                        self.assertIn('requires the pinned golden parity record', rec['not_scoreable']['detail'])

    def test_an_unpinned_golden_pass_never_makes_an_m5_score(self):
        none = {'defined': False, 'value': None, 'source': 'none'}
        for name in ('a golden-style PASS', 'any other passing gate'):
            with self.subTest(name):
                rec = self.record('M5-D01', 'FITTED_FORMULA', GATES[name], none)
                self.assertEqual(rec['status'], 'NOT_SCOREABLE')

    def test_the_pinned_golden_record_scores_in_shadow_without_a_verdict(self):
        none = {'defined': False, 'value': None, 'source': 'none'}
        rec = self.record('M5-D01', 'FITTED_FORMULA', GATES['the pinned golden parity record'], none)
        self.assertEqual((rec['status'], rec['score'], rec['verdict'], rec['mode']), ('SCORED', 0.5, 'NO_THRESHOLD', 'SHADOW'))
        self.assertNotIn('parity_evidence', rec)
        thr = {'defined': True, 'value': 0.4, 'source': 'test'}
        self.assertEqual(self.record('M5-D01', 'FITTED_FORMULA', GATES['the pinned golden parity record'], thr)['status'], 'NOT_SCOREABLE',
                         'a stream with a threshold could carry a verdict: it never scores under this record')

    def test_the_computational_class_scores_and_is_isolated(self):
        none = {'defined': False, 'value': None, 'source': 'none'}
        rec = self.record('M5-D02', 'FITTED_FORMULA', GATES['the computational evidence class'], none)
        self.assertEqual((rec['status'], rec['score'], rec['verdict']), ('SCORED', 0.5, 'NO_THRESHOLD'))
        self.assertEqual(self.admission(rec)[0], 'EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE')

    def test_other_streams_score_under_golden_parity_and_are_not_isolated(self):
        rec = self.record('M1', 'RULES', GATES['a golden-style PASS'], {'defined': True, 'value': 0.4, 'source': 'thresholds.json'})
        self.assertEqual((rec['status'], rec['verdict']), ('SCORED', 'ANOMALOUS'))
        self.assertNotIn('parity_evidence', rec)
        self.assertNotEqual(self.admission(rec)[0], 'EXPERIMENTAL_SHADOW_NOT_DECISION_EVIDENCE')


if __name__ == '__main__':
    unittest.main()
