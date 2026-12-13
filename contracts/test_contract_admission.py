"""Revision-2 contract tests: score binding and admission (adversarial), decision sequences, compatibility.

    python3 -I -m unittest discover -s contracts -p 'test_*.py'
"""
import copy
import datetime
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


def fit_times(b, cutoff):
    """The example bundle's times moved to sit at or before cutoff (the evaluation starts at it)."""
    c = oc.ts_epoch(cutoff)

    def at(v):
        return datetime.datetime.fromtimestamp(v, datetime.timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')
    b['evidence_window']['to'] = cutoff
    for o, k in ((b['evidence_window'], 'onset'), (b['deploy_risk'], 'rollout_at')):
        if o[k] is not None and oc.ts_epoch(o[k]) > c:
            o[k] = cutoff
    b['evaluation_window'].update({'from': cutoff, 'to': at(c + 360)})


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
    fit_times(d['explanation']['bundle'], cutoff)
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
            fuse(d)
            d['explanation']['bundle']['confidence']['value'] = d['confidence']['value'] = value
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

    def test_fused_confidence_is_pinned_to_the_rule_and_the_counted_models(self):
        weight = 'explanation.bundle.confidence: model_weight must be 0 for EVIDENCE_ONLY and 0.3 for EVIDENCE_AND_MODELS'
        needs = 'explanation.bundle.confidence: EVIDENCE_AND_MODELS needs at least one counted M1/M3/M4 contribution'
        part = ('explanation.bundle.confidence: model_part must be the ANOMALOUS share of the counted M1/M3/M4 '
                'contributions, one per counted model')
        eonly = 'explanation.bundle.confidence: EVIDENCE_ONLY counts no M1/M3/M4 contribution'
        status = ('explanation.bundle.model_health: status must follow the counted models (CORROBORATES above half '
                  'ANOMALOUS, CONTRADICTS below half, ADVISORY at half or with none counted)')

        def fused(d, *more):
            fuse(d)
            for f in more:
                f(d['explanation']['bundle'])
        self.assertEqual(self.mutate(fused), [])
        self.assertIn(weight, self.mutate(lambda d: fused(d, lambda b: b['confidence'].update(model_weight=1.0))))
        self.assertIn(needs, self.mutate(lambda d: fused(d, lambda b: [x.update(counted=False, weight=0.0)
                                                                        for x in b['confidence']['contributions'][1:]])))
        self.assertIn(part, self.mutate(lambda d: fused(d, lambda b: b['confidence']['contributions'][2].update(
            verdict='NOT_ANOMALOUS'))))
        self.assertIn(part, self.mutate(lambda d: fused(d, lambda b: b['model_health'].update(counted=3, healthy=3))))
        self.assertIn(status, self.mutate(lambda d: fused(d, lambda b: b['model_health'].update(status='CONTRADICTS'))))
        self.assertIn(status, self.mutate(lambda d: fused(d, lambda b: b['model_health'].update(
            status='NO_MODEL_EVIDENCE'))))
        self.assertIn(weight, self.mutate(lambda d: d['explanation']['bundle']['confidence'].update(model_weight=0.3)))
        self.assertIn(eonly, self.mutate(lambda d: d['explanation']['bundle']['confidence']['contributions'][1].update(
            counted=True)))

    def test_one_advise_model_is_counted(self):
        """No two-model rule: one healthy ADVISE model counts on its own."""
        def one(d):
            fuse(d)
            b = d['explanation']['bundle']
            b['confidence']['contributions'] = b['confidence']['contributions'][:2]
            b['confidence']['contributions'][1]['weight'] = 0.3
            b['authority']['streams'] = b['authority']['streams'][:1]
            b['model_health'].update(healthy=1, counted=1)
        self.assertEqual(self.mutate(one), [])

    def test_shadow_contributions_are_recorded_only(self):
        msg = ('explanation.bundle.confidence: a counted M1/M3/M4 contribution needs authority ADVISE or ACT_LOW '
               '(SHADOW is recorded only)')

        def shadow_counted(d):
            fuse(d)
            b = d['explanation']['bundle']
            b['confidence']['contributions'][2]['level'] = 'SHADOW'
            b['authority']['streams'][1]['level'] = 'SHADOW'
        self.assertIn(msg, self.mutate(shadow_counted))

    def test_authority_names_every_model_contribution(self):
        msg = ('explanation.bundle.authority: every M1/M3/M4 contribution needs its stream, model_version and level in '
               'authority.streams')
        self.assertIn(msg, self.mutate(lambda d: d['explanation']['bundle']['authority'].update(streams=[])))
        self.assertIn(msg, self.mutate(lambda d: d['explanation']['bundle']['authority']['streams'][0].update(
            level='ACT_LOW')))
        self.assertIn('explanation.bundle.authority: duplicate stream M1',
                      self.mutate(lambda d: d['explanation']['bundle']['authority']['streams'].append(
                          dict(d['explanation']['bundle']['authority']['streams'][0]))))

    def test_action_basis(self):
        none_iff = 'explanation.bundle.action_basis: NONE exactly when no non-escalate action is SELECTED'
        rules = 'explanation.bundle.action_basis: RULE_EVIDENCE needs evidence_grade STRONG or MODERATE'
        high = ('explanation.bundle.action_basis: a model never triggers or justifies a HIGH action '
                '(rollback, terminate_db_connections, load_shed): RULE_EVIDENCE only')
        act = ('explanation.bundle.action_basis: MODEL_AUTHORITY needs every named stream counted at ACT_LOW scoring the '
               'subject ANOMALOUS, and model_health CORROBORATES')
        streams = 'explanation.bundle.action_basis: stream_ids name the ACT_LOW streams of MODEL_AUTHORITY only'

        def basis(b, **kw):
            b['action_basis'].update(kw)
        self.assertIn(none_iff, self.mutate(lambda d: basis(d['explanation']['bundle'], basis='NONE')))
        self.assertIn(rules, self.mutate(lambda d: d['confidence'].update(evidence_grade='WEAK')))
        self.assertIn(high, self.mutate(lambda d: basis(d['explanation']['bundle'], basis='MODEL_AUTHORITY',
                                                        stream_ids=['M1'])))
        self.assertIn(streams, self.mutate(lambda d: basis(d['explanation']['bundle'], stream_ids=['M1'])))
        # a restart justified by one ACT_LOW model alone (WEAK telemetry evidence): valid
        self.assertEqual(self.mutate(act_low_restart), [])

        def advise_only(d):
            act_low_restart(d)
            b = d['explanation']['bundle']
            b['authority']['streams'][0]['level'] = 'ADVISE'
            b['confidence']['contributions'][1]['level'] = 'ADVISE'
        self.assertIn(act, self.mutate(advise_only))

        def contradicting(d):
            act_low_restart(d)
            b = d['explanation']['bundle']
            b['confidence']['contributions'][1]['verdict'] = 'NOT_ANOMALOUS'
            b['model_health']['status'] = 'CONTRADICTS'
            b['confidence'].update(model_part=0.0, value=0.294)
            d['confidence']['value'] = 0.294
        self.assertIn(act, self.mutate(contradicting))
        # an escalation needs no basis
        self.assertEqual(self.mutate(escalate_only), [])
        self.assertIn(none_iff, self.mutate(lambda d: (escalate_only(d), basis(d['explanation']['bundle'],
                                                                                basis='RULE_EVIDENCE'))))

    def test_rollout_pass_is_tied_to_cited_rollout_evidence(self):
        risk = 'explanation.bundle.deploy_risk: HIGH or MEDIUM needs evidence_ids, rollout_at and seconds_before_onset'
        rpass = ('explanation.bundle.gates: ROLLOUT PASS needs deploy_risk HIGH or MEDIUM and evidence_ids cited by '
                 'deploy_risk')

        def bundle(f):
            return self.mutate(lambda d: f(d['explanation']['bundle']))
        self.assertIn(risk, bundle(lambda b: b['deploy_risk'].update(evidence_ids=[])))
        self.assertIn(risk, bundle(lambda b: b['deploy_risk'].update(rollout_at=None)))
        self.assertIn(risk, bundle(lambda b: b['deploy_risk'].update(seconds_before_onset=None)))
        self.assertIn(rpass, bundle(lambda b: b['gates'][2].update(evidence_ids=[])))
        self.assertIn(rpass, bundle(lambda b: b['gates'][2].update(evidence_ids=['ev-1'])))
        self.assertEqual(bundle(lambda b: b['deploy_risk'].update(level='NONE', evidence_ids=[], rollout_at=None)), [rpass])

    def test_expected_effect_names_the_selected_action(self):
        msg = 'explanation.bundle.expected_effect does not name the SELECTED action'
        for ee in ({'action_id': 'a-restart', 'kind': 'restart'}, {'action_id': 'a-nope', 'kind': 'scale'},
                   {'action_id': None, 'kind': None}, {'action_id': 'a-rollback', 'kind': 'restart'}):
            self.assertIn(msg, self.mutate(lambda d: d['explanation']['bundle']['expected_effect'].update(ee)))

    def test_bundle_times_respect_the_cutoff(self):
        def cut(d, f=None):
            d['data_cutoff'] = '2026-11-14T10:11:45Z'
            if f:
                f(d['explanation']['bundle'])
        self.assertEqual(self.mutate(cut), [])
        late = '2026-11-14T10:12:00Z'
        self.assertEqual(self.mutate(lambda d: cut(d, lambda b: b['deploy_risk'].update(rollout_at=late))),
                         ['explanation.bundle: deploy_risk.rollout_at is after data_cutoff'])
        self.assertEqual(self.mutate(lambda d: cut(d, lambda b: b['evidence_window'].update(onset=late))),
                         ['explanation.bundle: evidence_window.onset is after data_cutoff'])
        self.assertIn('explanation.bundle: evidence_window.to is after data_cutoff',
                      self.mutate(lambda d: cut(d, lambda b: b['evidence_window'].update(to=late))))
        self.assertEqual(self.mutate(lambda d: cut(d, lambda b: b['evaluation_window'].update(
            {'from': '2026-11-14T10:11:40Z'}))), ['explanation.bundle: evaluation_window.from is not data_cutoff'])
        self.assertEqual(self.mutate(lambda d: d['explanation']['bundle']['evidence_window'].update(
            {'from': '2026-11-14T10:20:00Z'})), ['explanation.bundle: evidence_window.from is after evidence_window.to'])
        self.assertEqual(self.mutate(lambda d: d['explanation']['bundle']['evaluation_window'].update(
            to='2026-11-14T10:11:45Z')), ['explanation.bundle: evaluation_window.to is not after evaluation_window.from'])


class AuthorityFile(unittest.TestCase):
    """MODEL-AUTHORITY.json (odys.model-authority.v1): one level per stream and model version, nothing else."""

    def doc(self, *streams):
        return {'schema': oc.AUTHORITY_SCHEMA, 'statement': 'test', 'streams': list(streams)}

    def test_valid_and_projected(self):
        d = self.doc({'stream': 'M1', 'model_version': 'v1', 'level': 'ADVISE'},
                     {'stream': 'M3', 'model_version': 'v3', 'level': 'ACT_LOW'})
        self.assertEqual(oc.authority_problems(d), [])
        self.assertEqual(oc.authority_levels(d), {'M1': ('v1', 'ADVISE'), 'M3': ('v3', 'ACT_LOW')})

    def test_refusals(self):
        self.assertEqual(oc.authority_problems({'schema': 'x'}), ['MODEL-AUTHORITY: schema must be odys.model-authority.v1'])
        self.assertIn('MODEL-AUTHORITY: streams[0].level must be one of SHADOW, ADVISE, ACT_LOW',
                      oc.authority_problems(self.doc({'stream': 'M1', 'model_version': 'v1', 'level': 'HIGH'})))
        self.assertIn('MODEL-AUTHORITY: streams[0].stream must be one of M1, M2, M3, M4, M5-D01, M5-D02',
                      oc.authority_problems(self.doc({'stream': 'M9', 'model_version': 'v1', 'level': 'ADVISE'})))
        self.assertIn('MODEL-AUTHORITY: duplicate stream M1', oc.authority_problems(self.doc(
            {'stream': 'M1', 'model_version': 'v1', 'level': 'ADVISE'}, {'stream': 'M1', 'model_version': 'v2', 'level': 'SHADOW'})))
        self.assertIn('MODEL-AUTHORITY: streams[0] has unknown keys: precision',
                      oc.authority_problems(self.doc({'stream': 'M1', 'model_version': 'v1', 'level': 'ADVISE', 'precision': 0.99})))
        with self.assertRaises(ValueError):
            oc.authority_levels({'schema': 'x'})

    def test_level_of_a_new_version_is_shadow(self):
        levels = {'M1': ('v1', 'ACT_LOW')}
        self.assertEqual(oc.authority_level(levels, 'M1', 'v1'), 'ACT_LOW')
        self.assertEqual(oc.authority_level(levels, 'M1', 'v2'), 'SHADOW')
        self.assertEqual(oc.authority_level(levels, 'M3', 'v1'), 'SHADOW')


def fuse(d):
    """The example decision fused: two healthy ADVISE models (M1, M3) score the subject ANOMALOUS."""
    b = d['explanation']['bundle']
    c = b['confidence']
    sha = d['inputs']['score_sha256s'][0]
    c.update(basis='EVIDENCE_AND_MODELS', model_part=1.0, model_weight=0.3, evidence_only_reason=None, value=0.895,
             contributions=[dict(c['contributions'][0], weight=0.7),
                            {'source': 'M1', 'score_sha256': sha, 'verdict': 'ANOMALOUS', 'counted': True, 'weight': 0.15,
                             'reason': 'healthy', 'level': 'ADVISE', 'model_version': 'M1-EXAMPLE'},
                            {'source': 'M3', 'score_sha256': None, 'verdict': 'ANOMALOUS', 'counted': True,
                             'weight': 0.15, 'reason': 'healthy', 'level': 'ADVISE', 'model_version': 'M3-EXAMPLE'}])
    b['model_health'].update(status='CORROBORATES', healthy=2, abstaining=0, counted=2)
    b['authority']['streams'] = [{'stream': 'M1', 'model_version': 'M1-EXAMPLE', 'level': 'ADVISE'},
                                 {'stream': 'M3', 'model_version': 'M3-EXAMPLE', 'level': 'ADVISE'}]
    d['confidence']['value'] = 0.895


def act_low_restart(d):
    """The example decision with WEAK telemetry evidence, its restart SELECTED on one healthy ACT_LOW model (M1)."""
    fuse(d)
    b = d['explanation']['bundle']
    c = b['confidence']
    c['contributions'] = c['contributions'][:2]
    c['contributions'][1].update(level='ACT_LOW', weight=0.3)
    c.update(evidence_part=0.42, value=0.594)
    d['confidence'].update(value=0.594, evidence_grade='WEAK')
    b['authority']['streams'] = [{'stream': 'M1', 'model_version': 'M1-EXAMPLE', 'level': 'ACT_LOW'}]
    b['model_health'].update(healthy=1, counted=1)
    b['action_basis'] = {'basis': 'MODEL_AUTHORITY', 'stream_ids': ['M1'], 'reason': 'M1 at ACT_LOW scores svc-001 ANOMALOUS'}
    for a in d['candidate_actions']:
        if a['kind'] == 'restart':
            a.update(status='SELECTED', rejection_reason=None)
        else:
            a.update(status='REJECTED', rejection_reason='a rollback needs rule evidence')
    d['outcome']['selected_action_id'] = 'a-restart'
    b['expected_effect'].update(action_id='a-restart', kind='restart')
    b['gates'][2].update(result='NOT_APPLICABLE', evidence_ids=[], reason='no rollback proposed: no rollout evidence needed')


def escalate_only(d):
    """The example decision with nothing but an escalation selected."""
    b = d['explanation']['bundle']
    d['candidate_actions'].append({'action_id': 'a-escalate', 'kind': 'escalate', 'target': 'oncall', 'params': {},
                                   'addresses_hypothesis_ids': [], 'blast_radius': {'services': 0, 'pods': 0},
                                   'reversible': True, 'status': 'SELECTED', 'rejection_reason': None})
    for a in d['candidate_actions'][:-1]:
        a.update(status='REJECTED', rejection_reason='escalated instead')
    d['outcome']['selected_action_id'] = 'a-escalate'
    b['expected_effect'].update(action_id='a-escalate', kind='escalate')
    b['gates'][2].update(result='NOT_APPLICABLE', evidence_ids=[], reason='no rollback proposed: no rollout evidence needed')
    b['action_basis'] = {'basis': 'NONE', 'stream_ids': [], 'reason': 'an escalation needs no action basis'}


if __name__ == '__main__':
    unittest.main()
