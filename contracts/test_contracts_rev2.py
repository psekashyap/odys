"""Revision-2 contract tests: score binding and admission (adversarial), decision sequences, compatibility.

    python3 -I -m unittest discover -s contracts -p 'test_*.py'
"""
import copy
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import odys_contracts as oc  # noqa: E402

EX = os.path.join(HERE, 'examples')
VIEW = 'a' * 64
EP = 'ep-test'
WIN = {'start': '2026-11-13T06:56:53Z', 'end': '2026-11-13T07:08:53Z'}


def load(name):
    with open(os.path.join(EX, name)) as fh:
        return json.load(fh)


def bound(rec=None, **kw):
    r = copy.deepcopy(rec or load('score.scored-synthetic.json'))
    b = {'brainview_sha256': VIEW, 'episode_ref': EP, 'subject': {'kind': 'SERVICE', 'id': 'svc-001'},
         'window': {'from': '2026-11-13T07:01:53Z', 'to': '2026-11-13T07:02:08Z'},
         'observed_through': '2026-11-13T07:02:08Z'}
    b.update(kw.pop('binding', {}))
    r['binding'] = b
    r.update(kw)
    return oc.seal(r)


def admit(rec, cutoff='2026-11-13T07:02:53Z', data_state='SYNTHETIC', **kw):
    return oc.score_admission(rec, VIEW, EP, data_state, cutoff, **kw)[0]


class ScoreAdmission(unittest.TestCase):
    def test_bound_score_is_valid_and_admitted(self):
        r = bound()
        self.assertEqual(oc.problems(r), [])
        self.assertIsNone(admit(r))

    def test_unbound_score_is_valid_but_never_admitted(self):
        r = load('score.scored-synthetic.json')
        self.assertEqual(oc.problems(r), [])          # revision-1 records stay valid
        self.assertEqual(admit(r), 'UNBOUND')

    def test_future_window_is_refused(self):
        r = bound(binding={'window': {'from': '2026-11-13T07:02:53Z', 'to': '2026-11-13T07:03:08Z'},
                           'observed_through': '2026-11-13T07:03:08Z'})
        self.assertEqual(admit(r, cutoff='2026-11-13T07:02:53Z'), 'FUTURE_DATA')
        self.assertIsNone(admit(r, cutoff='2026-11-13T07:03:08Z'))

    def test_future_rolling_history_is_refused(self):
        # a window that ends before the cutoff but whose inputs were observed later cannot be constructed validly
        r = bound(binding={'observed_through': '2026-11-13T07:03:53Z'})
        self.assertIn('binding.observed_through is after binding.window.to', oc.problems(r)[0])
        self.assertEqual(admit(r), 'SCHEMA_OR_RULES_INVALID')

    def test_cross_service_is_refused(self):
        r = bound()
        self.assertEqual(admit(r, subject={'kind': 'SERVICE', 'id': 'svc-002'}), 'SUBJECT_MISMATCH')
        self.assertIsNone(admit(r, subject={'kind': 'SERVICE', 'id': 'svc-001'}))

    def test_wrong_view_hash_is_refused(self):
        self.assertEqual(admit(bound(binding={'brainview_sha256': 'b' * 64})), 'VIEW_MISMATCH')

    def test_wrong_episode_is_refused(self):
        self.assertEqual(admit(bound(binding={'episode_ref': 'ep-other'})), 'EPISODE_MISMATCH')

    def test_tampered_seal_is_refused(self):
        r = bound()
        r['score'] = r['score'] + 1.0
        self.assertEqual(admit(r), 'SEAL_INVALID')
        r = bound()
        r['binding']['subject']['id'] = 'svc-002'      # rebinding after sealing
        self.assertEqual(admit(r), 'SEAL_INVALID')

    def test_synthetic_never_enters_replay_and_replay_never_enters_live(self):
        self.assertEqual(admit(bound(), data_state='REPLAY'), 'DATA_STATE_INCOMPATIBLE')
        self.assertEqual(admit(bound(data_state='REPLAY'), data_state='LIVE'), 'DATA_STATE_INCOMPATIBLE')
        self.assertIsNone(admit(bound(data_state='REPLAY'), data_state='REPLAY'))

    def test_window_outside_view_is_refused(self):
        r = bound(binding={'window': {'from': '2026-11-13T06:56:38Z', 'to': '2026-11-13T06:56:53Z'},
                           'observed_through': '2026-11-13T06:56:53Z'})
        self.assertEqual(admit(r, view_window=WIN), 'WINDOW_OUTSIDE_VIEW')

    def test_stale_score_is_refused_when_max_age_given(self):
        self.assertEqual(admit(bound(), cutoff='2026-11-13T07:06:53Z', max_age_s=60), 'STALE')
        self.assertIsNone(admit(bound(), cutoff='2026-11-13T07:06:53Z'))

    def test_missing_inputs_and_garbage_are_refused(self):
        r = bound()
        del r['binding']['observed_through']
        self.assertEqual(admit(r), 'SCHEMA_OR_RULES_INVALID')
        self.assertEqual(admit({'schema': 'odys.model.score.v1'}), 'SCHEMA_OR_RULES_INVALID')
        self.assertEqual(admit(None), 'SCHEMA_OR_RULES_INVALID')

    def test_unverified_artifact_is_refused(self):
        r = bound()
        r = copy.deepcopy(r)
        r['artifact']['hash_verified'] = False
        r = oc.seal(r)
        self.assertIn(admit(r), ('SCHEMA_OR_RULES_INVALID', 'ARTIFACT_UNVERIFIED'))

    def test_select_scores_picks_latest_per_stream_and_subject_and_reports_rejections(self):
        early = bound(score_id='s-early')
        late = bound(score_id='s-late', binding={'window': {'from': '2026-11-13T07:02:08Z', 'to': '2026-11-13T07:02:23Z'},
                                                 'observed_through': '2026-11-13T07:02:23Z'})
        future = bound(score_id='s-future', binding={'window': {'from': '2026-11-13T07:02:53Z', 'to': '2026-11-13T07:03:08Z'},
                                                     'observed_through': '2026-11-13T07:03:08Z'})
        other = bound(score_id='s-other', binding={'subject': {'kind': 'SERVICE', 'id': 'svc-002'}})
        latest, rejected = oc.select_scores([early, late, future, other, future], VIEW, EP, 'SYNTHETIC',
                                            '2026-11-13T07:02:53Z')
        sid = early['stream']['stream_id']
        self.assertEqual(latest[(sid, 'SERVICE', 'svc-001')]['score_id'], 's-late')
        self.assertEqual(latest[(sid, 'SERVICE', 'svc-002')]['score_id'], 's-other')
        self.assertEqual([x['reason'] for x in rejected], ['FUTURE_DATA'])

    def test_refusals_keyed_by_content_and_future_can_be_counted(self):
        good = bound(score_id='s-good')
        tampered = copy.deepcopy(good)
        tampered['score'] = tampered['score'] + 5           # still claims good's seal
        future = bound(score_id='s-future', binding={'window': {'from': '2026-11-13T07:02:53Z', 'to': '2026-11-13T07:03:08Z'},
                                                     'observed_through': '2026-11-13T07:03:08Z'})
        counts = {}
        latest, rejected = oc.select_scores([good, tampered, future], VIEW, EP, 'SYNTHETIC', '2026-11-13T07:02:53Z',
                                            list_future=False, counts=counts)
        self.assertEqual(len(latest), 1)
        self.assertEqual([x['reason'] for x in rejected], ['SEAL_INVALID'])
        self.assertNotEqual(rejected[0]['score_sha256'], good['seal']['content_sha256'])
        self.assertEqual(counts, {'SEAL_INVALID': 1, 'FUTURE_DATA': 1})


def features_with(**source):
    r = copy.deepcopy(load('features.json'))
    r['source'].update(source)
    return oc.seal(r)


class FeatureRev2(unittest.TestCase):
    def test_observed_through_cannot_postdate_the_window(self):
        r = load('features.json')
        self.assertEqual(oc.problems(features_with(observed_through=r['window']['to'])), [])
        p = oc.problems(features_with(observed_through='2098-12-30T20:56:53Z'))
        self.assertTrue(any('observed_through' in x for x in p), p)

    def test_subject_is_optional_and_typed(self):
        r = copy.deepcopy(load('features.json'))
        r['subject'] = {'kind': 'SERVICE', 'id': 'svc-001'}
        self.assertEqual(oc.problems(oc.seal(r)), [])
        r['subject'] = {'kind': 'POD', 'id': 'svc-001-abc'}
        self.assertNotEqual(oc.problems(oc.seal(r)), [])


def seq_decision(base, index, prev, cutoff, final=False, final_reason=None, leading_before=None,
                 outcome_before=None, action_before=None, reasons=None):
    d = copy.deepcopy(base)
    inc = d['incident']['incident_id']
    sel = None
    for a in d['candidate_actions']:
        a['idempotency_key'] = oc.action_key(inc, a['kind'], a['target'])
        if a['status'] == 'SELECTED':
            sel = a['idempotency_key']
    lead = [h['hypothesis_id'] for h in d['hypotheses'] if h['status'] == 'LEADING']
    d['data_cutoff'] = cutoff
    d['expires_at'] = '2098-12-30T20:56:53Z' if d['outcome']['kind'] == 'RECOMMEND' else None
    d['sequence'] = {'index': index, 'previous_decision_sha256': prev, 'trigger': 'DETECTION' if index == 0 else 'SCHEDULED_REASSESSMENT',
                     'final': final, 'final_reason': final_reason,
                     'changes': {'leading_before': leading_before, 'leading_after': lead[0] if lead else None,
                                 'diagnosis_changed': index > 0 and leading_before != (lead[0] if lead else None),
                                 'outcome_before': outcome_before, 'outcome_after': d['outcome']['kind'],
                                 'action_before': action_before, 'action_after': sel, 'reasons': reasons or []}}
    return oc.seal(d)


class DecisionSequence(unittest.TestCase):
    def setUp(self):
        self.base = load('decision.json')
        self.cut0 = self.base['incident']['opened_at']
        self.d0 = seq_decision(self.base, 0, None, self.cut0)
        c0 = self.d0['sequence']['changes']
        self.d1 = seq_decision(self.base, 1, self.d0['seal']['content_sha256'], self.base['decided_at'], final=True,
                               final_reason='END_OF_OBSERVATION', leading_before=c0['leading_after'],
                               outcome_before=c0['outcome_after'], action_before=c0['action_after'])

    def sequence(self, ds, **kw):
        s = {'schema': 'odys.decision.sequence.v1', 'sequence_id': 'seq-1', 'data_state': self.base['data_state'],
             'mode': self.base['mode'], 'episode_ref': self.base['incident']['episode_ref'],
             'brainview_sha256': self.base['inputs']['brainview_sha256'],
             'incident_id': self.base['incident']['incident_id'],
             'schedule': {'detection': 'EVERY_OBSERVED_SAMPLE_INSTANT', 'reassess_every_s': 30, 'max_reassessments': 8,
                          'horizon_s': 600, 'resolution_rule': 'test', 'policy_sha256': 'c' * 64},
             'decisions': [{'index': d['sequence']['index'], 'decision_id': d['decision_id'],
                            'decision_sha256': d['seal']['content_sha256'], 'trace_sha256': d['investigation']['trace_sha256'],
                            'data_cutoff': d['data_cutoff'], 'trigger': d['sequence']['trigger'], 'outcome': d['outcome']['kind'],
                            'leading_hypothesis_id': d['sequence']['changes']['leading_after'],
                            'selected_action_key': d['sequence']['changes']['action_after']} for d in ds],
             'final_reason': 'END_OF_OBSERVATION', 'brain': self.base['brain']}
        s.update(kw)
        return oc.seal(s)

    def test_valid_chain(self):
        self.assertEqual(oc.problems(self.d0), [])
        self.assertEqual(oc.problems(self.d1), [])
        s = self.sequence([self.d0, self.d1])
        self.assertEqual(oc.problems(s), [])
        self.assertEqual(oc.sequence_problems(s, [self.d0, self.d1]), [])

    def test_revision1_decision_still_valid(self):
        self.assertEqual(oc.problems(self.base), [])

    def test_broken_chain_is_detected(self):
        bad = copy.deepcopy(self.d1)
        bad['sequence']['previous_decision_sha256'] = 'f' * 64
        bad = oc.seal(bad)
        s = self.sequence([self.d0, bad])
        self.assertTrue(any('previous_decision_sha256' in x for x in oc.sequence_problems(s, [self.d0, bad])))

    def test_rewritten_earlier_decision_is_detected(self):
        s = self.sequence([self.d0, self.d1])
        edited = copy.deepcopy(self.d0)
        edited['explanation']['summary'] = 'rewritten after the fact'
        edited = oc.seal(edited)
        self.assertTrue(any('seal or id differs' in x for x in oc.sequence_problems(s, [edited, self.d1])))

    def test_cutoffs_must_increase(self):
        s = self.sequence([self.d0, self.d1])
        s = copy.deepcopy(s)
        s['decisions'][1]['data_cutoff'] = s['decisions'][0]['data_cutoff']
        self.assertTrue(any('strictly increase' in x for x in oc.problems(oc.seal(s))))

    def test_reassessment_budget_and_horizon(self):
        s = self.sequence([self.d0, self.d1], schedule=dict(self.sequence([])['schedule'], max_reassessments=0))
        self.assertTrue(any('max_reassessments' in x for x in oc.problems(s)))

    def test_changed_outcome_needs_reason(self):
        d = copy.deepcopy(self.d1)
        d['sequence']['changes']['outcome_before'] = 'INSUFFICIENT_EVIDENCE'
        self.assertTrue(any('needs at least one reason' in x for x in oc.problems(oc.seal(d))))

    def test_idempotency_key_must_be_stable_identity(self):
        d = copy.deepcopy(self.d0)
        d['candidate_actions'][0]['idempotency_key'] = 'e' * 64
        self.assertTrue(any('idempotency_key' in x for x in oc.problems(oc.seal(d))))

    def test_expiry_only_for_recommendations(self):
        d = copy.deepcopy(self.d0)
        if d['outcome']['kind'] == 'RECOMMEND':
            d['expires_at'] = None
            self.assertTrue(any('expires_at' in x for x in oc.problems(oc.seal(d))))

    def test_no_incident_sequence(self):
        s = self.sequence([], incident_id=None, final_reason='NO_INCIDENT')
        self.assertEqual(oc.problems(s), [])
        s = self.sequence([], final_reason='NO_INCIDENT')
        self.assertNotEqual(oc.problems(s), [])

    def test_used_and_rejected_score_conflict(self):
        d = copy.deepcopy(self.d0)
        d['inputs']['score_sha256s'] = ['d' * 64]
        d['inputs']['rejected_scores'] = [{'score_sha256': 'd' * 64, 'reason': 'UNBOUND', 'detail': 'x'}]
        self.assertTrue(any('both used and rejected' in x for x in oc.problems(oc.seal(d))))


class TestExplanationBundle(unittest.TestCase):
    """explanation.bundle: optional in the schema, checked across fields when present."""

    def mutate(self, f):
        d = copy.deepcopy(load('decision.json'))
        d.pop('seal')
        f(d)
        return oc.problems(oc.seal(d))

    def test_example_is_valid_and_a_decision_without_bundle_still_is(self):
        self.assertEqual(oc.problems(load('decision.json')), [])
        self.assertEqual(self.mutate(lambda d: d['explanation'].pop('bundle')), [])

    def test_unknown_evidence(self):
        p = self.mutate(lambda d: d['explanation']['bundle']['deploy_risk'].update(evidence_ids=['ev-9', 'ev-10']))
        self.assertIn('explanation.bundle cites unknown evidence: ev-10, ev-9', p)

    def test_confidence_arithmetic(self):
        self.assertIn('explanation.bundle.confidence.value is not confidence.value',
                      self.mutate(lambda d: d['confidence'].update(value=0.5)))

        def no_reason(d):
            d['explanation']['bundle']['confidence']['evidence_only_reason'] = None
        self.assertTrue(any(x.startswith('explanation.bundle.confidence: EVIDENCE_ONLY') for x in self.mutate(no_reason)))

        def fused(d, value):
            c = d['explanation']['bundle']['confidence']
            c.update(basis='EVIDENCE_AND_MODELS', model_part=1.0, model_weight=0.3, evidence_only_reason=None, value=value)
            d['confidence']['value'] = value
        self.assertEqual(self.mutate(lambda d: fused(d, 0.895)), [])
        self.assertTrue(any(x.startswith('explanation.bundle.confidence: EVIDENCE_AND_MODELS')
                            for x in self.mutate(lambda d: fused(d, 0.9))))

    def test_contribution_of_an_unused_score(self):
        p = self.mutate(lambda d: d['explanation']['bundle']['confidence']['contributions'][1].update(score_sha256='b' * 64))
        self.assertIn('explanation.bundle.confidence: a contribution names a score the decision did not use', p)

    def test_gates(self):
        def dup(d):
            d['explanation']['bundle']['gates'].append(copy.deepcopy(d['explanation']['bundle']['gates'][0]))
        self.assertIn('explanation.bundle.gates: duplicate gate MODEL_HEALTH', self.mutate(dup))

        def telemetry_fails(d):
            d['explanation']['bundle']['gates'][1].update(result='FAIL', reason='STALE: no sample')
        self.assertIn('SELECTED action a-rollback past failed gate(s): TELEMETRY_HEALTH', self.mutate(telemetry_fails))

        def no_rollout(d):
            d['explanation']['bundle']['gates'][2].update(result='NOT_APPLICABLE')
        self.assertEqual(self.mutate(no_rollout), ['SELECTED rollback a-rollback needs the ROLLOUT gate PASS'])


if __name__ == '__main__':
    unittest.main()
