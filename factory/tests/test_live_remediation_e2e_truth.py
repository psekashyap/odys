"""End to end on a fake cluster: after an attributed remediation the evaluator's truth treats the fault as cleared from the
action's end (item 7), so the post-seal "no action needed" decisions after that instant are graded correct.

    python3 -I -B -m unittest discover -s factory/tests -p test_live_remediation_e2e_truth.py

The chain is test_live_remediation_e2e's (detect, decide, govern, execute on the FakeExecutor, recover in the synthetic world,
seal, score), borrowed method by method from its Chain case (its own scenarios stay in its file and are not re-run here).
Its truth holds the fault to the backstop in the journal (removed_at = deadline = backstop) and carries the harness's
replaced_by_remediation record naming the executed action (INTERFACES §4). Without item 7 the sequence decisions after the
action's end were scored FAULT_ACTIVE: a "no action needed" there was UNJUSTIFIED_INACTION (ACTION_BAD, the decision PARTIAL).
"""
import os
import sys
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
for p in (REPO, HERE):
    if p not in sys.path:
        sys.path.insert(0, p)

import test_live_remediation_e2e as e2e  # noqa: E402  (the chain: its helpers are reused, never edited)
from factory import common, decision_eval as de, decision_eval_executed as dx, governance as gv  # noqa: E402


class Truth(unittest.TestCase):
    """One LOW episode through the whole chain, then the post-seal grading after the action's end."""

    def sequence_evaluation(self, ep):
        run = os.path.join(os.path.dirname(self.out), 'run')
        return common.read_json(os.path.join(run, ep, de.WORK_DIR, de.EVALUATION))

    def test_post_seal_decisions_after_the_action_end_are_graded_correct(self):
        s, card, ev = self.episode('ep-chain-cleared', 'deploy', range(13, 30), 'F03', drop_events=True)
        self.assertEqual(self.pre_ops(), ['rollout_restart'])
        e = self.check_recovery(ev, s)                                   # executed, and the world is back after it
        self.assertEqual((e['attribution']['verdict'], e['attribution']['basis']), ('CREDITED', 'REMEDIATION_RECORD'))
        end = gv.ts(e['finished_at'])                                    # the action's end, as the connector audit journaled it
        seq = self.sequence_evaluation('ep-chain-cleared')
        # the truth: the journal still says the fault was removed at its backstop; the attributed action cleared it at its end
        tr = seq['truth']
        self.assertEqual(gv.ts(tr['removed_at']), gv.ts(e2e.synth.iso(e2e.BACKSTOP)))
        rc = tr['remediation_clearing']
        self.assertEqual((rc['applies'], rc['resolved'], rc['steps'][0]['kind'], rc['steps'][0]['end_source']),
                         (True, True, 'REPLACED_BY_REMEDIATION', 'CONNECTOR_AUDIT'))
        self.assertEqual(gv.ts(tr['fault_cleared_at']), end)
        self.assertEqual(ev['timing']['remediation_clearing'], rc)       # the live evaluation scores on the same truth
        # every post-seal "no action needed" after the action's end: the fault is over, the inaction justified, the decision PASS
        after = [r for r in seq['decisions'] if gv.ts(r['data_cutoff']) > end]
        idle = [r for r in after if r['outcome'] == 'NO_ACTION_NEEDED']
        self.assertTrue(idle, 'the post-seal Brain said "no action needed" after the action ended: %s' % [r['outcome'] for r in after])
        for r in after:
            with self.subTest(index=r['index'], outcome=r['outcome']):
                self.assertEqual(r['phase'], 'AFTER_FAULT_REMOVAL')
                if r['outcome'] == 'NO_ACTION_NEEDED':
                    self.assertEqual((r['action']['inaction']['verdict'], r['action_class']['class']),
                                     ('JUSTIFIED_INACTION_AFTER_FAULT_REMOVAL', 'GOOD'))
                    self.assertEqual(r['verdict'], 'PASS', r['reasons'])
                else:        # a remediation after the clearing follows the after-removal rule (lagged / unneeded), as today
                    self.assertIn(r['action']['verdict'], (de.LAG_VERDICT, de.RESOLVED_VERDICT, 'UNNEEDED_AFTER_FAULT_REMOVAL'))
        # the sequence scorecard: no "no action needed" decision makes it PARTIAL
        weak = [r for r in seq['decisions'] if r['verdict'] != 'PASS']
        self.assertFalse([r['index'] for r in weak if r['outcome'] == 'NO_ACTION_NEEDED'], [(r['index'], r['reasons']) for r in weak])
        self.assertEqual(card['verdict'], seq['overall'])
        if seq['overall'] != 'PASS':
            self.assertTrue(weak, 'a sequence short of PASS names the decisions that made it so')
        # the live evaluation grades its own decisions on the same phase boundary
        it, live_decs = dx.load_live_intake(os.path.join(os.path.dirname(self.out), 'run', 'ep-chain-cleared', de.WORK_DIR))
        for row in ev['decisions']:
            d = live_decs.get(row['index'])
            if isinstance(d, dict):
                cut = gv.ts(d.get('data_cutoff') or d.get('decided_at'))
                self.assertEqual(row['phase'], 'AFTER_FAULT_REMOVAL' if cut > end else de.phase_at(cut, tr), row['decision_id'])
        # the control: the same truth without the harness's record is the backstop removal, and the same decisions are FAULT_ACTIVE
        ends = dx.live_action_ends(it)
        self.assertEqual(ends[0]['source'], 'CONNECTOR_AUDIT')
        bare = e2e.tde.synthetic_truth(family='F03', target='svc-002', applied=e2e.synth.iso(e2e.ONSET),
                                       removed=e2e.synth.iso(e2e.BACKSTOP), episode='ep-chain-cleared')
        bare = de.remediation_clearing(bare, ends)
        self.assertNotIn('fault_cleared_at', bare)
        self.assertTrue(all(de.phase_at(gv.ts(r['data_cutoff']), bare) == 'FAULT_ACTIVE' for r in after))


for _k, _v in vars(e2e.Chain).items():           # borrow the chain (setUp, connector, put_view, episode, seal_and_score, ...)
    if not _k.startswith(('test', '__')) and _k not in vars(Truth):
        setattr(Truth, _k, _v)


if __name__ == '__main__':
    unittest.main()
