"""Incident reports of one sealed episode of a post-seal output directory (stdlib). Never in the decision path: it runs
after the decisions were sealed, governed and evaluated (local_env.post_seal runs it as its own step, and `odys report
<episode>` runs it again), with a deadline, and a failure here never changes an episode, its post-seal status or its
outcome. The Brain, the policy, governance, the executor and the evaluator never read what it writes
(tests/test_boundary.py).

    python3 -I -B apps/odys-reports/incident_report.py --post-seal <post-seal dir> --episode <ep> [--template] [--json]

Per decision dNNN of run/<ep>/brain (report_input.load_episode reads the Brain-safe inputs and verifies them):
  1. the template report (template.render) is written first, so a report exists whatever happens next;
  2. with a provider configured (providers.load_config) and its key set (providers.load_key), unless --template, the LLM
     rewrites the report input. Its answer is cached by the report input's sha256 (with the provider, the model and the
     prompt's sha256), so a replay shows the same text without a request. The answer is shown only when it passes the
     grounding check (grounding.check); otherwise the template is shown and the reasons are recorded;
  3. reports/<ep>/dNNN/INCIDENT-REPORT.json (odys.incident-report.v1, stamped content_sha256) and INCIDENT-REPORT.md
     (the text shown) are written, then reports/<ep>/REPORT-STEP.json, the step's summary.

The record never holds a key, and it keeps no rejected text (only its sha256; the text stays in the private cache).
Exit: 0 every decision has a report | 1 a decision did not verify and has none (PARTIAL) | 2 no Brain sequence | 3 error.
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


def _cache_path(env, home, bundle_sha, provider, model):
    return os.path.join(cache_dir(env, home), '%s.%s.%s.json' % (bundle_sha, provider, re.sub(r'[^A-Za-z0-9._-]', '_', model)))


def _cached(path, prompt_sha):
    try:
        with open(path) as f:
            c = json.load(f)
    except (OSError, ValueError):
        return None
    return c if isinstance(c, dict) and c.get('schema') == CACHE_SCHEMA and c.get('prompt_sha256') == prompt_sha else None


def _llm_text(bundle, bundle_sha, cfg, key, env, home, transport, timeout):
    """(answer dict or None, llm record fields). The answer holds 'text'."""
    provider, model = cfg['provider'], cfg['model']
    prompt = pv.build_prompt(bundle)
    why = pv.prompt_problems(prompt, env)
    if why:
        return None, {'status': 'PROMPT_REFUSED', 'reason': '; '.join(why)}
    prompt_sha = ri.oc.sha256_obj(pv.request_body(provider, model, prompt, cfg))
    path = _cache_path(env, home, bundle_sha, provider, model)
    hit = _cached(path, prompt_sha)
    if hit:
        return hit, {'prompt_sha256': prompt_sha, 'cache_hit': True}
    try:
        r = pv.call(provider, model, key, prompt, dict(cfg, timeout_s=timeout), transport=transport)
    except pv.ProviderError as e:
        return None, {'status': 'FAILED', 'reason': str(e), 'prompt_sha256': prompt_sha}
    except Exception as e:  # noqa: BLE001 - whatever the provider path does, the template stands
        return None, {'status': 'FAILED', 'reason': 'unexpected %s' % type(e).__name__, 'prompt_sha256': prompt_sha}
    entry = {'schema': CACHE_SCHEMA, 'bundle_sha256': bundle_sha, 'provider': provider, 'model': model, 'prompt_sha256': prompt_sha,
             'response_text': r['text'], 'response_sha256': sha(r['text']), 'input_tokens': r['input_tokens'],
             'output_tokens': r['output_tokens'], 'latency_ms': r['latency_ms'], 'stop_reason': r['stop_reason'],
             'served_model': r['model'], 'created_at': ri.now_iso()}
    try:
        _write_json(path, entry)
    except OSError:
        pass                    # no cache: the next replay asks again
    return entry, {'prompt_sha256': prompt_sha, 'cache_hit': False}


def report_one(item, cfg, key, key_why, env, home, transport, deadline, template_only):
    """The record of one verified decision."""
    bundle = ri.build_bundle(item)
    bundle_sha = ri.digest(bundle)
    tpl = template.render(bundle)
    provider, model = cfg.get('provider'), cfg.get('model')
    llm = {'provider': provider, 'model': model, 'status': None, 'reason': None, 'prompt_sha256': None, 'response_sha256': None,
           'input_tokens': None, 'output_tokens': None, 'latency_ms': None, 'cost_estimate_usd': None, 'cost_note': cfg.get('prices_note'),
           'cache_hit': False, 'stop_reason': None, 'prompt_version': pv.PROMPT_VERSION}
    shown, text, ground = 'template', tpl, {'passed': None, 'problems': []}
    now = time.monotonic()
    if template_only:
        llm['status'] = 'TEMPLATE_REQUESTED'
    elif cfg.get('problems'):
        llm.update(status='CONFIG_INVALID', reason='; '.join(cfg['problems']))
    elif provider == 'none':
        llm['status'] = 'NOT_CONFIGURED'
    elif key_why:
        llm.update(status='KEY_REFUSED', reason=key_why)
    elif not key:
        llm.update(status='NO_KEY', reason='%s is not set (nor in ~/.odys/llm.env)' % pv.KEY_ENV[provider])
    elif now >= deadline:
        llm.update(status='DEADLINE', reason='the step deadline (total_timeout_s) passed before this decision')
    else:
        answer, fields = _llm_text(bundle, bundle_sha, cfg, key, env, home, transport, max(1, min(cfg['timeout_s'], int(deadline - now))))
        llm.update(fields)
        if answer:
            llm.update(response_sha256=answer['response_sha256'], input_tokens=answer['input_tokens'], output_tokens=answer['output_tokens'],
                       latency_ms=answer['latency_ms'], stop_reason=answer['stop_reason'],
                       cost_estimate_usd=pv.estimate_cost(cfg, provider, model, answer['input_tokens'], answer['output_tokens']))
            problems = grounding.check(answer['response_text'], bundle)
            ground = {'passed': not problems, 'problems': problems[:50]}
            if problems:
                llm.update(status='REJECTED', reason='the text failed the grounding check (%d problem(s))' % len(problems))
            else:
                llm['status'] = 'ACCEPTED'
                shown, text = 'llm', answer['response_text']
    d = item['decision']
    rec = {'schema': SCHEMA, 'episode_ref': item.get('episode') or (d.get('incident') or {}).get('episode_ref'),
           'decision_id': d.get('decision_id'),
           'decision_index': item['index'], 'decision_sha256': (d.get('seal') or {}).get('content_sha256'),
           'sequence_sha256': (item['sequence'].get('seal') or {}).get('content_sha256'),
           'explanation_bundle_sha256': ri.explanation_bundle_sha256(item), 'bundle_sha256': bundle_sha, 'data_state': d.get('data_state'),
           'inputs': item['inputs'], 'notes': item['notes'], 'shown': shown,
           'badge': 'Written by %s %s from ODYS evidence' % (provider, model) if shown == 'llm' else TEMPLATE_BADGE,
           'markdown': text, 'template_markdown': tpl, 'citations': bundle['evidence'], 'llm': llm, 'grounding': ground,
           'generated_at': ri.now_iso()}
    rec['content_sha256'] = ri.oc.sha256_obj(rec)
    return rec


def generate(post_seal, episode, env=None, home=None, transport=pv.https_post, template_only=False):
    """Write the reports of one episode; returns the step summary (also written to reports/<ep>/REPORT-STEP.json).
    Raises report_input.NoDecisions when the episode has no Brain sequence."""
    env = os.environ if env is None else env
    home = home or env.get('HOME') or os.path.expanduser('~')
    start = time.monotonic()
    items = ri.load_episode(post_seal, episode)
    cfg = pv.load_config(env=env, home=home)
    key, key_why = (None, None)
    if not template_only and not cfg['problems'] and cfg['provider'] in pv.KEY_ENV:
        key, key_why = pv.load_key(cfg['provider'], env, home)
    deadline = start + (cfg['total_timeout_s'] if isinstance(cfg.get('total_timeout_s'), int) else 600)
    base = os.path.join(post_seal, 'reports', episode)
    os.makedirs(os.path.join(post_seal, 'reports'), mode=0o700, exist_ok=True)
    shown, refused, statuses = {'template': 0, 'llm': 0}, [], []
    for it in items:
        if it['problems']:
            refused.append({'index': it['index'], 'problems': it['problems'][:20]})
            continue
        d = os.path.join(base, 'd%03d' % it['index'])
        rec = report_one(dict(it, episode=episode), cfg, key, key_why, env, home, transport, deadline, template_only)
        _write(os.path.join(d, 'INCIDENT-REPORT.md'), rec['markdown'])
        _write_json(os.path.join(d, 'INCIDENT-REPORT.json'), rec)
        shown[rec['shown']] += 1
        statuses.append(rec['llm']['status'])
    step = {'schema': STEP_SCHEMA, 'episode_ref': episode, 'status': 'PARTIAL' if refused else 'DONE', 'decisions': len(items),
            'shown': shown, 'refused': refused, 'llm_statuses': {s: statuses.count(s) for s in sorted(set(statuses))},
            'provider': cfg.get('provider'), 'model': cfg.get('model'), 'generated_at': ri.now_iso()}
    _write_json(os.path.join(base, 'REPORT-STEP.json'), step)
    return step


def run_step(post_seal, episode, template_only=False):
    """generate() under a backstop deadline (SIGALRM at the total deadline + 60 s; each request has its own timeout within
    the deadline). Never raises: returns (exit, step or None, reason). exit: 0 DONE | 1 PARTIAL (a decision did not verify)
    | 2 not an episode id, or no Brain sequence | 3 failed."""
    if not re.fullmatch(ri.EP, episode or ''):
        return 2, None, '%r is not an episode id' % episode

    def on_alarm(signum, frame):
        raise TimeoutError('the report step ran past its deadline')
    cfg = pv.load_config()
    armed = hasattr(signal, 'SIGALRM') and threading.current_thread() is threading.main_thread()
    prev = None
    if armed:
        prev = signal.signal(signal.SIGALRM, on_alarm)
        signal.alarm((cfg['total_timeout_s'] if not cfg['problems'] else 600) + 60)
    try:
        step = generate(os.path.abspath(post_seal), episode, template_only=template_only)
    except ri.NoDecisions as e:
        return 2, None, str(e)
    except Exception as e:  # noqa: BLE001 - reported, never raised into the caller
        return 3, None, 'failed: %s: %s' % (type(e).__name__, str(e)[:300])
    finally:
        if armed:
            signal.alarm(0)
            signal.signal(signal.SIGALRM, prev)
    return (0 if step['status'] == 'DONE' else 1), step, ''


def summary(step, post_seal):
    return 'incident reports of %s: %d decision(s), %d by the LLM, %d template, %d refused (%s)' % (
        step['episode_ref'], step['decisions'], step['shown']['llm'], step['shown']['template'], len(step['refused']),
        os.path.join(post_seal, 'reports', step['episode_ref']))


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--post-seal', required=True, help='a post-seal output directory (<root>/<campaign id>)')
    ap.add_argument('--episode', required=True)
    ap.add_argument('--template', action='store_true', help='the template report only: no LLM request')
    ap.add_argument('--json', action='store_true')
    a = ap.parse_args(argv)
    rc, step, reason = run_step(a.post_seal, a.episode, a.template)
    if step is None:
        print('incident_report: %s' % reason, file=sys.stderr)
        return rc
    print(json.dumps(step, indent=1, sort_keys=True) if a.json else summary(step, a.post_seal))
    return rc


if __name__ == '__main__':
    sys.exit(main())
