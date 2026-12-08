"""The deterministic template report (no LLM) (stdlib only).

    python3 -I -B apps/odys-reports/tests/test_template.py
"""
import os
import shutil
import sys
import tempfile
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(TESTS))
sys.path.insert(0, TESTS)
import fixture  # noqa: E402
import grounding  # noqa: E402
import report_input as ri  # noqa: E402
import template  # noqa: E402


class Template(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.d = tempfile.mkdtemp()
        items = ri.load_episode(fixture.build(os.path.join(cls.d, 'c')), fixture.EP)
        cls.bundles = [ri.build_bundle(i) for i in items]

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.d)

    def test_the_live_loop_s_actions_and_approvals_are_stated_from_its_record(self):
        out = fixture.build(os.path.join(self.d, 'live'))
        fixture.live(out)
        b = ri.build_bundle(ri.load_episode(out, fixture.EP)[0])
        tail = template.tail(b)
        self.assertIn('- Live action executed: restart on deployment/checkout, outcome SUCCEEDED, from 2026-11-14T10:12:00Z to '
                      '2026-11-14T10:12:04Z [ev:live:loop].', tail)
        self.assertIn('- Live approval request opened at 2026-11-14T10:14:00Z: DENIED at 2026-11-14T10:15:30Z [ev:live:loop].', tail)
        self.assertIn('- The live loop ended with LANE_ENDED at 2026-11-14T10:32:00Z [ev:live:loop].', tail)
        self.assertIn('this report credits no action with it', tail)
        self.assertNotIn('Live action', template.tail(self.bundles[0]))      # no live record: nothing about it

    def test_the_actions_section_states_the_action_basis_and_each_streams_earned_authority(self):
        b = self.bundles[1]
        tail = template.tail(b)
        self.assertIn('- Action basis: RULE_EVIDENCE', tail)
        self.assertIn('- Model authority: M1 (M1-RULES-V2-SC-CORE-N2R) at ADVISE', tail)
        self.assertIn('- Models counted in the confidence: 0', tail)

    def test_the_report_is_the_narrative_then_the_sections_only_the_template_writes(self):
        for b in self.bundles:
            text = template.render(b)
            self.assertEqual(text, template.compose(template.narrative(b), b))
            heads = [line[3:] for line in text.split('\n') if line.startswith('## ')]
            self.assertEqual(tuple(heads), grounding.SECTIONS)
            self.assertEqual([line[3:] for line in template.narrative(b).split('\n') if line.startswith('## ')], list(grounding.NARRATIVE))
        llm = '## Summary\n\nWritten by the narrator [ev:ev-1].\n'
        shown = template.compose(llm, self.bundles[1])
        self.assertTrue(shown.startswith(llm.rstrip('\n') + '\n\n## Actions taken and rejected\n'))
        self.assertEqual(shown.split('## Actions taken and rejected')[1], template.render(self.bundles[1]).split('## Actions taken and rejected')[1])

    def test_the_template_is_deterministic(self):
        self.assertEqual(template.render(self.bundles[1]), template.render(self.bundles[1]))

    def test_it_states_the_root_cause_with_its_confidence_the_rejected_action_and_the_refusal(self):
        text = template.render(self.bundles[1])
        root = text.split('## Likely root cause')[1].split('## Evidence')[0]
        self.assertIn('the new svc-001 rollout introduced the errors', root)
        self.assertIn('0.8', root)
        actions = text.split('## Actions taken and rejected')[1].split('## Recovery')[0]
        self.assertIn('a restart keeps the faulty revision', actions)
        self.assertIn('APPROVAL_REQUIRED', actions)
        self.assertIn('[ev:governance:verdict]', actions)

    def test_open_questions_name_what_odys_left_unresolved(self):
        text = template.render(self.bundles[1])
        oq = text.split('## Open questions')[1]
        self.assertIn('MODEL_HEALTH', oq)
        self.assertIn('NO_MODEL_EVIDENCE', oq)

    def test_neither_the_report_nor_the_llm_prompt_names_the_scenario(self):
        """Which scenario ran is evaluator truth: the report is built from the Brain's sealed records only, so neither the
        template nor the prompt the LLM gets can name it, by its plain name (factory/scenario_names.py) or by its code."""
        import json
        import re
        sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.dirname(TESTS))))
        from factory import scenario_names
        import providers
        # the plain control name 'healthy' is ordinary report vocabulary (a service reads healthy): the hyphenated control
        # names and the control codes still may not appear
        names = [n for n in scenario_names.NAMES if n != 'healthy']
        words = re.compile(r'(?<![\w-])(%s)(?![\w-])' % '|'.join(re.escape(w) for w in names + list(scenario_names.CODES)))
        for b in self.bundles:
            for shown in (template.render(b), json.dumps(providers.build_prompt(b), sort_keys=True), json.dumps(b, sort_keys=True)):
                self.assertEqual(words.findall(shown), [])

    def test_a_decision_without_a_verdict_says_so(self):
        b = dict(self.bundles[0], governance=None, evidence=[e for e in self.bundles[0]['evidence'] if e['id'] != 'governance:verdict'])
        text = template.render(b)
        self.assertIn('No governance verdict was recorded', text)


if __name__ == '__main__':
    unittest.main()
