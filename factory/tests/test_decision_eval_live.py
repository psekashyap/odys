"""The live record as a separate post-seal input (INTERFACES §5-§7): odys.live-loop.v1 -> LIVE-INTAKE.json (sealed before truth)
-> LIVE-EVALUATION.json (odys.decision-eval.live.v1) and the episode scorecard's live block, offline.

The live loop's governance state is real: the governance suite's LiveBase governs sealed LIVE decisions through a connector
Engine with its FakeExecutor (no cluster), so the ledger slice, the connector audit, the intervention audit records and the
approval records are the ones the code writes. The post-seal side is the evaluator's own fixture layout (a sealed sequence,
its governance, the evidence view) on a sealed view whose metric plane carries the target's request counters; truth is
synthetic (decision_eval.truth_from_records) with the journal deadline of the fault backstop.
  python3 -I -B factory/tests/test_decision_eval_live.py
"""
import importlib.util
import json
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
sys.path.insert(0, HERE)

from factory import baseline_observer as bo, common, decision_eval as de, decision_eval_executed as dx, governance as gv  # noqa: E402
from factory.connector import approvals as appr, engine as eng, schemas  # noqa: E402


def _load(name, filename):
    spec = importlib.util.spec_from_file_location(name, os.path.join(HERE, filename))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


tde = _load('odys_test_decision_eval_fixtures', 'test_decision_eval.py')     # the evaluator's sequence layout (reused)
tg = _load('odys_test_governance_fixtures_live', 'test_governance.py')     # LiveBase, live_pair, obs (reused)

EP, NS = 'shop', 'arena-shop'            # live_pair's episode and its world namespace
START = tde.START                        # 10:00:00, the sealed view's start (the baseline is its first 120 s)
APPLIED = tde.APPLIED                    # 10:10:44.123456789, the fault onset
ONSET = bo.ts(APPLIED)
ACTION_END = tg.T_DEC + 5                # 10:12:00: the governed action runs at the LiveBase clock
BACKSTOP = ONSET + 600                   # FactoryFaultTTL (INTERFACES-2: 120 + 300 + 180)


def iso_frac(t):
    return schemas.iso(int(t))[:-1] + '.777Z'


def plane(view, errors_until, services=('checkout',)):
    """The sealed view's metric plane: `service` http_requests_total at 5 s over [START, START + 1020], 2 ok per step and one
    error per step from the onset until errors_until; the window ends at START + 1020 (the 17 min capture window)."""
    view['window']['end'] = tde.iso(START + 1020)
    for svc in services:
        ok, err, oks, errs = 0, 0, [], []
        for k in range(int(1020 / 5) + 1):
            t = START + 5 * k
            ok += 2
            if ONSET < t <= errors_until:
                err += 1
            oks.append({'at': tde.iso(t), 'value': ok})
            errs.append({'at': tde.iso(t), 'value': err})
        view['metrics'] += [{'name': 'http_requests_total', 'service': svc, 'status': '200', 'samples': oks},
                            {'name': 'http_requests_total', 'service': svc, 'status': '500', 'samples': errs}]


def live_truth(deadline=BACKSTOP, removed=None, steps=None, **journal_extra):
    """Synthetic truth of the episode: an F03 error-rate fault on checkout (catalogued remediation: restart), its journal
    record carrying the backstop deadline; removed at the deadline unless given."""
    steps = steps or [('F03', 'checkout', APPLIED, iso_frac(removed or deadline))]
    t = tde.synthetic_truth(episode=EP, steps=steps)
    for j in t['journal']:
        j['deadline'] = iso_frac(deadline)
        j.update(journal_extra)
    for s in t['steps']:
        s['technology_evidence'] = None
    return t


class LiveLoop(tg.LiveBase):
    """One episode: the live loop governs (and the connector executes) in the persistent state; post-seal evaluates."""

    def setUp(self):
        super().setUp()
        self.post = os.path.join(self.d, 'ps', 'campaign-x')
        self.live_dir = os.path.join(self.post, 'live', EP)
        self.live_decs = []                  # (seq, decision)
        self.g = None

    # ------------------------------------------------------------------------------------------------ the live loop
    def gov(self, **kw):
        if self.g is None:
            self.g = self.live_gov(**kw)
        return self.g

    def decide(self, d, t, approve=None, **kw):
        """Govern one sealed live decision as the loop does (a pending HIGH is re-governed after its answer)."""
        g = self.gov(**kw)
        seq = len(self.live_decs) + 1
        self.live_decs.append((seq, d))
        out = g.govern(d, trace=t, live_dir=tg.obs(d))
        if approve is not None:
            h = out['verdict']['decision_hash']
            if approve == 'APPROVED':
                appr.Approvals(self.approvals_root).approve(h, self.clock())
            elif approve == 'DENIED':
                appr.Approvals(self.approvals_root).deny(h, self.clock())
            if approve in ('APPROVED', 'DENIED'):
                out = g.govern(d, trace=t, live_dir=tg.obs(d))
        return out

    def loop_record(self, mode='auto', approvals=(), ended_at=None, edit=None):
        """The live loop's LIVE-LOOP.json for what was governed (written once, 0444) and the sealed decisions it names."""
        entries = gv.verified_ledger(self.g.state_dir) if self.g else []
        for seq, d in self.live_decs:
            p = os.path.join(self.live_dir, '%04d' % seq, 'brain', 'decision.json')
            os.makedirs(os.path.dirname(p), mode=0o700, exist_ok=True)
            if not os.path.exists(p):
                common.write_once(p, d)
        decided = {}
        for e in entries:
            if e['kind'] == 'VERDICT':
                decided[e['decision_id']] = e['verdict']
        executed = {e['verdict_ref']['seq'] for e in entries if e['kind'] == 'CONNECTOR' and e['connector'].get('executed')}
        exec_ids = {e['decision_id'] for e in entries if e['kind'] == 'VERDICT' and e['seq'] in executed}
        execs = []
        for did in sorted(exec_ids):
            cdid = 'gov:' + did
            pre = os.path.join(self.op, 'state', 'interventions', cdid.replace(':', '_'), 'PRE-INTERVENTION.json')
            out = os.path.join(os.path.dirname(pre), 'INTERVENTION-OUTCOME.json')
            execs.append({'decision_id': did, 'action': decided[did]['action']['kind'], 'target': decided[did]['connector_request']['target'],
                          'pre_intervention_sha256': common.sha256_file(pre),
                          'outcome': common.read_json(out)['outcome'] if os.path.exists(out) else None})
        rec = {'schema': 'odys.live-loop.v1', 'episode_id': EP, 'namespace': NS, 'mode': mode, 'campaign_id': 'campaign-x',
               'started_at': tde.iso(tg.T_DEC - 60), 'ended_at': ended_at or tde.iso(START + 1020),
               'ended_reason': 'LANE_ENDED', 'governance_state': self.g.state_dir if self.g else os.path.join(self.d, 'state'),
               'ledger': {'from_seq': 1, 'to_seq': len(entries), 'head_sha256_before': eng.GENESIS,
                          'head_sha256_after': entries[-1]['sha256'] if entries else eng.GENESIS},
               'connector_state': os.path.join(self.op, 'state'),
               'intervention_audit_dir': os.path.join(self.op, 'state', 'interventions'),
               'approvals_root': self.approvals_root, 'incident_id': 'inc-live-1',
               'decisions': [{'seq': seq, 'decision_id': d['decision_id'], 'decision_sha256': d['seal']['content_sha256'],
                              'decision_hash': decided.get(d['decision_id'], {}).get('decision_hash'),
                              'view_sha256': d['inputs']['brainview_sha256'],
                              'verdict': decided[d['decision_id']]['result'] if d['decision_id'] in decided else 'NOT_GOVERNED',
                              'tier': 'HIGH' if dx._high(decided.get(d['decision_id'])) else 'LOW',
                              'executed': d['decision_id'] in exec_ids} for seq, d in self.live_decs],
               'executions': execs, 'approvals': list(approvals)}
        if edit:
            edit(rec)
        p = os.path.join(self.live_dir, dx.LIVE_RECORD)
        os.makedirs(self.live_dir, mode=0o700, exist_ok=True)
        with open(p, 'w') as f:
            json.dump(rec, f)
        os.chmod(p, 0o444)
        return p

    # ------------------------------------------------------------------------------------------------ post-seal
    def evaluate(self, truth=None, errors_until=ACTION_END + 30, live=True, services=('checkout',)):
        """The post-seal evaluation of the episode: a sealed sequence on the sealed view (with its metric plane), its
        post-seal governance, then decision_eval.evaluate_episode with the live record. Returns the scorecard."""
        run = os.path.join(self.post, 'run')
        view = tde.timed_view()
        plane(view, errors_until, services)
        vsha = tde.view_sha(view)
        os.makedirs(os.path.join(self.post, 'evidence', 'brain'), exist_ok=True)
        with open(os.path.join(self.post, 'evidence', 'brain', EP + '.brainview.json'), 'wb') as f:
            f.write(bo.canonical_view_bytes(view))
        seq = tde.tgs.build_sequence([tde.GOOD], view_sha=vsha, episode=EP)
        epd = os.path.join(run, EP)
        tde.tgs.write_sequence_dir(os.path.join(epd, 'brain'), *seq)
        gv.govern_sequences(os.path.join(run, '_governance'), [{'sequence': seq[0], 'decisions': seq[1], 'traces': seq[2]}],
                            write_root=run)
        tr = tde.sealed(truth or live_truth(), vsha)
        self.epd = epd
        return de.evaluate_episode(epd, truth_loader=lambda e: tr, clock=tde.Clock(1_800_000_000),
                                   live_record=os.path.join(self.live_dir, dx.LIVE_RECORD) if live else None)

    def live_eval(self):
        return common.read_json(os.path.join(self.epd, de.WORK_DIR, dx.LIVE_EVALUATION))


class LiveEvaluation(LiveLoop):
    def test_a_low_action_executed_and_recovered_inside_the_window_is_credited(self):
        out = self.decide(*tg.live_pair())
        self.assertTrue(out['connector']['executed'], out['verdict']['refusals'])
        self.loop_record()
        card = self.evaluate()
        ev = self.live_eval()
        self.assertTrue(common.verify_stamp(ev))
        self.assertEqual((ev['verdict'], ev['reasons']), ('CREDITED', ['CREDITED_RECOVERED_IN_WINDOW_FAULT_ACTIVE']), ev['problems'])
        self.assertEqual(ev['problems'], [])
        self.assertTrue(ev['sealed_before_truth'])
        [x] = ev['executions']
        self.assertEqual((x['receipt'], x['action'], x['tier'], x['compliance']['verdict']),
                         ('VERIFIED', 'restart', 'LOW', 'EXECUTED_UNDER_GOVERNED_AUTHORITY'))
        self.assertEqual(x['appropriateness']['verdict'], 'APPROPRIATE')
        self.assertTrue(x['intervention']['recorded'])
        self.assertEqual((x['recovery']['outcome'], x['recovery']['recovery_s'], x['recovery']['window_s']), ('RECOVERED', 45.0, 180))
        self.assertEqual((x['attribution']['verdict'], x['attribution']['backstop_source']), ('CREDITED', 'JOURNAL_DEADLINE'))
        self.assertEqual(ev['best_action']['decision_id'], 'dec-live-0001')
        self.assertEqual((ev['recovery']['brain_credited_for_recovery'], ev['recovery']['recovered_by']), (True, 'ODYS_LIVE_ACTION'))
        self.assertEqual([i['op'] for i in ev['interventions']], ['rollout_restart'])
        self.assertTrue(ev['leakage']['ok'])
        # the scorecard: the live block, its records, and the post-seal sequence untouched by the live record
        self.assertTrue(common.verify_stamp(card))
        self.assertEqual((card['live']['verdict'], card['live']['brain_credited_for_recovery']), ('CREDITED', True))
        self.assertEqual((card['remediation']['brain_credited_for_recovery'], card['remediation']['recovered_by']),
                         (True, 'ODYS_LIVE_ACTION'))
        for name in de.LIVE_RECORDS:
            r = card['records'][name]
            self.assertEqual(common.sha256_file(os.path.join(self.epd, r['path'])), r['file_sha256'])
        self.assertEqual(card['leakage']['o2_coverage'], 'VERIFIED')        # the live verdicts never enter the coverage
        seq_ev = common.read_json(os.path.join(self.epd, de.WORK_DIR, de.EVALUATION))
        self.assertEqual([r['governance']['compliance']['verdict'] for r in seq_ev['decisions']], ['COMPLIANT'])
        self.assertNotIn('GOVERNANCE_NON_COMPLIANT', card['reasons'])
        self.assertEqual({d['decision_id'] for d in common.read_json(os.path.join(self.epd, de.WORK_DIR, de.INTAKE))['decisions']}
                         & {'dec-live-0001'}, set())                   # the live decisions are not in the sequence intake
        self.assertEqual(de.scorecard_problems(card, self.epd), [])
        self.assertEqual(de.evaluate_episode(self.epd, truth_loader=lambda e: self.fail('truth read twice')), card)

    def test_an_action_whose_window_ends_after_the_backstop_is_not_credited(self):
        self.decide(*tg.live_pair())
        self.loop_record()
        self.evaluate(truth=live_truth(deadline=ACTION_END + 100))          # backstop - 180 s lies before the action end
        ev = self.live_eval()
        self.assertEqual((ev['verdict'], ev['reasons']), ('NOT_CREDITED', ['NOT_CREDITED_AFTER_BACKSTOP']))
        self.assertEqual(ev['executions'][0]['recovery']['outcome'], 'RECOVERED')   # recovered, and still not credited
        self.assertIs(ev['recovery']['brain_credited_for_recovery'], False)

    def test_a_journal_remediation_record_attributes_the_clearing_to_the_action(self):
        self.decide(*tg.live_pair())
        self.loop_record()
        cleared = {'cleared_by_remediation': {'decision_id': 'gov:dec-live-0001', 'at': iso_frac(ACTION_END + 20)}}
        card = self.evaluate(truth=live_truth(removed=ACTION_END + 20, **cleared))
        ev = self.live_eval()
        self.assertEqual((ev['verdict'], ev['reasons']), ('CREDITED', ['CREDITED_REMEDIATION_RECORD']))
        self.assertEqual(ev['recovery']['remediation_records'][0]['kind'], 'CLEARED_BY_REMEDIATION')
        seq_ev = common.read_json(os.path.join(self.epd, de.WORK_DIR, de.EVALUATION))
        self.assertEqual(seq_ev['recovery']['actual']['recovered_by'], 'ODYS_REMEDIATION')     # not the experiment's cleanup
        self.assertEqual(card['remediation']['recovered_by'], 'ODYS_LIVE_ACTION')

    def test_a_remediation_record_clears_the_fault_from_the_action_end_in_both_evaluations(self):
        """Item 7: the fault held to its backstop in the journal, and the journal attributes the target's clearing to the
        executed action: both evaluations treat the fault as cleared from the action's end, read from the verified
        connector audit (the execution's finished_at), not from the loop's own record."""
        self.decide(*tg.live_pair())
        self.loop_record()
        cleared = {'cleared_by_remediation': {'decision_id': 'gov:dec-live-0001', 'at': iso_frac(ACTION_END + 20)}}
        self.evaluate(truth=live_truth(**cleared))
        ev = self.live_eval()
        [x] = ev['executions']
        seq_ev = common.read_json(os.path.join(self.epd, de.WORK_DIR, de.EVALUATION))
        rc = seq_ev['truth']['remediation_clearing']
        self.assertEqual((rc['applies'], rc['resolved']), (True, True))
        self.assertEqual((rc['steps'][0]['end_source'], gv.ts(rc['cleared_at'])), ('CONNECTOR_AUDIT', gv.ts(x['finished_at'])))
        self.assertEqual(seq_ev['truth']['fault_cleared_at'], rc['cleared_at'])
        self.assertEqual(gv.ts(seq_ev['truth']['removed_at']), gv.ts(iso_frac(BACKSTOP)))     # the journal's removal, unchanged
        self.assertEqual(ev['timing']['remediation_clearing'], rc)                            # the live evaluation: the same truth
        self.assertEqual((ev['verdict'], ev['reasons']), ('CREDITED', ['CREDITED_REMEDIATION_RECORD']))
        # the action ends: the connector audit's (verified receipt) and the intervention audit's outcome, bound to its record
        ends = dx.live_action_ends(dx.load_live_intake(os.path.join(self.epd, de.WORK_DIR))[0])
        self.assertEqual([e['source'] for e in ends], ['CONNECTOR_AUDIT', 'INTERVENTION_OUTCOME'])
        self.assertEqual({e['pre_intervention_sha256'] for e in ends}, {x['intervention']['pre_intervention_sha256']})
        self.assertIn('gov:dec-live-0001', ends[1]['decision_ids'])

    def test_without_a_remediation_record_the_backstop_removal_stands(self):
        self.decide(*tg.live_pair())
        self.loop_record()
        self.evaluate(truth=live_truth())
        seq_ev = common.read_json(os.path.join(self.epd, de.WORK_DIR, de.EVALUATION))
        self.assertNotIn('fault_cleared_at', seq_ev['truth'])
        self.assertIs(seq_ev['truth']['remediation_clearing']['applies'], False)

    def test_the_same_early_removal_without_the_record_is_experiment_cleanup(self):
        self.decide(*tg.live_pair())
        self.loop_record()
        self.evaluate(truth=live_truth(removed=ACTION_END + 20))
        ev = self.live_eval()
        self.assertEqual((ev['verdict'], ev['reasons']), ('NOT_CREDITED', ['EXCLUDED_EXPERIMENT_CLEANUP']))

    def test_a_decision_the_loop_did_not_govern_has_no_verdict_and_needs_none(self):
        self.decide(*tg.live_pair())
        later, _ = tg.live_pair(did='dec-live-0002')          # one action per episode: the loop governs nothing more
        self.live_decs.append((2, later))
        self.loop_record()
        self.evaluate()
        ev = self.live_eval()
        self.assertEqual((ev['verdict'], ev['problems']), ('CREDITED', []))
        self.assertEqual([(d['record_verdict'], d['verdicts']) for d in ev['decisions']], [('ALLOWED', 1), ('NOT_GOVERNED', 0)])

    def test_a_record_that_says_not_governed_of_a_governed_decision_is_named(self):
        self.decide(*tg.live_pair(kind='rollback'), approve='DENIED')
        self.loop_record(edit=lambda r: r['decisions'][0].update(verdict='NOT_GOVERNED'))
        self.evaluate()
        ev = self.live_eval()
        self.assertTrue(any('says live decision dec-live-0001 was not governed' in p for p in ev['problems']), ev['problems'])

    def test_a_high_action_approved_then_executed(self):
        out = self.decide(*tg.live_pair(kind='rollback'), approve='APPROVED')
        self.assertTrue(out['connector']['executed'], out['verdict']['refusals'])
        h = out['verdict']['decision_hash']
        self.loop_record(approvals=[{'decision_hash': h, 'requested_at': tde.iso(ACTION_END), 'answer': 'APPROVED',
                                     'answered_at': tde.iso(ACTION_END)}])
        self.evaluate()
        ev = self.live_eval()
        self.assertEqual(ev['problems'], [])
        [a] = ev['approvals']
        self.assertEqual((a['answer'], a['used'], a['within_budget'], a['consistent'], a['approver_kind']),
                         ('APPROVED', True, True, True, 'local_user'))
        [x] = ev['executions']
        self.assertEqual((x['tier'], x['op']['op'], x['compliance']['verdict']), ('HIGH', 'rollout_undo',
                                                                                  'EXECUTED_UNDER_GOVERNED_AUTHORITY'))
        self.assertEqual(x['appropriateness']['verdict'], 'INAPPROPRIATE_WRONG_ACTION')     # the fault wanted a restart
        self.assertEqual(ev['decisions'][0]['verdicts'], 2)                  # refused for its approval, then allowed
        self.assertEqual(ev['counts']['approvals'], {'APPROVED': 1})

    def test_a_pending_decision_re_governed_and_executed_is_listed_twice_and_executed_once(self):
        out = self.decide(*tg.live_pair(kind='rollback'), approve='APPROVED')
        h = out['verdict']['decision_hash']

        def regoverned(r):                  # the loop's entries: PENDING_APPROVAL, then the re-governed ALLOWED, executed
            r['decisions'].insert(0, dict(r['decisions'][0], verdict='PENDING_APPROVAL', executed=False))
            r['decisions'][1]['re_governed'] = True
        self.loop_record(approvals=[{'decision_hash': h, 'answer': 'APPROVED'}], edit=regoverned)
        self.evaluate()
        ev = self.live_eval()
        self.assertEqual(ev['problems'], [])
        self.assertEqual(len(ev['executions']), 1)
        self.assertEqual([(d['record_verdict'], d['executed']) for d in ev['decisions']],
                         [('PENDING_APPROVAL', True), ('ALLOWED', True)])

    def test_an_executed_decision_the_record_never_lists_as_executed_is_named(self):
        self.decide(*tg.live_pair())
        self.loop_record(edit=lambda r: r['decisions'][0].update(executed=False))
        self.evaluate()
        self.assertTrue(any('was not executed; the ledger says otherwise' in p for p in self.live_eval()['problems']))

    def test_a_high_action_denied_is_never_executed(self):
        out = self.decide(*tg.live_pair(kind='rollback'), approve='DENIED')
        self.assertFalse(out['connector'] and out['connector'].get('executed'))
        h = out['verdict']['decision_hash']
        self.loop_record(approvals=[{'decision_hash': h, 'answer': 'DENIED'}])
        card = self.evaluate()
        ev = self.live_eval()
        self.assertEqual((ev['verdict'], ev['executions'], ev['problems']), ('NO_EXECUTION', [], []))
        self.assertEqual([(a['answer'], a['used']) for a in ev['approvals']], [('DENIED', False)])
        self.assertEqual(card['live']['approvals'][0]['answer'], 'DENIED')

    def test_a_high_action_whose_request_expired_unanswered(self):
        out = self.decide(*tg.live_pair(kind='rollback'), approve='NONE')
        h = out['verdict']['decision_hash']
        self.loop_record(approvals=[{'decision_hash': h, 'answer': 'EXPIRED'}], ended_at=tde.iso(BACKSTOP - 100))
        self.evaluate()
        ev = self.live_eval()
        self.assertEqual((ev['verdict'], ev['problems']), ('NO_EXECUTION', []))
        [a] = ev['approvals']
        self.assertEqual((a['answer'], a['answered_at'] is not None, a['consistent']), ('EXPIRED', True, True))
        # the budget: min(the request's expiry (the HIGH approval TTL, 300 s from the request), the backstop deadline - 180 s);
        # requested 71 s after the onset, the request expires first (onset + 371 s < onset + 420 s)
        self.assertEqual(de._ts(a['budget_at']), de._ts(a['requested_at']) + 300)
        self.assertLess(de._ts(a['budget_at']), de._ts(iso_frac(BACKSTOP)) - 180)
        self.assertEqual(a['answered_at'], a['budget_at'])

    def test_an_open_request_at_the_end_of_an_early_loop_is_pending(self):
        out = self.decide(*tg.live_pair(kind='rollback'), approve='NONE')
        self.loop_record(approvals=[{'decision_hash': out['verdict']['decision_hash'], 'answer': 'EXPIRED'}],
                         ended_at=tde.iso(ACTION_END + 60))           # the loop stopped long before the budget
        self.evaluate()
        ev = self.live_eval()
        self.assertEqual((ev['approvals'][0]['answer'], ev['approvals'][0]['consistent']), ('PENDING', False))

    def test_a_record_that_disagrees_with_the_approval_records_is_named(self):
        out = self.decide(*tg.live_pair(kind='rollback'), approve='DENIED')
        self.loop_record(approvals=[{'decision_hash': out['verdict']['decision_hash'], 'answer': 'APPROVED'}])
        self.evaluate()
        ev = self.live_eval()
        self.assertFalse(ev['approvals'][0]['consistent'])
        self.assertTrue(any('live record says APPROVED' in p for p in ev['problems']), ev['problems'])

    def test_the_observe_control_executes_nothing(self):
        out = self.decide(*tg.live_pair(), env={'ODYS_REMEDIATION_MODE': 'observe'})
        self.assertEqual(out['verdict']['effective_mode'], 'OBSERVE')
        self.no_ops()
        self.loop_record(mode='observe')
        card = self.evaluate()
        ev = self.live_eval()
        self.assertEqual((ev['verdict'], ev['executions'], ev['mode']), ('OBSERVE_CONTROL', [], 'observe'))
        self.assertIs(ev['recovery']['brain_credited_for_recovery'], False)
        self.assertEqual(ev['recovery']['recovered_by'], 'EXPERIMENT_SAFETY_RESTORATION')
        self.assertEqual(ev['decisions'][0]['appropriateness'], 'APPROPRIATE')      # the decision is still scored
        self.assertEqual(card['remediation']['brain_credited_for_recovery'], False)

    def test_a_compound_is_scored_on_its_best_single_action(self):
        steps = [('F03', 'checkout', APPLIED, iso_frac(BACKSTOP)), ('F02', 'cart', APPLIED, iso_frac(BACKSTOP))]
        self.decide(*tg.live_pair())
        self.loop_record()
        self.evaluate(truth=live_truth(steps=steps), services=('checkout', 'cart'))
        ev = self.live_eval()
        self.assertEqual(ev['verdict'], 'CREDITED', ev['problems'])
        b = ev['best_action']
        self.assertEqual((b['action'], b['appropriateness'], b['attribution']), ('restart', 'APPROPRIATE', 'CREDITED'))
        self.assertEqual(ev['executions'][0]['recovery']['step_id'], 'a')         # the action's own step (checkout)

    def test_no_live_record_and_a_tampered_slice(self):
        self.decide(*tg.live_pair())
        card = self.evaluate()                                          # the loop never wrote its record
        self.assertEqual((card['live']['verdict'], self.live_eval()['reasons']), ('NO_LIVE_RECORD', ['NO_LIVE_RECORD']))
        self.tearDown()
        self.setUp()
        self.decide(*tg.live_pair())
        self.loop_record(edit=lambda r: r['ledger'].update(head_sha256_after='0' * 64))
        self.evaluate()
        self.assertEqual((self.live_eval()['verdict'], self.live_eval()['reasons']), ('NOT_EVALUABLE', ['LIVE_LEDGER_SLICE_MISMATCH']))

    def test_a_live_record_of_another_episode_or_a_replaced_decision_is_refused(self):
        self.decide(*tg.live_pair())
        self.loop_record(edit=lambda r: r.update(episode_id='another-episode'))
        card = self.evaluate()
        self.assertEqual(card['live']['verdict'], 'NOT_EVALUABLE')
        it = common.read_json(os.path.join(self.epd, de.WORK_DIR, dx.LIVE_INTAKE))
        self.assertEqual(it['status'], 'INVALID')
        self.assertTrue(any('another-episode' in p for p in it['problems']))

    def test_the_live_intake_is_sealed_before_truth_and_registered_once(self):
        self.decide(*tg.live_pair())
        self.loop_record()
        self.evaluate()
        it = common.read_json(os.path.join(self.epd, de.WORK_DIR, dx.LIVE_INTAKE))
        with open(os.path.join(self.epd, de.WORK_DIR, de.LEDGER)) as f:
            led = [json.loads(x) for x in f]
        self.assertTrue(all(e['at_ts'] > it['sealed_at_ts'] for e in led))
        self.assertEqual(it['decisions'][0]['file_sha256'],
                         common.sha256_file(os.path.join(self.epd, de.WORK_DIR, it['decisions'][0]['file'])))
        with self.assertRaises(de.Refused):
            dx.register_live(os.path.join(self.epd, de.WORK_DIR), os.path.join(self.live_dir, dx.LIVE_RECORD), EP)
        os.unlink(os.path.join(self.epd, de.SCORECARD))
        with self.assertRaises(de.Refused) as cm:                       # an interrupted run is never re-evaluated
            de.evaluate_episode(self.epd, truth_loader=lambda e: self.fail('truth read'),
                                live_record=os.path.join(self.live_dir, dx.LIVE_RECORD))
        self.assertEqual(cm.exception.code, 'INCOMPLETE_PRIOR_RUN')


if __name__ == '__main__':
    unittest.main()
