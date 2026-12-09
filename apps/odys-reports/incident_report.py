"""Incident reports of one sealed episode of a post-seal output directory (stdlib). Never in the decision path: it runs
after the decisions were sealed, governed and evaluated (local_env.post_seal runs it as its own step, and `odys report
<episode>` runs it again), with a deadline, and a failure here never changes an episode, its post-seal status or its
outcome. The Brain, the policy, governance, the executor and the evaluator never read what it writes
(tests/test_boundary.py).

    python3 -I -B apps/odys-reports/incident_report.py [--hold-files F1:F2] --post-seal <post-seal dir> --episode <ep>
        [--template] [--json] [--out <reports root>]

reports/<ep>/REPORT-STEP.json (odys.incident-report.step.v1) holds the step's state: RUNNING (with its pid, started_at
and deadline_at) from its start, then DONE, PARTIAL, NOT_RUN, FAILED, ABORTED_BY_HOLD or STOPPED (with the reason).
local_env.post_seal launches this program detached and never waits for it, so this file is the only record of how the
step went.

The host hold (tools/odys-hold): launched in a session of its own, the step is outside the process group that
hold-run.sh stops, so it watches the same hold files itself: --hold-files (local_env passes the campaign's), else
HOLD_FILES, else hold-run.sh's default ~/odys-work/completion/LIVE-HOLD:~/factory-store/STOP (hold_files_of). A hold
present at the start, before any LLM request, between decisions, or appearing while a request is in flight (a watcher
polls every HOLD_POLL_S seconds, default 2, and interrupts the step) ends it at once: ABORTED_BY_HOLD, exit 8, as
hold-run.sh's own. SIGTERM, SIGHUP or Ctrl-C end it as STOPPED (exit 4). The template reports already written stay.

Per decision dNNN of run/<ep>/brain (report_input.load_episode reads the Brain-safe inputs and verifies them):
  1. the template report (template.render) of every verified decision is written first (INCIDENT-REPORT.json with
     llm.status PENDING when an LLM pass follows, and INCIDENT-REPORT.md), so a report exists whatever happens next,
     the backstop included;
  2. with a provider configured (providers.load_config) and its key set (providers.load_key), unless --template, the LLM
     rewrites the report input. Its answer is cached by the report input's sha256 (with the provider, the model and the
     prompt's sha256; the file name holds the prompt version and the request's sha256, so another prompt never reads or
     overwrites it), so a replay shows the same text without a request. The LLM writes only the narrative sections
     (grounding.NARRATIVE); its answer is shown only when every sentence passes the strict grounding check
     (grounding.check), followed by the template's own sections that can carry advice (grounding.TEMPLATE_ONLY:
     template.compose). One failing sentence rejects the whole answer: the template is shown (status REJECTED) and the
     failures, each {section, sentence, rule, token}, are recorded in grounding.failures and in REPORT-STEP.json;
  3. reports/<ep>/dNNN/INCIDENT-REPORT.json (odys.incident-report.v1, stamped content_sha256) and INCIDENT-REPORT.md
     (the text shown) are replaced with the outcome, then REPORT-STEP.json with the step's summary.

The record never holds a key, and it keeps no rejected text (only its sha256 and the offending words; the text stays in
the private cache). Provider auto (providers.load_config) records what it chose in REPORT-STEP.json (provider_setting,
provider_choice) and, when it chose the template, in each record's llm.reason (status NO_KEY).
Exit: 0 every decision has a report | 1 a decision did not verify and has none (PARTIAL) | 2 no Brain sequence | 3 error
(FAILED: a crash or the backstop, with the reason in REPORT-STEP.json) | 4 STOPPED by a signal | 8 ABORTED_BY_HOLD.
"""
import argparse
import hashlib
import json
import os
import re
import signal
import sys
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import grounding  # noqa: E402
import providers as pv  # noqa: E402
import report_input as ri  # noqa: E402
import template  # noqa: E402

SCHEMA = 'odys.incident-report.v1'
STEP_SCHEMA = 'odys.incident-report.step.v1'
CACHE_SCHEMA = 'odys.incident-report.cache.v1'
TEMPLATE_BADGE = 'Template report'
BACKSTOP_GRACE_S = 60


class Backstop(BaseException):
    """The step ran past its deadline (SIGALRM). A BaseException, so no `except Exception` on the provider path swallows it."""


class HoldAbort(BaseException):
    """A host hold file exists (tools/odys-hold): the step ends at once. A BaseException, like Backstop."""


class Stopped(BaseException):
    """SIGTERM, SIGHUP or Ctrl-C reached the step."""


HOLD_POLL_S = 2.0


def hold_files_of(env, home):
    """The hold files the step watches when none are named: HOLD_FILES (':'-separated; an empty value is unset), else the
    default of tools/odys-hold/hold-run.sh."""
    listed = env.get('HOLD_FILES') or '%s:%s' % (os.path.join(home, 'odys-work', 'completion', 'LIVE-HOLD'),
                                                os.path.join(home, 'factory-store', 'STOP'))
    return [f for f in listed.split(':') if f]


def held(files):
    """The first hold file that exists, or None."""
    return next((f for f in files or () if os.path.lexists(f)), None)


def check_hold(files):
    h = held(files)
    if h:
        raise HoldAbort('the hold file %s exists: stopped before any further LLM request' % h)


def sha(b):
    return hashlib.sha256(b if isinstance(b, bytes) else b.encode()).hexdigest()


def _write(path, data):
    """Replace path atomically with data (mode 0600; its directories 0700)."""
    os.makedirs(os.path.dirname(path), mode=0o700, exist_ok=True)
    tmp = '%s.tmp-%d' % (path, os.getpid())
    fd = os.open(tmp, os.O_WRONLY | os.O_CREAT | os.O_TRUNC | os.O_NOFOLLOW, 0o600)
    with os.fdopen(fd, 'w') as f:
        f.write(data)
        f.flush()
        os.fsync(f.fileno())
    os.replace(tmp, path)


def _write_json(path, obj):
    _write(path, json.dumps(obj, indent=1, sort_keys=True) + '\n')


def cache_dir(env, home):
    return os.path.join(env.get('XDG_CACHE_HOME') or os.path.join(home, '.cache'), 'odys', 'incident-reports')


def _safe(s):
    return re.sub(r'[^A-Za-z0-9._-]', '_', s)


def _cache_path(env, home, bundle_sha, provider, model, prompt_sha=None):
    """The cache file of one request: the report input's sha256, the provider, the model, and (prompt_sha given) the prompt
    version and the request's sha256, so an answer to one prompt is never read for, nor overwritten by, another prompt.
    prompt_sha None: the file name of the prompts before odys-incident-report-5 (read only, never written)."""
    if prompt_sha is None:
        return os.path.join(cache_dir(env, home), '%s.%s.%s.json' % (bundle_sha, provider, _safe(model)))
    return os.path.join(cache_dir(env, home), '%s.%s.%s.%s.%s.json' % (bundle_sha, provider, _safe(model), _safe(pv.PROMPT_VERSION),
                                                                       prompt_sha[:16]))


def _cached(path, prompt_sha):
    try:
        with open(path) as f:
            c = json.load(f)
    except (OSError, ValueError):
        return None
    return c if isinstance(c, dict) and c.get('schema') == CACHE_SCHEMA and c.get('prompt_sha256') == prompt_sha else None


def _llm_text(bundle, bundle_sha, cfg, key, env, home, transport, timeout, clock=time.time):
    """(answer dict or None, llm record fields). The answer holds 'text'."""
    provider, model = cfg['provider'], cfg['model']
    prompt = pv.build_prompt(bundle)
    why = pv.prompt_problems(prompt, env)
    if why:
        return None, {'status': 'PROMPT_REFUSED', 'reason': '; '.join(why)}
    prompt_sha = ri.oc.sha256_obj(pv.request_body(provider, model, prompt, cfg))
    path = _cache_path(env, home, bundle_sha, provider, model, prompt_sha)
    hit = _cached(path, prompt_sha) or _cached(_cache_path(env, home, bundle_sha, provider, model), prompt_sha)
    if hit:
        return hit, {'prompt_sha256': prompt_sha, 'cache_hit': True}
    try:
        r = pv.call(provider, model, key, prompt, dict(cfg, timeout_s=timeout), transport=transport)
    except pv.ProviderError as e:
        return None, {'status': 'FAILED', 'reason': str(e), 'prompt_sha256': prompt_sha}
    except Exception as e:  # noqa: BLE001 - whatever the provider path does, the template stands
        return None, {'status': 'FAILED', 'reason': 'unexpected %s' % type(e).__name__, 'prompt_sha256': prompt_sha}
    entry = {'schema': CACHE_SCHEMA, 'bundle_sha256': bundle_sha, 'provider': provider, 'model': model, 'prompt_sha256': prompt_sha,
             'prompt_version': pv.PROMPT_VERSION,
             'response_text': r['text'], 'response_sha256': sha(r['text']), 'input_tokens': r['input_tokens'],
             'output_tokens': r['output_tokens'], 'latency_ms': r['latency_ms'], 'stop_reason': r['stop_reason'],
             'served_model': r['model'], 'created_at': ri.now_iso(clock)}
    try:
        _write_json(path, entry)
    except OSError:
        pass                    # no cache: the next replay asks again
    return entry, {'prompt_sha256': prompt_sha, 'cache_hit': False}


def _no_llm(cfg, key, key_why, template_only):
    """(status, reason) when no LLM request is made for this step, else None."""
    provider = cfg.get('provider')
    if template_only:
        return 'TEMPLATE_REQUESTED', None
    if cfg.get('problems'):
        return 'CONFIG_INVALID', '; '.join(cfg['problems'])
    if provider == 'none':
        return ('NO_KEY', cfg['provider_choice']) if cfg.get('provider_setting') == 'auto' else ('NOT_CONFIGURED', None)
    if key_why:
        return 'KEY_REFUSED', key_why
    if not key:
        return 'NO_KEY', '%s is not set (nor in ~/.odys/llm.env)' % pv.KEY_ENV[provider]
    return None


def _prepared(item, cfg):
    """(bundle, its sha256, the template report, the llm fields with no status) of one verified decision."""
    bundle = ri.build_bundle(item)
    llm = {'provider': cfg.get('provider'), 'model': cfg.get('model'), 'status': None, 'reason': None, 'prompt_sha256': None,
           'response_sha256': None, 'input_tokens': None, 'output_tokens': None, 'latency_ms': None, 'cost_estimate_usd': None,
           'cost_note': cfg.get('prices_note'), 'cache_hit': False, 'stop_reason': None, 'prompt_version': pv.PROMPT_VERSION}
    return bundle, ri.digest(bundle), template.render(bundle), llm


def _record(item, bundle, bundle_sha, tpl, llm, shown='template', text=None, ground=None, clock=time.time):
    d = item['decision']
    provider, model = llm['provider'], llm['model']
    rec = {'schema': SCHEMA, 'episode_ref': item.get('episode') or (d.get('incident') or {}).get('episode_ref'),
           'decision_id': d.get('decision_id'),
           'decision_index': item['index'], 'decision_sha256': (d.get('seal') or {}).get('content_sha256'),
           'sequence_sha256': (item['sequence'].get('seal') or {}).get('content_sha256'),
           'explanation_bundle_sha256': ri.explanation_bundle_sha256(item), 'bundle_sha256': bundle_sha, 'data_state': d.get('data_state'),
           'inputs': item['inputs'], 'notes': item['notes'], 'shown': shown,
           'badge': 'Written by %s %s from ODYS evidence' % (provider, model) if shown == 'llm' else TEMPLATE_BADGE,
           'markdown': tpl if text is None else text, 'template_markdown': tpl, 'citations': bundle['evidence'], 'llm': llm,
           'grounding': ground or {'passed': None, 'problems': [], 'failures': []}, 'generated_at': ri.now_iso(clock)}
    rec['content_sha256'] = ri.oc.sha256_obj(rec)
    return rec


def template_record(item, cfg, key, key_why, template_only, clock=time.time):
    """The template record of one verified decision, written before any LLM request: its llm.status is the final one when no
    request will be made, else PENDING."""
    bundle, bundle_sha, tpl, llm = _prepared(item, cfg)
    status, reason = _no_llm(cfg, key, key_why, template_only) or ('PENDING', 'the LLM pass has not finished')
    llm.update(status=status, reason=reason)
    return _record(item, bundle, bundle_sha, tpl, llm, clock=clock)


def report_one(item, cfg, key, key_why, env, home, transport, deadline, template_only, hold=(), clock=time.time):
    """The record of one verified decision. A hold file raises HoldAbort before the LLM request."""
    bundle, bundle_sha, tpl, llm = _prepared(item, cfg)
    provider, model = cfg.get('provider'), cfg.get('model')
    shown, text, ground = 'template', tpl, {'passed': None, 'problems': [], 'failures': []}
    skip = _no_llm(cfg, key, key_why, template_only)
    if skip:
        llm.update(status=skip[0], reason=skip[1])
    elif time.monotonic() >= deadline:
        llm.update(status='DEADLINE', reason='the step deadline (total_timeout_s) passed before this decision')
    else:
        check_hold(hold)                                                      # before each LLM request
        now = time.monotonic()
        answer, fields = _llm_text(bundle, bundle_sha, cfg, key, env, home, transport, max(1, min(cfg['timeout_s'], int(deadline - now))),
                                   clock)
        llm.update(fields)
        if answer:
            llm.update(response_sha256=answer['response_sha256'], input_tokens=answer['input_tokens'], output_tokens=answer['output_tokens'],
                       latency_ms=answer['latency_ms'], stop_reason=answer['stop_reason'],
                       cost_estimate_usd=pv.estimate_cost(cfg, provider, model, answer['input_tokens'], answer['output_tokens']))
            failures = grounding.check(answer['response_text'], bundle)
            ground = {'passed': not failures, 'problems': [grounding.describe(f) for f in failures], 'failures': failures}
            if failures:
                llm.update(status='REJECTED', reason='%d failure(s) of the strict grounding check: the whole text is rejected and '
                                                     'the template is shown' % len(failures))
            else:
                llm['status'] = 'ACCEPTED'      # the narrative, then the sections only the template writes (from ODYS's records)
                shown, text = 'llm', template.compose(answer['response_text'], bundle)
    return _record(item, bundle, bundle_sha, tpl, llm, shown, text, ground, clock)


def _reports_root(post_seal, out=None):
    """Where the reports are written: <post_seal>/reports, or the --out directory (a regeneration that leaves the post-seal
    directory's own reports untouched)."""
    return out if out else os.path.join(post_seal, 'reports')


def _step_path(post_seal, episode, out=None):
    return os.path.join(_reports_root(post_seal, out), episode, 'REPORT-STEP.json')


def _write_step(post_seal, episode, state, clock=time.time, out=None, **fields):
    """Write REPORT-STEP.json: the state of this step, keeping its pid, started_at and deadline_at. Raises NoDecisions when
    post_seal is not a post-seal directory (no run/): nothing is created there."""
    if not os.path.isdir(os.path.join(post_seal, 'run')):
        raise ri.NoDecisions('%s is not a post-seal directory (it has no run/)' % post_seal)
    prev = {}
    try:
        with open(_step_path(post_seal, episode, out)) as f:
            prev = json.load(f)
    except (OSError, ValueError):
        pass
    step = {'schema': STEP_SCHEMA, 'episode_ref': episode, 'status': state, 'pid': os.getpid()}
    if isinstance(prev, dict) and prev.get('pid') == os.getpid():
        step.update({k: prev[k] for k in ('started_at', 'deadline_at') if k in prev})
    step.update(fields)
    if state != 'RUNNING':
        step.setdefault('finished_at', ri.now_iso(clock))
    os.makedirs(_reports_root(post_seal, out), mode=0o700, exist_ok=True)
    _write_json(_step_path(post_seal, episode, out), step)
    return step


def _iso_in(seconds, clock=time.time):
    return time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(clock() + seconds))


def generate(post_seal, episode, env=None, home=None, transport=pv.https_post, template_only=False, hold=(), clock=time.time,
             out=None):
    """Write the reports of one episode; returns the step summary (also written to reports/<ep>/REPORT-STEP.json).
    Raises report_input.NoDecisions when the episode has no Brain sequence, HoldAbort when a hold file exists (checked
    before every decision and every LLM request). clock: the wall clock the records' times are read from (seconds since
    the epoch; a test fixture passes a fixed one). out: the reports root to write to instead of <post_seal>/reports."""
    env = os.environ if env is None else env
    home = home or env.get('HOME') or os.path.expanduser('~')
    start = time.monotonic()
    cfg = pv.load_config(env=env, home=home)
    total = cfg['total_timeout_s'] if isinstance(cfg.get('total_timeout_s'), int) and not cfg['problems'] else 600
    _write_step(post_seal, episode, 'RUNNING', clock, out, started_at=ri.now_iso(clock), deadline_at=_iso_in(total + BACKSTOP_GRACE_S, clock))
    items = ri.load_episode(post_seal, episode)
    key, key_why = (None, None)
    if not template_only and not cfg['problems'] and cfg['provider'] in pv.KEY_ENV:
        key, key_why = pv.load_key(cfg['provider'], env, home)
    deadline = start + total
    base = os.path.join(_reports_root(post_seal, out), episode)
    shown, refused, statuses, verified, rejected = {'template': 0, 'llm': 0}, [], [], [], []
    for it in items:
        check_hold(hold)                                                      # between decisions
        if it['problems']:
            refused.append({'index': it['index'], 'problems': it['problems'][:20]})
            continue
        it = dict(it, episode=episode)
        verified.append(it)
        rec = template_record(it, cfg, key, key_why, template_only, clock)    # 1. the template first, for every decision
        d = os.path.join(base, 'd%03d' % it['index'])
        _write(os.path.join(d, 'INCIDENT-REPORT.md'), rec['markdown'])
        _write_json(os.path.join(d, 'INCIDENT-REPORT.json'), rec)
    for it in verified:                                                       # 2. then the LLM pass
        check_hold(hold)
        rec = report_one(it, cfg, key, key_why, env, home, transport, deadline, template_only, hold, clock)
        d = os.path.join(base, 'd%03d' % it['index'])
        _write(os.path.join(d, 'INCIDENT-REPORT.md'), rec['markdown'])
        _write_json(os.path.join(d, 'INCIDENT-REPORT.json'), rec)
        shown[rec['shown']] += 1
        statuses.append(rec['llm']['status'])
        if rec['llm']['status'] == 'REJECTED':
            rejected.append({'index': it['index'], 'failures': rec['grounding']['failures']})
    return _write_step(post_seal, episode, 'PARTIAL' if refused else 'DONE', clock, out, decisions=len(items), shown=shown, refused=refused,
                       llm_statuses={s: statuses.count(s) for s in sorted(set(statuses))}, rejected=rejected,
                       provider=cfg.get('provider'), provider_setting=cfg.get('provider_setting'),
                       provider_choice=cfg.get('provider_choice'), model=cfg.get('model'), generated_at=ri.now_iso(clock))


class _HoldWatch:
    """While the step runs in the main thread: SIGTERM, SIGHUP and SIGINT raise Stopped, and a thread polls the hold files
    every HOLD_POLL_S seconds and, when one appears, interrupts the main thread (SIGUSR1, which raises HoldAbort), so an LLM
    request in flight is cut short too. Elsewhere only the checks between decisions and before each request apply."""

    def __init__(self, files, poll):
        self.files, self.poll, self.prev, self.lock = files, poll, {}, threading.Lock()
        self.stop, self.armed, self.found = threading.Event(), False, None
        self.on = threading.current_thread() is threading.main_thread() and hasattr(signal, 'SIGUSR1')

    def _usr1(self, signum, frame):
        if self.armed:
            raise HoldAbort('the hold file %s appeared: stopped during the step' % self.found)

    def _stop(self, signum, frame):
        if self.armed:
            raise Stopped('stopped by signal %d' % signum)

    def _watch(self):
        while not self.stop.wait(self.poll):
            h = held(self.files)
            if h:
                with self.lock:
                    if not self.stop.is_set():
                        self.found = h
                        signal.pthread_kill(threading.main_thread().ident, signal.SIGUSR1)
                return

    def __enter__(self):
        if self.on:
            self.prev[signal.SIGUSR1] = signal.signal(signal.SIGUSR1, self._usr1)
            for s in (signal.SIGTERM, signal.SIGHUP, signal.SIGINT):
                self.prev[s] = signal.signal(s, self._stop)
            self.armed = True
            self.thread = threading.Thread(target=self._watch, daemon=True)
            self.thread.start()
        return self

    def __exit__(self, *exc):
        if self.on:
            self.armed = False                # a signal that still arrives is ignored from here
            with self.lock:
                self.stop.set()
            self.thread.join()
            for s, h in self.prev.items():
                signal.signal(s, h)
        return False


def run_step(post_seal, episode, template_only=False, env=None, home=None, transport=None, hold_files=None, out=None):
    """generate() under a backstop deadline (SIGALRM at the total deadline + 60 s; each request has its own timeout within
    the deadline) and the host hold (hold_files, default hold_files_of: _HoldWatch). Never raises: returns (exit, step or
    None, reason), and records a failure in REPORT-STEP.json. exit: 0 DONE | 1 PARTIAL (a decision did not verify) | 2 not
    an episode id, or no Brain sequence (NOT_RUN) | 3 FAILED (a crash anywhere in the step, configuration included, or the
    backstop) | 4 STOPPED (a signal) | 8 ABORTED_BY_HOLD."""
    if not re.fullmatch(ri.EP, episode or ''):
        return 2, None, '%r is not an episode id' % episode
    post_seal = os.path.abspath(post_seal)
    out = os.path.abspath(out) if out else None
    env = os.environ if env is None else env
    hold = list(hold_files) if hold_files is not None else hold_files_of(env, home or env.get('HOME') or os.path.expanduser('~'))
    try:
        poll = max(0.05, float(env.get('HOLD_POLL_S') or HOLD_POLL_S))
    except ValueError:
        poll = HOLD_POLL_S

    def on_alarm(signum, frame):
        raise Backstop('the report step ran past its deadline')
    armed = hasattr(signal, 'SIGALRM') and threading.current_thread() is threading.main_thread()
    prev = None
    try:
        with _HoldWatch(hold, poll):
            try:
                check_hold(hold)                                              # at the start: nothing is written but the state
                cfg = pv.load_config(env=env, home=home or env.get('HOME'))
                total = cfg['total_timeout_s'] if not cfg['problems'] else 600
                if armed:
                    prev = signal.signal(signal.SIGALRM, on_alarm)
                    signal.alarm(total + BACKSTOP_GRACE_S)
                step = generate(post_seal, episode, env=env, home=home, transport=transport or pv.https_post,
                                template_only=template_only, hold=hold, out=out)
            finally:
                if armed:
                    signal.alarm(0)
                    if prev is not None:
                        signal.signal(signal.SIGALRM, prev)
    except HoldAbort as e:
        _safe_step(post_seal, episode, 'ABORTED_BY_HOLD', str(e), out)
        return 8, None, str(e)
    except (Stopped, KeyboardInterrupt) as e:
        reason = str(e) if isinstance(e, Stopped) else 'stopped by Ctrl-C'
        _safe_step(post_seal, episode, 'STOPPED', reason, out)
        return 4, None, reason
    except ri.NoDecisions as e:
        _safe_step(post_seal, episode, 'NOT_RUN', str(e), out)
        return 2, None, str(e)
    except (Exception, Backstop) as e:  # noqa: BLE001 - recorded, never raised into the caller
        reason = 'failed: %s: %s' % (type(e).__name__, str(e)[:300])
        _safe_step(post_seal, episode, 'FAILED', reason, out)
        return 3, None, reason
    return (0 if step['status'] == 'DONE' else 1), step, ''


def _safe_step(post_seal, episode, state, reason, out=None):
    try:
        return _write_step(post_seal, episode, state, out=out, reason=reason)
    except Exception:  # noqa: BLE001 - nowhere to record it: the exit status still says it
        return None


def summary(step, post_seal, out=None):
    return 'incident reports of %s: %d decision(s), %d by the LLM, %d template, %d refused (%s)' % (
        step['episode_ref'], step['decisions'], step['shown']['llm'], step['shown']['template'], len(step['refused']),
        os.path.join(_reports_root(post_seal, out), step['episode_ref']))


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--post-seal', required=True, help='a post-seal output directory (<root>/<campaign id>)')
    ap.add_argument('--episode', required=True)
    ap.add_argument('--template', action='store_true', help='the template report only: no LLM request')
    ap.add_argument('--json', action='store_true')
    ap.add_argument('--hold-files', help="the host hold files to watch, ':'-separated (default: HOLD_FILES, else hold-run.sh's)")
    ap.add_argument('--out', help='the reports root to write to instead of <post-seal>/reports (<out>/<ep>/dNNN/...): a '
                                  'regeneration that leaves the post-seal directory untouched')
    a = ap.parse_args(argv)
    rc, step, reason = run_step(a.post_seal, a.episode, a.template,
                                hold_files=[f for f in a.hold_files.split(':') if f] if a.hold_files is not None else None,
                                out=a.out)
    if step is None:
        print('incident_report: %s' % reason, file=sys.stderr)
        return rc
    print(json.dumps(step, indent=1, sort_keys=True) if a.json else summary(step, a.post_seal, a.out))
    return rc


if __name__ == '__main__':
    sys.exit(main())
