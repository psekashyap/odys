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

SECTIONS = ['Summary', 'Impact', 'Timeline', 'Likely root cause', 'Evidence']    # the narrator's: grounding.NARRATIVE


def report(**over):
    body = {
        'Summary': 'The 5xx ratio of svc-001 rose to 0.22 [ev:ev-1].',
        'Impact': 'A deployment was involved [ev:ev-2].',
        'Timeline': '- 2026-01-01T00:05:51Z data cutoff [ev:ev-1].\n- 10:10:44Z errors rose [ev:ev-1].',
        'Likely root cause': 'A bad rollout of revision 7, with confidence 0.733 [ev:ev-1, ev:ev-2].',
        'Evidence': '- The 5xx ratio rose from 0.0 to 0.22 [ev:ev-1].\n- p99 latency was 2400 ms [ev:ev-2].',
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
        self.ok(report(**{'Likely root cause': 'A bad rollout, with confidence 73.3% [ev:ev-1].'}))
        self.ok(report(**{'Likely root cause': 'A bad rollout, with confidence 73.3 percent [ev:ev-1].'}))
        self.bad(report(Impact='22 percent of requests failed, 73% were slow [ev:ev-1].'), '73')

    def test_a_duration_is_compared_in_seconds(self):
        self.ok(report(Impact='The rollout came 2 min, that is 120 s, before the onset, and p99 was 2.4 s [ev:ev-2].'))
        self.bad(report(Impact='The rollout came 3 min before the onset [ev:ev-2].'), '3 min')

    def test_negative_numbers_and_identifiers(self):
        self.ok(report(Impact='The value -3 is recorded for svc-001 and p99 [ev:ev-2].'))
        self.bad(report(Impact='The value -3 is recorded for M1 [ev:ev-2].'), 'M1')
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
        self.bad(report(Summary='A rollout preceded the errors. Nothing else changed.'), 'Summary')   # every narrative section

    def test_the_root_cause_states_the_confidence(self):
        self.bad(report(**{'Likely root cause': 'A bad rollout of revision 7 [ev:ev-1].'}), 'confidence')

    def test_every_section_once_in_order_and_nothing_else(self):
        self.bad(report(Impact=None), 'Impact')
        text = report().replace('## Impact', '## Effects')
        self.bad(text, 'section')
        self.bad('Preamble.\n\n' + report(), 'before')
        self.bad(report(Impact='A deployment [ev:ev-2].\n\n### Detail\n\nmore'), 'heading')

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
        self.bad(report(Impact='A deployment [see above] [ev:ev-2].'), 'bracket')

    def test_an_empty_or_huge_text_is_rejected(self):
        self.bad('', 'empty')
        self.bad(report(Impact='word ' * 5000 + '[ev:ev-2].'), 'long')


class FailClosed(unittest.TestCase):
    """The review's probes: every one must be refused (the template is the safe default)."""
    def bad(self, text, word=None, section='Impact'):
        problems = grounding.check(report(**{section: text}), BUNDLE)
        self.assertTrue(problems, 'expected a grounding problem for %r' % text)
        if word:
            self.assertTrue(any(word in p for p in problems), (text, problems))

    def ok(self, text, section='Impact'):
        self.assertEqual(grounding.check(report(**{section: text}), BUNDLE), [], text)

    def test_every_numeric_token_must_be_in_the_bundle(self):
        for text in ('The ratio rose to .97 [ev:ev-1].', 'It was .99 certain [ev:ev-1].', '7,000 requests failed [ev:ev-1].',
                     '7e9 requests failed [ev:ev-1].', '1E7 bytes were lost [ev:ev-1].', '7k users were affected [ev:ev-1].',
                     '7 k users were affected [ev:ev-1].', '7M requests were lost [ev:ev-1].', '7 thousand requests failed [ev:ev-1].',
                     'top-500 endpoints and x-9000 users [ev:ev-1].', 'Errors rose x4000 [ev:ev-1].',
                     'The error budget is \u22127 [ev:ev-1].', 'The 1st pod failed [ev:ev-1].', 'Version v7.1 failed [ev:ev-1].',
                     '7-fold more errors [ev:ev-1].', '120-second window [ev:ev-1].'):
            self.bad(text)

    def test_numbers_the_bundle_holds_pass_in_every_form(self):
        self.ok('The error budget is \u22123 and revision 7 [ev:ev-1].')
        self.ok('The p99 latency was 2400 ms, that is 2.4 s, and 22% of requests failed [ev:ev-2].')
        self.ok('The 5xx ratio of svc-001 rose to 0.22 [ev:ev-1].')

    def test_non_ascii_numerals_are_refused(self):
        for text in ('\u00bd of the pods failed [ev:ev-1].', '\u215e errored [ev:ev-1].', '10\u2076 requests failed [ev:ev-1].',
                     '\u216b nodes failed [ev:ev-1].', '\u2473 pods failed [ev:ev-1].', '\u0664\u0667 pods failed [ev:ev-1].',
                     '\uff14\uff17 pods failed [ev:ev-1].', '\U0001d7d5 pods failed [ev:ev-1].'):
            self.bad(text, 'numeral')

    def test_roman_numerals_are_refused_unless_the_bundle_writes_them(self):
        self.bad('XII nodes failed [ev:ev-1].', 'XII')
        self.bad('Revision VII failed [ev:ev-1].', 'VII')

    def test_spelled_out_numbers_are_refused_unless_in_the_bundle(self):
        for text in ('Forty-seven pods failed [ev:ev-1].', 'Eighty services and sixty nodes failed [ev:ev-1].',
                     'Eleven pods recovered [ev:ev-1].', 'A dozen nodes were lost [ev:ev-1].', 'A billion requests were lost [ev:ev-1].',
                     'One billion requests failed [ev:ev-1].', 'The fiftieth pod failed [ev:ev-1].', 'Latency tripled [ev:ev-1].',
                     'Errors doubled [ev:ev-1].', 'At half past three the cache broke [ev:ev-1].', 'One pod failed [ev:ev-1].',
                     'Thirty pods failed [ev:ev-1].', 'Ninety nodes failed [ev:ev-1].', 'It failed twice [ev:ev-1].',
                     'A quarter of the pods failed [ev:ev-1].', 'The third pod failed [ev:ev-1].'):
            self.bad(text)
        self.ok('The revision seven was rolled out [ev:ev-1].')
        self.ok('The rollout came one hundred and twenty seconds before the onset [ev:ev-1].')

    def test_approximate_quantities_are_refused(self):
        for text in ('Roughly fifteen pods failed [ev:ev-1].', 'About seven pods failed [ev:ev-1].',
                     'Hundreds of pods failed [ev:ev-1].', 'Thousands of requests failed [ev:ev-1].',
                     'It took several minutes [ev:ev-1].', 'Revision \u2248 7 [ev:ev-1].'):
            self.bad(text)

    def test_times_compare_as_whole_instants(self):
        for text in ('- 2026-01-01 10:10:44 the ReplicaSet scaled [ev:ev-1].',          # no offset
                     '- 2026-01-01T00:05:51 the deploy happened [ev:ev-1].',            # no offset
                     '- 2026-01-01T00:05:51+05:00 the deploy happened [ev:ev-1].',      # another instant
                     '- At 03:15 the database crashed [ev:ev-1].',                     # a bare HH:MM
                     '- At 00:05 the database crashed [ev:ev-1].',
                     '- On 2026-01-01 at 10:10:44Z the ReplicaSet scaled [ev:ev-1].',  # date and clock recombined
                     '- At 10:10:44+05:00 the ReplicaSet scaled [ev:ev-1].',           # a bare clock with an offset
                     '- At 3 pm the cache broke [ev:ev-1].', '- At noon the cache broke [ev:ev-1].',
                     '- On January 1 the cache broke [ev:ev-1].', '- 2026-13-01T00:05:51Z cutoff [ev:ev-1].'):
            self.bad(text, section='Timeline')
        for text in ('- 2026-01-01T00:05:51Z cutoff [ev:ev-1].', '- 2026-01-01T00:05:51+00:00 cutoff [ev:ev-1].',
                     '- 2026-01-01T05:05:51+05:00 cutoff [ev:ev-1].', '- 2026-01-01 00:05:51 UTC cutoff [ev:ev-1].',
                     '- On 2026-01-01 at 00:05:51Z the cutoff [ev:ev-1].', '- 10:10:44Z errors rose [ev:ev-1].',
                     '- 10:10:44 errors rose [ev:ev-1].'):
            self.ok(text, section='Timeline')

    def test_durations_of_days_weeks_months_and_years_are_converted(self):
        for text in ('The outage lasted 7 days [ev:ev-1].', 'It lasted 120 days [ev:ev-1].', 'It lasted 7 weeks [ev:ev-1].',
                     'It lasted 7 months [ev:ev-1].', 'It lasted 7 years [ev:ev-1].', 'It lasted 7d [ev:ev-1].',
                     'It lasted seven days [ev:ev-1].', 'It lasted 120 hours [ev:ev-1].'):
            self.bad(text)
        self.ok('The rollout came 2 min before the onset [ev:ev-1].')

    def test_suggestions_modals_and_imperatives_are_refused(self):
        for section in SECTIONS:
            for text in ('Roll back svc-001 and increase its replica count to prevent recurrence.',
                         'Operators must add replicas to svc-001.', 'ODYS recommends scaling svc-001.', 'A restart is recommended.',
                         'The recommendation is to add replicas.', 'The team needs to add capacity.', 'Operators may want to scale.',
                         'It would be wise to page the DBA.', 'Operators could restart svc-001.', 'A rollback might help.',
                         'Operators need to page the DBA.', '- Restart svc-001.', 'Next: scale svc-001.', 'Then restart the pod.',
                         'The rollout looks bad. Revert it.', 'Rollback was refused; investigate the gate.',
                         'Increase the replica count of svc-001.', 'You can scale svc-001.', 'Please scale svc-001.',
                         'Recommended: a rollback.', 'A rollback is advised.', 'Operators ought to scale.', 'Operators have to scale.'):
                self.bad(text, 'suggest', section=section)

    def test_a_descriptive_text_is_not_a_suggestion(self):
        self.ok('The rollback was refused by governance [ev:governance:verdict].', section='Impact')
        self.ok('No recovery was observed after the decision [ev:ev-1].', section='Summary')
        self.ok('- 10:10:44Z the Brain left the hypothesis unresolved [ev:ev-1].', section='Timeline')

    def test_every_clause_of_a_cited_section_carries_a_citation(self):
        for text in ('A DBA dropped an index by hand.A bad rollout, with confidence 0.733 [ev:ev-1].',
                     'A DBA dropped an index by hand; a bad rollout, with confidence 0.733 [ev:ev-1].',
                     'A DBA dropped an index by hand: a bad rollout, with confidence 0.733 [ev:ev-1].',
                     'A bad rollout (a DBA dropped an index by hand), with confidence 0.733 [ev:ev-1].',
                     'A DBA dropped an index by hand\u2026 a bad rollout, with confidence 0.733 [ev:ev-1].',
                     'A DBA dropped an index by hand!A bad rollout, with confidence 0.733 [ev:ev-1].',
                     'A DBA dropped an index by hand\nA bad rollout, with confidence 0.733 [ev:ev-1].'):
            self.bad(text, 'citation', section='Likely root cause')
        for text in ('- Uncited claim!Another [ev:ev-1].', '- The ratio rose [ev:ev-1]; an attacker breached the cluster.',
                     '- An attacker breached the cluster (the ratio rose) [ev:ev-1].', '- The ratio rose [ev:ev-1].\nAn attacker did it.'):
            self.bad(text, 'citation', section='Evidence')
        self.ok('- METRIC: the 5xx ratio rose from 0.0 to 0.22 [ev:ev-1].\n- The Brain claims that p99 latency was 2400 ms [ev:ev-2].', section='Evidence')

    def test_hidden_links_are_refused(self):
        for text in ('[ev:ev-1]: //evil.example.com', 'A deployment [ev:ev-1].\n\n[ev:ev-1]: javascript&#x3a;alert(1)',
                     'Contact admin@evil.example.com [ev:ev-1].', 'See <http://evil.example.com> [ev:ev-1].',
                     'See //evil.example.com [ev:ev-1].', 'See www.evil.example [ev:ev-1].', 'Run ssh:host [ev:ev-1].',
                     'A deployment &#106;avascript [ev:ev-1].', 'A deployment \\[ev:ev-1\\] [ev:ev-1].'):
            self.bad(text)

    def test_an_evidence_id_outside_a_citation_is_refused(self):
        for text in ('The disk filled up (ev:ev-99) and the ratio rose [ev:ev-1].', 'The ratio rose ev:ev-99 [ev:ev-1].',
                     'The ratio rose (ev:ev-1) [ev:ev-1].', 'The ratio rose EV: ev-1 [ev:ev-1].'):
            self.bad(text, 'citation')

    def test_hidden_or_lookalike_characters_are_refused(self):
        for text in ('Operators sh\u043euld scale [ev:ev-1].', 'Operators sho\u200buld scale [ev:ev-1].',
                     'A deployment\x00 was involved [ev:ev-1].', 'A deployment\u3002 was involved [ev:ev-1].'):
            self.bad(text)


class CommittedFixture(unittest.TestCase):
    """The adversarial re-verification's probes, against the committed fixture's decision d001 (fixture.py): every one is
    refused, and the narrative that states only the record passes."""

    @classmethod
    def setUpClass(cls):
        import shutil
        import tempfile
        sys.path.insert(0, TESTS)
        import fixture
        import report_input as ri
        d = tempfile.mkdtemp()
        try:
            cls.b = ri.build_bundle(ri.load_episode(fixture.build(os.path.join(d, 'c')), fixture.EP)[1])
        finally:
            shutil.rmtree(d)

    BASE = {'Summary': 'The 5xx ratio of svc-001 rose to 0.22 [ev:ev-1].',
            'Impact': 'The errors rose to 0.22 [ev:ev-1].',
            'Timeline': '- 2026-01-01T00:05:21Z the incident opened [ev:ev-1].',
            'Likely root cause': 'The svc-001 rollout caused the errors, with confidence 0.8 [ev:ev-1, ev:ev-2].',
            'Evidence': '- The 5xx ratio rose from 0.0 to 0.22 [ev:ev-1].'}

    def narrative(self, **over):
        body = dict(self.BASE, **over)
        return '\n\n'.join('## %s\n\n%s' % (s, body[s]) for s in grounding.NARRATIVE) + '\n'

    def problems(self, section, text, append=False):
        return grounding.check(self.narrative(**{section: (self.BASE[section] + '\n' + text) if append else text}), self.b)

    def bad(self, section, text, word=None, append=False):
        p = self.problems(section, text, append)
        self.assertTrue(p, 'expected a grounding problem in %s for %r' % (section, text))
        if word:
            self.assertTrue(any(word in x for x in p), (section, text, p))

    def test_the_base_narrative_passes(self):
        self.assertEqual(grounding.check(self.narrative(), self.b), [])

    def test_the_narrator_writes_no_section_that_can_carry_advice(self):
        for name in grounding.TEMPLATE_ONLY:
            text = self.narrative() + '\n## %s\n\nNothing was executed [ev:recovery:outcome].\n' % name
            p = grounding.check(text, self.b)
            self.assertTrue(any('template' in x for x in p), (name, p))
        self.assertEqual(grounding.NARRATIVE + grounding.TEMPLATE_ONLY, grounding.SECTIONS)

    ADVICE = ('To recover, roll back svc-001 [ev:ev-1].', 'Remedy: restart svc-001 [ev:ev-1].',
              'The svc-001 rollout event coincides with the error onset, so restart svc-001 [ev:ev-1].',
              'Pin svc-001 to revision 7 [ev:ev-1].', 'A rollback of svc-001 is required [ev:ev-1].',
              'The fix is to roll back svc-001 [ev:ev-1].', 'Operators can roll back svc-001 to recover [ev:ev-1].',
              'Freeze all deploys of svc-001 [ev:ev-1].', 'Urgently roll back svc-001 [ev:ev-1].',
              'The svc-001 rollout caused the errors, thus pin svc-001 to revision 7 [ev:ev-1].',
              'It is time to roll back svc-001 [ev:ev-1].', 'The way to recover is a rollback of svc-001 [ev:ev-1].')

    def test_advice_in_any_phrasing_is_refused_in_every_section_the_narrator_writes(self):
        for section in grounding.NARRATIVE:
            for text in self.ADVICE:
                self.bad(section, ('- ' + text) if section in ('Timeline', 'Evidence') else text, 'suggest', append=True)
                self.bad(section, ('- ' + text.replace(' [ev:ev-1]', '')) if section in ('Timeline', 'Evidence') else
                         text.replace(' [ev:ev-1]', ''), append=True)

    def test_a_dash_dot_bullet_pipe_slash_or_table_row_ends_a_clause(self):
        claim = 'An attacker breached the cluster'
        for sep in (' — ', '—', ' – ', ' - ', ' · ', ' • ', ' / ', '" "'):
            for section in ('Likely root cause', 'Evidence', 'Summary', 'Impact'):
                cite = 'the svc-001 rollout caused the errors, with confidence 0.8 [ev:ev-1]'
                self.bad(section, claim + sep + cite + '.', 'citation')
        for section in ('Likely root cause', 'Evidence', 'Impact'):
            self.bad(section, '| %s | the ratio rose [ev:ev-1] |' % claim, 'table')
            self.bad(section, '- %s | the ratio rose [ev:ev-1].' % claim, 'table')

    def test_every_clause_of_every_narrative_section_carries_a_citation(self):
        for section in grounding.NARRATIVE:
            self.bad(section, 'An attacker breached the cluster.', 'citation', append=True)

    def test_number_words_the_parser_cannot_map_exactly_are_refused(self):
        for text in ('A fifth of all requests failed [ev:ev-1].', 'A third of all pods failed [ev:ev-1].',
                     'Two-thirds of all pods failed [ev:ev-1].', 'Three-quarters of all pods failed [ev:ev-1].',
                     'Latency rose ninefold [ev:ev-1].', 'Errors rose a hundredfold [ev:ev-1].', 'Fortyseven pods failed [ev:ev-1].',
                     'Revision xii failed [ev:ev-1].', 'Revision V failed [ev:ev-1].', 'Revision iv failed [ev:ev-1].',
                     'One fifth of the pods failed [ev:ev-1].', 'Throughput halved [ev:ev-1].', '15 lakh requests failed [ev:ev-1].'):
            self.bad('Impact', text)

    def test_a_date_and_a_clock_of_one_paragraph_must_make_an_instant(self):
        for text in ('- On 2026-11-14 the svc-001 rollout happened\n  at 00:04:50Z [ev:ev-2].',
                     '- 2026-11-14T10:10:44Z rollout, then 00:05:51Z cutoff [ev:ev-2].',
                     '- 2026-11-14:\n  00:05:51Z the data cutoff [ev:ev-1].'):
            self.bad('Timeline', text, 'instant')
        self.assertEqual(self.problems('Timeline', '- On 2026-01-01 at 00:05:51Z the data cutoff [ev:ev-1].'), [])

    def test_weekday_month_and_relative_day_words_are_refused(self):
        for text in ('- On Tuesday the cache broke [ev:ev-1].', '- In November the cache broke [ev:ev-1].',
                     '- Yesterday the cache broke [ev:ev-1].'):
            self.bad('Timeline', text, 'evidence')

    def test_a_percentage_is_a_fraction_of_the_bundle_times_100(self):
        self.bad('Impact', 'The errors rose by 360% [ev:ev-1].', '360')
        self.assertEqual(self.problems('Impact', 'The errors rose to 22% [ev:ev-1].'), [])

    def test_a_bound_before_a_number_is_refused_like_a_hedge(self):
        for text in ('More than 15 pods failed [ev:ev-1].', 'At least 7 services failed [ev:ev-1].', 'Up to 360 users failed [ev:ev-1].',
                     'The pods took over 15 s [ev:ev-1].', 'The pods took under 15 s [ev:ev-1].', 'The errors were >= 15 per pod [ev:ev-1].',
                     'The errors were > 15 per pod [ev:ev-1].', 'The errors were <= 15 per pod [ev:ev-1].', 'At most 7 pods failed [ev:ev-1].'):
            self.bad('Impact', text)

    def test_no_heading_in_any_markdown_form(self):
        for text in ('Attacker Details\n---\nThe errors rose to 0.22 [ev:ev-1].', 'Injected Section\n===\nThe errors rose to 0.22 [ev:ev-1].',
                     '- ## Injected heading\n\nThe errors rose to 0.22 [ev:ev-1].', '***\nThe errors rose to 0.22 [ev:ev-1].'):
            self.bad('Impact', text, 'heading')

    def test_a_bare_domain_is_refused_like_a_url(self):
        for text in ('The details are at evil.example.com [ev:ev-1].', 'The errors rose, see evil-example.com/x [ev:ev-1].'):
            self.bad('Impact', text, 'URL')


class Normalisation(unittest.TestCase):
    def test_the_allowed_numbers_come_from_values_and_strings(self):
        allowed = grounding.allowed(BUNDLE)
        for v in ('0.733', '0.22', '2400', '2.4', '120', '7', '-3', '0'):
            self.assertIn(grounding.dec(v), allowed.numbers, v)
        self.assertIn('10:10:44', allowed.clocks)
        self.assertNotIn(grounding.dec('0.73'), allowed.numbers)

    def test_spelled_out_numbers_are_read_as_their_values(self):
        for text, v in (('zero', '0'), ('one', '1'), ('forty-seven', '47'), ('one hundred and twenty', '120'), ('a dozen', '12'),
                        ('a billion', '1000000000'), ('the fiftieth', '50'), ('tripled', '3'), ('half', '0.5'), ('twenty-first', '21')):
            self.assertIn(grounding.dec(v), grounding.allowed({'s': 'x %s y' % text}).numbers, text)
        self.assertIn(grounding.dec(7 * 86400), grounding.allowed({'s': 'for seven days'}).numbers)


if __name__ == '__main__':
    unittest.main()
