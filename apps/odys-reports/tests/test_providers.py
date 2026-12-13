"""The LLM providers of the incident report narrator: configuration, keys, request shapes and cost estimates. Every call
goes through a fake transport; no socket is ever opened (stdlib only).

    python3 -I -B apps/odys-reports/tests/test_providers.py
"""
import email.message
import io
import json
import os
import shutil
import socket
import sys
import tempfile
import time
import unittest
import urllib.request
import urllib.response
from unittest import mock

TESTS = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(TESTS))
import providers as pv  # noqa: E402

KEY = 'sk-test-NEVER-A-REAL-KEY-0123456789'


def no_socket(*a, **k):
    raise AssertionError('a socket was opened')


class Config(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()

    def tearDown(self):
        shutil.rmtree(self.d)

    def test_the_committed_defaults(self):
        c = pv.load_config(env={}, home=self.d)
        self.assertEqual((c['provider_setting'], c['provider'], c['model']), ('auto', 'none', None))
        self.assertEqual(c['problems'], [])
        self.assertTrue(c['timeout_s'] > 0 and c['max_tokens'] > 0)
        self.assertIn('estimate', c['prices_note'])

    def test_an_openai_model_must_be_named_by_the_user(self):
        p = os.path.join(self.d, 'reports.json')
        with open(p, 'w') as f:
            json.dump({'provider': 'openai'}, f)
        c = pv.load_config(env={'ODYS_REPORTS_CONFIG': p}, home=self.d)
        self.assertIsNone(c['model'])
        self.assertTrue(any('model' in x for x in c['problems']), c['problems'])
        with open(p, 'w') as f:
            json.dump({'provider': 'openai', 'models': {'openai': 'my-openai-model'}}, f)
        c = pv.load_config(env={'ODYS_REPORTS_CONFIG': p}, home=self.d)
        self.assertEqual((c['model'], c['problems']), ('my-openai-model', []))

    def test_provider_auto_is_claude_when_its_key_is_set_else_the_template(self):
        c = pv.load_config(env={'ANTHROPIC_API_KEY': 'sk-test-auto'}, home=self.d)
        self.assertEqual((c['provider_setting'], c['provider'], c['model'], c['problems']), ('auto', 'anthropic', 'claude-sonnet-5-5', []))
        self.assertEqual(c['provider_choice'], 'provider auto chose anthropic: ANTHROPIC_API_KEY is set')
        c = pv.load_config(env={'OPENAI_API_KEY': 'sk-test-auto'}, home=self.d)
        self.assertEqual((c['provider'], c['model']), ('none', None), 'auto never chooses OpenAI')
        self.assertIn('the template report', c['provider_choice'])
        os.makedirs(os.path.join(self.d, '.odys'))
        key_file = os.path.join(self.d, '.odys', 'llm.env')
        with open(key_file, 'w') as f:
            f.write('ANTHROPIC_API_KEY=sk-test-auto\n')
        os.chmod(key_file, 0o600)
        self.assertEqual(pv.load_config(env={}, home=self.d)['provider'], 'anthropic', 'the key file counts as set')
        os.chmod(key_file, 0o644)
        c = pv.load_config(env={}, home=self.d)
        self.assertEqual(c['provider'], 'anthropic', 'a refused key file is reported (KEY_REFUSED), not silently skipped')
        self.assertNotIn('sk-test-auto', json.dumps(c))
        for explicit in ('none', 'anthropic', 'openai'):
            p = os.path.join(self.d, 'reports.json')
            with open(p, 'w') as f:
                json.dump({'provider': explicit, 'models': {'openai': 'my-openai-model'}}, f)
            c = pv.load_config(env={'ODYS_REPORTS_CONFIG': p}, home=self.d)
            self.assertEqual((c['provider_setting'], c['provider'], c['provider_choice'], c['problems']), (explicit, explicit, None, []))

    def test_the_user_file_in_the_odys_home_is_read(self):
        os.makedirs(os.path.join(self.d, '.odys'))
        with open(os.path.join(self.d, '.odys', 'reports.json'), 'w') as f:
            json.dump({'provider': 'none'}, f)
        self.assertEqual(pv.load_config(env={}, home=self.d)['provider'], 'none')

    def test_the_request_timeout_fits_a_whole_non_streaming_answer(self):
        c = pv.load_config(env={}, home=self.d)
        self.assertGreaterEqual(c['timeout_s'], c['max_tokens'] / 30)    # 30 output tokens a second, the slow case
        self.assertLessEqual(c['timeout_s'], c['total_timeout_s'])

    def test_timeouts_and_tokens_have_ceilings(self):
        for over in ({'timeout_s': 901}, {'total_timeout_s': 3601}, {'max_tokens': 64001},
                     {'timeout_s': 700, 'total_timeout_s': 600}):
            path = os.path.join(self.d, 'cfg.json')
            with open(path, 'w') as f:
                json.dump(over, f)
            c = pv.load_config(env={'ODYS_REPORTS_CONFIG': path}, home=self.d)
            self.assertTrue(c['problems'], over)

    def test_a_malformed_field_is_a_problem_not_a_crash(self):
        for over in ({'models': 'claude'}, {'prices_usd_per_mtok': ['x']}, {'models': {'anthropic': 7}}, ['not', 'an', 'object']):
            path = os.path.join(self.d, 'cfg.json')
            with open(path, 'w') as f:
                json.dump(over, f)
            c = pv.load_config(env={'ODYS_REPORTS_CONFIG': path}, home=self.d)
            self.assertTrue(c['problems'], over)

    def test_an_unknown_provider_or_setting_is_a_problem(self):
        p = os.path.join(self.d, 'reports.json')
        for doc in ({'provider': 'other'}, {'timeout_s': 0}, {'max_tokens': 'many'}, {'surprise': 1}):
            with open(p, 'w') as f:
                json.dump(doc, f)
            self.assertTrue(pv.load_config(env={'ODYS_REPORTS_CONFIG': p}, home=self.d)['problems'], doc)


class Keys(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp()
        os.makedirs(os.path.join(self.d, '.odys'), mode=0o700)
        self.f = os.path.join(self.d, '.odys', 'llm.env')

    def tearDown(self):
        shutil.rmtree(self.d)

    def write(self, mode):
        with open(self.f, 'w') as f:
            f.write('# keys\nANTHROPIC_API_KEY=%s\nOPENAI_API_KEY="%s-o"\n' % (KEY, KEY))
        os.chmod(self.f, mode)

    def test_the_environment_comes_first(self):
        self.assertEqual(pv.load_key('anthropic', {'ANTHROPIC_API_KEY': KEY}, self.d), (KEY, None))
        self.assertEqual(pv.load_key('openai', {'OPENAI_API_KEY': KEY}, self.d), (KEY, None))

    def test_the_odys_key_file_with_mode_0600(self):
        self.write(0o600)
        self.assertEqual(pv.load_key('anthropic', {}, self.d), (KEY, None))
        self.assertEqual(pv.load_key('openai', {}, self.d), (KEY + '-o', None))

    def test_a_looser_key_file_is_refused_and_the_reason_holds_no_key(self):
        for mode in (0o640, 0o604, 0o644):
            self.write(mode)
            key, why = pv.load_key('anthropic', {}, self.d)
            self.assertIsNone(key)
            self.assertIn('0600', why)
            self.assertNotIn(KEY, why)

    def test_a_symlinked_key_file_is_refused(self):
        real = os.path.join(self.d, 'real.env')
        with open(real, 'w') as f:
            f.write('ANTHROPIC_API_KEY=%s\n' % KEY)
        os.chmod(real, 0o600)
        os.symlink(real, self.f)
        key, why = pv.load_key('anthropic', {}, self.d)
        self.assertIsNone(key)
        self.assertNotIn(KEY, why)

    def test_no_key(self):
        self.assertEqual(pv.load_key('anthropic', {}, self.d), (None, None))


class FakeTransport:
    def __init__(self, status, body):
        self.status, self.body, self.calls = status, body, []

    def __call__(self, url, headers, body, timeout):
        self.calls.append({'url': url, 'headers': dict(headers), 'body': json.loads(body), 'timeout': timeout})
        return self.status, json.dumps(self.body).encode()


PROMPT = {'system': 'rules', 'user': 'record'}


class Requests(unittest.TestCase):
    def setUp(self):
        p = mock.patch.object(socket.socket, 'connect', no_socket)
        p.start()
        self.addCleanup(p.stop)

    def test_the_anthropic_messages_request_and_answer(self):
        t = FakeTransport(200, {'model': 'claude-sonnet-5-5', 'stop_reason': 'end_turn', 'usage': {'input_tokens': 1200, 'output_tokens': 800},
                                'content': [{'type': 'thinking', 'thinking': ''}, {'type': 'text', 'text': '## Summary\n'},
                                            {'type': 'text', 'text': 'x'}]})
        r = pv.call('anthropic', 'claude-sonnet-5-5', KEY, PROMPT, {'timeout_s': 30, 'max_tokens': 4000, 'anthropic_effort': 'low'}, transport=t)
        c = t.calls[0]
        self.assertEqual(c['url'], 'https://api.anthropic.com/v1/messages')
        self.assertEqual(c['headers']['x-api-key'], KEY)
        self.assertEqual(c['headers']['anthropic-version'], '2026-10-21')
        self.assertEqual(c['headers']['content-type'], 'application/json')
        self.assertEqual(c['body'], {'model': 'claude-sonnet-5-5', 'max_tokens': 4000, 'system': 'rules',
                                     'messages': [{'role': 'user', 'content': 'record'}], 'output_config': {'effort': 'low'}})
        self.assertEqual(c['timeout'], 30)
        self.assertEqual((r['text'], r['input_tokens'], r['output_tokens'], r['stop_reason']), ('## Summary\nx', 1200, 800, 'end_turn'))
        self.assertNotIn(KEY, json.dumps(pv.request_body('anthropic', 'claude-sonnet-5-5', PROMPT, {'max_tokens': 4000})))

    def test_the_openai_chat_completions_request_and_answer(self):
        t = FakeTransport(200, {'model': 'm', 'choices': [{'message': {'role': 'assistant', 'content': 'text'}, 'finish_reason': 'stop'}],
                                'usage': {'prompt_tokens': 10, 'completion_tokens': 20}})
        r = pv.call('openai', 'my-openai-model', KEY, PROMPT, {'timeout_s': 30, 'max_tokens': 4000}, transport=t)
        c = t.calls[0]
        self.assertEqual(c['url'], 'https://api.openai.com/v1/chat/completions')
        self.assertEqual(c['headers']['authorization'], 'Bearer ' + KEY)
        self.assertEqual(c['body'], {'model': 'my-openai-model', 'max_completion_tokens': 4000,
                                     'messages': [{'role': 'system', 'content': 'rules'}, {'role': 'user', 'content': 'record'}]})
        self.assertEqual((r['text'], r['input_tokens'], r['output_tokens'], r['stop_reason']), ('text', 10, 20, 'stop'))

    def test_a_truncated_refused_or_failed_answer_is_an_error_without_the_key(self):
        for prov, status, body in (
                ('anthropic', 200, {'stop_reason': 'max_tokens', 'content': [{'type': 'text', 'text': 'x'}], 'usage': {}}),
                ('anthropic', 200, {'stop_reason': 'refusal', 'content': [], 'usage': {}}),
                ('anthropic', 401, {'error': {'type': 'authentication_error', 'message': 'invalid x-api-key'}}),
                ('openai', 200, {'choices': [{'message': {'content': 'x'}, 'finish_reason': 'length'}], 'usage': {}}),
                ('openai', 500, {'error': 'boom'})):
            with self.assertRaises(pv.ProviderError) as e:
                pv.call(prov, 'm', KEY, PROMPT, {'timeout_s': 1, 'max_tokens': 10}, transport=FakeTransport(status, body))
            self.assertNotIn(KEY, str(e.exception))

    def test_only_https_endpoints(self):
        with self.assertRaises(pv.ProviderError):
            pv.https_post('http://api.anthropic.com/v1/messages', {}, b'{}', 1)


class Fake30x(urllib.request.BaseHandler):
    """Answers every http(s) request in-process (before the real HTTPS handler, so no socket) with `code` and a Location."""
    handler_order = 100

    def __init__(self, code, location):
        self.code, self.location, self.seen = code, location, []

    def https_open(self, req):
        self.seen.append({'url': req.full_url, 'headers': {k.lower(): v for k, v in req.header_items()}})
        h = email.message.Message()
        h['Location'] = self.location
        h['Content-Type'] = 'application/json'
        r = urllib.response.addinfourl(io.BytesIO(b'{}'), h, req.full_url, self.code)
        r.msg = 'Redirect'
        return r

    http_open = https_open


class SlowBody(urllib.request.BaseHandler):
    """A 200 whose body drips one byte per read while a fake clock advances `step` seconds per read."""
    handler_order = 100

    def __init__(self, clock, step):
        self.clock, self.step = clock, step

    def https_open(self, req):
        clock, step = self.clock, self.step

        class Drip(io.RawIOBase):
            def readable(self):
                return True

            def readinto(self, b):
                clock[0] += step
                b[0:1] = b' '
                return 1
        h = email.message.Message()
        r = urllib.response.addinfourl(io.BufferedReader(Drip(), 1), h, req.full_url, 200)
        r.msg = 'OK'
        return r


class Https(unittest.TestCase):
    """https_post itself, driven through fake urllib handlers: no socket is opened (attempts are recorded and must be none)."""
    def setUp(self):
        self.sockets = []
        p = mock.patch.object(socket.socket, 'connect', lambda s, *a, **k: self.sockets.append(a) or no_socket())
        p.start()
        self.addCleanup(p.stop)

    def tearDown(self):
        self.assertEqual(self.sockets, [])

    def _with(self, handler):
        real = pv.opener
        return mock.patch.object(pv, 'opener', lambda: real(handler))

    def test_every_redirect_is_refused_and_the_key_is_never_resent(self):
        for code in (301, 302, 303, 307, 308):
            for loc in ('http://api.anthropic.com/v1/messages', 'https://elsewhere.example/v1/messages',
                        'https://api.anthropic.com/v1/other'):
                h = Fake30x(code, loc)
                with self._with(h), self.assertRaises(pv.ProviderError) as e:
                    pv.https_post(pv.ANTHROPIC_URL, {'x-api-key': KEY}, b'{}', 5)
                self.assertEqual([x['url'] for x in h.seen], [pv.ANTHROPIC_URL], (code, loc))
                self.assertIn('redirect', str(e.exception))
                self.assertNotIn(KEY, str(e.exception))
                self.assertNotIn(loc, str(e.exception))

    def test_a_body_slower_than_the_timeout_is_cut(self):
        clock = [0.0]
        with self._with(SlowBody(clock, 10.0)), mock.patch.object(pv.time, 'monotonic', lambda: clock[0]), \
                self.assertRaises(pv.ProviderError) as e:
            pv.https_post(pv.ANTHROPIC_URL, {'x-api-key': KEY}, b'{}', 25)
        self.assertIn('longer than', str(e.exception))
        self.assertLess(clock[0], 100)


class DrippingServer(unittest.TestCase):
    """https_post against a local TLS server on 127.0.0.1 (no external network) that drips its status line and headers: the
    whole request, its header phase included, ends at the wall-clock deadline."""

    def setUp(self):
        import shutil as sh
        import ssl
        import subprocess
        import threading
        if not sh.which('openssl'):
            self.skipTest('openssl is not installed: no test certificate')
        self.d = tempfile.mkdtemp()
        self.addCleanup(shutil.rmtree, self.d)
        cert, key = os.path.join(self.d, 'c.pem'), os.path.join(self.d, 'k.pem')
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-keyout', key, '-out', cert, '-days', '1',
                        '-subj', '/CN=localhost', '-addext', 'subjectAltName=DNS:localhost'], check=True, capture_output=True, timeout=60)
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(cert, key)
        self.ls = socket.socket()
        self.ls.bind(('127.0.0.1', 0))
        self.ls.listen(1)
        self.addCleanup(self.ls.close)
        self.stop = threading.Event()

        def serve():
            try:
                c, _ = self.ls.accept()
                with ctx.wrap_socket(c, server_side=True) as t:
                    buf = b''
                    while b'\r\n\r\n' not in buf:
                        buf += t.recv(65536)
                    t.sendall(b'HTTP/1.1 200 OK\r\n')
                    for ch in b'X-Drip: ' + b'a' * 40 + b'\r\n':        # one byte every 0.25 s: about 12 s of headers
                        if self.stop.wait(0.25):
                            return
                        t.sendall(bytes([ch]))
                    t.sendall(b'Content-Length: 2\r\n\r\n{}')
            except OSError:
                pass
        self.server = threading.Thread(target=serve, daemon=True)
        self.server.start()
        self.addCleanup(self.server.join, 15)
        self.addCleanup(self.stop.set)
        env = {k: v for k, v in os.environ.items() if k.lower() not in ('https_proxy', 'http_proxy', 'all_proxy')}
        env.update(SSL_CERT_FILE=cert, NO_PROXY='*', no_proxy='*')
        p = mock.patch.dict(os.environ, env, clear=True)
        p.start()
        self.addCleanup(p.stop)

    def test_a_server_dripping_its_headers_is_cut_at_the_deadline(self):
        t0 = time.monotonic()
        with self.assertRaises(pv.ProviderError) as e:
            pv.https_post('https://localhost:%d/v1/messages' % self.ls.getsockname()[1], {'x-api-key': KEY}, b'{}', 2)
        took = time.monotonic() - t0
        self.assertLess(took, 5, 'the header phase is bounded by the deadline (timeout 2 s), took %.1f s' % took)
        self.assertIn('longer than', str(e.exception))
        self.assertNotIn(KEY, str(e.exception))


class Cost(unittest.TestCase):
    def test_a_known_model_has_an_estimate_and_an_unknown_one_none(self):
        c = pv.load_config(env={}, home=tempfile.gettempdir())
        self.assertEqual(pv.estimate_cost(c, 'anthropic', 'claude-sonnet-5-5', 1000000, 100000), 3.0)
        self.assertIsNone(pv.estimate_cost(c, 'openai', 'my-openai-model', 10, 10))
        self.assertIsNone(pv.estimate_cost(c, 'anthropic', 'claude-sonnet-5-5', None, 10))


class Prompt(unittest.TestCase):
    def test_the_prompt_holds_the_record_and_the_rules(self):
        p = pv.build_prompt({'schema': 'odys.incident-report.input.v1', 'evidence': [{'id': 'ev-1'}]})
        self.assertIn('ev-1', p['user'])
        for rule in ('[ev:', 'never', 'suggest', '## Likely root cause', 'exactly'):
            self.assertIn(rule, p['system'])

    def test_the_prompt_states_the_fail_closed_grounding_rules(self):
        s = pv.build_prompt({})['system']
        for rule in ('Every sentence ends with its citation', 'semicolon', 'parentheses', 'modal', 'imperative', 'ending in Z',
                     'character for character', 'this sentence cites', 'spell', 'plain prose', 'rejects the whole text'):
            self.assertIn(rule, s)
        self.assertEqual(pv.PROMPT_VERSION, 'odys-incident-report-6')

    def test_the_narrator_is_asked_for_the_narrative_sections_only(self):
        s = pv.SYSTEM
        sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
        import grounding
        self.assertIn(', '.join('## %s' % x for x in grounding.NARRATIVE), s)
        for name in grounding.TEMPLATE_ONLY:
            self.assertIn(name, s.split('Do not write')[1].split('\n')[0], name)
        for rule in ('dash', 'slash', 'table', 'more than', 'weekday', 'subject'):
            self.assertIn(rule, s)

    def test_a_prompt_with_a_path_user_host_or_key_is_not_sent(self):
        env = {'ANTHROPIC_API_KEY': KEY}
        self.assertEqual(pv.prompt_problems({'system': 's', 'user': 'svc-001 deployment/svc-001'}, env, user='odysuser', host='odyshost'), [])
        for text in ('/home/odysuser/x', '/tmp/claude/x', 'ran by odysuser', 'on odyshost', KEY, '/Users/someone/x'):
            self.assertTrue(pv.prompt_problems({'system': 's', 'user': text}, env, user='odysuser', host='odyshost'), text)


class PromptMatchesTheCheck(unittest.TestCase):
    """The rules the prompt states are the rules grounding.check enforces: the per-sentence citation, no number word or
    ordinal, no unit word alone, no advice word, and only words the check admits (prompt odys-incident-report-6)."""

    @classmethod
    def setUpClass(cls):
        sys.path.insert(0, os.path.dirname(TESTS))
        import grounding
        cls.g = grounding
        cls.bundle = {'evidence': [
            {'id': 'ev-003', 'kind': 'METRIC', 'summary': 'HTTP 5xx ratio svc-000 confirmed above its baseline band at '
                                                          '2026-01-01T00:05:21.000Z (baseline 0, anomalous values 0.5)'},
            {'id': 'ev-1', 'kind': 'METRIC', 'summary': 'error ratio svc-001 rose from a baseline of 0 to 0.5'}]}

    def text(self, sentence):
        return '\n\n'.join('## %s\n\n%s' % (name, sentence) for name in self.g.NARRATIVE)

    def failures(self, sentence):
        return self.g.check(self.text(sentence), self.bundle)

    def test_the_prompt_asks_for_one_citation_in_every_sentence(self):
        s = pv.SYSTEM
        for rule in ('Every sentence carries its own citation', 'Two sentences never share one citation', 'write a period nowhere else',
                     'no abbreviation', 'this sentence itself cites', 'No number word and no ordinal', 'first, second, third',
                     'No derived quantity', 'Never a unit word without its number', 'upper-case word', 'is a value',
                     'its fraction included'):
            self.assertIn(rule, s)

    def test_the_prompt_s_own_examples_pass_and_its_counter_example_fails(self):
        good = 'The HTTP 5xx ratio of svc-000 was confirmed above its baseline band at 2026-01-01T00:05:21.000Z [ev:ev-003].'
        self.assertIn(good, pv.SYSTEM)
        self.assertEqual(self.failures(good), [])
        self.assertEqual(self.failures('The error ratio rose [ev:ev-1]. The error ratio fell [ev:ev-1].'), [])
        self.assertIn('markup', {f['rule'] for f in self.failures('The error ratio rose. The error ratio fell [ev:ev-1].')})
        self.assertEqual(self.failures('The error ratio rose and remained above its baseline band [ev:ev-1].'), [])
        self.assertTrue(self.failures('The error ratios rose and were confirmed [ev:ev-1].'))
        self.assertTrue(self.failures('The error ratio rose, then fell [ev:ev-1].'))
        self.bundle = dict(self.bundle, evidence=self.bundle['evidence'] + [{'id': 'ev-2', 'kind': 'TRACE', 'summary': 'svc-001 had 0 crash/kill/rollout events up to the cutoff'}])
        self.assertIn('no crash event, no kill event and no rollout event', pv.SYSTEM)
        self.assertEqual(self.failures('The svc-001 service had no crash event, no kill event and no rollout event [ev:ev-2].'), [])
        for s in ('The svc-001 service had no crash, kill or rollout events [ev:ev-2].', 'The svc-001 service had no crash or kill events [ev:ev-2].'):
            self.assertIn('advice', {f['rule'] for f in self.failures(s)}, s)
        self.assertIn('time', {f['rule'] for f in self.failures('The incident opened at 2026-01-01T00:05:21.000Z [ev:ev-1].')})
        self.assertEqual(self.failures('The incident opened at 2026-01-01T00:05:21.000Z [ev:ev-1, ev:ev-003].'), [])

    def test_every_listed_narrative_word_passes_the_word_rule(self):
        for w in pv.NARRATIVE_WORDS:
            self.assertIn(w, pv.SYSTEM)
            self.assertIn(w, self.g.VOCABULARY, w)
            for bad in (self.g.ADVICE, self.g.IMPERATIVES, self.g.NUMBER_WORDS, self.g.HEDGES, self.g.TIME_WORDS):
                self.assertNotIn(w, bad, w)

    def test_every_word_the_prompt_forbids_is_rejected_by_the_check(self):
        s = pv.SYSTEM
        listed = s.split('none of these words, even where the record writes them: ')[1].split('.\n')[0]
        modals = s.split('No modal verb (')[1].split(')')[0]
        numbers = s.split('also not as an ordinary word: never ')[1].split(' and the like')[0]
        for w in [x.strip() for x in (listed + ', ' + modals + ', ' + numbers).split(',')]:
            if w in ('last-but-one',):
                continue
            self.assertTrue(self.failures('The error ratio of svc-001 rose %s [ev:ev-1].' % w), w)
        for unit in ('seconds', 'minutes', 'percent', 's', 'ms'):
            self.assertTrue(self.failures('The error ratio of svc-001 rose within %s [ev:ev-1].' % unit), unit)
        for hedge in ('about', 'over', 'above', 'nearly', 'more than', 'up to', 'at least'):
            self.assertTrue(self.failures('The error ratio of svc-001 rose to %s 0.5 [ev:ev-1].' % hedge), hedge)
        self.assertEqual(self.failures('The error ratio of svc-001 rose to 0.5 [ev:ev-1].'), [])

    def test_the_words_never_written_after_a_comma_or_a_conjunction_are_refused_there(self):
        for w in ('is', 'are', 'were', 'be', 'been', 'time', 'then', 'so', 'one', 'noon', 'restart', 'trigger', 'grade'):
            self.assertIn(w if w not in ('trigger', 'grade') else 'base-form verb', pv.SYSTEM)
            self.assertTrue(self.failures('The error ratio of svc-001 rose and %s 0.5 [ev:ev-1].' % w), w)
        self.assertTrue(self.failures('The queue svc-019[q0] rose [ev:ev-1].'), 'a bracket of a name the record writes')

    def test_a_number_time_or_code_counts_only_in_the_evidence_this_sentence_cites(self):
        self.assertTrue(self.failures('The ratio of svc-000 was confirmed at 2026-01-01T00:05:21.000Z [ev:ev-1].'))
        self.assertTrue(self.failures('The ratio of svc-000 was confirmed at 2026-01-01T00:05:21Z [ev:ev-003].'))
        self.assertTrue(self.failures('The HTTP ratio of svc-001 rose [ev:ev-1].'))
        self.assertTrue(self.failures('The error ratio of svc-001 rose by 0.4 [ev:ev-1].'))


if __name__ == '__main__':
    unittest.main()
