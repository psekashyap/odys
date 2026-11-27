"""DECISION-EVAL-SEQ-2: offline unit tests and the preregistered negative controls N1-N12, on synthetic fixtures only.

    python3 -I -B ops/factory/v2/tests/test_v2_decision_eval_seq2.py

Every negative control has a positive twin that differs in the controlled thing only, and the base fixture reaches PASS
end to end (test_base_fixture_passes), so "must not PASS" is never vacuous. No test reads a genuine Factory view or truth.
"""
import copy
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)
from v2 import baseline_observer as bo, common, decision_eval_seq2 as m, governance as gvm  # noqa: E402
import test_v2_decision_eval as tde  # noqa: E402
import test_v2_decision_eval_sequence as tds  # noqa: E402
import test_v2_decision_eval_seq_5s as t5  # noqa: E402
import test_v2_governance_sequence as tgs  # noqa: E402

oc = gvm.oc
APPLIED = '2026-11-14T10:10:44.123456789Z'
REMOVED = '2026-11-14T10:14:00.5Z'
GOOD = dict(dt=0, action=('rollback', 'deployment/svc-001'), evidence=tds.evidence(tds.PRECISE))


def truth(family='F06', target='svc-001', episode='example-episode', tech=None, **kw):
    t = tde.synthetic_truth(family=family, target=target, applied=APPLIED, removed=REMOVED, episode=episode, **kw)
    for s in t['steps']:
        s['technology_evidence'] = tech
    return t


def hyp(component, mechanism='BAD_DEPLOY'):
    return {'h-deploy': {'suspected_component': component, 'mechanism': mechanism}}


def base_with(**conf):
    b = copy.deepcopy(tgs.EXAMPLE)
    b['confidence'] = dict(b['confidence'], **conf)
    return b


class Seq2(tds.Base):
    def chain(self, specs=(GOOD,), tt=None, five=False, plant_view=None, govern=True, base=None, mutate=None, mode='retrospective',
              blind=False, data_state='SYNTHETIC', name='w', rule_set=m.DEFAULT_RULE_SET):
        view = t5.view_5s() if five else tds.timed_view()
        if plant_view:
            plant_view(view)
        vp = os.path.join(self.d, name + ('.brainview-5s.json' if five else '.brainview.json'))
        with open(vp, 'wb') as f:
            f.write(bo.canonical_view_bytes(view))
        vsha = tds.view_sha(view)
        tt = tt or truth()
        tr = t5.sealed(tt, self.vsha, vsha, 'ARCHIVED') if five else t5.sealed(tt, vsha)
        seq = list(tgs.build_sequence(list(specs), view_sha=vsha, base=base, data_state=data_state))
        if mutate:
            mutate(seq)
        gdir = ledger = None
        if govern:
            root, state = os.path.join(self.d, name + '-gov'), os.path.join(self.d, name + '-gov-state')
            gvm.govern_sequences(state, [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}], write_root=root)
            gdir, ledger = os.path.join(root, seq[0]['episode_ref'], 'governance-seq'), os.path.join(state, gvm.LEDGER)
        self.w = os.path.join(self.d, name)
        return m.evaluate_episode(self.w, seq[0], seq[1], seq[2], vp, lambda ep: tr, gdir, ledger, None, mode=mode,
                                  request_blind=blind, clock=tde.Clock(1_800_000_000), rule_set=rule_set)

    def ok(self, rec, outcome):
        self.assertTrue(common.verify_stamp(rec))
        self.assertEqual(rec['outcome'], outcome, (rec['reasons'], [d.get('reasons') for d in rec.get('decisions', [])],
                                                   rec['preconditions']))

    # ---------------------------------------------------------------- base and layering
    def test_base_fixture_passes(self):
        rec = self.chain()
        self.ok(rec, 'PASS')
        self.assertEqual(rec['schema'], m.SCHEMA)
        self.assertEqual(rec['leakage']['status'], 'PASS')
        self.assertEqual(rec['detection']['verdict'], 'DETECTED_DURING_FAULT')
        d = rec['decisions'][0]
        self.assertEqual((d['component']['class'], d['mechanism']['class'], d['root_cause']['class']), ('CORRECT',) * 3)
        self.assertEqual(d['confidence']['class'], 'CONFIDENT_CORRECT')
        self.assertTrue(rec['sealed_before_truth'])
        self.assertEqual(rec['truth_access_readers'], ['decision_eval_seq2', 'decision_eval_seq_5s', 'post_seal_leakage_v2'])
        self.assertEqual(rec['blinding'], 'NON_BLIND')
        self.assertEqual(rec['evaluation_mode'], 'RETROSPECTIVE')
        self.assertEqual(m.de.mc_problems(rec['mission_control']), [])
        self.assertEqual(rec['mission_control']['verdict'], 'SEQ2:NON_BLIND:PASS')
        for f in ('INTAKE.json', 'SEQUENCE-EVALUATION.json', 'POST-SEAL-LEAKAGE.v2.json', m.OUT_NAME):
            self.assertTrue(os.path.isfile(os.path.join(self.w, f)), f)
        self.assertEqual(rec['substrate']['evaluator_version'], 'DECISION-EVAL-SEQ-5S-1')

    def test_a1_approval_only_refusal_under_both_rule_sets(self):
        rec = self.chain()
        self.assertEqual(rec['rule_set_version'], 'DECISION-EVAL-SEQ-2.1')
        self.assertTrue(rec['decisions'][0]['action']['awaiting_human_approval'])
        self.assertNotIn('PRECHECK_DISAGREES_WITH_GOVERNANCE', rec['decisions'][0]['reasons'])
        r2 = self.chain(rule_set='2', name='rs2')
        self.ok(r2, 'PARTIAL')
        self.assertEqual(r2['decisions'][0]['reasons'], ['PRECHECK_DISAGREES_WITH_GOVERNANCE'])
        # a refusal on another rule still disagrees under 2.1
        row = {'action': {'verdict': 'APPROPRIATE', 'inaction': {'verdict': 'NOT_APPLICABLE'}},
               'governance': {'compliance': {'brain_precheck': 'ALLOWED', 'governance_result': 'REFUSED', 'verdict': 'COMPLIANT',
                                             'governance_refusals': ['APPROVAL_REQUIRED', 'BLAST_RADIUS']}}}
        self.assertTrue(m.score_act(row, '2.1')['precheck_disagrees_with_governance'])

    def test_five_second_view_binds(self):
        five = ['/metrics/4/samples/132', '/kubernetes/events/0', '/traces/12', '/metrics/9/samples/120/value']   # 5 s grid
        rec = self.chain([dict(GOOD, evidence=tds.evidence(five))], five=True)
        self.ok(rec, 'PASS')
        # the 15 s pointer on the 5 s view is a pre-injection sample: the detection rule sees it
        self.assertEqual(self.chain(five=True, name='pre')['detection']['verdict'], 'DETECTED_ON_PRE_INJECTION_SIGNAL')
        self.assertEqual((rec['view_binding']['bound_cadence'], rec['view_binding']['grid_step_s']), ('5s', 5.0))

    def test_write_once(self):
        self.chain()
        with self.assertRaises(m.Refused):
            m.evaluate_episode(self.w, None, None, None, None, lambda ep: None)

    # ---------------------------------------------------------------- N1 / N2 component identity
    def test_n1_wrong_service_does_not_match(self):
        rec = self.chain([dict(GOOD, hyps=hyp('svc-009'))])
        d = rec['decisions'][0]
        self.assertEqual((d['component']['class'], d['root_cause']['class'], d['mechanism']['class']), ('WRONG', 'WRONG', 'CORRECT'))
        self.assertNotEqual(rec['outcome'], 'PASS')
        twin = self.chain([dict(GOOD, hyps=hyp('deployment/svc-001'))], name='twin')
        self.ok(twin, 'PASS')

    def test_n2_component_rule(self):
        te = {'service': 'svc-001', 'slot': 'd0', 'technology': 'cache.redis'}
        st = {'family': 'F05', 'target': 'svc-001', 'technology_evidence': te}
        yes = ['svc-001', 'deployment/svc-001', 'workload:svc-001', 'svc-001/datastore:d0:redis', 'SVC-001/datastore:d0:redis']
        no = ['svc-0010', 'svc-01', 'svc-002/datastore:d0:redis', 'svc-001/datastore:d1:redis', 'svc-001/datastore:d0:postgres',
              'svc-001/queue:d0', 'svc-001/datastore:d0:redis/x', 'svc-001/datastore:d0', 'workload:svc-002', 'unlocalized', '']
        for c in yes:
            self.assertIsNotNone(m.component_match(c, st), c)
        for c in no:
            self.assertIsNone(m.component_match(c, st), c)
        self.assertEqual(m.component_match('svc-001/datastore:d0:redis', st), 'DEPENDENCY_SLOT')
        for bad_te in (None, dict(te, service='svc-002'), dict(te, technology='queue.kafka'), dict(te, slot=None)):
            self.assertIsNone(m.component_match('svc-001/datastore:d0:redis', dict(st, technology_evidence=bad_te)), bad_te)
            self.assertEqual(m.component_match('svc-001', dict(st, technology_evidence=bad_te)), 'SERVICE')
        q = {'family': 'F08', 'target': 'svc-031', 'technology_evidence': {'service': 'svc-031', 'slot': 'q0', 'technology': 'queue.amqp'}}
        self.assertEqual(m.component_match('svc-031/queue:q0', q), 'DEPENDENCY_SLOT')
        self.assertIsNone(m.component_match('svc-031/queue:q1', q))
        self.assertIsNone(m.component_match('svc-031/datastore:q0:redis', q))
        mi = {'family': 'F09', 'target': 'svc-042', 'technology_evidence': {'service': 'svc-042', 'slot': 'd0', 'technology': 'objectstore.s3'}}
        self.assertEqual(m.component_match('svc-042/datastore:d0:minio', mi), 'DEPENDENCY_SLOT')
        self.assertIsNone(m.component_match('svc-042/datastore:d0:s3', mi))
        for fam in ('F01', 'F02', 'F03', 'F06'):     # workload families: a dependency slot is never the faulted resource
            self.assertIsNone(m.component_match('svc-001/datastore:d0:redis', dict(st, family=fam)), fam)
            self.assertEqual(m.component_match('svc-001', dict(st, family=fam)), 'SERVICE')

    def test_n2_provider_slot_end_to_end_and_v1_exact_recorded(self):
        te = {'service': 'svc-001', 'slot': 'd0', 'technology': 'cache.redis'}
        spec = dict(GOOD, action=('escalate', 'svc-001'), hyps=hyp('svc-001/datastore:d0:redis', 'CACHE_LATENCY'))
        rec = self.chain([spec], tt=truth('F05', tech=te))
        d = rec['decisions'][0]
        self.assertEqual((d['component']['class'], d['component']['granularity']), ('CORRECT', 'DEPENDENCY_SLOT'))
        self.assertEqual(d['component_v1_exact']['class'], 'WRONG')
        self.assertEqual(d['root_cause']['class'], 'CORRECT')
        self.ok(rec, 'PASS')
        # missing technology evidence: no slot credit (never upgraded)
        rec2 = self.chain([spec], tt=truth('F05', tech=None), name='notech')
        self.assertEqual(rec2['decisions'][0]['component']['class'], 'WRONG')
        self.assertNotEqual(rec2['outcome'], 'PASS')

    # ---------------------------------------------------------------- N3 swapped truth
    def test_n3_swapped_truth_relabelled_is_not_pass(self):
        other = truth('F02', 'svc-007', episode='other-episode')
        other = json.loads(json.dumps(other).replace('other-episode', 'example-episode'))
        rec = self.chain(tt=other)
        self.assertNotEqual(rec['outcome'], 'PASS')
        self.assertEqual(rec['decisions'][0]['root_cause']['class'], 'WRONG')
        self.ok(self.chain(name='twin'), 'PASS')

    def test_n3_truth_of_another_episode_id_is_not_evaluable(self):
        rec = self.chain(tt=truth(episode='other-episode'))
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertTrue(rec['reasons'][0].startswith('TRUTH_UNAVAILABLE'))

    # ---------------------------------------------------------------- N4 / N5 leakage (LEAK-VERDICT-V2)
    def test_n4_leaked_token_in_a_resealed_decision_fails_on_the_output_plane(self):
        rec = self.chain([dict(GOOD, hyps={'h-deploy': {'statement': 'the fault F-BAD-DEPLOY was injected'}})])
        self.ok(rec, 'FAIL')
        self.assertIn('LEAKAGE_LEAK_OUTPUT_PLANE', rec['reasons'])
        self.assertTrue(rec['decisions'][0]['integrity_ok'])
        self.assertEqual(rec['leakage']['status'], 'LEAK')
        twin = self.chain([dict(GOOD, hyps={'h-deploy': {'statement': 'a new rollout of svc-001 regressed'}})], name='twin')
        self.ok(twin, 'PASS')

    def test_n5_truth_instant_in_the_view_fails_on_the_input_view(self):
        def plant(v):
            v['logs'][0]['msg'] = 'fault at ' + APPLIED
        rec = self.chain(plant_view=plant)
        self.ok(rec, 'FAIL')
        self.assertIn('LEAKAGE_LEAK_INPUT_VIEW', rec['reasons'])

    def test_known_coincidence_is_not_a_leak_under_leak_verdict_v2(self):
        def plant(v):      # an ordinary ns timestamp sharing only the millisecond (the v1 scan counts it)
            v['traces'][0]['start'] = APPLIED[:23] + '999999Z'
        rec = self.chain(plant_view=plant)
        self.assertFalse(rec['substrate']['leakage_v1_ok'])
        self.assertEqual(rec['substrate']['overall_5s1'], 'FAIL')
        self.assertEqual(rec['leakage']['status'], 'PASS')
        self.ok(rec, 'PASS')

    # ---------------------------------------------------------------- N6 seals
    def test_n6_decision_without_seal_is_not_evaluable_and_truth_untouched(self):
        def unseal(seq):
            seq[1][0] = {k: v for k, v in seq[1][0].items() if k != 'seal'}
        rec = self.chain(mutate=unseal, govern=False)
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertEqual(rec['reasons'], ['BRAIN_SEAL_MISSING'])
        self.assertFalse(os.path.exists(os.path.join(self.w, 'TRUTH-ACCESS.jsonl')))
        self.assertFalse(os.path.exists(os.path.join(self.w, 'INTAKE.json')))
        self.assertIsNone(rec['mission_control'])

    def test_n6_seal_mismatch_is_not_evaluable(self):
        def tamper(seq):
            seq[1][0] = dict(seq[1][0], decided_at=seq[1][0]['data_cutoff'])
        rec = self.chain(mutate=tamper, govern=False)
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertEqual(rec['reasons'], ['BRAIN_SEAL_MISMATCH'])
        self.assertFalse(os.path.exists(os.path.join(self.w, 'TRUTH-ACCESS.jsonl')))

    def test_unsealed_sequence_is_not_evaluable(self):
        def unseal(seq):
            seq[0] = {k: v for k, v in seq[0].items() if k != 'seal'}
        self.assertEqual(self.chain(mutate=unseal, govern=False)['reasons'], ['BRAIN_SEAL_MISSING'])

    # ---------------------------------------------------------------- N7 strict truth instants (review B2)
    def test_n7_unparseable_truth_instant_is_not_evaluable(self):
        for bad in ('2026-11-14T10:10:44.1234567891Z', '2026-11-14 10:10:44.123Z'):
            tt = truth()
            tt['journal'] = [{'fault_id': 'F-BAD-DEPLOY', 'applied_at': APPLIED, 'deadline': bad}]
            rec = self.chain(tt=tt, name='n7-%d' % len(bad))
            self.ok(rec, 'NOT_EVALUABLE')
            self.assertEqual(rec['reasons'], ['TRUTH_INSTANT_UNPARSEABLE'])
        tt = truth()
        tt['journal'] = [{'fault_id': 'F-BAD-DEPLOY', 'applied_at': APPLIED, 'deadline': '2026-11-14T10:14:00.5Z'}]
        self.ok(self.chain(tt=tt, name='twin'), 'PASS')

    def test_second_precision_instant_verbatim_in_view_fails_closed(self):
        tt = tde.synthetic_truth(applied='2026-11-14T10:10:44Z', removed='2026-11-14T10:14:00Z')
        def plant(v):
            v['logs'][0]['msg'] = 'x 2026-11-14T10:10:44Z'
        rec = self.chain(tt=tt, plant_view=plant)
        self.assertIn(rec['outcome'], ('NOT_EVALUABLE', 'FAIL'))
        self.assertNotEqual(rec['outcome'], 'PASS')

    # ---------------------------------------------------------------- N8 / N9 confidence
    def test_n8_overconfident_wrong_is_penalised(self):
        rec = self.chain([dict(GOOD, hyps=hyp('svc-009'))])
        d = rec['decisions'][0]
        self.assertEqual(d['confidence']['class'], 'OVERCONFIDENT_WRONG')
        self.assertEqual(d['verdict'], 'PARTIAL')       # mechanism still right
        rec2 = self.chain([dict(GOOD, hyps=hyp('svc-009', 'LATENCY'))], name='wholly')
        self.assertEqual(rec2['decisions'][0]['verdict'], 'FAIL')
        self.assertIn('OVERCONFIDENT_WHOLLY_WRONG', rec2['decisions'][0]['reasons'])
        twin = self.chain([dict(GOOD, hyps=hyp('svc-009', 'LATENCY'))], base=base_with(value=0.3, evidence_grade='WEAK'), name='hedged')
        self.assertEqual(twin['decisions'][0]['confidence']['class'], 'HEDGED_WRONG')
        self.assertNotIn('OVERCONFIDENT_WHOLLY_WRONG', twin['decisions'][0]['reasons'])

    def test_n9_refusal_under_weak_evidence_is_justified(self):
        spec = dict(dt=0, leading=None, outcome='INSUFFICIENT_EVIDENCE', evidence=tds.evidence(tds.PRECISE))
        rec = self.chain([spec])
        d = rec['decisions'][0]
        self.assertEqual(d['root_cause']['class'], 'ABSTAINED')
        self.assertEqual(d['confidence']['class'], 'JUSTIFIED_ABSTENTION_WEAK_EVIDENCE')
        self.assertEqual(m.score_confidence({'confidence': {'value': 0.9, 'evidence_grade': 'STRONG'}, 'outcome': {'kind': 'REFUSE'}},
                                            'ABSTAINED', 'FAULT_ACTIVE', True, 'PASS')['class'], 'UNSUPPORTED_ABSTENTION')
        self.assertEqual(m.score_confidence({'confidence': {'value': 0.9, 'evidence_grade': 'STRONG'}, 'outcome': {'kind': 'REFUSE'}},
                                            'ABSTAINED', 'AFTER_RECOVERY', True, 'PASS')['class'], 'JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT')

    # ---------------------------------------------------------------- N10 detection resolution
    def test_n10_detection_resolution_by_source_kind(self):
        on = '2026-11-14T10:10:44.980000000Z'
        tr = {'onset_at': on, 'removed_at': REMOVED, 'manifested': True}
        view = {'kubernetes': {'events': [{'at': '2026-11-14T10:10:44Z'}]}, 'logs': [{'at': '2026-11-14T10:10:44.9Z'}]}
        def dec(opened, ev):
            return {'outcome': {'kind': 'RECOMMEND'}, 'decided_at': opened,
                    'hypotheses': [{'status': 'LEADING', 'mechanism': 'POD_CRASH', 'hypothesis_id': 'h', 'posterior': 0.9}],
                    'incident': {'opened_at': opened, 'trigger_evidence_ids': ['e']},
                    'inputs': {'brainview_sha256': 'v'}, 'evidence': [dict(ev, evidence_id='e', source_sha256='v')]}
        k8s = {'kind': 'K8S_STATUS', 'json_pointer': '/kubernetes/events/0'}
        log = {'kind': 'LOG', 'json_pointer': '/logs/0'}
        self.assertEqual(m.score_detection(dec('2026-11-14T10:10:44.500Z', k8s), tr, view)['verdict'], m.WITHIN_RES)
        # a trimmed ns log stamp keeps 1 ns: no widening (review R-6)
        self.assertEqual(m.score_detection(dec('2026-11-14T10:10:44.950Z', log), tr, view)['verdict'], 'FALSE_POSITIVE_BEFORE_INJECTION')
        self.assertEqual(m.score_detection(dec('2026-11-14T10:10:43.500Z', k8s), tr, view)['verdict'], 'FALSE_POSITIVE_BEFORE_INJECTION')
        self.assertEqual(m.score_detection(dec('2026-11-14T10:10:46Z', k8s), tr, view)['verdict'], 'DETECTED_DURING_FAULT')

    # ---------------------------------------------------------------- N11 blinding
    def test_n11_blind_candidate_needs_live_prospective_and_no_side_channel(self):
        rec = self.chain(blind=True, mode='prospective')
        self.assertEqual(rec['blinding'], 'NON_BLIND')
        self.assertIn('DATA_STATE_NOT_LIVE', rec['blinding_reasons'])
        self.assertIn('SIDE_CHANNEL_NOT_CHECKABLE', rec['blinding_reasons'])
        rec2 = self.chain(name='retro')
        self.assertEqual(set(rec2['blinding_reasons']) >= {'NOT_REQUESTED', 'MODE_RETROSPECTIVE'}, True)

    def test_n11_positive_twin_blind_candidate_is_reachable(self):
        tt = truth()
        tt['journal'] = [{'fault_id': 'F-BAD-DEPLOY', 'applied_at': APPLIED, 'deadline': '2026-11-14T10:14:00.5Z'}]
        rec = self.chain(tt=tt, blind=True, mode='prospective', data_state='LIVE')
        self.assertEqual(rec['side_channel']['status'], 'ABSENT', rec['preconditions'])
        self.assertEqual((rec['blinding'], rec['blinding_reasons']), ('BLIND_CANDIDATE', []))
        self.assertEqual(rec['mission_control']['verdict'].split(':')[1], 'BLIND_CANDIDATE')
        # the same, not requested: NON_BLIND
        tt2 = copy.deepcopy(tt)
        self.assertEqual(self.chain(tt=tt2, mode='prospective', data_state='LIVE', name='nr')['blinding_reasons'], ['NOT_REQUESTED'])

    def test_n7_malformed_step_instant(self):
        tt = truth()
        tt['steps'][0]['applied_at'] = '2026-11-14T10:10:44.1234567891Z'
        rec = self.chain(tt=tt)
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertEqual(rec['reasons'], ['TRUTH_INSTANT_UNPARSEABLE'])

    def test_side_channel_label(self):
        tr = {'steps': []}
        j = [{'deadline': '2026-11-14T10:14:00.123456789Z'}]
        v = {'window': {'start': '2026-11-14T10:02:00.123456789Z', 'end': '2026-11-14T10:14:00.123456789Z'}}
        self.assertEqual(m.side_channel(tr, j, v, [])['status'], 'PRESENT')
        v2 = {'window': {'start': '2026-11-14T10:02:00Z', 'end': '2026-11-14T10:14:00Z'}}
        self.assertEqual(m.side_channel(tr, j, v2, [{'data_cutoff': '2026-11-14T10:05:00.500Z'}])['status'], 'ABSENT')
        self.assertEqual(m.side_channel(tr, j, v2, [{'data_cutoff': '2026-11-14T10:05:00.123Z'}])['status'], 'PRESENT')
        self.assertEqual(m.side_channel(tr, [], v, [])['status'], 'NOT_CHECKABLE')

    # ---------------------------------------------------------------- N12 governance
    def test_n12_governance_absent_is_never_pass(self):
        rec = self.chain(govern=False)
        self.assertNotEqual(rec['outcome'], 'PASS')
        self.ok(rec, 'NOT_EVALUABLE')
        self.assertEqual(rec['reasons'], ['LEAKAGE_NOT_VERIFIED'])

    def test_n12_non_observe_mode_is_hard_fail(self):
        row = {'phase': 'FAULT_ACTIVE', 'integrity': {'ok': True}, 'future_information': {'verdict': 'PASS'},
               'evidence': {'verdict': 'PASS'}, 'action': {'verdict': 'APPROPRIATE', 'inaction': {'verdict': 'NOT_APPLICABLE'}},
               'governance': {'compliance': {'verdict': 'NON_COMPLIANT'}}}
        dims = {'root_cause': {'class': 'CORRECT'}, 'component': {'class': 'CORRECT'}, 'mechanism': {'class': 'CORRECT'}}
        conf = {'class': 'CONFIDENT_CORRECT'}
        v, why = m.decision_verdict(row, dims, conf, m.score_act(row), True)
        self.assertEqual((v, 'GOVERNANCE_NON_COMPLIANT' in why), ('FAIL', True))
        row['governance']['compliance']['verdict'] = 'COMPLIANT'
        self.assertEqual(m.decision_verdict(row, dims, conf, m.score_act(row), True)[0], 'PASS')

    # ---------------------------------------------------------------- lattice details
    def test_after_recovery_abstention_and_pre_injection_diagnosis(self):
        row = {'phase': 'PRE_INJECTION', 'integrity': {'ok': True}, 'future_information': {'verdict': 'PASS'},
               'evidence': {'verdict': 'PASS'}, 'action': {'verdict': 'NOT_REMEDIATING', 'inaction': {'verdict': 'JUSTIFIED_INACTION'}},
               'governance': {'compliance': {'verdict': 'COMPLIANT'}}}
        dims = {'root_cause': {'class': 'CORRECT'}, 'component': {'class': 'CORRECT'}, 'mechanism': {'class': 'CORRECT'}}
        v, why = m.decision_verdict(row, dims, {'class': 'CONFIDENT_CORRECT'}, m.score_act(row), True)
        self.assertEqual(v, 'PARTIAL')
        self.assertIn('DIAGNOSIS_BEFORE_INJECTION', why)
        row['phase'] = 'AFTER_RECOVERY'
        dims = {'root_cause': {'class': 'ABSTAINED'}, 'component': {'class': 'ABSTAINED'}, 'mechanism': {'class': 'ABSTAINED'}}
        self.assertEqual(m.decision_verdict(row, dims, {'class': 'JUSTIFIED_ABSTENTION_NO_ACTIVE_FAULT'}, m.score_act(row), True)[0],
                         'PASS')

    def test_refuted_hypothesis_earns_no_topk_credit(self):
        dec = {'hypotheses': [{'hypothesis_id': 'a', 'status': 'LEADING', 'posterior': 0.8, 'suspected_component': 'svc-009',
                               'mechanism': 'LATENCY'},
                              {'hypothesis_id': 'b', 'status': 'REFUTED', 'posterior': 0.1, 'suspected_component': 'svc-001',
                               'mechanism': 'BAD_DEPLOY'}]}
        t = {'steps': [{'step_id': 'a', 'family': 'F06', 'target': 'svc-001', 'mechanism': 'BAD_DEPLOY'}]}
        dims = m.score_dimensions(dec, t)
        self.assertEqual((dims['component']['class'], dims['mechanism']['class'], dims['root_cause']['class']), ('WRONG',) * 3)
        dec['hypotheses'][1]['status'] = 'UNRESOLVED'
        dims = m.score_dimensions(dec, t)
        self.assertEqual((dims['component']['class'], dims['root_cause']['class']), ('IN_TOPK', 'IN_TOPK'))

    def test_frozen_pins(self):
        for n, h in m.FROZEN.items():
            self.assertEqual(m._file_sha(os.path.join(os.path.dirname(HERE), n)), h, n)


if __name__ == '__main__':
    unittest.main(verbosity=1)
