"""Incident reports of a post-seal episode: the template always, the LLM text only when it is grounded, the record of each
report, the cache, and the boundaries (Brain-safe inputs only, no socket, no key anywhere). A fake transport stands in
for the provider (stdlib only).

    python3 -I -B apps/odys-reports/tests/test_incident_report.py
"""
import builtins
import io
import itertools
import json
import os
import re
import shutil
import socket
import sys
import tempfile
import unittest
from contextlib import redirect_stdout
from unittest import mock

TESTS = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(TESTS))
sys.path.insert(0, TESTS)
import fixture  # noqa: E402
import incident_report as ir  # noqa: E402
import report_input as ri  # noqa: E402
import template  # noqa: E402

KEY = 'sk-test-NEVER-A-REAL-KEY-9876543210'


def no_socket(*a, **k):
    raise AssertionError('a socket was opened')


class SocketGuard:
    """Records every attempt to open a connection and refuses it (OSError, which the code under test may catch): the test's
    tearDown asserts there was none, so a caught refusal cannot hide one."""

    def __init__(self):
        self.attempts = []

    def __call__(self, *a, **k):
        self.attempts.append(repr(a[1:] or a)[:200])
        raise OSError('a socket was opened')


class Fake:
    """An Anthropic-shaped answer per call: `texts(bundle)` gives the text; every request is kept."""

    def __init__(self, texts, status=200, stop='end_turn'):
        self.texts, self.status, self.stop, self.calls = texts, status, stop, []

    def __call__(self, url, headers, body, timeout):
        req = json.loads(body)
        self.calls.append({'url': url, 'headers': headers, 'body': req, 'timeout': timeout})
        record = json.loads(req['messages'][0]['content'].split('\n', 1)[1])
        return self.status, json.dumps({'model': req['model'], 'stop_reason': self.stop, 'usage': {'input_tokens': 5000, 'output_tokens': 1500},
                                        'content': [{'type': 'text', 'text': self.texts(record)}]}).encode()


class Reports(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        self.home = os.path.join(self.d, 'home')
        os.makedirs(self.home)
        self.out = fixture.build(os.path.join(self.d, 'post-seal', 'campaign-x'))
        self.sockets = SocketGuard()
        for target in ((socket.socket, 'connect'), (socket.socket, 'connect_ex'), (socket, 'create_connection'),
                       (socket, 'getaddrinfo')):
            p = mock.patch.object(*target, self.sockets)
            p.start()
            self.addCleanup(p.stop)

    def tearDown(self):
        shutil.rmtree(self.d)
        self.assertEqual(self.sockets.attempts, [], 'a socket was opened')

    def env(self, **more):
        return dict({'HOME': self.home, 'XDG_CACHE_HOME': os.path.join(self.home, '.cache')}, **more)

    def gen(self, env=None, transport=None, **kw):
        return ir.generate(self.out, fixture.EP, env=self.env() if env is None else env, home=self.home, transport=transport or Fake(fixture.grounded), **kw)

    def test_the_live_loop_s_executions_and_approvals_appear_in_every_report(self):
        fixture.live(self.out)
        self.gen(template_only=True)
        for i in range(3):
            rec = self.record(i)
            self.assertIn('live/%s/LIVE-LOOP.json' % fixture.EP, [x['file'] for x in rec['inputs']])
            self.assertIn('Live action executed: restart on deployment/checkout, outcome SUCCEEDED', rec['markdown'])
            self.assertIn('DENIED', rec['markdown'])
            self.assertIn('live:loop', [c['id'] for c in rec['citations']])
        for path, text in self.written():
            self.assertNotIn(fixture.LIVE_PATHS, text, path)

    def record(self, i):
        with open(os.path.join(self.out, 'reports', fixture.EP, 'd%03d' % i, 'INCIDENT-REPORT.json')) as f:
            return json.load(f)

    def written(self):
        for root in (os.path.join(self.out, 'reports'), self.home):
            for d, _, files in os.walk(root):
                for f in files:
                    with open(os.path.join(d, f), 'rb') as fh:
                        yield os.path.join(d, f), fh.read().decode()

    def test_without_a_key_every_decision_gets_the_template_report(self):
        t = Fake(fixture.grounded)
        step = self.gen(transport=t)
        self.assertEqual(t.calls, [])
        self.assertEqual((step['status'], step['decisions'], step['shown']), ('DONE', 3, {'template': 3, 'llm': 0}))
        r = self.record(1)
        self.assertEqual((r['schema'], r['shown'], r['badge']), ('odys.incident-report.v1', 'template', 'Template report'))
        self.assertEqual((r['llm']['status'], r['llm']['provider'], r['llm']['model']), ('NO_KEY', 'none', None))
        self.assertIn('provider auto chose the template report', r['llm']['reason'])
        self.assertEqual((step['provider_setting'], step['provider']), ('auto', 'none'), 'auto records what it chose')
        self.assertEqual(r['markdown'], r['template_markdown'])
        self.assertEqual(r['decision_id'], 'dec-test-1')
        self.assertEqual(r['decision_sha256'], fixture.decisions()[1]['seal']['content_sha256'])
        self.assertEqual(r['content_sha256'], ri.oc.sha256_obj({k: v for k, v in r.items() if k != 'content_sha256'}))
        with open(os.path.join(self.out, 'reports', fixture.EP, 'd001', 'INCIDENT-REPORT.md')) as f:
            self.assertEqual(f.read(), r['markdown'])
        self.assertEqual([c['id'] for c in r['citations']][:2], ['ev-1', 'ev-2'])

    def test_a_grounded_llm_text_is_shown_with_its_record(self):
        t = Fake(fixture.grounded)
        step = self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
        self.assertEqual(step['shown'], {'template': 0, 'llm': 3})
        self.assertEqual((step['provider_setting'], step['provider'], step['rejected']), ('auto', 'anthropic', []))
        self.assertIn('ANTHROPIC_API_KEY is set', step['provider_choice'])
        r = self.record(1)
        self.assertEqual((r['shown'], r['badge']), ('llm', 'Written by anthropic claude-sonnet-5-5 from ODYS evidence'))
        self.assertIn('ended with the outcome RECOMMEND, with confidence 0.8 [ev:decision:record].', r['markdown'])
        narrative = t.texts(json.loads(t.calls[1]['body']['messages'][0]['content'].split('\n', 1)[1]))
        self.assertEqual(r['markdown'], template.compose(narrative, None or ri.build_bundle(dict(
            ri.load_episode(self.out, fixture.EP)[1], episode=fixture.EP))), 'the narrative, then the template-only sections')
        self.assertEqual(r['markdown'].split('## Actions taken and rejected')[1], r['template_markdown'].split('## Actions taken and rejected')[1])
        llm = r['llm']
        self.assertEqual((llm['status'], llm['input_tokens'], llm['output_tokens'], llm['cache_hit']), ('ACCEPTED', 5000, 1500, False))
        self.assertEqual(llm['cost_estimate_usd'], 0.025)
        self.assertIn('estimate', llm['cost_note'])
        for k in ('prompt_sha256', 'response_sha256'):
            self.assertRegex(llm[k], r'^[0-9a-f]{64}$')
        self.assertIsInstance(llm['latency_ms'], int)
        self.assertEqual(r['grounding'], {'passed': True, 'problems': [], 'failures': []})
        self.assertEqual(t.calls[0]['url'], 'https://api.anthropic.com/v1/messages')

    def test_a_replay_shows_the_cached_text_without_a_request(self):
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=Fake(fixture.grounded))
        first = self.record(2)
        t = Fake(lambda b: 'something else entirely')
        shutil.rmtree(os.path.join(self.out, 'reports'))
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
        again = self.record(2)
        self.assertEqual(t.calls, [])
        self.assertEqual(again['markdown'], first['markdown'])
        self.assertTrue(again['llm']['cache_hit'])
        self.assertEqual(again['llm']['response_sha256'], first['llm']['response_sha256'])

    def cache_files(self):
        d = ir.cache_dir(self.env(), self.home)
        out = {}
        for n in sorted(os.listdir(d)) if os.path.isdir(d) else []:
            with open(os.path.join(d, n), 'rb') as f:
                out[n] = f.read()
        return out

    def test_the_cache_file_names_the_prompt_version_and_another_prompt_never_reads_or_overwrites_it(self):
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=Fake(fixture.grounded))
        first = self.cache_files()
        self.assertEqual(len(first), 3)
        for n in first:
            self.assertRegex(n, r'^[0-9a-f]{64}\.anthropic\.claude-sonnet-5-5\.%s\.[0-9a-f]{16}\.json$' % re.escape(ir.pv.PROMPT_VERSION))
            self.assertEqual(json.loads(first[n])['prompt_version'], ir.pv.PROMPT_VERSION)
        shutil.rmtree(os.path.join(self.out, 'reports'))
        t = Fake(lambda b: 'another answer')
        with mock.patch.object(ir.pv, 'PROMPT_VERSION', 'odys-incident-report-test'), \
                mock.patch.object(ir.pv, 'SYSTEM', ir.pv.SYSTEM + '\n- A rule of a later prompt.'):
            self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
        self.assertEqual(len(t.calls), 3, 'a new prompt is asked again: the old answers are not reused')
        self.assertFalse(self.record(0)['llm']['cache_hit'])
        after = self.cache_files()
        self.assertEqual(len(after), 6)
        self.assertEqual({n: after[n] for n in first}, first, 'the earlier answers stay as they were')
        self.assertEqual(len([n for n in after if '.odys-incident-report-test.' in n]), 3)

    def test_an_answer_cached_under_the_old_file_name_is_read_for_its_own_prompt_and_never_overwritten(self):
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=Fake(fixture.grounded))
        d = ir.cache_dir(self.env(), self.home)
        for n in os.listdir(d):                     # the name of prompt 4 and before: <bundle>.<provider>.<model>.json
            os.rename(os.path.join(d, n), os.path.join(d, '.'.join(n.split('.')[:3]) + '.json'))
        legacy = self.cache_files()
        shutil.rmtree(os.path.join(self.out, 'reports'))
        t = Fake(lambda b: 'something else entirely')
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
        self.assertEqual((t.calls, self.record(1)['llm']['cache_hit']), ([], True), 'the same prompt reads its old answer')
        shutil.rmtree(os.path.join(self.out, 'reports'))
        with mock.patch.object(ir.pv, 'SYSTEM', ir.pv.SYSTEM + '\n- A rule of a later prompt.'):
            self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
        self.assertEqual(len(t.calls), 3)
        after = self.cache_files()
        self.assertEqual({n: after[n] for n in legacy}, legacy, 'an old cache file is never overwritten')
        self.assertEqual(len(after), 6)

    def test_out_writes_the_reports_elsewhere_and_leaves_the_post_seal_reports_untouched(self):
        self.gen(template_only=True)
        before = dict(self.written())
        other = os.path.join(self.d, 'regenerated')
        step = self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=Fake(fixture.grounded), out=other)
        self.assertEqual(step['shown'], {'template': 0, 'llm': 3})
        self.assertEqual({p: t for p, t in self.written() if p.startswith(os.path.join(self.out, 'reports'))},
                         {p: t for p, t in before.items() if p.startswith(os.path.join(self.out, 'reports'))})
        with open(os.path.join(other, fixture.EP, 'd001', 'INCIDENT-REPORT.json')) as f:
            self.assertEqual(json.load(f)['shown'], 'llm')
        with open(os.path.join(other, fixture.EP, 'REPORT-STEP.json')) as f:
            self.assertEqual(json.load(f)['status'], 'DONE')
        cli = os.path.join(self.d, 'cli-out')
        with redirect_stdout(io.StringIO()), mock.patch.dict(os.environ, self.env(), clear=True):
            rc = ir.main(['--post-seal', self.out, '--episode', fixture.EP, '--template', '--hold-files', '', '--out', cli])
        self.assertEqual(rc, 0)
        self.assertTrue(os.path.isfile(os.path.join(cli, fixture.EP, 'd002', 'INCIDENT-REPORT.md')))
        self.assertEqual({p: t for p, t in self.written() if p.startswith(os.path.join(self.out, 'reports'))},
                         {p: t for p, t in before.items() if p.startswith(os.path.join(self.out, 'reports'))})

    def test_an_ungrounded_text_is_rejected_and_the_template_shown_with_the_reasons(self):
        def text(b):        # one grounded narrative, but one sentence states a number its evidence does not write
            return fixture.grounded(b).replace('## Impact\n\n', '## Impact\n\nThe decision ended with confidence 0.85 [ev:decision:record]. ')
        step = self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=Fake(text))
        r = self.record(1)
        self.assertEqual((r['shown'], r['badge'], r['llm']['status']), ('template', 'Template report', 'REJECTED'))
        self.assertFalse(r['grounding']['passed'])
        failure = {'section': 'Impact', 'sentence': 1, 'rule': 'number', 'token': '0.85'}
        self.assertEqual(r['grounding']['failures'], [failure], 'one failing sentence rejects the whole text')
        self.assertEqual(r['grounding']['problems'], ["Impact, sentence 1: a number, unit, spelled-out number or hedge that its "
                                                      "cited evidence does not write ('0.85')"])
        self.assertIn('the template is shown', r['llm']['reason'])
        self.assertEqual(r['markdown'], r['template_markdown'])
        self.assertNotIn('confidence 0.85', json.dumps(r), 'the rejected text is not kept in the record')
        self.assertEqual(step['rejected'], [{'index': i, 'failures': [failure]} for i in range(3)])
        with open(os.path.join(self.out, 'reports', fixture.EP, 'REPORT-STEP.json')) as f:
            self.assertEqual(json.load(f)['rejected'], step['rejected'])

    def test_an_answer_that_writes_a_template_only_section_is_rejected(self):
        t = Fake(lambda b: template.render(b).replace('The Brain summarised it as', 'In the Brain\'s words'))
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
        r = self.record(1)
        self.assertEqual((r['shown'], r['llm']['status']), ('template', 'REJECTED'))
        self.assertIn({'section': None, 'sentence': None, 'rule': 'structure', 'token': '## Recovery'}, r['grounding']['failures'])
        self.assertEqual(r['markdown'], r['template_markdown'])

    def test_a_provider_failure_never_fails_the_step(self):
        step = self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=Fake(fixture.grounded, status=529))
        self.assertEqual(step['status'], 'DONE')
        r = self.record(0)
        self.assertEqual((r['shown'], r['llm']['status']), ('template', 'FAILED'))
        self.assertIn('529', r['llm']['reason'])

        def boom(*a, **k):
            raise RuntimeError('unexpected')
        shutil.rmtree(os.path.join(self.out, 'reports'))
        step = self.gen(env=self.env(ANTHROPIC_API_KEY=KEY, XDG_CACHE_HOME=os.path.join(self.d, 'c2')), transport=boom)
        self.assertEqual((step['status'], self.record(0)['llm']['status']), ('DONE', 'FAILED'))

    def test_the_deadline_leaves_the_rest_to_the_template(self):
        clock = itertools.chain([0, 0], itertools.repeat(10 ** 6))
        with mock.patch.object(ir.time, 'monotonic', lambda: next(clock)):
            self.gen(env=self.env(ANTHROPIC_API_KEY=KEY))
        self.assertEqual([self.record(i)['llm']['status'] for i in range(3)], ['ACCEPTED', 'DEADLINE', 'DEADLINE'])

    def test_provider_none_and_template_requested(self):
        cfg = os.path.join(self.d, 'reports.json')
        with open(cfg, 'w') as f:
            json.dump({'provider': 'none'}, f)
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY, ODYS_REPORTS_CONFIG=cfg))
        self.assertEqual((self.record(0)['llm']['status'], self.record(0)['llm']['provider']), ('NOT_CONFIGURED', 'none'))
        t = Fake(fixture.grounded)
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t, template_only=True)
        self.assertEqual((self.record(0)['llm']['status'], t.calls), ('TEMPLATE_REQUESTED', []))

    def test_the_key_is_never_written_and_the_request_carries_it_only_in_its_header(self):
        t = Fake(fixture.grounded)
        buf = io.StringIO()
        with redirect_stdout(buf):
            self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
            self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=Fake(lambda b: 'bad [ev:x]'), )
        self.assertNotIn(KEY, buf.getvalue())
        self.assertTrue(t.calls)
        for path, text in self.written():
            self.assertNotIn(KEY, text, path)
        for c in t.calls:
            self.assertNotIn(KEY, json.dumps(c['body']))
            self.assertEqual(c['headers']['x-api-key'], KEY)

    def test_only_brain_safe_files_are_read_and_no_evaluator_value_reaches_the_prompt_or_the_report(self):
        opened = []
        real_open, real_os_open = builtins.open, os.open

        def spy_open(f, *a, **k):
            opened.append(str(f))
            return real_open(f, *a, **k)

        paths = {}   # fd -> path, so an open relative to a directory fd (openat) is recorded by its full path

        def spy_os_open(f, *a, **k):
            full = os.path.join(paths[k['dir_fd']], f) if k.get('dir_fd') is not None else str(f)
            opened.append(full)
            fd = real_os_open(f, *a, **k)
            paths[fd] = full
            return fd
        t = Fake(fixture.grounded)
        with mock.patch.object(builtins, 'open', spy_open), mock.patch.object(os, 'open', spy_os_open):
            self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
        under = [os.path.relpath(p, self.out) for p in opened if p.startswith(self.out + os.sep)]
        reads = [p for p in under if not p.startswith('reports' + os.sep)]
        self.assertTrue(reads)
        files = [p for p in reads if not os.path.isdir(os.path.join(self.out, p))]
        self.assertTrue(files)
        for p in files:
            self.assertTrue(ri.brain_safe(p.replace(os.sep, '/')), p)
        for p in set(reads) - set(files):   # the directories walked to reach them, one component at a time
            self.assertTrue(any(f.startswith(p + os.sep) for f in files), p)
        self.assertEqual(len(t.calls), 3)
        for c in t.calls:
            self.assertNotIn(fixture.CANARY, json.dumps(c['body']))
            self.assertNotIn(self.d, json.dumps(c['body']))
        for path, text in self.written():
            self.assertNotIn(fixture.CANARY, text, path)

    def test_a_decision_that_does_not_verify_gets_no_report_and_the_step_says_so(self):
        p = os.path.join(self.out, 'run', fixture.EP, 'brain', 'd002', 'decision.json')
        with open(p) as f:
            d = json.load(f)
        d['confidence']['value'] = 0.99
        with open(p, 'w') as f:
            json.dump(d, f)
        step = self.gen()
        self.assertEqual(step['status'], 'PARTIAL')
        self.assertEqual([x['index'] for x in step['refused']], [2])
        self.assertFalse(os.path.exists(os.path.join(self.out, 'reports', fixture.EP, 'd002', 'INCIDENT-REPORT.json')))
        with open(os.path.join(self.out, 'reports', fixture.EP, 'REPORT-STEP.json')) as f:
            self.assertEqual(json.load(f)['status'], 'PARTIAL')

    def test_the_command_line(self):
        buf = io.StringIO()
        with redirect_stdout(buf), mock.patch.dict(os.environ, self.env(), clear=True):
            rc = ir.main(['--post-seal', self.out, '--episode', fixture.EP, '--json'])
        self.assertEqual(rc, 0)
        self.assertEqual(json.loads(buf.getvalue())['shown'], {'template': 3, 'llm': 0})
        with redirect_stdout(io.StringIO()), mock.patch.dict(os.environ, self.env(), clear=True):
            self.assertEqual(ir.main(['--post-seal', self.out, '--episode', 'ep-00000000000000000000']), 2)

    def test_the_template_report_of_every_decision_is_written_before_any_llm_request(self):
        seen = []

        def text(bundle):
            for i in range(3):
                r = self.record(i)
                seen.append((i, r['shown'], r['llm']['status'], r['markdown'] == r['template_markdown']))
            return fixture.grounded(bundle)
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=Fake(text))
        self.assertEqual(seen[:3], [(0, 'template', 'PENDING', True), (1, 'template', 'PENDING', True), (2, 'template', 'PENDING', True)])
        self.assertEqual([self.record(i)['llm']['status'] for i in range(3)], ['ACCEPTED'] * 3)
        r = self.record(0)
        self.assertEqual(r['content_sha256'], ri.oc.sha256_obj({k: v for k, v in r.items() if k != 'content_sha256'}))

    def test_the_backstop_leaves_every_decision_its_template_report(self):
        def late(*a, **k):
            raise ir.Backstop('the report step ran past its deadline')
        with self.assertRaises(ir.Backstop):
            self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=late)
        for i in range(3):
            r = self.record(i)
            self.assertEqual((r['shown'], r['llm']['status']), ('template', 'PENDING'))
            with open(os.path.join(self.out, 'reports', fixture.EP, 'd%03d' % i, 'INCIDENT-REPORT.md')) as f:
                self.assertEqual(f.read(), r['template_markdown'])

    def step_file(self):
        with open(os.path.join(self.out, 'reports', fixture.EP, 'REPORT-STEP.json')) as f:
            return json.load(f)

    def test_the_step_records_its_state_while_it_runs_and_when_it_ends(self):
        seen = []
        t = Fake(lambda b: seen.append(self.step_file()) or fixture.grounded(b))
        self.gen(env=self.env(ANTHROPIC_API_KEY=KEY), transport=t)
        run = seen[0]
        self.assertEqual((run['schema'], run['status'], run['pid'], run['episode_ref']),
                         ('odys.incident-report.step.v1', 'RUNNING', os.getpid(), fixture.EP))
        self.assertRegex(run['started_at'], r'^\d{4}-\d{2}-\d{2}T')
        self.assertGreater(ri.oc.ts_epoch(run['deadline_at']), ri.oc.ts_epoch(run['started_at']))
        end = self.step_file()
        self.assertEqual((end['status'], end['pid'], end['started_at']), ('DONE', os.getpid(), run['started_at']))
        self.assertIn('finished_at', end)

    def run_step(self, transport=None, **env):
        return ir.run_step(self.out, fixture.EP, env=self.env(**env), home=self.home, transport=transport)

    def test_a_crash_anywhere_in_the_step_is_failed_with_its_reason(self):
        with mock.patch.object(ir.pv, 'load_config', side_effect=RuntimeError('boom in config')):
            rc, step, reason = self.run_step()
        self.assertEqual((rc, step), (3, None))
        self.assertIn('boom in config', reason)
        st = self.step_file()
        self.assertEqual(st['status'], 'FAILED')
        self.assertIn('boom in config', st['reason'])

    def test_the_backstop_is_failed_with_its_reason_and_the_templates_stay(self):
        def late(*a, **k):
            raise ir.Backstop('the report step ran past its deadline')
        rc, step, reason = self.run_step(transport=late, ANTHROPIC_API_KEY=KEY)
        self.assertEqual(rc, 3)
        self.assertIn('deadline', reason)
        self.assertEqual(self.step_file()['status'], 'FAILED')
        self.assertEqual(self.record(1)['shown'], 'template')

    def test_a_missing_post_seal_directory_is_never_created(self):
        gone = os.path.join(self.d, 'no-such-campaign')
        rc, step, reason = ir.run_step(gone, fixture.EP, env=self.env(), home=self.home)
        self.assertEqual((rc, step), (2, None))
        self.assertFalse(os.path.exists(gone))

    def test_an_episode_without_a_sequence_records_not_run(self):
        shutil.rmtree(os.path.join(self.out, 'run', fixture.EP, 'brain'))
        rc, step, reason = self.run_step()
        self.assertEqual(rc, 2)
        self.assertEqual(self.step_file()['status'], 'NOT_RUN')

    # -- the host hold (tools/odys-hold): the detached step escapes hold-run.sh's process group, so it watches the same files
    def hold(self):
        return os.path.join(self.d, 'LIVE-HOLD'), os.path.join(self.d, 'factory-store', 'STOP')

    def test_a_hold_present_at_the_start_stops_the_step_before_any_request(self):
        live, stop = self.hold()
        with open(live, 'w'):
            pass
        t = Fake(fixture.grounded)
        rc, step, reason = ir.run_step(self.out, fixture.EP, env=self.env(ANTHROPIC_API_KEY=KEY), home=self.home, transport=t,
                                       hold_files=[live, stop])
        self.assertEqual((rc, t.calls), (8, []))
        st = self.step_file()
        self.assertEqual(st['status'], 'ABORTED_BY_HOLD')
        self.assertIn(live, st['reason'])

    def test_a_hold_between_decisions_stops_the_step_and_the_templates_stay(self):
        live, stop = self.hold()
        os.makedirs(os.path.dirname(stop))

        def first_then_hold(b):
            with open(stop, 'w'):
                pass
            return fixture.grounded(b)
        t = Fake(first_then_hold)
        rc, step, reason = ir.run_step(self.out, fixture.EP, env=self.env(ANTHROPIC_API_KEY=KEY), home=self.home, transport=t,
                                       hold_files=[live, stop])
        self.assertEqual((rc, len(t.calls)), (8, 1), 'no LLM request after the hold appeared')
        self.assertEqual(self.step_file()['status'], 'ABORTED_BY_HOLD')
        self.assertEqual([self.record(i)['shown'] for i in range(3)], ['llm', 'template', 'template'])

    def test_a_hold_during_a_request_ends_the_step_promptly(self):
        import threading
        import time
        live, stop = self.hold()
        started = threading.Event()

        def slow(url, headers, body, timeout):
            started.set()
            time.sleep(60)
            raise AssertionError('the request was not cut short')

        def hold_soon():
            started.wait(10)
            with open(live, 'w'):
                pass
        threading.Thread(target=hold_soon, daemon=True).start()
        t0 = time.monotonic()
        rc, step, reason = ir.run_step(self.out, fixture.EP, env=self.env(ANTHROPIC_API_KEY=KEY, HOLD_POLL_S='0.1'), home=self.home,
                                       transport=slow, hold_files=[live, stop])
        self.assertLess(time.monotonic() - t0, 10)
        self.assertEqual(rc, 8)
        self.assertEqual(self.step_file()['status'], 'ABORTED_BY_HOLD')

    def test_without_named_hold_files_the_step_watches_those_of_hold_run(self):
        self.assertEqual(ir.hold_files_of({'HOLD_FILES': '/a:/b'}, self.home), ['/a', '/b'])
        self.assertEqual(ir.hold_files_of({'HOLD_FILES': ''}, self.home), [os.path.join(self.home, 'odys-work', 'completion', 'LIVE-HOLD'),
                                                                          os.path.join(self.home, 'factory-store', 'STOP')])

    def test_a_terminating_signal_records_the_step_as_stopped(self):
        import signal

        def term(*a, **k):
            os.kill(os.getpid(), signal.SIGTERM)
            raise AssertionError('SIGTERM did not stop the step')
        rc, step, reason = self.run_step(transport=term, ANTHROPIC_API_KEY=KEY)
        self.assertEqual(rc, 4)
        st = self.step_file()
        self.assertEqual(st['status'], 'STOPPED')
        self.assertIn('signal 15', st['reason'])

    def test_reports_are_private_files(self):
        self.gen()
        base = os.path.join(self.out, 'reports')
        self.assertEqual(os.stat(base).st_mode & 0o077, 0)
        for d, _, files in os.walk(base):
            for f in files:
                self.assertEqual(os.stat(os.path.join(d, f)).st_mode & 0o077, 0, f)
        self.assertTrue(all(re.fullmatch(r'd\d{3}|REPORT-STEP\.json', n) for n in os.listdir(os.path.join(base, fixture.EP))))


if __name__ == '__main__':
    unittest.main()
