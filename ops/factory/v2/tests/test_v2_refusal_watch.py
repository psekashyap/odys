"""Security lane: the servers' refusal counts (odys.refusal-counts.v1) judged against configured thresholds, offline.

Warnings are raised only when a fixed reason code reaches its threshold in one window; an escalation goes through the existing
notification-only escalate action and is written once per server, code and deduplication window. Nothing blocks, deletes or
changes a credential.
  python3 -I -B ops/factory/v2/tests/test_v2_refusal_watch.py
"""
import contextlib
import io
import json
import os
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import refusal_watch as rw  # noqa: E402

CODES = ['unauthorized', 'forbidden', 'forbidden_origin', 'rate_limited']


def snapshot(windows, server='brain', window_s=60, keep=60):
    return {'schema': 'odys.refusal-counts.v1', 'server': server, 'window_s': window_s, 'keep': keep, 'codes': list(CODES),
            'windows': [{'start': s, 'counts': c} for s, c in windows]}


class RefusalWatch(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.dir = self._tmp.name
        self.config = rw.config({'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 3600,
                                 'thresholds': {'unauthorized': 20, 'forbidden': 20, 'forbidden_origin': 5, 'rate_limited': 50}})

    def tearDown(self):
        self._tmp.cleanup()

    def write(self, name, obj):
        p = os.path.join(self.dir, name)
        with open(p, 'w') as f:
            f.write(obj if isinstance(obj, str) else json.dumps(obj))
        return p

    def esc_dir(self):
        return os.path.join(self.dir, 'escalations')

    def notify_lines(self):
        p = os.path.join(self.esc_dir(), 'NOTIFY.jsonl')
        if not os.path.exists(p):
            return []
        with open(p) as f:
            return [json.loads(x) for x in f if x.strip()]

    # normal requests and threshold crossings

    def test_counts_below_every_threshold_raise_no_warning_and_escalate_nothing(self):
        snap = rw.load(self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 19, 'rate_limited': 49}),
                                                      ('2026-12-04T10:01:00Z', {'forbidden': 3})])))
        warnings = rw.assess([snap], self.config)
        self.assertEqual(warnings, [])
        self.assertEqual(rw.escalate(warnings, self.esc_dir(), self.config), [])
        self.assertFalse(os.path.exists(self.esc_dir()))

    def test_an_empty_count_file_from_a_quiet_server_is_normal(self):
        self.assertEqual(rw.assess([rw.load(self.write('b.json', snapshot([])))], self.config), [])

    def test_a_code_reaching_its_threshold_in_one_window_is_a_warning(self):
        snap = rw.load(self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 20, 'forbidden_origin': 4})])))
        self.assertEqual(rw.assess([snap], self.config), [
            {'server': 'brain', 'code': 'unauthorized', 'window_start': '2026-12-04T10:00:00Z', 'window_s': 60, 'count': 20,
             'threshold': 20}])

    def test_counts_are_judged_per_window_never_summed_across_windows(self):
        snap = rw.load(self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'forbidden_origin': 4}),
                                                      ('2026-12-04T10:01:00Z', {'forbidden_origin': 4})])))
        self.assertEqual(rw.assess([snap], self.config), [])

    def test_a_code_without_a_configured_threshold_is_never_a_warning(self):
        cfg = rw.config({'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {'rate_limited': 1}})
        snap = rw.load(self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 1000})])))
        self.assertEqual(rw.assess([snap], cfg), [])

    def test_the_default_thresholds_are_used_without_a_config(self):
        cfg = rw.config(None)
        self.assertEqual(cfg['thresholds'], rw.DEFAULT_THRESHOLDS)
        self.assertEqual(sorted(cfg['thresholds']), sorted(CODES))

    # escalation through the existing notification-only action, deduplicated

    def test_a_warning_is_escalated_once_through_the_notification_only_action(self):
        snap = rw.load(self.write('e.json', snapshot([('2026-12-04T10:00:00Z', {'rate_limited': 80})], server='eval')))
        out = rw.escalate(rw.assess([snap], self.config), self.esc_dir(), self.config)
        self.assertEqual([o['escalated'] for o in out], [True])
        [line] = self.notify_lines()
        self.assertEqual(line['severity'], 'ticket')
        with open(os.path.join(self.esc_dir(), line['record'])) as f:
            rec = json.load(f)
        self.assertEqual(rec['target'], {'server': 'eval', 'code': 'rate_limited', 'window_start': '2026-12-04T10:00:00Z',
                                         'window_s': 60, 'count': 80, 'threshold': 50})
        self.assertIn('rate_limited', rec['summary'])
        self.assertLessEqual(len(rec['summary']), 500)

    def test_the_same_warning_judged_again_is_not_escalated_again(self):
        p = self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 30})]))
        for _ in range(3):
            rw.escalate(rw.assess([rw.load(p)], self.config), self.esc_dir(), self.config)
        self.assertEqual(len(self.notify_lines()), 1)

    def test_later_windows_inside_the_dedup_window_are_not_escalated_again(self):
        snap = rw.load(self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 30}),
                                                      ('2026-12-04T10:01:00Z', {'unauthorized': 31}),
                                                      ('2026-12-04T10:59:00Z', {'unauthorized': 32})])))
        warnings = rw.assess([snap], self.config)
        self.assertEqual(len(warnings), 3)
        out = rw.escalate(warnings, self.esc_dir(), self.config)
        self.assertEqual([o['escalated'] for o in out], [True, False, False])
        self.assertEqual(len(self.notify_lines()), 1)

    def test_a_window_after_the_dedup_window_is_escalated_again(self):
        snap = rw.load(self.write('b.json', snapshot([('2026-12-04T10:59:00Z', {'unauthorized': 30}),
                                                      ('2026-12-04T11:00:00Z', {'unauthorized': 30})])))
        out = rw.escalate(rw.assess([snap], self.config), self.esc_dir(), self.config)
        self.assertEqual([o['escalated'] for o in out], [True, True])
        self.assertEqual(len(self.notify_lines()), 2)

    def test_different_servers_and_codes_are_escalated_separately(self):
        b = rw.load(self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 30, 'forbidden': 30})])))
        e = rw.load(self.write('e.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 30})], server='eval')))
        rw.escalate(rw.assess([b, e], self.config), self.esc_dir(), self.config)
        self.assertEqual(len(self.notify_lines()), 3)

    # bounded storage

    def test_escalations_are_bounded_by_servers_codes_and_dedup_windows_not_by_refusals(self):
        wins = [('2026-12-04T10:%02d:00Z' % m, {c: 10_000 for c in CODES}) for m in range(60)]
        snap = rw.load(self.write('b.json', snapshot(wins)))
        rw.escalate(rw.assess([snap], self.config), self.esc_dir(), self.config)
        self.assertEqual(len(self.notify_lines()), len(CODES))
        self.assertEqual(len([n for n in os.listdir(self.esc_dir()) if n.startswith('ESC-')]), len(CODES))

    def test_a_count_file_holding_more_windows_than_it_keeps_is_refused(self):
        wins = [('2026-12-04T10:%02d:00Z' % m, {}) for m in range(3)]
        with self.assertRaisesRegex(rw.RefusalWatchRefused, 'windows'):
            rw.load(self.write('b.json', snapshot(wins, keep=2)))

    def test_a_count_file_keeping_more_than_the_bound_is_refused(self):
        with self.assertRaisesRegex(rw.RefusalWatchRefused, 'keep'):
            rw.load(self.write('b.json', snapshot([], keep=rw.MAX_WINDOWS + 1)))

    def test_an_oversized_count_file_is_refused_before_it_is_parsed(self):
        with self.assertRaisesRegex(rw.RefusalWatchRefused, 'large'):
            rw.load(self.write('b.json', ' ' * (rw.MAX_BYTES + 1)))

    # what is never kept

    def test_an_escalation_holds_only_the_code_the_window_and_the_count(self):
        snap = rw.load(self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 30})])))
        rw.escalate(rw.assess([snap], self.config), self.esc_dir(), self.config)
        for name in os.listdir(self.esc_dir()):
            with open(os.path.join(self.esc_dir(), name)) as f:
                text = f.read()
            for absent in ('Bearer', 'token', 'Authorization', 'http', '/v1/', '127.0.0.1'):
                self.assertNotIn(absent, text)

    # refused input

    def test_count_files_that_are_not_exactly_the_contract_are_refused(self):
        good = snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 1})])
        bad = {
            'schema': dict(good, schema='odys.refusal-counts.v2'),
            'server': dict(good, server='Brain!'),
            'window_s': dict(good, window_s=0),
            'codes': dict(good, codes=CODES + ['token']),
            'extra key': dict(good, token='Bearer x'),
            'unknown code': snapshot([('2026-12-04T10:00:00Z', {'teapot': 1})]),
            'negative count': snapshot([('2026-12-04T10:00:00Z', {'unauthorized': -1})]),
            'bool count': snapshot([('2026-12-04T10:00:00Z', {'unauthorized': True})]),
            'start': snapshot([('yesterday', {'unauthorized': 1})]),
            'unaligned start': snapshot([('2026-12-04T10:00:30Z', {'unauthorized': 1})]),
            'out of order': snapshot([('2026-12-04T10:01:00Z', {}), ('2026-12-04T10:00:00Z', {})]),
            'window extra key': dict(good, windows=[{'start': '2026-12-04T10:00:00Z', 'counts': {}, 'path': '/x'}]),
        }
        for why, obj in bad.items():
            with self.subTest(why), self.assertRaises(rw.RefusalWatchRefused):
                rw.load(self.write('bad.json', obj))
        with self.assertRaises(rw.RefusalWatchRefused):
            rw.load(self.write('bad.json', 'not json'))

    def test_a_count_file_through_a_link_or_not_a_regular_file_is_refused(self):
        p = self.write('b.json', snapshot([]))
        link = os.path.join(self.dir, 'link.json')
        os.symlink(p, link)
        for path in (link, self.dir, os.path.join(self.dir, 'missing.json')):
            with self.subTest(path), self.assertRaises(rw.RefusalWatchRefused):
                rw.load(path)

    def test_threshold_configs_that_are_not_exactly_the_contract_are_refused(self):
        bad = [
            {'schema': 'odys.refusal-thresholds.v2', 'dedup_s': 600, 'thresholds': {}},
            {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 0, 'thresholds': {}},
            {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {'teapot': 1}},
            {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {'unauthorized': 0}},
            {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {'unauthorized': '5'}},
            {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {'unauthorized': True}},
            {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {}, 'block': True},
            {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 59.5, 'thresholds': {}},
        ]
        for cfg in bad:
            with self.subTest(cfg), self.assertRaises(rw.RefusalWatchRefused):
                rw.config(cfg)

    def test_a_dedup_window_shorter_than_a_count_window_is_refused_when_judged(self):
        cfg = rw.config({'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 30, 'thresholds': {'unauthorized': 1}})
        snap = rw.load(self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 1})])))
        with self.assertRaisesRegex(rw.RefusalWatchRefused, 'dedup'):
            rw.assess([snap], cfg)

    # the command

    def run_main(self, *argv):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = rw.main(list(argv))
        return rc, out.getvalue(), err.getvalue()

    def test_the_check_command_reports_warnings_and_escalates_only_when_asked(self):
        p = self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'unauthorized': 30})]))
        rc, out, _ = self.run_main('check', '--counts', p, '--json')
        self.assertEqual(rc, 0)
        doc = json.loads(out)
        self.assertEqual(doc['schema'], 'odys.refusal-watch.v1')
        self.assertEqual([w['code'] for w in doc['warnings']], ['unauthorized'])
        self.assertEqual(doc['escalations'], [])
        self.assertFalse(os.path.exists(self.esc_dir()))
        rc, out, _ = self.run_main('check', '--counts', p, '--escalation-dir', self.esc_dir(), '--json')
        self.assertEqual((rc, [e['escalated'] for e in json.loads(out)['escalations']]), (0, [True]))
        self.assertEqual(len(self.notify_lines()), 1)

    def test_the_check_command_refuses_bad_input_and_unknown_options(self):
        rc, _, err = self.run_main('check', '--counts', os.path.join(self.dir, 'missing.json'))
        self.assertEqual(rc, 2)
        self.assertIn('refused', err)
        with self.assertRaises(SystemExit):
            self.run_main('check', '--counts', self.write('b.json', snapshot([])), '--block-ip')

    def test_the_check_command_reads_a_threshold_config(self):
        p = self.write('b.json', snapshot([('2026-12-04T10:00:00Z', {'forbidden': 2})]))
        c = self.write('c.json', {'schema': 'odys.refusal-thresholds.v1', 'dedup_s': 600, 'thresholds': {'forbidden': 2}})
        rc, out, _ = self.run_main('check', '--counts', p, '--config', c, '--json')
        self.assertEqual((rc, [w['code'] for w in json.loads(out)['warnings']]), (0, ['forbidden']))


if __name__ == '__main__':
    unittest.main()
