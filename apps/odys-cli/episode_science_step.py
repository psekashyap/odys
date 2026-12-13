"""Post-seal Q1/Q2 step: an episode-science record for EVERY episode of one campaign, VALID or INVALID (stdlib).

It reads either kind of campaign record:
  - an `odys run` campaign, <store>/campaigns/<id>/CAMPAIGN.json (schema odys.local.v1.campaign): every episode that reached
    the Factory runner, its earlier tries included, has its lifecycle record <cluster store>/runs/<episode>-lifecycle/
    EPISODE.json in the store of the cluster it ran on (the store itself, or <store>/clusters/<name>). local_env runs this
    step once per campaign, after the last episode's post-seal, into <post-seal dir>/episode-science (Mission Control reads
    it there);
  - a recorded campaign of the earlier Factory campaign runner, <store>/factory/<UTC>/campaign/CAMPAIGN.json, whose lifecycle
    records are campaign/episodes/*/*/lifecycle/EPISODE.json (requalify_campaign.py, `odys evaluate science`).

  1. a scoped read-only STORE VIEW in a temporary directory OUTSIDE <out> (removed when the tools finish): symlinks to the
     campaign's episodes (an `odys run` campaign: runs/<episode> and runs/<episode>-lifecycle of each, from whichever cluster
     store holds it; a recorded campaign: its run dir <store>/factory/<UTC>) and to the store-level inputs the tools read
     (releases, approved, dispositions, STORE.json of --store). Nothing is written into the store; the tools refuse an --out
     inside their --store, and <out> must not lie inside the real store;
  2. factory/tools/dataset_provider.py --store <view> --out <out>/provider   (~10 s for one campaign, not the
     whole store);
  3. factory/tools/episode_science.py --store <view> --snapshot <snapshot> --post-seal-root <roots> --out <out>/science;
  4. <out>/EPISODE-SCIENCE-STEP.json: status OK or MISSING, scope CAMPAIGN, per lifecycle record its Q1 / Q2 verdict, the
     records sha256 and the snapshot content sha256;
  5. <out>/provider.log and <out>/science.log: what each tool printed, private (0600), bounded and redacted. Evaluator
     plane only: they are never staged for the Brain-safe server.

Fail closed: if any part fails (or times out), or a lifecycle record of the campaign has no science record, that episode
is recorded with Q1 MISSING and Q2 MISSING (never VALID / ADMIT). The step always exits 0: it never fails the Factory
result, the campaign or the post-seal run. Scope note: dataset-provider split and healthy-control criteria are computed over
the campaign only, so Q2 may carry refusal reasons a whole-store snapshot would not; scoping can only add Q2 refusals.

  python3 -I -B apps/odys-cli/episode_science_step.py --store ~/factory-store --campaign <store>/campaigns/<id>/CAMPAIGN.json \\
      --out <post-seal dir>/episode-science [--post-seal-root <post-seal dir>/run ...] [--timeout-s 900]
"""
import argparse
import glob
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
SCHEMA = 'odys.post-seal.episode-science-step.v1'
STORE_LEVEL = ('releases', 'approved', 'dispositions', 'STORE.json')
RUN_CAMPAIGN_SCHEMA = 'odys.local.v1.campaign'          # `odys run` (factory/local_env.execute)
EPISODE_ID_RE = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$')


def _sha(p):
    with open(p, 'rb') as f:
        return hashlib.sha256(f.read()).hexdigest()


def lifecycles(run_dir):
    return sorted(glob.glob(os.path.join(run_dir, 'campaign', 'episodes', '*', '*', 'lifecycle', 'EPISODE.json')))


def _within(path, base):
    return path == base or path.startswith(base + os.sep)


def campaign_scope(campaign, store):
    """What the step covers: {'rows': [(lifecycle path in the view, row fields)], 'links': [(path in the view, target)],
    'store_run', 'problem'}. A problem (fail closed: every row MISSING) is raised by main once the rows are recorded."""
    try:
        with open(campaign) as f:
            c = json.load(f)
    except (OSError, ValueError):
        c = None
    if isinstance(c, dict) and c.get('schema') == RUN_CAMPAIGN_SCHEMA:
        return run_campaign_scope(c, campaign, store)
    run_dir = os.path.dirname(os.path.dirname(os.path.realpath(campaign)))      # <store>/factory/<UTC>
    rel_run = os.path.relpath(run_dir, store)
    lcs = lifecycles(run_dir) if not rel_run.startswith('..') else []
    problem = None
    if rel_run.startswith('..') or not rel_run.startswith('factory' + os.sep):
        problem = 'the campaign is not under <store>/factory/<UTC>/campaign'
    elif not lcs:
        problem = 'no lifecycle record under the campaign'
    return {'rows': [(os.path.join(rel_run, os.path.relpath(p, run_dir)), {}) for p in lcs],
            'links': [(rel_run, run_dir)], 'store_run': rel_run, 'problem': problem}


def run_campaign_scope(c, campaign, store):
    """The episodes of an `odys run` campaign record: every try that reached the runner (it has an episode id and a run dir),
    VALID or not, earlier tries of a resumed campaign included. Each lies in the store of its cluster; the view gathers them
    under one runs/, which is where the tools look (<store>/runs/*-lifecycle/EPISODE.json)."""
    rows, links, problems, seen = [], [], [], {}
    if not _within(os.path.realpath(campaign), store):
        problems.append('the campaign record lies outside the store')
    for e in c.get('episodes') or []:
        tries = [e] + list(e.get('earlier') or []) if isinstance(e, dict) else []
        for t in (t for t in tries if isinstance(t, dict)):
            ep, rd = t.get('episode_id'), t.get('run_dir')
            if not (isinstance(ep, str) and isinstance(rd, str)):
                continue                                     # never reached the runner: no lifecycle record
            if not EPISODE_ID_RE.match(ep):
                problems.append('a malformed episode id')
                continue
            real = os.path.realpath(rd)
            lc_rel = os.path.join('runs', ep + '-lifecycle', 'EPISODE.json')
            if ep in seen:
                if seen[ep] != real:
                    problems.append('episode %s is in two run dirs' % ep)
                continue
            seen[ep] = real
            rows.append((lc_rel, {'store_lifecycle': os.path.relpath(real + '-lifecycle', store) + '/EPISODE.json'}))
            if os.path.basename(real) != ep or os.path.basename(os.path.dirname(real)) != 'runs' or not _within(real, store):
                problems.append('the run dir of %s lies outside the store\'s runs/' % ep)
                continue
            for name, target in ((ep, real), (ep + '-lifecycle', real + '-lifecycle')):
                if os.path.isdir(target):
                    links.append((os.path.join('runs', name), target))
    if not rows and not problems:
        problems.append('no episode of the campaign reached the runner')
    return {'rows': sorted(rows), 'links': links, 'store_run': None, 'problem': '; '.join(problems) or None}


LOG_HEAD, LOG_TAIL = 64 << 10, 192 << 10        # bytes kept per stream: the start and the end; the middle is counted, not kept
PUMP_JOIN_S = 10                               # how long a finished tool's output is waited for when a child of it keeps the pipe open
# A name that holds a credential: any identifier containing one of these words (MINIO_ROOT_PASSWORD, access_token, secret_key,
# api-key), an identifier ending in _pass (RABBITMQ_DEFAULT_PASS), or the lowercase words pass / pwd. The bare upper-case
# word PASS is a test result, not a credential, and is kept.
_NAME = (r'(?:[A-Za-z0-9_.-]*(?:passw(?:or)?d|passphrase|secret|token|api[_-]?key|credential|access[_-]?key|private[_-]?key)[A-Za-z0-9_.-]*'
         r'|[A-Za-z0-9_.]*[_.-]pass|(?-i:pass|pwd))')
_VALUE = r'(?:"[^"\n]*"|\'[^\'\n]*\'|\S+)'
_SECRET = re.compile(r'(?i)(?<![A-Za-z0-9])(["\']?' + _NAME + r'["\']?[ \t]*[=:][ \t]*)' + _VALUE)
_OPTION = re.compile(r'(?i)(--?[A-Za-z0-9-]*(?:passw(?:or)?d|secret|token|api-?key)[A-Za-z0-9-]*(?:=|[ \t]+))' + _VALUE)
_AUTH = re.compile(r'(?i)\b(authorization[ \t]*[=:][ \t]*)(?:[A-Za-z][A-Za-z0-9_-]*[ \t]+)?\S+')
_BEARER = re.compile(r'(?i)\b(bearer[ \t]+)[A-Za-z0-9._~+/=-]{8,}')
_JWT = re.compile(r'\beyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{6,}')
_PEM = re.compile(r'-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----', re.S)
_URLCRED = re.compile(r'(://)[^/\s:@]*:[^/\s@]+@')


def redact(text, paths=()):
    """Hygiene for everything this step persists from a tool's output. Named host paths become placeholders and what is
    shaped like a credential is removed: private keys, URL passwords, Authorization values of any scheme, bearer tokens,
    JWTs, and the value of any name that holds a credential (assignment, JSON pair or command-line option). sha256 digests
    are evidence identities and are kept. This is a list of shapes, not a proof that no secret escapes: the tools logged
    here print audit rows and verdicts, not configuration."""
    for p, name in paths:
        if p:
            text = text.replace(p, name)
    text = _PEM.sub('<REDACTED PRIVATE KEY>', text)
    text = _URLCRED.sub(r'\1<REDACTED>@', text)
    text = _JWT.sub('<REDACTED JWT>', text)
    text = _AUTH.sub(r'\1<REDACTED>', text)
    text = _BEARER.sub(r'\1<REDACTED>', text)
    text = _OPTION.sub(r'\1<REDACTED>', text)
    return _SECRET.sub(r'\1<REDACTED>', text)


class _Bounded:
    """The first LOG_HEAD and the last LOG_TAIL bytes of a stream, and a count of what was dropped: bounded memory and disk."""

    def __init__(self):
        self.head, self.tail, self.n = b'', b'', 0

    def feed(self, chunk):
        self.n += len(chunk)
        room = LOG_HEAD - len(self.head)
        if room > 0:
            self.head, chunk = self.head + chunk[:room], chunk[room:]
        if chunk:
            self.tail = (self.tail + chunk)[-LOG_TAIL:]

    def text(self):
        head, tail = self.head, self.tail
        if self.n > len(head) + len(tail):
            # the cut may fall inside a line, and a name cut from its value would escape redaction: both partial lines go
            head = head[:head.rfind(b'\n') + 1]
            tail = tail[tail.find(b'\n') + 1:] if b'\n' in tail else b''
        dropped = self.n - len(head) - len(tail)
        mid = '\n[... %d bytes not kept ...]\n' % dropped if dropped > 0 else ''
        return head.decode('utf-8', 'replace') + mid + tail.decode('utf-8', 'replace')


def _pump(stream, sink):
    # read1: what the tool has written is taken as it arrives, so it is kept even when a child of the tool holds the pipe open
    for chunk in iter(lambda: stream.read1(65536), b''):
        sink.feed(chunk)
    stream.close()


def run_logged(args, log, timeout_s, cwd, env, paths=(), problems=None):
    """Run one tool and keep a PRIVATE (0600), BOUNDED, REDACTED log of its stdout and stderr beside the step record (the
    300-character tail in the record lost the root cause of D2). Returns (returncode, redacted 300-character tail for the
    record). A timeout kills the tool, logs what it printed, and raises. A log that cannot be written (its path is taken)
    is named in `problems` and never changes the tool's result: the derivation does not depend on its own diagnostics."""
    out, err = _Bounded(), _Bounded()
    p = subprocess.Popen(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE, cwd=cwd, env=env)
    pumps = [threading.Thread(target=_pump, args=(p.stdout, out), daemon=True),
             threading.Thread(target=_pump, args=(p.stderr, err), daemon=True)]
    for t in pumps:
        t.start()
    rc = 'TIMEOUT'
    try:
        rc = p.wait(timeout=timeout_s)
    except subprocess.TimeoutExpired:
        p.kill()
        p.wait()
    for t in pumps:
        t.join(PUMP_JOIN_S)
    so, se = redact(out.text(), paths), redact(err.text(), paths)
    try:
        fd = os.open(log, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'w') as f:
            f.write('# EVALUATOR-PLANE LOG. Never a Brain or Mission Control input. Private (0600), bounded, redacted.\n'
                    '# tool: %s\n# rc: %s\n# stdout bytes: %d, stderr bytes: %d\n# ---- stdout\n%s\n# ---- stderr\n%s\n'
                    % (os.path.basename(args[3]) if len(args) > 3 else '?', rc, out.n, err.n, so, se))
    except OSError as e:
        if problems is not None:
            problems.append('%s could not be written: %s' % (os.path.basename(log), type(e).__name__))
    if rc == 'TIMEOUT':
        raise subprocess.TimeoutExpired([os.path.basename(str(a)) for a in args[:4]], timeout_s)
    return rc, (so + se)[-300:]


def main(argv=None, tools=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--store', required=True)
    ap.add_argument('--campaign', required=True)
    ap.add_argument('--out', required=True)
    ap.add_argument('--post-seal-root', action='append', default=[])
    ap.add_argument('--timeout-s', type=float, default=900.0)
    a = ap.parse_args(argv)
    tools = tools or os.path.join(REPO, 'factory', 'tools')
    store, out = os.path.realpath(os.path.expanduser(a.store)), os.path.abspath(os.path.expanduser(a.out))
    if os.path.realpath(out) == store or os.path.realpath(out).startswith(store + os.sep):
        print('refused: --out lies inside the store (read-only input)')
        return 0
    if os.path.exists(out):
        print('refused: %s exists (write-once)' % out)
        return 0
    os.makedirs(out)
    scope = campaign_scope(a.campaign, store)
    rec = {'schema': SCHEMA, 'scope': 'CAMPAIGN', 'campaign': os.path.realpath(a.campaign), 'store_run': scope['store_run'],
           'started_at': time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), 'status': 'MISSING', 'error': None,
           'tools': {}, 'snapshot': None, 'records_sha256': None,
           'episodes': [dict(extra, lifecycle=lc, episode_id=None, q1='MISSING', q2='MISSING') for lc, extra in scope['rows']]}
    view, log_problems = None, []
    try:
        if scope['problem']:
            raise RuntimeError(scope['problem'])
        for t in ('dataset_provider.py', 'episode_science.py'):
            rec['tools'][t] = _sha(os.path.join(tools, t))
        view = tempfile.mkdtemp(prefix='odys-store-view-')     # never under <out>: no store symlink is left behind
        for rel, target in scope['links']:
            os.makedirs(os.path.dirname(os.path.join(view, rel)), exist_ok=True)
            os.symlink(target, os.path.join(view, rel))
        for x in STORE_LEVEL:
            if os.path.exists(os.path.join(store, x)):
                os.symlink(os.path.join(store, x), os.path.join(view, x))
        env = {'PATH': os.environ.get('PATH', '/usr/bin:/bin'), 'HOME': os.environ.get('HOME', '/')}
        paths = ((view, '<STORE-VIEW>'), (store, '<STORE>'), (os.path.expanduser('~'), '~'))
        rc, tail = run_logged([sys.executable, '-I', '-B', os.path.join(tools, 'dataset_provider.py'), '--store', view,
                               '--out', os.path.join(out, 'provider')], os.path.join(out, 'provider.log'), a.timeout_s, REPO, env, paths,
                              log_problems)
        if rc != 0:
            raise RuntimeError('dataset_provider rc %d: %s' % (rc, tail))
        snaps = sorted(glob.glob(os.path.join(out, 'provider', 'snapshot-*')))
        if len(snaps) != 1:
            raise RuntimeError('dataset_provider wrote %d snapshots' % len(snaps))
        with open(os.path.join(snaps[0], 'MANIFEST.json')) as f:
            man = json.load(f)
        rec['snapshot'] = {'path': snaps[0], 'content_sha256': man.get('content_sha256')}
        roots = [r for r in a.post_seal_root if os.path.isdir(r)]
        args = [sys.executable, '-I', '-B', os.path.join(tools, 'episode_science.py'), '--store', view, '--snapshot', snaps[0],
                '--out', os.path.join(out, 'science')]
        for r in roots:
            args += ['--post-seal-root', r]
        rec['post_seal_roots'] = roots
        rc, tail = run_logged(args, os.path.join(out, 'science.log'), a.timeout_s, REPO, env, paths, log_problems)
        if rc != 0:
            raise RuntimeError('episode_science rc %d: %s' % (rc, tail))
        rp = os.path.join(out, 'science', 'EPISODE-SCIENCE-RECORDS.jsonl')
        rec['records_sha256'] = _sha(rp)
        got, dup = {}, set()
        with open(rp) as f:
            for line in f:
                if line.strip():
                    r = json.loads(line)
                    if r.get('lifecycle') in got:
                        dup.add(r['lifecycle'])     # two records for one lifecycle: CONFLICTING, never last-wins
                    got[r.get('lifecycle')] = r
        for e in rec['episodes']:
            r = got.get(e['lifecycle'])
            if e['lifecycle'] in dup:
                e.update(q1='MISSING', q2='MISSING', conflict='CONFLICTING_RECORDS')
            elif r is not None:
                q1, q2 = (r.get('q1') or {}).get('verdict'), (r.get('q2') or {}).get('verdict')
                e.update(episode_id=r.get('episode_id'),
                         q1=q1 if q1 in ('VALID', 'INVALID', 'INDETERMINATE') else 'MISSING',
                         q2=q2 if q2 in ('ADMIT', 'REFUSE') and q1 in ('VALID', 'INVALID', 'INDETERMINATE') else 'MISSING',
                         q1_reasons=(r.get('q1') or {}).get('reasons'), q2_reasons=(r.get('q2') or {}).get('reasons'))
        rec['status'] = 'OK' if rec['episodes'] and all(e['q1'] != 'MISSING' for e in rec['episodes']) else 'MISSING'
    except (Exception, subprocess.TimeoutExpired) as x:  # noqa: BLE001 - fail closed: every episode stays MISSING
        rec['status'], rec['error'] = 'MISSING', '%s: %s' % (type(x).__name__, str(x)[:400])
        for e in rec['episodes']:
            e.update(q1='MISSING', q2='MISSING')
    finally:
        if view is not None:
            shutil.rmtree(view, ignore_errors=True)    # removes the symlinks only; never follows them into the store
    rec['logs'] = sorted(n for n in ('provider.log', 'science.log') if os.path.isfile(os.path.join(out, n)))
    if log_problems:
        rec['log_problems'] = log_problems
    rec['store_view'] = 'TEMPORARY_REMOVED'
    rec['finished_at'] = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime())
    sp = os.path.join(out, 'EPISODE-SCIENCE-STEP.json')
    with open(sp, 'x') as f:
        json.dump(rec, f, indent=1, sort_keys=True)
        f.write('\n')
    print('episode science: %s (%d episodes: %s) %s sha256 %s' % (
        rec['status'], len(rec['episodes']), ', '.join('%s Q1 %s Q2 %s' % (e['episode_id'] or e['lifecycle'], e['q1'], e['q2'])
                                                      for e in rec['episodes']), sp, _sha(sp)))
    return 0


if __name__ == '__main__':
    sys.exit(main())
