"""The grounding check an LLM-written incident report must pass before it is shown (stdlib only).

    python3 -I -B apps/odys-reports/tests/test_grounding.py
"""
import os
import sys
import unittest

TESTS = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(TESTS))
import grounding  # noqa: E402

BUNDLE = {
    'decision': {'confidence': {'value': 0.733, 'evidence_grade': 'MODERATE'}, 'data_cutoff': '2026-01-01T00:05:51Z'},
    'evidence': [{'id': 'ev-1', 'kind': 'METRIC', 'summary': 'svc-001 5xx ratio rose from 0.0 to 0.22 after 10:10:44Z'},
                 {'id': 'ev-2', 'kind': 'K8S_STATUS', 'summary': 'p99 latency 2400 ms'},
                 {'id': 'governance:verdict', 'kind': 'GOVERNANCE_VERDICT', 'summary': 'REFUSED'}],
    'bundle': {'deploy_risk': {'seconds_before_onset': 120, 'revision': 7}, 'blast': -3},
}

SECTIONS = ['Summary', 'Impact', 'Timeline', 'Likely root cause', 'Evidence', 'Actions taken and rejected', 'Recovery',
            'Open questions']


def report(**over):
    body = {
        'Summary': 'The 5xx ratio of svc-001 rose to 0.22 [ev:ev-1].',
        'Impact': 'One deployment was involved [ev:ev-2].',
        'Timeline': '- 2026-01-01T00:05:51Z data cutoff.\n- 10:10:44Z errors rose [ev:ev-1].',
        'Likely root cause': 'A bad rollout of revision 7, with confidence 0.733 [ev:ev-1, ev:ev-2].',
        'Evidence': '- The 5xx ratio rose from 0.0 to 0.22 [ev:ev-1].\n- p99 latency was 2400 ms [ev:ev-2].',
        'Actions taken and rejected': 'The rollback was refused by governance [ev:governance:verdict].',
        'Recovery': 'No recovery was observed.',
        'Open questions': 'None recorded.',
    }
    body.update(over)
    return '\n\n'.join('## %s\n\n%s' % (s, body[s]) for s in SECTIONS if body.get(s) is not None) + '\n'


class Grounding(unittest.TestCase):
    def ok(self, text):
        self.assertEqual(grounding.check(text, BUNDLE), [])

    def bad(self, text, word):
        problems = grounding.check(text, BUNDLE)
        self.assertTrue(problems, 'expected a grounding problem')
        self.assertTrue(any(word in p for p in problems), problems)

    def test_a_grounded_report_passes(self):
        self.ok(report())

    def test_a_citation_of_an_id_the_bundle_does_not_hold_is_rejected(self):
        self.bad(report(Evidence='- The ratio rose [ev:ev-9].'), 'ev-9')

    def test_a_number_the_bundle_does_not_hold_is_rejected(self):
        self.bad(report(Impact='Three hundred users? No: 300 requests failed [ev:ev-2].'), '300')

    def test_rounding_is_rejected(self):
        self.bad(report(**{'Likely root cause': 'A bad rollout, with confidence 0.73 [ev:ev-1].'}), '0.73')

    def test_a_percentage_is_the_fraction_times_100_exactly(self):
        self.ok(report(**{'Likely root cause': 'A bad rollout, with confidence 73.3% (0.733) [ev:ev-1].'}))
        self.bad(report(Impact='22 percent of requests failed, 73% were slow [ev:ev-1].'), '73')

    def test_a_duration_is_compared_in_seconds(self):
        self.ok(report(Impact='The rollout came 2 min (120 s) before the onset; p99 was 2.4 s [ev:ev-2].'))
        self.bad(report(Impact='The rollout came 3 min before the onset [ev:ev-2].'), '3 min')

    def test_negative_numbers_and_identifiers(self):
        self.ok(report(Impact='The value -3 is recorded for svc-001 and M1 [ev:ev-2].'))
        self.bad(report(Impact='The value -4 is recorded [ev:ev-2].'), '-4')

    def test_spelled_out_numbers_and_hedges_are_checked(self):
        self.bad(report(Impact='Twelve pods restarted [ev:ev-2].'), 'twelve')
        self.bad(report(Impact='The ratio rose to roughly 0.22 [ev:ev-1].'), 'approximate')
        self.bad(report(Impact='The ratio rose to ~0.22 [ev:ev-1].'), 'approximate')

    def test_timestamps_and_clock_times_must_appear_in_the_bundle(self):
        self.ok(report(Timeline='- 2026-01-01T00:05:51.000Z cutoff [ev:ev-1].'))
        self.bad(report(Timeline='- 2026-01-01T00:06:51Z cutoff [ev:ev-1].'), '2026-01-01T00:06:51Z')
        self.bad(report(Timeline='- 10:11:44Z errors [ev:ev-1].'), '10:11:44')

    def test_every_sentence_of_evidence_and_root_cause_needs_a_citation(self):
        self.bad(report(Evidence='- The ratio rose [ev:ev-1]. It stayed high.'), 'Evidence')
        self.bad(report(**{'Likely root cause': 'A bad rollout, with confidence 0.733.'}), 'Likely root cause')
        self.ok(report(Summary='A rollout preceded the errors. Nothing else changed.'))

    def test_the_root_cause_states_the_confidence(self):
        self.bad(report(**{'Likely root cause': 'A bad rollout of revision 7 [ev:ev-1].'}), 'confidence')

    def test_every_section_once_in_order_and_nothing_else(self):
        self.bad(report(Recovery=None), 'Recovery')
        text = report().replace('## Impact', '## Effects')
        self.bad(text, 'section')
        self.bad('Preamble.\n\n' + report(), 'before')
        self.bad(report(Impact='One deployment [ev:ev-2].\n\n### Detail\n\nmore'), 'heading')

    def test_markup_links_and_urls_are_rejected(self):
        for text, word in (('<b>bold</b> [ev:ev-1].', 'HTML'), ('see [the log](http://x) [ev:ev-1].', 'link'),
                           ('see https://example.test [ev:ev-1].', 'URL'), ('`code` [ev:ev-1].', 'code'),
                           ('![img](x) [ev:ev-1].', 'link'), ('javascript:alert(0) [ev:ev-1].', 'URL'),
                           ('&lt;script&gt; [ev:ev-1].', 'HTML')):
            self.bad(report(Impact=text), word)

    def test_a_suggestion_is_rejected(self):
        for text in ('Operators should roll back [ev:ev-1].', 'We recommend a rollback [ev:ev-1].',
                     'Consider scaling svc-001 [ev:ev-1].', 'Next steps: roll back [ev:ev-1].', 'I suggest a rollback [ev:ev-1].'):
            self.bad(report(Impact=text), 'suggest')

    def test_a_bracket_that_is_not_a_citation_is_rejected(self):
        self.bad(report(Impact='One deployment [see above] [ev:ev-2].'), 'bracket')

    def test_an_empty_or_huge_text_is_rejected(self):
        self.bad('', 'empty')
        self.bad(report(Impact='word ' * 5000 + '[ev:ev-2].'), 'long')


class Normalisation(unittest.TestCase):
    def test_the_allowed_numbers_come_from_values_and_strings(self):
        allowed = grounding.allowed(BUNDLE)
        for v in ('0.733', '0.22', '2400', '2.4', '120', '7', '-3', '0'):
            self.assertIn(grounding.dec(v), allowed.numbers, v)
        self.assertIn('10:10:44', allowed.clocks)
        self.assertNotIn(grounding.dec('0.73'), allowed.numbers)


if __name__ == '__main__':
    unittest.main()
