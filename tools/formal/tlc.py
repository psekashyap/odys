#!/usr/bin/env python3
"""TLC for the ODYS safety kernel spec (formal/OdysSafety.tla), stdlib only.

  python3 -I -B tools/formal/tlc.py fetch                 download tla2tools.jar v1.7.4 and verify its pinned sha256
  python3 -I -B tools/formal/tlc.py check [--config NAME|CFG] [--workers N] [--json]
                                                          model-check one configuration: fast (the default),
                                                          medium (exhaustive, about 30 min on 3 workers), main (does
                                                          not finish), liveness, budget, or a .cfg path
  python3 -I -B tools/formal/tlc.py mutants [--only NAME] [--json]
                                                          every mutant of formal/mutants.json must be refuted by TLC
  python3 -I -B tools/formal/tlc.py fast [--json]         the fast model, the liveness model, every other model a mutant
                                                          runs on, and every mutant

The jar is $ODYS_TLA2TOOLS when set, else ~/.cache/odys/tla2tools.jar; it is used only when its sha256 is the pinned one
(a third-party tool, pinned by the hash of its release asset). Nothing is downloaded except by `fetch`. Each run copies the
spec and its configuration into a fresh temporary directory and runs TLC there (its states/ and trace files never reach
the checkout).

Exit: 0 as expected | 1 a property failed (a model run found a violation, or a mutant survived) | 2 usage or TLC error |
      3 UNAVAILABLE: no java or no verified jar (nothing was checked)
"""
import argparse
import hashlib
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
FORMAL = os.path.join(REPO, 'formal')
SPEC = os.path.join(FORMAL, 'OdysSafety.tla')
FAST_CONFIG = os.path.join(FORMAL, 'OdysSafetyFast.cfg')
LIVENESS_CONFIG = os.path.join(FORMAL, 'OdysLiveness.cfg')
MUTANTS = os.path.join(FORMAL, 'mutants.json')
CONFIGS = {'fast': FAST_CONFIG, 'medium': os.path.join(FORMAL, 'OdysSafetyMedium.cfg'), 'main': os.path.join(FORMAL, 'OdysSafety.cfg'),
           'liveness': LIVENESS_CONFIG, 'budget': os.path.join(FORMAL, 'OdysBudget.cfg')}
JAR_ENV = 'ODYS_TLA2TOOLS'
JAR_URL = 'https://github.com/tlaplus/tlaplus/releases/download/v1.7.4/tla2tools.jar'
JAR_SHA256 = '936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88'
UNAVAILABLE = 'UNAVAILABLE'
COUNTS_RE = re.compile(r'([\d,]+) states generated, ([\d,]+) distinct states found, ([\d,]+) states left on queue')
DEPTH_RE = re.compile(r'The depth of the complete state graph search is (\d+)')
INVARIANT_RE = re.compile(r'Error: Invariant (\w+) is violated')
TEMPORAL_RE = re.compile(r'Error: Temporal propert(?:y (\w+) was|ies were) violated')


class Unavailable(RuntimeError):
    pass


def jar_path(env=None):
    env = os.environ if env is None else env
    return env.get(JAR_ENV) or os.path.join(os.path.expanduser('~'), '.cache', 'odys', 'tla2tools.jar')


def sha256_file(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for chunk in iter(lambda: f.read(1 << 20), b''):
            h.update(chunk)
    return h.hexdigest()


def tools(env=None):
    """(java, jar), both present and the jar the pinned one; Unavailable (with the reason) otherwise."""
    java = shutil.which('java', path=(os.environ if env is None else env).get('PATH'))
    if not java:
        raise Unavailable('no java on PATH (TLC needs a Java runtime, 11 or newer)')
    jar = jar_path(env)
    if not os.path.isfile(jar):
        raise Unavailable('no TLC jar at %s (python3 -I -B tools/formal/tlc.py fetch)' % jar)
    got = sha256_file(jar)
    if got != JAR_SHA256:
        raise Unavailable('the TLC jar %s has sha256 %s, not the pinned %s: refused' % (jar, got, JAR_SHA256))
    return java, jar


def fetch(env=None, opener=urllib.request.urlopen):
    """Download the pinned jar to jar_path(); refuse bytes whose sha256 is not the pinned one. Returns the path."""
    dest = jar_path(env)
    if os.path.isfile(dest):
        got = sha256_file(dest)
        if got == JAR_SHA256:
            return dest
        raise Unavailable('%s exists with sha256 %s, not the pinned %s: refused (remove it to fetch again)' % (dest, got, JAR_SHA256))
    os.makedirs(os.path.dirname(dest), mode=0o700, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix='.tla2tools-', dir=os.path.dirname(dest))
    try:
        h = hashlib.sha256()
        with os.fdopen(fd, 'wb') as out, opener(JAR_URL, timeout=120) as resp:
            for chunk in iter(lambda: resp.read(1 << 20), b''):
                h.update(chunk)
                out.write(chunk)
        if h.hexdigest() != JAR_SHA256:
            raise Unavailable('the download of %s has sha256 %s, not the pinned %s: refused' % (JAR_URL, h.hexdigest(), JAR_SHA256))
        os.chmod(tmp, 0o444)
        os.replace(tmp, dest)
        return dest
    finally:
        if os.path.exists(tmp):
            os.unlink(tmp)


def parse(text):
    """The result of one TLC run from its output: PASS, VIOLATION (with the invariant or 'temporal') or ERROR."""
    counts = [m.groups() for m in COUNTS_RE.finditer(text)]
    res = {'generated': None, 'distinct': None, 'depth': None}
    if counts:
        g, d, _ = counts[-1]
        res.update(generated=int(g.replace(',', '')), distinct=int(d.replace(',', '')))
    m = DEPTH_RE.search(text)
    if m:
        res['depth'] = int(m.group(1))
    inv, temporal = INVARIANT_RE.search(text), TEMPORAL_RE.search(text)
    if inv or temporal:
        res.update(result='VIOLATION', violated=inv.group(1) if inv else (temporal.group(1) or 'temporal'))
        start = max(text.find('Error: The behavior up to this point is:'), text.find('Error: The following behavior constitutes'))
        res['trace'] = text[start:].strip() if start >= 0 else ''
    elif 'Model checking completed. No error has been found.' in text:
        res.update(result='PASS', violated=None)
    else:
        res.update(result='ERROR', violated=None, detail='\n'.join(l for l in text.splitlines() if 'Error' in l or 'error' in l)[:2000])
    return res


def run(config, spec_text=None, workers='auto', timeout=3600, env=None):
    """Model-check `config` (a path) against the spec (its text: default formal/OdysSafety.tla) in a temporary directory."""
    java, jar = tools(env)
    if spec_text is None:
        with open(SPEC) as f:
            spec_text = f.read()
    with tempfile.TemporaryDirectory(prefix='odys-tlc-') as d:
        with open(os.path.join(d, 'OdysSafety.tla'), 'w') as f:
            f.write(spec_text)
        shutil.copyfile(config, os.path.join(d, 'model.cfg'))
        argv = [java, '-XX:+UseParallelGC', '-cp', jar, 'tlc2.TLC', '-config', 'model.cfg', '-workers', str(workers),
                '-deadlock', '-metadir', os.path.join(d, 'states'), 'OdysSafety.tla']
        t0 = time.monotonic()
        try:
            p = subprocess.run(argv, cwd=d, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=timeout)
            text = p.stdout
        except subprocess.TimeoutExpired as e:
            text = (e.stdout or b'').decode() if isinstance(e.stdout, bytes) else (e.stdout or '')
            res = parse(text)
            res.update(result='ERROR', detail='TLC did not finish within %d s' % timeout)
            return dict(res, seconds=round(time.monotonic() - t0, 1), config=os.path.relpath(config, REPO))
    res = parse(text)
    if res['result'] == 'VIOLATION' and res['violated'] == 'temporal':
        # TLC 2.19 reports "Temporal properties were violated" without the name; with one property checked it is that one
        props = temporal_properties(config)
        if len(props) == 1:
            res['violated'] = props[0]
    return dict(res, seconds=round(time.monotonic() - t0, 1), config=os.path.relpath(config, REPO))


def temporal_properties(config):
    """The names under PROPERTIES (or PROPERTY) in a TLC configuration file."""
    names, inside = [], False
    with open(config) as f:
        for raw in f:
            line = raw.split('\\*', 1)[0].strip()
            if not line:
                continue
            word = line.split()[0]
            if word in ('PROPERTIES', 'PROPERTY'):
                inside = True
                names.extend(line.split()[1:])
            elif word.isupper() and word.isalpha():
                inside = False
            elif inside:
                names.extend(line.split())
    return names


def config_path(name):
    """A model by its name in CONFIGS, else a .cfg path."""
    return CONFIGS.get(name) or os.path.abspath(name)


def load_mutants(path=MUTANTS):
    with open(path) as f:
        doc = json.load(f)
    return doc['mutants']


def mutate(spec_text, mutant):
    """The spec with the mutant's edits applied; each `old` must occur exactly once (a stale mutant is an error)."""
    for e in mutant['edits']:
        n = spec_text.count(e['old'])
        if n != 1:
            raise ValueError('mutant %s: %r occurs %d times in the spec (must be once)' % (mutant['name'], e['old'][:80], n))
        spec_text = spec_text.replace(e['old'], e['new'])
    return spec_text


def model_configs():
    """The fast model, the liveness model and every other model a mutant runs on: each must PASS unmutated, so a mutant's
    counterexample is the mutation's and not the model's."""
    out = [FAST_CONFIG, LIVENESS_CONFIG]
    for m in load_mutants():
        cfg = os.path.join(FORMAL, m.get('config', 'OdysSafetyFast.cfg'))
        if cfg not in out:
            out.append(cfg)
    return out


def run_mutants(only=None, workers='auto', env=None):
    with open(SPEC) as f:
        spec = f.read()
    out = []
    for m in load_mutants():
        if only and m['name'] not in only:
            continue
        cfg = os.path.join(FORMAL, m.get('config', 'OdysSafetyFast.cfg'))
        res = run(cfg, mutate(spec, m), workers=workers, env=env)
        killed = res['result'] == 'VIOLATION' and res['violated'] == m['violates']
        out.append(dict(res, mutant=m['name'], expected=m['violates'], killed=killed))
    return out


def _brief(r):
    what = r.get('mutant') or r['config']
    if r.get('mutant'):
        state = 'KILLED' if r['killed'] else 'SURVIVED'
        return '%-28s %-8s expected %-31s got %s %s (%s distinct states, %.1f s)' % (
            what, state, r['expected'], r['result'], r['violated'] or '', r['distinct'], r['seconds'])
    return '%-34s %s %s (%s states, %s distinct, depth %s, %.1f s)' % (
        what, r['result'], r['violated'] or '', r['generated'], r['distinct'], r['depth'], r['seconds'])


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest='cmd', required=True)
    sub.add_parser('fetch')
    c = sub.add_parser('check')
    c.add_argument('--config', default='fast', help='%s, or a .cfg path' % ', '.join(CONFIGS))
    m = sub.add_parser('mutants')
    m.add_argument('--only', action='append')
    f = sub.add_parser('fast')
    for p in (c, m, f):
        p.add_argument('--workers', default='auto')
        p.add_argument('--json', action='store_true')
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'fetch':
            print('ok %s (sha256 %s)' % (fetch(), JAR_SHA256))
            return 0
        if a.cmd == 'check':
            results = [run(config_path(a.config), workers=a.workers)]
        elif a.cmd == 'mutants':
            results = run_mutants(a.only, a.workers)
        else:
            results = [run(c, workers=a.workers) for c in model_configs()] + run_mutants(workers=a.workers)
    except Unavailable as e:
        print('%s: %s' % (UNAVAILABLE, e))
        return 3
    except ValueError as e:
        print('ERROR: %s' % e)
        return 2
    for r in results:
        print(json.dumps(r, sort_keys=True) if a.json else _brief(r))
        if not a.json and r['result'] == 'VIOLATION' and not r.get('mutant'):
            print(r['trace'])
    if any(r['result'] == 'ERROR' for r in results):
        return 2
    bad = [r for r in results if (not r['killed'] if r.get('mutant') else r['result'] != 'PASS')]
    return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
