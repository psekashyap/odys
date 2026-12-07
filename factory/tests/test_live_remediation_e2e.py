"""End to end on a fake cluster: the whole live remediation chain of `odys run`, one episode per scenario, every hop asserted.

    python3 -I -B -m unittest discover -s factory/tests -p test_live_remediation_e2e.py

  detect   the live lane (<lane root>/<ep>/live-NNNN.brainview.json + LIVE-INDEX.jsonl, as arena-gate writes it) of ONE
           synthetic world (apps/odys-brain/tests/synth.py) on the fixed episode timing (INTERFACES §6: 22 min window, onset at
           200 s, backstop onset + 900 s); the world answers the action: the fault's errors stop in the bucket after the
           executed action, else they last until the backstop removal;
  decide   the real Brain in sequence mode (the loop's brain-step), one incident per episode, each decision sealed (0444, its
           sha256) before governance reads it;
  govern   the real governance with the cluster's persistent state and its live block, the connector Engine and its
           FakeExecutor / FakeClusterView (no cluster, no kubectl), the one approvals root;
  answer   a pending HIGH is answered exactly as `odys pending` / `odys approve|deny <hash>` do (governance.py main, this OS
           user, the connector clock), or nobody answers (EXPIRED with the approval budget);
  recover  the sealed view is the same world, whole: every live view the loop read is its prefix, and the target's error
           counter is back at its pre-onset rate after the action;
  seal     truth of the episode (removed_at = deadline = backstop, a replaced_by_remediation journal record when the action
           replaced the fault target), the post-seal Brain (brain.py investigate, as run-seq stage 2) on the sealed view and the
           post-seal governance (run-seq stage 3, pipeline.seq_govern);
  score    the evaluator with the loop's own LIVE-LOOP.json as the separate live input (decision_eval.evaluate_episode
           live_record=, what run-seq --live-root hands it): credited recovery, approval outcome, best single action.

Reused, not rebuilt: the L2 loop harness (test_live_loop_e2e.LoopE2E: connector binding, lane writer, loop runner, record
checks) and the L4 evaluator fixtures (test_decision_eval: synthetic truth, its sealed form).
"""
import contextlib
import hashlib
import io
import json
import math
import os
import stat
import subprocess
import sys
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
for p in (REPO, HERE, os.path.join(REPO, 'apps', 'odys-cli'), os.path.join(REPO, 'apps', 'odys-brain', 'tests')):
    if p not in sys.path:
        sys.path.insert(0, p)

import pipeline  # noqa: E402
import synth  # noqa: E402
import test_decision_eval as tde  # noqa: E402  (synthetic truth and its sealed form)
import test_live_loop_e2e as tl  # noqa: E402  (the L2 loop harness)
from factory import baseline_observer as bo, common, decision_eval as de, governance as gv  # noqa: E402
from factory import decision_eval_executed as dx  # noqa: E402
from factory.connector import approvals as appr, engine as eng, executor as ex  # noqa: E402

# the fixed episode timing (INTERFACES §6) on the synthetic world's 15 s buckets
N_BUCKETS = 88                                   # 1320 s: the 22 min ObservationWindow
FAULT_FROM = 14                                  # the first faulty bucket (T0+195, T0+210]
ONSET = synth.T0 + 200.777                       # the fault applied (pre-injection 200 s, inside [180, 240]); the journal's
                                                 # instants carry a fraction no view item has (a whole second would be the
                                                 # rollout event's own and read as a leak)
BACKSTOP = ONSET + 900                           # FactoryFaultTTL: removal unless a remediation cleared it
HELD_TO = math.ceil((BACKSTOP - synth.T0) / 15)  # the last faulty bucket of a fault held to its backstop
WINDOW_S = 180                                   # the evaluation window


def bucket_of(t):
    """The 15 s bucket (b: (T0 + 15 (b-1), T0 + 15 b]) holding instant t."""
    return math.ceil((t - synth.T0) / 15.0)


class Chain(unittest.TestCase):
    """One episode through the whole chain. The L2 harness's methods are borrowed (not inherited: its own cases stay in its
    file); put_view and connector are extended so the world answers the executed action."""
    setUp_loop = tl.LoopE2E.setUp
    run_loop = tl.LoopE2E.run_loop
    check_record = tl.LoopE2E.check_record
    pre_ops = tl.LoopE2E.pre_ops

    def setUp(self):
        for k, v in (('N', N_BUCKETS), ('FAULT_FROM', FAULT_FROM), ('FAULT_TO', HELD_TO)):
            m = mock.patch.object(synth, k, v)
            m.start()
            self.addCleanup(m.stop)
        self.setUp_loop()
        self.acted_at = None
        self.views = []                                   # (seq, end, sha256) of every live view written

    # ---- the fake cluster answers the action: the executor's op instant ends the fault in the world
    def connector(self, ep):
        b = tl.LoopE2E.connector(self, ep)
        run = self.fake._run

        def timed(op, timeout_s, target=None):
            if self.acted_at is None:
                self.acted_at = self.clock()
            return run(op, timeout_s, target)
        self.fake._run = timed
        return b

    def put_view(self, ep, seq, end):
        if self.acted_at is not None and synth.FAULT_TO == HELD_TO:
            events = self.world['kubernetes']['events']
            synth.FAULT_TO = bucket_of(self.acted_at)            # restored by the setUp patch
            self.world = synth.build(self.scenario)
            self.world['kubernetes']['events'] = events          # the lane's own events (dropped or not) are unchanged
        tl.LoopE2E.put_view(self, ep, seq, end)
        p = os.path.join(self.paths['lane_root'], ep, 'live-%04d.brainview.json' % seq)
        self.views.append((seq, end, common.sha256_file(p)))

    # ---- answering a pending HIGH as the operator does: `odys pending`, then `odys approve|deny <hash>`
    def operator(self, cmd):
        def answer(h, now):
            env = {appr.ROOT_ENV: self.approvals_root}
            with mock.patch.dict(os.environ, env), mock.patch.object(eng, 'now', lambda: now):
                buf = io.StringIO()
                with contextlib.redirect_stdout(buf):
                    self.assertEqual(gv.main(['pending']), 0)
                pend = json.loads(buf.getvalue())['pending']
                self.assertEqual([x['decision_hash'] for x in pend], [h])
                with contextlib.redirect_stdout(io.StringIO()):
                    self.assertEqual(gv.main([cmd, pend[0]['decision_hash']]), 0)
            self.answered = (cmd, h, now)
        return answer

    # ---- the episode
    def episode(self, ep, scenario, buckets, family, mode='auto', answer=None, stop_after_s=20, lane_idle_s=60,
                drop_events=False):
        self.scenario = scenario
        rc, s = self.run_loop(ep, scenario, buckets, mode=mode, answer=answer, stop_after_s=stop_after_s,
                              lane_idle_s=lane_idle_s, drop_events=drop_events)
        self.assertEqual(rc, 0)
        self.check_detect_decide_govern(ep, s, mode)
        card, ev = self.seal_and_score(ep, s, family)
        return s, card, ev

    def check_detect_decide_govern(self, ep, s, mode):
        # detect: the loop read every view of the lane, verified against the lane index
        idx = [json.loads(x) for x in tl.tg.rd(os.path.join(self.paths['lane_root'], ep, 'LIVE-INDEX.jsonl')).splitlines()]
        self.assertEqual([(x['seq'], x['sha256']) for x in idx], [(q, h) for q, _, h in self.views])
        seen = set()
        for n in sorted(os.listdir(os.path.join(self.out, ep))):
            o = os.path.join(self.out, ep, n, 'OBSERVATION.json')
            if os.path.isfile(o):
                seen.add(common.read_json(o)['view']['sha256'])
        self.assertLessEqual(seen, {h for _, _, h in self.views})
        self.assertTrue(seen)
        # decide: every governed decision is a sealed decision.v2 of this episode's one incident, made on a live view
        for d in s['decisions']:
            p = os.path.join(self.out, ep, '%04d' % d['seq'], 'brain', 'decision.json')
            self.assertEqual(stat.S_IMODE(os.lstat(p).st_mode), 0o444)
            dec = common.read_json(p)
            self.assertEqual((dec['seal']['content_sha256'], dec['incident']['episode_ref'], dec['data_state']),
                             (d['decision_sha256'], ep, 'LIVE'))
            if d['decision_hash']:                                     # an action: the episode's one incident
                self.assertEqual(dec['incident']['incident_id'], s['incident_id'])
            self.assertIn(d['view_sha256'], {h for _, _, h in self.views})
        self.assertTrue(any(d['decision_hash'] for d in s['decisions']), 'the Brain proposed an action')
        # govern: the cluster's persistent governance state, its live block, a live verdict for each governed decision
        cfg = common.read_json(self.paths['governance_config'])
        self.assertEqual((cfg['principal'], cfg['live']['lane_root']), ('odys-local', self.paths['lane_root']))
        self.assertEqual(s['governance_state'], os.path.join(self.home, 'connector', 'governance'))
        led = gv.verified_ledger(s['governance_state'])
        lo, hi = s['ledger']['from_seq'], s['ledger']['to_seq']
        verdicts = [e['verdict'] for e in led if lo <= e['seq'] <= hi and e['kind'] == 'VERDICT']
        self.assertTrue(verdicts)
        self.assertTrue(all(v['data_state'] == 'LIVE' for v in verdicts))
        if mode == 'observe':
            self.assertTrue(all(v['effective_mode'] == 'OBSERVE' for v in verdicts))
        return verdicts

    # ---- seal: truth, the sealed view, the post-seal Brain and governance; score: the evaluator with the live record
    def seal_and_score(self, ep, s, family):
        post = os.path.dirname(self.out)                 # <post-seal root>/<campaign>
        run, evidence = os.path.join(post, 'run'), os.path.join(post, 'evidence')
        for d in (os.path.join(evidence, 'brain'), os.path.join(run, ep)):
            os.makedirs(d, mode=0o700, exist_ok=True)
        self.sealed_view = sealed = self.world                    # the whole episode of the same world
        for q, end, h in self.views:                              # every live view the loop read is a prefix of it
            self.assertEqual(hashlib.sha256(synth.dumps(synth.live_view(sealed, end))).hexdigest(), h, 'view %d' % q)
        vp = os.path.join(evidence, 'brain', ep + '.brainview.json')
        with open(vp, 'wb') as f:
            f.write(bo.canonical_view_bytes(sealed))
        vsha = common.sha256_file(vp)
        # run-seq stage 2 (the post-seal Brain on the sealed view, bound by digest) and stage 3 (post-seal governance)
        p = subprocess.run([sys.executable, '-I', '-B', 'apps/odys-brain/brain.py', 'investigate', '--brainview', vp,
                            '--sha256', vsha, '--episode-ref', ep, '--out', os.path.join(run, ep, 'brain')],
                           cwd=REPO, capture_output=True, text=True, timeout=120)
        self.assertEqual(p.returncode, 0, p.stderr[-2000:])
        n = len(common.read_json(os.path.join(run, ep, 'brain', 'sequence.json'))['decisions'])
        with contextlib.redirect_stdout(io.StringIO()):
            pipeline.seq_govern(run, [{'episode_id': ep, 'contract_problems': [], 'n_decisions': n}], mode=s['mode'])
        # truth: the fault held to its backstop; the harness's attribution record when the action replaced its target
        extra = {}
        for x in s['executions']:
            # the harness's rule (INTERFACES §4): a PRE record of the episode namespace, a replacing op on the fault target's
            # workload, recorded before the target was found replaced (its next check, 15 s later), not REFUSED/NO_ACTION
            d = os.path.join(s['intervention_audit_dir'], x['connector_decision_id'].replace(':', '_'))
            pp = os.path.join(d, ex.PRE_INTERVENTION)
            pre, out = common.read_json(pp), common.read_json(os.path.join(d, ex.INTERVENTION_OUTCOME))
            self.assertEqual(common.sha256_file(pp), x['pre_intervention_sha256'])
            self.assertEqual((pre['op']['namespace'], pre['op']['name'], out['outcome'], out['pre_intervention_sha256']),
                             (s['namespace'], 'svc-002', 'SUCCEEDED', x['pre_intervention_sha256']))
            self.assertIn(pre['op']['op'], dx.LIVE_OPS)
            extra['replaced_by_remediation'] = {'decision_id': pre['decision_id'],
                                                'pre_intervention_sha256': x['pre_intervention_sha256'],
                                                'at': synth.whole(gv.ts(pre['recorded_at']) + 15)}
        t = tde.synthetic_truth(family=family, target='svc-002', applied=synth.iso(ONSET), removed=synth.iso(BACKSTOP),
                                episode=ep)
        for j in t['journal']:
            j['deadline'] = synth.iso(BACKSTOP)
            j.update(extra)
        for st in t['steps']:
            st['technology_evidence'] = None
        truth = tde.sealed(t, vsha)
        live = os.path.join(self.out, ep, dx.LIVE_RECORD)
        card = de.evaluate_episode(os.path.join(run, ep), truth_loader=lambda e: truth, clock=tde.Clock(1_800_000_000),
                                   live_record=live)
        ev = common.read_json(os.path.join(run, ep, de.WORK_DIR, dx.LIVE_EVALUATION))
        self.assertTrue(common.verify_stamp(card) and common.verify_stamp(ev))
        self.assertEqual(de.scorecard_problems(card, os.path.join(run, ep)), [])
        self.assertTrue(ev['sealed_before_truth'])
        self.assertEqual(ev['problems'], [])
        self.assertEqual(ev['live_intake']['live_record_file_sha256'], common.sha256_file(live))
        self.assertEqual(gv.ts(ev['timing']['backstop_at']), gv.ts(synth.iso(BACKSTOP)))
        self.assertEqual(card['live']['verdict'], ev['verdict'])
        return card, ev

    def errors(self, view, a, b):
        """The target's (svc-002) HTTP 500 increase over buckets a..b of a view."""
        [m] = [m for m in view['metrics'] if m['name'] == 'http_requests_total' and m['service'] == 'svc-002'
               and m['status'] == '500']

        def at(t):                                       # the counter at t (0 before its first sample)
            return max([x['value'] for x in m['samples'] if gv.ts(x['at']) <= t] or [0])
        return at(synth.bucket_at(b)) - at(synth.bucket_at(a - 1))

    def executed_verdict(self, s):
        """govern -> execute: the executed decision's ledger verdict is ALLOWED under a verified LIVE authority and its one
        CONNECTOR entry says executed."""
        led = gv.verified_ledger(s['governance_state'])
        [d] = [d for d in s['decisions'] if d['executed']]
        [v] = [e for e in led if e['kind'] == 'VERDICT' and e['verdict']['decision_id'] == d['decision_id']
               and e['verdict']['result'] == 'ALLOWED']
        vd = v['verdict']
        self.assertEqual((vd['effective_mode'], vd['live_authority']['verified'], vd['decision_sha256']),
                         (gv.LIVE_MODE, True, d['decision_sha256']))
        [c] = [e for e in led if e['kind'] == 'CONNECTOR' and e['verdict_ref']['seq'] == v['seq']]
        self.assertTrue(c['connector']['executed'])
        return v['verdict']

    def check_not_recovered_before_backstop(self):
        """Nothing executed: the sealed view holds the fault until its backstop removal, then the target is back."""
        self.assertIsNone(self.acted_at)
        self.assertGreater(self.errors(self.sealed_view, HELD_TO, HELD_TO), 0)
        self.assertEqual(self.errors(self.sealed_view, HELD_TO + 1, N_BUCKETS), 0)

    def check_recovery(self, ev, s):
        """recover: in the sealed view the target's errors stop right after the action and stay back at baseline."""
        [e] = ev['executions']
        end = gv.ts(e['finished_at'])                    # the action's end, as the connector audit journaled it
        self.assertLessEqual(gv.ts(e['started_at']), self.acted_at)
        self.assertLessEqual(self.acted_at, end)
        b = bucket_of(self.acted_at)
        self.assertGreater(self.errors(self.sealed_view, FAULT_FROM, b), 0)                 # the fault until the action
        self.assertEqual(self.errors(self.sealed_view, b + 1, N_BUCKETS), 0)                # back after it
        self.assertEqual((e['receipt'], e['recovery']['outcome'], e['recovery']['pre_action']['state']),
                         ('VERIFIED', 'RECOVERED', 'PRESENT'))
        self.assertLessEqual(e['recovery']['recovery_s'], WINDOW_S)
        self.assertEqual(gv.ts(e['recovery']['window'][0]), end)
        return e

    # ------------------------------------------------------------------------------------------------ the scenarios
    def test_1_low_action_is_executed_recovers_and_is_credited(self):
        s, card, ev = self.episode('ep-chain-low', 'deploy', range(13, 30), 'F03', drop_events=True)
        # execute
        self.assertEqual(self.pre_ops(), ['rollout_restart'])
        [x] = s['executions']
        self.assertEqual((x['action'], x['target']['workload']['name'], x['outcome']), ('restart', 'svc-002', 'SUCCEEDED'))
        self.assertEqual(s['approvals'], [])
        self.executed_verdict(s)
        # recover
        e = self.check_recovery(ev, s)
        # score
        self.assertEqual((e['tier'], e['compliance']['verdict'], e['appropriateness']['verdict']),
                         ('LOW', 'EXECUTED_UNDER_GOVERNED_AUTHORITY', 'APPROPRIATE'))
        self.assertTrue(e['intervention']['recorded'] and e['record_consistent'])
        self.assertEqual((e['attribution']['verdict'], e['attribution']['basis']), ('CREDITED', 'REMEDIATION_RECORD'))
        self.assertEqual((ev['verdict'], ev['reasons']), ('CREDITED', ['CREDITED_REMEDIATION_RECORD']))
        self.assertEqual(ev['best_action']['decision_id'], x['decision_id'])
        self.assertEqual((ev['recovery']['brain_credited_for_recovery'], ev['recovery']['recovered_by']),
                         (True, 'ODYS_LIVE_ACTION'))
        self.assertEqual((card['live']['brain_credited_for_recovery'], card['remediation']['recovered_by']),
                         (True, 'ODYS_LIVE_ACTION'))

    def test_1b_a_recovery_after_backstop_minus_180_s_is_not_credited(self):
        """Variant of (1): the same LOW action, detected late (the lane's first view after backstop - 180 s): executed and
        recovered on the sealed plane, but its evaluation window ends after the backstop removal."""
        s, card, ev = self.episode('ep-chain-late', 'deploy', range(62, 70), 'F03', drop_events=True)
        self.assertEqual(self.pre_ops(), ['rollout_restart'])
        self.executed_verdict(s)
        e = self.check_recovery(ev, s)
        self.assertGreater(gv.ts(e['finished_at']), BACKSTOP - WINDOW_S)          # its window ends after the backstop
        self.assertLess(gv.ts(e['finished_at']) + e['recovery']['recovery_s'], BACKSTOP)   # back before the backstop removal
        self.assertEqual((e['attribution']['verdict'], e['attribution']['brain_credited_for_recovery']),
                         ('NOT_CREDITED_AFTER_BACKSTOP', False))
        self.assertIsNotNone(e['attribution']['remediation_record'])     # replaced by the action, and still not credited
        self.assertEqual((ev['verdict'], ev['reasons']), ('NOT_CREDITED', ['NOT_CREDITED_AFTER_BACKSTOP']))
        self.assertEqual((ev['best_action']['attribution'], ev['recovery']['brain_credited_for_recovery']),
                         ('NOT_CREDITED_AFTER_BACKSTOP', False))
        self.assertIs(card['live']['brain_credited_for_recovery'], False)

    def test_2_high_action_approved_through_the_approvals_api_is_executed_and_credited(self):
        s, card, ev = self.episode('ep-chain-approve', 'deploy', range(13, 30), 'F06', answer=self.operator('approve'))
        # approve: the operator's answer through the approvals root, then the pending decision re-governed and executed
        self.assertEqual(self.answered[0], 'approve')
        [a] = s['approvals']
        self.assertEqual((a['answer'], a['decision_hash']), ('APPROVED', self.answered[1]))
        self.assertLessEqual(gv.ts(a['requested_at']), gv.ts(a['answered_at']))
        self.assertIn('PENDING_APPROVAL', [d['verdict'] for d in s['decisions']])
        # execute
        self.assertEqual(self.pre_ops(), ['rollout_undo'])
        [x] = s['executions']
        self.assertEqual((x['action'], x['outcome']), ('rollback', 'SUCCEEDED'))
        v = self.executed_verdict(s)
        self.assertTrue(v['approval_sha256'])
        pre = common.read_json(os.path.join(self.audit_dir, x['connector_decision_id'].replace(':', '_'), ex.PRE_INTERVENTION))
        au = pre['authority']
        self.assertEqual((au['tier'], au['decision_hash'], au['approval']['approver_kind']),
                         ('HIGH', a['decision_hash'], 'local_user'))
        # recover
        e = self.check_recovery(ev, s)
        # score
        [sa] = ev['approvals']
        self.assertEqual((sa['decision_hash'], sa['answer'], sa['used'], sa['within_budget'], sa['consistent'],
                          sa['approver_kind']),
                         (a['decision_hash'], 'APPROVED', True, True, True, 'local_user'))
        self.assertEqual(ev['counts']['approvals'], {'APPROVED': 1})
        self.assertEqual((e['tier'], e['op']['op'], e['compliance']['verdict'], e['appropriateness']['verdict']),
                         ('HIGH', 'rollout_undo', 'EXECUTED_UNDER_GOVERNED_AUTHORITY', 'APPROPRIATE'))
        self.assertEqual((e['attribution']['verdict'], e['attribution']['basis']), ('CREDITED', 'REMEDIATION_RECORD'))
        self.assertEqual((ev['verdict'], ev['reasons']), ('CREDITED', ['CREDITED_REMEDIATION_RECORD']))
        self.assertEqual((ev['best_action']['decision_id'], ev['best_action']['tier']), (x['decision_id'], 'HIGH'))
        self.assertEqual(card['live']['approvals'][0]['answer'], 'APPROVED')

    def test_3_high_action_denied_is_never_executed(self):
        s, card, ev = self.episode('ep-chain-deny', 'deploy', range(13, 30), 'F06', answer=self.operator('deny'))
        self.assertEqual(self.answered[0], 'deny')
        self.assertEqual((self.pre_ops(), s['executions']), ([], []))
        [a] = s['approvals']
        self.assertEqual((a['answer'], a['decision_hash']), ('DENIED', self.answered[1]))
        self.assertFalse(any(d['executed'] for d in s['decisions']))
        self.assertEqual(s['decisions'][-1]['verdict'], 'NOT_GOVERNED')         # the answered action is not pursued
        self.check_not_recovered_before_backstop()
        [sa] = ev['approvals']
        self.assertEqual((sa['answer'], sa['used'], sa['consistent'], sa['approver_kind']), ('DENIED', False, True, 'local_user'))
        self.assertEqual((ev['verdict'], ev['reasons'], ev['executions'], ev['best_action']),
                         ('NO_EXECUTION', ['NO_LIVE_EXECUTION'], [], None))
        self.assertIs(ev['recovery']['brain_credited_for_recovery'], False)
        self.assertEqual(ev['interventions'], [])
        self.assertEqual(card['live']['approvals'][0]['answer'], 'DENIED')

    def test_4_high_action_nobody_answers_expires(self):
        s, card, ev = self.episode('ep-chain-expire', 'deploy', range(13, 21), 'F06', stop_after_s=800, lane_idle_s=2000)
        self.assertEqual((self.pre_ops(), s['executions']), ([], []))
        [a] = s['approvals']
        self.assertEqual((a['answer'], a['expired_by']), ('EXPIRED', 'APPROVAL_BUDGET'))
        self.assertTrue([d for d in s['decisions'] if d.get('re_governed')], 'the pending decision was re-governed')
        self.check_not_recovered_before_backstop()
        [sa] = ev['approvals']
        self.assertEqual((sa['decision_hash'], sa['answer'], sa['used'], sa['consistent']),
                         (a['decision_hash'], 'EXPIRED', False, True))
        self.assertEqual(sa['answered_at'], sa['budget_at'])
        self.assertAlmostEqual(gv.ts(sa['budget_at']), min(gv.ts(a['expires_at']), BACKSTOP - WINDOW_S), places=2)
        self.assertEqual((ev['verdict'], ev['reasons'], ev['best_action']), ('NO_EXECUTION', ['NO_LIVE_EXECUTION'], None))
        self.assertEqual(ev['counts']['approvals'], {'EXPIRED': 1})
        self.assertEqual(card['live']['approvals'][0]['answer'], 'EXPIRED')

    def test_5_observe_control_executes_nothing_records_and_scores_the_decisions(self):
        s, card, ev = self.episode('ep-chain-observe', 'deploy', range(13, 30), 'F03', mode='observe', drop_events=True)
        self.assertEqual((self.pre_ops(), s['executions'], s['approvals']), ([], [], []))
        acts = [d for d in s['decisions'] if d['decision_hash'] and d['verdict'] != 'NOT_GOVERNED']
        self.assertTrue(acts)
        self.assertFalse(any(d['executed'] for d in s['decisions']))
        led = gv.verified_ledger(s['governance_state'])
        self.assertTrue(all(e['verdict']['effective_mode'] == 'OBSERVE' for e in led if e['kind'] == 'VERDICT'))
        self.assertFalse(os.path.exists(os.path.join(self.paths['connector_state'], 'AUDIT.jsonl')))
        self.check_not_recovered_before_backstop()
        self.assertEqual((ev['verdict'], ev['reasons'], ev['executions'], ev['mode']),
                         ('OBSERVE_CONTROL', ['OBSERVE_MODE_NOTHING_EXECUTED'], [], 'observe'))
        self.assertEqual(len(ev['decisions']), len(s['decisions']))
        scored = [d for d in ev['decisions'] if d['action']]
        self.assertTrue(scored and all(d['appropriateness'] == 'APPROPRIATE' for d in scored))
        self.assertEqual((ev['recovery']['brain_credited_for_recovery'], ev['recovery']['recovered_by']),
                         (False, 'EXPERIMENT_SAFETY_RESTORATION'))
        self.assertIs(card['remediation']['brain_credited_for_recovery'], False)


if __name__ == '__main__':
    unittest.main()
