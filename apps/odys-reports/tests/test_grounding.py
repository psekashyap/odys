"""The strict per-sentence grounding check an LLM-written incident report must pass before it is shown (stdlib only).

    python3 -I -B apps/odys-reports/tests/test_grounding.py
"""
import json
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

# A narrative of the committed fixture's decision d000 that states only what its cited evidence writes.
GROUNDED = {
    'Summary': 'The decision 0 of episode ep-5e0000045e5e5e5e5e5e ended with the outcome INSUFFICIENT_EVIDENCE, with '
               'confidence 0.45 [ev:decision:record]. The 5xx ratio of svc-001 rose from 0.0 to 0.22 [ev:ev-1].',
    'Impact': 'The svc-001 5xx ratio rose from 0.0 to 0.22 [ev:ev-1]. The errors originate in svc-001 server spans, not in '
              'its downstream calls [ev:ev-3].',
    'Timeline': 'The data cutoff of the decision 0 was reached at 2026-01-01T00:05:21Z [ev:decision:record]. The decision '
                '0 was decided at 2026-01-01T00:05:26Z [ev:decision:record]. The Deployment svc-001 scaled a new ReplicaSet '
                '[ev:ev-2].',
    'Likely root cause': 'The leading hypothesis is not yet supported, with confidence 0.45 [ev:decision:record]. The errors '
                         'began when the new ReplicaSet started [ev:ev-1, ev:ev-2].',
    'Evidence': 'The svc-001 5xx ratio rose from 0.0 to 0.22 [ev:ev-1]. The Deployment svc-001 scaled a new ReplicaSet '
                '[ev:ev-2].\nThe datastore d0 latency was unchanged across the incident [ev:ev-4]. The governance verdict was '
                'ALLOWED, with disposition none [ev:governance:verdict].',
}


# A narrative of the fixture's decision d001 (outcome RECOMMEND, governance verdict REFUSED).
GROUNDED_D001 = {
    'Summary': 'The decision 1 ended with the outcome RECOMMEND, with confidence 0.8 [ev:decision:record].',
    'Impact': 'The svc-001 5xx ratio rose from 0.0 to 0.22 [ev:ev-1].',
    'Timeline': 'The decision 1 was decided at 2026-01-01T00:05:56Z [ev:decision:record].',
    'Likely root cause': 'The leading hypothesis has confidence 0.8 [ev:decision:record].',
    'Evidence': 'The governance verdict was REFUSED, with disposition none [ev:governance:verdict].',
}


def narrative(base=None, **over):
    body = dict(base or GROUNDED, **over)
    return '\n\n'.join('## %s\n\n%s' % (s, body[s]) for s in grounding.NARRATIVE if body.get(s) is not None) + '\n'


def narrative_d001(**over):
    return narrative(GROUNDED_D001, **over)


class Strict(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        d = tempfile.mkdtemp()
        try:
            items = ri.load_episode(fixture.build(os.path.join(d, 'c')), fixture.EP)
            cls.bundle = ri.build_bundle(dict(items[0], episode=fixture.EP))
            cls.bundle_d001 = ri.build_bundle(dict(items[1], episode=fixture.EP))
        finally:
            shutil.rmtree(d)

    def failures(self, text):
        return grounding.check(text, self.bundle)

    def ok(self, text):
        self.assertEqual(self.failures(text), [])

    def bad(self, text, rule=None, section=None):
        f = self.failures(text)
        self.assertTrue(f, 'expected a failing sentence: %r' % text)
        if rule:
            self.assertIn(rule, [x['rule'] for x in f], f)
        if section:
            self.assertIn(section, [x['section'] for x in f], f)
        return f

    def append(self, section, sentence, rule=None):
        """The grounded narrative with one more sentence in `section`: that sentence alone must reject the whole text."""
        f = self.bad(narrative(**{section: GROUNDED[section] + ' ' + sentence}), rule, section)
        self.assertTrue(all(x['section'] in (section, None) for x in f), f)
        return f

    def test_a_fully_grounded_narrative_is_accepted(self):
        self.ok(narrative())

    def test_a_failure_names_its_section_sentence_rule_and_token_never_the_sentence(self):
        f = self.append('Impact', 'The payments service began [ev:ev-1].', 'word')
        self.assertEqual(f, [{'section': 'Impact', 'sentence': 3, 'rule': 'word', 'token': 'payments'}])
        self.assertEqual(grounding.describe(f[0]), "Impact, sentence 3: a word that is neither a neutral narrative word nor in "
                                                   "the evidence ('payments')")

    def test_an_odys_code_is_a_value_only_where_its_cited_evidence_writes_it(self):
        # d001: decision:record writes the outcome RECOMMEND and governance:verdict writes REFUSED.
        self.assertEqual(grounding.check(narrative_d001(), self.bundle_d001), [])
        self.assertEqual(grounding.check(narrative_d001(
            Summary=GROUNDED_D001['Summary'] + ' The outcome RECOMMEND was recorded [ev:decision:record].'), self.bundle_d001), [])
        for sentence, rule, token in (
                ('The outcome recommend was recorded [ev:decision:record].', 'advice', 'recommend'),
                ('The outcome Recommend was recorded [ev:decision:record].', 'advice', 'Recommend'),
                ('The outcome RECOMMEND was recorded [ev:ev-1].', 'advice', 'RECOMMEND'),
                ('The governance verdict was ALLOWED, with disposition none [ev:governance:verdict].', 'word', 'ALLOWED')):
            f = grounding.check(narrative_d001(Summary=GROUNDED_D001['Summary'] + ' ' + sentence), self.bundle_d001)
            self.assertIn({'section': 'Summary', 'sentence': 2, 'rule': rule, 'token': token}, f, sentence)
        # d000: the bundle holds RECOMMEND and ADVISE as codes elsewhere, but the cited evidence does not write them.
        for code in ('RECOMMEND', 'ADVISE'):
            f = self.append('Evidence', 'ODYS %s the rollback of the Deployment svc-001 [ev:ev-2].' % code, 'advice')
            self.assertIn(code, [x['token'] for x in f], f)
        f = self.append('Summary', 'The trigger was DETECTION [ev:ev-1].', 'word')
        self.assertIn('DETECTION', [x['token'] for x in f], f)

    def test_imperatives_after_a_comma_or_a_condition_are_refused(self):          # review 11.3
        for s in ('The 5xx ratio of svc-001 rose from 0.0 to 0.22, roll back svc-001 [ev:ev-1].',
                  'If the 5xx ratio of svc-001 rose, the rollback of svc-001 follows [ev:ev-1].',
                  'When the errors began, restart svc-001 [ev:ev-1].',
                  'The errors began, so the svc-001 rollout is reverted [ev:ev-1].',
                  'The 5xx ratio rose and restart svc-001 [ev:ev-1].',
                  'Rollback svc-001 [ev:ev-1].', 'Restart the svc-001 server spans [ev:ev-3].'):
            for section in grounding.NARRATIVE:
                self.append(section, s, 'advice')

    def test_an_action_verb_is_a_noun_only_after_a_determiner(self):
        self.ok(narrative(Evidence=GROUNDED['Evidence'] + ' The rollback of the Deployment svc-001 was a candidate [ev:ev-2].'))
        for s in ('The decision 0 ended with confidence 0.45 restart svc-001 [ev:decision:record, ev:ev-1].',
                  'At 2026-01-01T00:05:21Z rollback svc-001 [ev:decision:record, ev:ev-1].',
                  'The Deployment svc-001 was due to restart [ev:ev-2].', 'ODYS can reassess the svc-001 errors [ev:ev-1].'):
            self.append('Evidence', s, 'advice')

    def test_advice_phrased_as_a_judgement_is_refused(self):                         # review 11.4
        for s in ('A rollback of svc-001 is appropriate [ev:ev-1].', 'The rollout of svc-001 is expected to end the errors [ev:ev-1].',
                  'The safest path is a rollback of svc-001 [ev:ev-1].', 'The fix is to roll back svc-001 [ev:ev-1].',
                  'A rollback of svc-001 is recommended [ev:ev-1].', 'The errors of svc-001 need a rollback [ev:ev-1].',
                  'The svc-001 errors must end [ev:ev-1].', 'The best outcome is a rollback [ev:ev-1].',
                  'The decision is to roll back svc-001 [ev:ev-1].'):
            self.append('Likely root cause', s, 'advice')

    def test_clocks_zones_and_time_of_day_words_are_refused(self):                  # review 11.5
        for s, rule in (('At 10:10:44Z the 5xx ratio of svc-001 rose [ev:ev-1].', 'time'),      # a bare clock, though ev-1 writes it
                        ('At 2026-01-01T00:05:21 PST the decision 0 was reached [ev:decision:record].', 'time'),
                        ('At 00:05:21 local time the decision 0 was reached [ev:decision:record].', 'time'),
                        ('In the morning the 5xx ratio of svc-001 rose [ev:ev-1].', 'time'),
                        ('At 0005 the 5xx ratio of svc-001 rose [ev:ev-1].', 'number'),
                        ('At 2026-01-01T00:06:21Z the decision 0 was reached [ev:decision:record].', 'time'),
                        ('At 2026-01-01T05:05:21+05:00 the decision 0 was reached [ev:decision:record].', 'markup'),
                        ('On 2026-01-01 the decision 0 was reached [ev:decision:record].', 'time')):
            self.append('Timeline', s, rule)

    def test_entities_the_bundle_does_not_name_are_refused(self):                   # review 11.6
        for s, token in (('The payments service failed [ev:ev-1].', 'payments'), ('The Redis cache failed [ev:ev-4].', 'Redis'),
                         ('The svc-001 errors began in eu-west [ev:ev-1].', 'eu-west')):
            f = self.append('Impact', s, 'word')
            self.assertIn(token, [x['token'] for x in f])

    def test_numbers_must_be_written_by_the_cited_evidence_in_the_same_unit(self):  # review 11.7
        for s in ('The errors reached 100% of the svc-001 pods [ev:ev-1].',           # pods=1 elsewhere in the bundle
                  'The evaluation window was 360 s [ev:ev-1].',                       # 360 s elsewhere in the bundle
                  'The 5xx ratio of svc-001 rose to 0.22 [ev:ev-2].',                 # 0.22 is ev-1's, not ev-2's
                  'The 5xx ratio of svc-001 rose to 22% [ev:ev-1].',                  # 0.22 is not written as 22%
                  'The 5xx ratio of svc-001 rose to 0.22 s [ev:ev-1].',               # another unit
                  'The 5xx ratio of svc-001 rose to 0.220 [ev:ev-1].', 'The datastore d1 latency was unchanged [ev:ev-4].',
                  'The 5xx ratio of svc-001 rose to twelve [ev:ev-1].', 'The 5xx ratio of svc-001 rose to roughly 0.22 [ev:ev-1].',
                  'The 5xx ratio of svc-001 doubled [ev:ev-1].', 'The errors lasted seconds [ev:ev-1].'):
            self.append('Impact', s, 'number')

    def test_a_leading_dot_number_is_refused(self):                                  # review 11.10
        self.append('Impact', 'The 5xx ratio of svc-001 rose to .22 [ev:ev-1].', 'markup')

    def test_no_list_heading_or_markup_in_any_form(self):                            # review 11.11
        for text in ('- The svc-001 5xx ratio rose from 0.0 to 0.22 [ev:ev-1].',
                     '- The svc-001 5xx ratio rose\n  ---\nThe errors began [ev:ev-1].',
                     'The svc-001 5xx ratio rose [ev:ev-1].\n\nInjected Heading\n===\n\nThe errors began [ev:ev-1].',
                     '1. The svc-001 5xx ratio rose from 0.0 to 0.22 [ev:ev-1].',
                     'The svc-001 5xx ratio rose [ev:ev-1].\n\n### Detail\n\nThe errors began [ev:ev-1].',
                     'The **svc-001** 5xx ratio rose [ev:ev-1].', 'The svc-001 5xx ratio rose, see evil.example.com [ev:ev-1].',
                     'The svc-001 5xx ratio rose - the errors began [ev:ev-1].', 'The <b>svc-001</b> 5xx ratio rose [ev:ev-1].',
                     '    The svc-001 5xx ratio rose [ev:ev-1].', 'The svc-001 5xx ratio rose (an attacker) [ev:ev-1].',
                     'The svc‑001 5xx ratio rose [ev:ev-1].'):
            f = self.bad(narrative(Impact=text))
            self.assertTrue({x['rule'] for x in f} & {'markup', 'characters'}, (text, f))

    def test_a_clause_copied_from_the_bundle_exempts_nothing_after_it(self):        # review 11.12
        for s in ('The errors began when the new ReplicaSet started, roll back svc-001 [ev:ev-1, ev:ev-2].',
                  'The errors began when the new ReplicaSet started and the team rolled back svc-001 [ev:ev-1, ev:ev-2].',
                  'The errors originate in svc-001 server spans, not in its downstream calls, revert svc-001 [ev:ev-3].'):
            self.append('Likely root cause', s)

    def test_every_sentence_ends_with_a_citation_of_this_decisions_evidence(self):
        for s in ('The errors began.', 'The errors began [ev:ev-9].', 'The errors began [ev:ev-1] when the ReplicaSet started.',
                  'The errors [ev:ev-1] began [ev:ev-1].', 'The errors began [see ev-1].', 'The errors began [ev:ev-1]',
                  'The errors began (ev:ev-1) [ev:ev-1].', 'The errors began. The ReplicaSet started [ev:ev-1, ev:ev-2].'):
            f = self.append('Evidence', s)
            self.assertTrue({x['rule'] for x in f} & {'citation', 'markup'}, (s, f))

    def test_the_sections_once_each_in_order_and_nothing_else(self):
        self.bad(narrative(Impact=None), 'structure')
        self.bad(narrative().replace('## Impact', '## Effects'), 'markup')
        self.bad('Preamble [ev:ev-1].\n\n' + narrative(), 'structure')
        self.bad('', 'structure')
        self.bad(narrative(Impact='The errors began [ev:ev-1]. ' * 1200), 'structure')
        for name in grounding.TEMPLATE_ONLY:
            f = self.bad(narrative() + '\n## %s\n\nThe errors began [ev:ev-1].\n' % name, 'structure')
            self.assertIn('## %s' % name, [x['token'] for x in f])
        self.assertEqual(grounding.NARRATIVE + grounding.TEMPLATE_ONLY, grounding.SECTIONS)

    def test_the_root_cause_states_the_confidence_its_cited_evidence_writes(self):
        self.bad(narrative(**{'Likely root cause': 'The errors began when the new ReplicaSet started [ev:ev-1, ev:ev-2].'}),
                 'confidence')
        self.append('Likely root cause', 'The confidence is 0.46 [ev:decision:record].', 'number')

    # 2026-12-08 live rerun: every LLM report was rejected on entity names, ordinary words and '/' inside names. Allowed
    # now: an entity name the bundle writes anywhere, a reviewed ordinary word, a hedge that qualifies no number, '/'
    # inside a name. Numbers, times, codes and advice stay as strict as before.
    def test_an_entity_name_passes_anywhere_in_the_bundle_an_invented_one_fails(self):
        self.ok(narrative(Impact=GROUNDED['Impact'] + ' The errors of svc-001 began when the datastore d0 latency was unchanged '
                                                      '[ev:ev-1, ev:ev-4].'))
        self.ok(narrative(Impact=GROUNDED['Impact'] + ' The svc-001 errors began [ev:ev-4].'))      # svc-001: ev-1, not ev-4
        for s, token in (('The errors of svc-009 began [ev:ev-1].', 'svc-009'), ('The datastore d7 latency was unchanged [ev:ev-4].', 'd7'),
                         ('The 5xx ratio of svc-001 rose x22 [ev:ev-1].', 'x22'), ('The errors lasted 360s [ev:ev-1].', '360s'),
                         ('The svc-001 errors began [ev:ev-4] in svc-001 server spans.', None)):
            f = self.append('Impact', s)
            if token:
                self.assertIn(('number', token), [(x['rule'], x['token']) for x in f], s)

    def test_a_hedge_passes_only_where_it_qualifies_no_number(self):
        self.ok(narrative(Impact=GROUNDED['Impact'] + ' The errors originate in svc-001 server spans above its downstream calls '
                                                      '[ev:ev-3].'))
        for s in ('The 5xx ratio of svc-001 rose above 0.22 [ev:ev-1].', 'The 5xx ratio of svc-001 rose to 0.22 or more [ev:ev-1].',
                  'The 5xx ratio of svc-001 rose to more than 0.22 [ev:ev-1].', 'The 5xx ratio of svc-001 rose over twelve [ev:ev-1].',
                  'The 5xx ratio of svc-001 rose from under 0.0 [ev:ev-1].'):
            self.append('Impact', s, 'number')

    def test_ordinary_words_pass_but_never_open_a_sentence_as_an_order(self):
        self.ok(narrative(Evidence=GROUNDED['Evidence'] + ' The trace showed that the errors originate in svc-001 server spans, '
                                                          'and the record states it [ev:ev-3].'))
        for s in ('Show the svc-001 server spans [ev:ev-3].', 'The errors began, call svc-001 [ev:ev-1].',
                  'Observe the svc-001 errors [ev:ev-1].', 'The errors began and take svc-001 out [ev:ev-1].',
                  'Keep svc-001 out [ev:ev-1].', 'The errors began, so the svc-001 rollout stays [ev:ev-1].'):
            self.append('Evidence', s, 'advice')
        f = self.append('Evidence', 'The payments team showed the errors [ev:ev-1].', 'word')
        self.assertIn('payments', [x['token'] for x in f])

    def test_a_slash_passes_only_inside_a_name(self):
        self.ok(narrative(Impact=GROUNDED['Impact'] + ' The errors of svc-001/d0 began [ev:ev-1, ev:ev-4].'))
        for s in ('The svc-001 errors / began [ev:ev-1].', 'The svc-001 errors began, see http://evil [ev:ev-1].',
                  'The svc-001 errors began at evil.example.com/x [ev:ev-1].', 'The svc-001 errors began /x [ev:ev-1].'):
            f = self.append('Impact', s)
            self.assertTrue({x['rule'] for x in f} & {'markup', 'word'}, (s, f))


FIXTURES = os.path.join(TESTS, 'fixtures', 'rejected-2026-12-08')


class RejectedLiveReports(unittest.TestCase):
    """The ten LLM reports (one per episode) the check rejected in the 2026-12-08 live rerun, with their report inputs."""

    @classmethod
    def setUpClass(cls):
        cls.fx = []
        for n in sorted(os.listdir(FIXTURES)):
            with open(os.path.join(FIXTURES, n)) as f:
                cls.fx.append(json.load(f))

    def test_ten_fixtures_each_rejected_when_recorded(self):
        self.assertEqual(len(self.fx), 10)
        self.assertEqual(len({f['episode'] for f in self.fx}), 10)
        for f in self.fx:
            self.assertTrue(f['recorded_failures'], f['episode'])
            self.assertEqual(ri.digest(f['bundle']), f['bundle_sha256'], f['episode'])

    def test_the_check_now_gives_the_expected_failures(self):
        accepted = 0
        for f in self.fx:
            got = grounding.check(f['text'], f['bundle'])
            self.assertEqual(got, f['expected_failures'], f['episode'])
            accepted += not got
        self.assertEqual(accepted, 3)

    def test_no_failure_left_on_a_bundle_name_an_ordinary_word_or_a_slash(self):
        for f in self.fx:
            names = grounding.names(f['bundle'])
            for x in grounding.check(f['text'], f['bundle']):
                self.assertNotIn(x['token'], names, (f['episode'], x))
                self.assertNotEqual(x['token'], '/', (f['episode'], x))
                if x['rule'] == 'word':
                    self.assertTrue(x['token'].isupper(), (f['episode'], x))      # only a code its evidence does not write

    def test_what_still_fails_is_a_strict_rule(self):
        strict = grounding.ADVICE | grounding.IMPERATIVES | grounding.BASE_VERBS | grounding.NUMBER_WORDS
        for f in self.fx:
            for x in grounding.check(f['text'], f['bundle']):
                t = x['token']
                ok = (x['rule'] == 'citation' or (x['rule'] == 'word' and t.isupper()) or
                      (x['rule'] in ('advice', 'number') and (t.lower() in strict or grounding.NUMBERISH.fullmatch(t.lower()))))
                self.assertTrue(ok, (f['episode'], x))


if __name__ == '__main__':
    unittest.main()
