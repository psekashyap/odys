"""LLM providers of the incident report narrator: Anthropic (Messages API) and OpenAI (Chat Completions), over HTTPS with
the standard library only (urllib, ssl). The HTTPS proxy of the environment is honoured (urllib's ProxyHandler) and the
system CA bundle verifies the server (ssl.create_default_context; SSL_CERT_FILE is honoured).

Configuration (load_config): reports-config.json beside this file, then the fields of ODYS_REPORTS_CONFIG=<file> or else
~/.odys/reports.json. Provider auto (the default) is Anthropic when ANTHROPIC_API_KEY is set, else the template report with
no request; none, anthropic and openai are explicit settings. Keys (load_key): ANTHROPIC_API_KEY / OPENAI_API_KEY, else that line of ~/.odys/llm.env, a regular
file of this user with mode 0600 or stricter (a looser mode, another owner or a symlink is refused). A key is held in
memory for the request only: it is never logged, recorded, cached or put in an error message.

The model receives only the report input (report_input.build_bundle) and the rules (SYSTEM); prompt_problems() refuses to
send a prompt that holds an absolute path, this user's or this host's name, or a key.
"""
import http.client
import json
import os
import re
import socket
import ssl
import stat
import threading
import time
import urllib.error
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
DEFAULT_CONFIG = os.path.join(HERE, 'reports-config.json')
PROVIDERS = ('auto', 'none', 'anthropic', 'openai')
KEY_ENV = {'anthropic': 'ANTHROPIC_API_KEY', 'openai': 'OPENAI_API_KEY'}
ANTHROPIC_URL = 'https://api.anthropic.com/v1/messages'
ANTHROPIC_VERSION = '2026-10-21'
OPENAI_URL = 'https://api.openai.com/v1/chat/completions'
FIELDS = ('schema', 'about', 'provider', 'models', 'timeout_s', 'total_timeout_s', 'max_tokens', 'anthropic_effort', 'prices_note',
          'prices_usd_per_mtok')
MAX_RESPONSE = 4 << 20
CHUNK = 64 << 10
CEILINGS = {'timeout_s': 900, 'total_timeout_s': 3600, 'max_tokens': 64000}   # a larger value is a configuration problem
PROMPT_VERSION = 'odys-incident-report-6'

# The narrative words the prompt lists (grounding.VOCABULARY without its verbs in the base form): any of them passes the
# word rule whatever the record says (tests/test_providers.py checks the list against grounding).
NARRATIVE_WORDS = """a across after against all also alternative among an and are as at became because been before began
being between both but by carried cause caused changed cited cites concentrated confidence contradicting contradicts
decision decreased described describes detected did does during each earlier ended error errors evidence example fell
followed follows for found from gap gave given had handled happened has held in incident included includes increased into
is it item items its kept latency later led likely listed lists made marked measured named no none nor not numbered
observed occurred of on only opened or other per period placed raised rate ratio reached recorded remained remains
reported request requests result results rose root ruled same sample samples saw seen selected service services showed
shown shows since started stated states stayed stopped supported supports than that the their them there these they this
those through throughout to toward until value verdict via was were when where whether which while who whose window
windows with within without wrote""".split()

SYSTEM = """You rewrite one ODYS incident record into the narrative of a root-cause-analysis report for a person.
A strict automatic checker reads your text sentence by sentence and checks each sentence only against the summaries of the evidence items that this sentence itself cites. One sentence that breaks a rule rejects the whole text, and ODYS then shows its own template report. Prefer fewer, shorter, plainer sentences that copy the record over any sentence that could fail.

Output
- Output exactly these second-level headings, once each, in this order: ## Summary, ## Impact, ## Timeline, ## Likely root cause, ## Evidence. Nothing before ## Summary and no other heading.
- Do not write the sections Actions taken and rejected, Recovery or Open questions: ODYS writes them itself from its records and shows them after your text.
- Under each heading write plain prose: paragraphs of sentences. No list, no numbered item, no table, no quote, no code, no HTML, no link, no URL, no domain name, no emphasis. Every line starts with a letter or a digit.

One citation in every sentence
- Every sentence ends with its citation and then a period: "The HTTP 5xx ratio of svc-000 was confirmed above its baseline band at 2026-01-01T00:05:21.000Z [ev:ev-003]." Every sentence carries its own citation, also the first sentence of a paragraph and a short sentence. Two sentences never share one citation: "A rose. B fell [ev:ev-1]." is rejected; write "A rose [ev:ev-1]. B fell [ev:ev-1]."
- The checker ends a sentence only at a closing citation bracket followed by a period, so write a period nowhere else: no abbreviation (e.g, i.e, vs, etc, approx), no initials, no sentence without a citation. A dot appears only inside a number or a name copied from the record (0.884, x0.9846).
- Cite only ids of the record's "evidence" list, copied exactly (several in one bracket: [ev:a, ev:b]). Put no citation anywhere else in the sentence, no square bracket anywhere else, and write "ev:" nowhere else.
- Cite the evidence item whose summary writes the facts of the sentence. Every number, time and upper-case code of a sentence must be written in the summary of an item that this sentence cites: a hypothesis, a claim, another part of the record or an item cited by another sentence does not count. When the facts come from two items, cite both or write two sentences.

Characters
- Use only ASCII letters, digits, spaces, commas and periods. A colon only inside a timestamp or a name the record writes (queue:q0). A hyphen, an underscore or a slash only inside a name or value the record writes (svc-001, INSUFFICIENT_EVIDENCE, svc-002/datastore:d0:postgres). A percent sign only right after a number where a cited summary writes it so. No semicolon, no parentheses, no quote or apostrophe, no dash between words, no question or exclamation mark. Write a name without the bracketed part the record adds to it: svc-000[r0] becomes svc-000.

Numbers
- Every number in a sentence is copied character for character from the summary of an evidence item that this sentence cites, with the same unit word after it as there, or none when the summary writes none. Write no number those cited summaries do not write: do not round, convert, compute, add, subtract, count, compare, estimate or spell out a number. No derived quantity: no difference, sum, ratio, multiple or duration between two times (no "3 s later", no "rose by 0.4").
- Do not hedge or bound a number: no about, around, roughly, nearly, almost, some, several, many, few, multiple, over, under, above, below, beyond, exceeding, more than, less than, fewer, higher, lower, greater, up to, at least, at most within two words of a number.
- No number word and no ordinal anywhere, also not as an ordinary word: never zero, one, two, three, ten, single, double, triple, half, quarter, once, twice, dozen, first, second, third, fourth, last-but-one and the like. Write "began" or "earlier" where you would write first, and "later" where you would write second or then.
- A unit word (ms, s, sec, seconds, m, min, minutes, h, hours, d, days, weeks, months, years, percent, pct) only right after a number that a cited summary writes followed by that same unit word. Never a unit word without its number (no "within seconds", "minutes later", "a second").

Times
- Write a time only as a full timestamp ending in Z that a cited summary writes, copied character for character, its fraction included (2026-12-08T15:14:04.000Z stays 2026-12-08T15:14:04.000Z, never 2026-12-08T15:14:04Z). Before writing a timestamp, find it in the summary of an item that this sentence cites: a cutoff, decision or opening time that only the decision:record evidence writes needs ev:decision:record in that sentence, cited together with the other items ([ev:ev-148, ev:decision:record]); otherwise leave the time out. Never a bare clock time, a date alone, a time zone, UTC, a time of day, a weekday, a month or a relative day (today, morning, night, noon).

Words
- Use the record's own words and these plain narrative words: """ + ' '.join(NARRATIVE_WORDS) + """. Any other word must be written somewhere in the record. Name no service, system, place, team, mechanism or cause the record does not name.
- An upper-case word (STRONG, NO_ACTION_NEEDED, HTTP) is a value: write it only where an evidence item that this sentence cites writes it, as is. A code that only a hypothesis, a claim or another part of the record writes, such as a mechanism like DB_LOCK_CONTENTION, is written in the record's lower-case words instead (db lock contention) or left out. ODYS may always be written.

No advice
- Restate only what the record says. You never decide, never suggest or recommend an action, never judge what to do, never speculate beyond the record, and you have no access to ground truth. Describe; never instruct.
- No modal verb (should, could, would, may, might, must, can, cannot, will, shall, need) and none of these words, even where the record writes them: recommend, recommended, suggest, consider, propose, proposed, appropriate, expected, expect, important, critical, necessary, required, require, essential, best, better, safe, worth, fix, resolve, remedy, mitigate, mitigation, workaround, solution, option, options, path, way, course, plan, step, steps, next, forward, priority, prevent, avoid, ensure, warrant, justify, let, please, if, unless, otherwise, instead, so, therefore, thus, hence, then, now, immediately, you, your, we, our, us, I.
- Use an action word in its base form (restart, rollback, roll, revert, redeploy, deploy, scale, kill, stop, start, run, set, use, check, change, update, patch, limit, block, drop, clear, reset, hold, watch, review, monitor, page, route, switch, move, wait, keep, make, try, do, add, remove, increase, decrease, reduce, raise, lower and the like) only as a noun right after the, a, an, this, that, its, their, no, each or any, or one word after them (the rollback, a restart, the svc-001 restart): anywhere else it reads as an imperative. This holds inside a phrase copied from the record too, and such a word never comes right after a comma or after and, or, but or nor: for the record's crash, kill or rollout events write no crash event, no kill event and no rollout event. Elsewhere use its past form ending in -ed (restarted, rolled back, killed), a noun of the record, or leave it out. Never write a past participle that looks like the base form (set, run, cut, put, hit) after was or were.
- Never write is to, was to, are to, were to, be to or time to.

Sentence shape
- Begin every sentence with its subject: The, A, An, This, Its, Each, No, ODYS, Governance, Decision or a name the record writes (svc-002), never with a preposition, a time, a number word, a verb or an adverb (write "The decision 0 was decided at 2026-01-01T00:05:26Z", not "At 2026-01-01T00:05:26Z decision 0 was decided" and not "Then decision 0 was decided").
- After every comma and after every and, or, but or nor, the next word is one of: the, a, an, this, its, their, it, not, with, at, on, in, from, by, after, before, during, while, which, whose, a number, a name the record writes, or a verb in the past tense ending in -ed. Never is, are, were, be, been, time, then, so, a base-form verb, a number word or a time word there. Write "The ratio rose and remained above its baseline band" or "The ratio rose, and the latency rose" and never "The ratio rose and was confirmed".
- ## Likely root cause states the decision's confidence (decision.confidence.value) copied exactly as the decision:record evidence writes it, in a sentence that cites ev:decision:record.
- One sentence that breaks a rule rejects the whole text, and ODYS then shows its own template report."""


class ProviderError(Exception):
    pass


def _read_json(path):
    with open(path) as f:
        return json.load(f)


def load_config(env=None, home=None):
    """The narrator configuration with 'model' (the provider's model) and 'problems' ([] when usable). Provider 'auto' (the
    default) becomes 'anthropic' when ANTHROPIC_API_KEY is set (or ~/.odys/llm.env exists: load_key) and 'none' otherwise;
    'provider_setting' keeps the configured value and 'provider_choice' says what auto chose and why."""
    env = os.environ if env is None else env
    home = home or os.path.expanduser('~')
    c = _read_json(DEFAULT_CONFIG)
    problems = []
    user = env.get('ODYS_REPORTS_CONFIG') or (os.path.join(home, '.odys', 'reports.json')
                                              if os.path.isfile(os.path.join(home, '.odys', 'reports.json')) else None)
    if user:
        try:
            u = _read_json(user)
        except (OSError, ValueError) as e:
            u = {}
            problems.append('the reports config %s does not load (%s)' % (os.path.basename(user), type(e).__name__))
        if not isinstance(u, dict):
            u, problems = {}, problems + ['the reports config is not an object']
        for k, v in u.items():
            if k not in FIELDS:
                problems.append('the reports config has an unknown field %r' % k)
            elif k in ('models', 'prices_usd_per_mtok') and not isinstance(v, dict):
                problems.append('%s must be an object' % k)
            elif k == 'models':
                c['models'] = dict(c['models'], **v)
            elif k == 'prices_usd_per_mtok':
                if not all(isinstance(m, dict) or m is None for m in v.values()):
                    problems.append('prices_usd_per_mtok must map a provider to an object')
                else:
                    c[k] = dict(c[k], **{p: dict(c[k].get(p) or {}, **(m or {})) for p, m in v.items()})
            else:
                c[k] = v
    if c.get('provider') not in PROVIDERS:
        problems.append('provider must be one of %s' % ', '.join(PROVIDERS))
    c['provider_setting'], c['provider_choice'] = c.get('provider'), None
    if c.get('provider') == 'auto':                   # Claude when its key is set, else the template report (no request)
        key, why = load_key('anthropic', env, home)
        c['provider'] = 'anthropic' if key or why else 'none'
        c['provider_choice'] = ('provider auto chose anthropic: ANTHROPIC_API_KEY is set' if key else
                                'provider auto chose anthropic: ~/.odys/llm.env exists but is refused' if why else
                                'provider auto chose the template report: ANTHROPIC_API_KEY is not set (nor in ~/.odys/llm.env)')
    for k in ('timeout_s', 'total_timeout_s', 'max_tokens'):
        if isinstance(c.get(k), bool) or not isinstance(c.get(k), int) or c[k] <= 0:
            problems.append('%s must be a positive integer' % k)
        elif c[k] > CEILINGS[k]:
            problems.append('%s must be at most %d' % (k, CEILINGS[k]))
    if not problems and c['timeout_s'] > c['total_timeout_s']:
        problems.append('timeout_s must not exceed total_timeout_s')
    named = 'anthropic' if c['provider_setting'] == 'auto' else c.get('provider')    # auto's model is checked whatever it chose
    model = (c.get('models') or {}).get(named) if named in KEY_ENV else None
    if named in KEY_ENV and not (isinstance(model, str) and re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._:-]{0,127}', model)):
        problems.append('provider %s needs a model in models.%s (an OpenAI model has no default)' % (named, named))
        model = None
    c['model'] = model if c.get('provider') in KEY_ENV else None
    c['problems'] = problems
    return c


def load_key(provider, env=None, home=None):
    """(key, None), (None, None) when no key is set, or (None, why) when the key file is refused. `why` holds no key."""
    env = os.environ if env is None else env
    name = KEY_ENV.get(provider)
    if not name:
        return None, None
    if env.get(name):
        return env[name], None
    path = os.path.join(home or os.path.expanduser('~'), '.odys', 'llm.env')
    try:
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW)
    except FileNotFoundError:
        return None, None
    except OSError:
        return None, '~/.odys/llm.env is refused: not a regular file of this user (a symlink is refused)'
    with os.fdopen(fd) as f:
        st = os.fstat(f.fileno())
        if not stat.S_ISREG(st.st_mode) or st.st_uid != os.getuid():
            return None, '~/.odys/llm.env is refused: not a regular file of this user'
        if st.st_mode & 0o077:
            return None, '~/.odys/llm.env is refused: its mode %04o is looser than 0600 (chmod 600 ~/.odys/llm.env)' % stat.S_IMODE(st.st_mode)
        for line in f.read(1 << 16).splitlines():
            k, sep, v = line.strip().partition('=')
            if sep and k.strip() == name:
                v = v.strip()
                if len(v) >= 2 and v[0] == v[-1] and v[0] in '"\'':
                    v = v[1:-1]
                return (v or None), None
    return None, None


def build_prompt(bundle):
    return {'system': SYSTEM, 'user': 'ODYS incident record (JSON):\n' + json.dumps(bundle, indent=1, sort_keys=True, ensure_ascii=False)}


GENERIC_ACCOUNTS = ('root', 'user', 'admin', 'ubuntu', 'runner', 'node', 'odys')   # name no person: not looked for
ABSOLUTE_PATH = re.compile(r'(?<![\w.-])/(home|root|tmp|Users|var|etc|opt|private|mnt|srv|run)/')


def prompt_problems(prompt, env=None, user=None, host=None):
    """Why a prompt may not be sent: it holds an absolute path, the user's or the host's name (a generic account name such
    as root names no person and is not looked for), or a key."""
    env = os.environ if env is None else env
    if user is None:
        import getpass
        try:
            user = getpass.getuser()
        except Exception:     # noqa: BLE001 - no user name: nothing to look for
            user = ''
    if host is None:
        import socket
        host = socket.gethostname()
    text = prompt['system'] + '\n' + prompt['user']
    p = []
    if ABSOLUTE_PATH.search(text):
        p.append('the prompt holds an absolute path')
    for what, word in (('user', user), ('host', host)):
        if word and len(word) >= 3 and word.lower() not in GENERIC_ACCOUNTS and re.search(r'(?<![A-Za-z0-9])%s(?![A-Za-z0-9])' % re.escape(word), text):
            p.append('the prompt holds this %s name' % what)
    for name in KEY_ENV.values():
        if env.get(name) and env[name] in text:
            p.append('the prompt holds a key')
    return p


def request_body(provider, model, prompt, cfg):
    if provider == 'anthropic':
        body = {'model': model, 'max_tokens': cfg['max_tokens'], 'system': prompt['system'],
                'messages': [{'role': 'user', 'content': prompt['user']}]}
        if cfg.get('anthropic_effort'):
            body['output_config'] = {'effort': cfg['anthropic_effort']}
        return body
    return {'model': model, 'max_completion_tokens': cfg['max_tokens'],
            'messages': [{'role': 'system', 'content': prompt['system']}, {'role': 'user', 'content': prompt['user']}]}


class NoRedirect(urllib.request.HTTPRedirectHandler):
    """Every redirect is refused: a 30x is never followed, so the key in the request headers is never re-sent to another
    scheme, host or path. The error names neither the location nor the key."""
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise ProviderError('the endpoint answered HTTP %s, a redirect: redirects are refused' % code)


class Watchdog:
    """Ends one request at its wall-clock deadline, whatever phase it is in (connect, TLS, status line, headers, body): at
    the deadline every connection the request opened is shut down (both directions), so a blocked read returns at once.
    A socket read is otherwise bounded only by the socket timeout, which a server that drips one byte at a time resets."""

    def __init__(self):
        self.conns, self.expired, self.done, self.lock = [], False, False, threading.Lock()

    def track(self, conn):
        with self.lock:
            self.conns.append(conn)
            late = self.expired
        if late:
            self._shut(conn)

    @staticmethod
    def _shut(conn):
        sock = getattr(conn, 'sock', None)
        if sock is not None:
            try:
                socket.socket.shutdown(sock, socket.SHUT_RDWR)   # the plain socket's: an SSL socket keeps its state for the reader
            except OSError:
                pass

    def expire(self):
        with self.lock:
            if self.done:
                return
            self.expired = True
            conns = list(self.conns)
        for c in conns:
            self._shut(c)

    def finish(self):
        with self.lock:
            self.done = True


class WatchedHTTPS(urllib.request.HTTPSHandler):
    """The real HTTPS handler, whose connections its watchdog (set by https_post) can shut down at the deadline."""
    watchdog = None

    def https_open(self, req):
        dog = self.watchdog

        class Conn(http.client.HTTPSConnection):
            def connect(self):
                if dog is not None:
                    dog.track(self)
                super().connect()
                if dog is not None and dog.expired:
                    Watchdog._shut(self)
        return self.do_open(Conn, req, context=self._context)


def opener(*extra):
    """The urllib opener of https_post: the system CA bundle, the environment's proxy and NoRedirect (extra: handlers a test
    adds in front of the real HTTPS handler)."""
    return urllib.request.build_opener(WatchedHTTPS(context=ssl.create_default_context()), NoRedirect(), *extra)


def _read(r, deadline, timeout):
    """At most MAX_RESPONSE + 1 bytes of r, read in chunks, refused once the wall clock passes the deadline: a slow drip
    cannot hold the request past timeout (each socket read is itself bounded by timeout)."""
    out, read = bytearray(), getattr(r, 'read1', None) or r.read    # read1: one socket read, whatever has arrived
    while len(out) <= MAX_RESPONSE:
        if time.monotonic() > deadline:
            raise ProviderError('the answer took longer than %ss' % timeout)
        chunk = read(min(CHUNK, MAX_RESPONSE + 1 - len(out)))
        if not chunk:
            break
        out += chunk
    return bytes(out)


def https_post(url, headers, body, timeout):
    """(status, response bytes) of one HTTPS POST: the system CA bundle, the environment's proxy, every redirect refused,
    the whole request within `timeout` seconds of wall clock: _read checks the deadline between reads, and a Watchdog
    shuts the connection down at the deadline, so neither a slow connect nor a dripped status line, header or body holds
    it longer."""
    if not url.startswith('https://'):
        raise ProviderError('only https endpoints are used')
    req = urllib.request.Request(url, data=body, headers=headers, method='POST')
    deadline = time.monotonic() + timeout
    dog, op = Watchdog(), opener()
    for h in op.handlers:
        if isinstance(h, WatchedHTTPS):
            h.watchdog = dog
    timer = threading.Timer(timeout, dog.expire)
    timer.daemon = True
    timer.start()
    try:
        try:
            with op.open(req, timeout=timeout) as r:
                status, data = r.status, _read(r, deadline, timeout)
        except urllib.error.HTTPError as e:
            status, data = e.code, _read(e, deadline, timeout)
        except (urllib.error.URLError, OSError, ssl.SSLError, http.client.HTTPException) as e:
            if dog.expired or time.monotonic() > deadline:
                raise ProviderError('the answer took longer than %ss' % timeout) from None
            raise ProviderError('the request failed: %s' % type(getattr(e, 'reason', e)).__name__) from None
        if dog.expired:                 # the watchdog cut the answer short: what was read is not the answer
            raise ProviderError('the answer took longer than %ss' % timeout)
        return status, data
    finally:
        dog.finish()
        timer.cancel()


def call(provider, model, key, prompt, cfg, transport=https_post):
    """{'text', 'input_tokens', 'output_tokens', 'stop_reason', 'model', 'latency_ms', 'raw'} of one request; ProviderError
    for a failed, truncated or refused answer (its message never holds the key)."""
    body = json.dumps(request_body(provider, model, prompt, cfg)).encode()
    if provider == 'anthropic':
        headers = {'content-type': 'application/json', 'x-api-key': key, 'anthropic-version': ANTHROPIC_VERSION}
        url = ANTHROPIC_URL
    elif provider == 'openai':
        headers = {'content-type': 'application/json', 'authorization': 'Bearer ' + key}
        url = OPENAI_URL
    else:
        raise ProviderError('no provider')
    t0 = time.monotonic()
    status, raw = transport(url, headers, body, cfg['timeout_s'])
    latency = int((time.monotonic() - t0) * 1000)
    if len(raw) > MAX_RESPONSE:
        raise ProviderError('the answer is larger than %d bytes' % MAX_RESPONSE)
    try:
        doc = json.loads(raw.decode())
    except (UnicodeDecodeError, ValueError):
        raise ProviderError('HTTP %s: the answer is not JSON' % status) from None
    if status != 200:
        err = doc.get('error') if isinstance(doc, dict) else None
        kind = err.get('type') if isinstance(err, dict) else None
        raise ProviderError('HTTP %s%s' % (status, (' (%s)' % kind) if isinstance(kind, str) and re.fullmatch(r'[a-z_]{1,64}', kind) else ''))
    usage = doc.get('usage') or {}
    if provider == 'anthropic':
        stop = doc.get('stop_reason')
        text = ''.join(b.get('text', '') for b in doc.get('content') or [] if isinstance(b, dict) and b.get('type') == 'text')
        tin, tout, ok = usage.get('input_tokens'), usage.get('output_tokens'), stop == 'end_turn'
    else:
        ch = (doc.get('choices') or [{}])[0]
        stop = ch.get('finish_reason')
        text = (ch.get('message') or {}).get('content') or ''
        tin, tout, ok = usage.get('prompt_tokens'), usage.get('completion_tokens'), stop == 'stop'
    if not ok:
        raise ProviderError('the answer stopped with %s' % (stop if isinstance(stop, str) and len(stop) < 40 else 'an unknown reason'))
    return {'text': text, 'input_tokens': tin if isinstance(tin, int) else None, 'output_tokens': tout if isinstance(tout, int) else None,
            'stop_reason': stop, 'model': doc.get('model') if isinstance(doc.get('model'), str) else model, 'latency_ms': latency}


def estimate_cost(cfg, provider, model, tokens_in, tokens_out):
    """An estimate in USD from the configured list prices, or None when the model is not listed or a count is missing."""
    price = ((cfg.get('prices_usd_per_mtok') or {}).get(provider) or {}).get(model)
    if not isinstance(price, dict) or not isinstance(tokens_in, int) or not isinstance(tokens_out, int):
        return None
    try:
        return round((tokens_in * float(price['input']) + tokens_out * float(price['output'])) / 1e6, 6)
    except (KeyError, TypeError, ValueError):
        return None
