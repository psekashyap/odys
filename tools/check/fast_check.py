#!/usr/bin/env python3
"""odys check: the offline product check (stdlib). Target: 300 seconds of wall-clock time on the Factory VM.

Runs every item of a manifest in parallel, each under its own timeout, and reports each as exactly one of

  PASS       every command of the item ran and succeeded, and no test was skipped beyond the skips the manifest declares
  FAIL       a command failed, ran no test at all, or skipped a test the manifest does not declare
  TIMEOUT    the item exceeded its own limit and was killed
  NOT RUN    a requirement of the item is absent on this host, or the run was stopped before the item finished
  UNAVAILABLE  a third-party tool the item declares optional is absent on this host (its requirement says
             "when_absent": "UNAVAILABLE" and gives the one-line "fix"): never counted as passed, and no reason the run
             is not green, on every profile; a run in which nothing else executed is still NOT GREEN

An item excluded by the chosen profile is listed as EXCLUDED with its reason and is never counted as passed. Nothing that
did not execute is ever reported as PASS, and a run in which no item executed is NOT GREEN.

UNAVAILABLE (only in a profile that declares it, such as `export`: a published export without the private lab evidence,
the lab store or the Git history). A profile may declare, each with its reason, a whole item, single commands of an item
(by the label the runner prints for them) or single tests (unittest ids `module.Class.test`, the module being the file
name of the item's `unittest` command; Go tests as `<package directory>:<TestName>`, the directory relative to the
command's cwd, such as internal/server:TestX). What is declared is not run at all, is
reported as UNAVAILABLE separately from PASS and FAIL, and is never counted as passed. A declared test is removed from
the suite before it runs (tools/check/unittest_excluding.py; `go test -skip '^(A|B)$'`), so it is no skip either, and
the skip-count rule still holds for every test that runs. A declaration that matches nothing fails its item, so
declarations cannot outlive the tests they name. A profile may also `replace` the commands, requirements or declared
skips of an item, for an item whose form differs in that profile, and `add` items that only that profile runs. Tests
that no item of the profile runs can be recorded in `unavailable_not_run`, each with its reason; they are listed and
reported as declared and not run, and one that an item does run is refused. GREEN is then: every item that is not
UNAVAILABLE passed.

How an item is judged. A `unittest` or `go_test` command is judged by its exit status and by what it reports: it must run
at least one test, and the number of skipped tests must be exactly the number the manifest declares for the item, with a
reason (the count is checked, not which tests they are). A `run` command is any other command: it is judged by its exit
status alone, so a script that prints "skipped" and exits 0 passes; `run` is for checks that are a single yes or no.

  python3 -I -B tools/check/fast_check.py [--manifest FILE] [--profile vm|ci|export] [--only ID,ID] [--jobs N] [--out DIR] [--list]
                                          [--repo DIR]

Exit: 0 every item PASS within the time budget | 1 an item is FAIL, TIMEOUT or NOT RUN | 2 refused to start
      3 every item PASS but the run exceeded the time budget

Safety on the Factory host. It refuses to start while a campaign, launch or post-seal process is running (Go tests are on
the heavy-work list, local_env.HEAVY_WORK, so `odys run` waits for them) or while a host hold file exists. Every command runs with kubectl, docker, kind, helm,
sg and sudo replaced by refusing stand-ins that come first on PATH whatever an item adds to it, and with KUBECONFIG
pointing nowhere, which also leaves a kubectl called by its absolute path without a cluster. The output directory is
refused inside a Factory store, a Git checkout, recorded outputs or a post-seal directory. Before the first item and
after the last, the mode, size, modification time and inode change time of the lab store and of every path below it
are compared: a run that changed any of them, or during which a store appeared, is NOT GREEN.

The Go toolchain. A manifest may pin the toolchain of its Go tests: "go_toolchain": "go1.24.0" (an exact release). Every
command then runs with GOTOOLCHAIN set to it, whatever the caller's environment says (an item may not override it), so a
host whose `go` is older or newer runs the tests under the same Go as CI: the arena's stepped test clock does not advance
under go1.22, whose goroutine wait states it does not recognise. Before an item's first Go test command the runner asks
that toolchain for its version offline (GOPROXY=off); when it is not in the Go module cache the item is NOT RUN, and
`odys setup` is what fetches it. The production build is not affected: it builds with GOTOOLCHAIN=local
(factory/build_manifest.py, the Dockerfiles), and arena/go.mod keeps `go 1.22` and no toolchain line (the planner checks
that go.mod is byte-identical to the release).

A manifest names the commands that run, with their environment: it is code. `odys check` therefore takes a manifest only
by name from tools/check/, and adds the hold watchdog and the shared heavy lock around this file. --manifest FILE and
--repo DIR of this file itself are for its own tests.
"""
import argparse
import json
import os
import queue
import re
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
SCHEMA = 'odys.check.report.v1'
BUSY = re.compile(r'odys_local\.py run|cli\.py factory')
BLOCKED = ('kubectl', 'docker', 'kind', 'helm', 'sg', 'sudo', 'crictl', 'ctr')
RAN = re.compile(r'^Ran (\d+) tests? in ', re.M)
STALE = re.compile(r'^UNAVAILABLE DECLARATION MATCHES NO TEST: (.+)$', re.M)     # printed by unittest_excluding.py
GO_NAME = re.compile(r'^(Test|Example|Fuzz)[A-Za-z0-9_]*$')
GO_RELEASE = re.compile(r'^go1\.\d+\.\d+$')     # the form of a pinned toolchain: an exact release, no +auto, no local
REPLACEABLE = ('commands', 'requires', 'declared_skips')
SKIPPED = re.compile(r'^OK \(.*?skipped=(\d+)', re.M)
STORE = os.path.expanduser(os.environ.get('ODYS_FACTORY_STORE', '~/factory-store'))
HOLD_FILES = os.environ.get('HOLD_FILES') or (os.path.expanduser('~/odys-work/completion/LIVE-HOLD') + ':' + os.path.join(STORE, 'STOP'))   # empty = unset


class Stop(Exception):
    pass


class Run:
    def __init__(self, out, jobs, durations=0, go_toolchain=None):
        self.out, self.jobs, self.durations, self.go_toolchain = out, jobs, durations, go_toolchain
        self.stopping = threading.Event()
        self.procs, self.lock = set(), threading.Lock()
        self.mutexes = {}
        self.shims = os.path.join(out, 'blocked-bin')
        os.makedirs(self.shims)
        for name in BLOCKED:
            p = os.path.join(self.shims, name)
            with open(p, 'w') as f:
                f.write('#!/bin/sh\necho "BLOCKED: %s is not available inside odys check (offline)" >&2\nexit 97\n' % name)
            os.chmod(p, 0o755)
        self.env = dict(os.environ, PATH=self.shims + os.pathsep + os.environ.get('PATH', ''), PYTHONDONTWRITEBYTECODE='1',
                        KUBECONFIG=os.path.join(out, 'no-kubeconfig'), GOPROXY='off',
                        ODYS_CHECK='1')         # GOPROXY=off: offline; the Go toolchain and modules must already be cached
        # Go keeps its build cache where it always does (GOCACHE, by default ~/.cache/go-build), so a second run compiles
        # nothing it compiled before; -count=1 still runs every test. -p builds and tests as many packages as there are CPUs.
        self.go_p = os.cpu_count() or 1
        self.env.pop('ODYS_SKIP_SLOW', None)    # a check run never skips a test marked slow (tools/check/slow.py)
        if go_toolchain:                        # the manifest's pin, whatever the caller set (see the module docstring)
            self.env['GOTOOLCHAIN'] = go_toolchain

    def stop(self, *_):
        self.stopping.set()
        with self.lock:
            for p in list(self.procs):
                kill(p)

    def command(self, argv, cwd, log, deadline, env=None):
        """(returncode | 'TIMEOUT' | 'STOPPED', output text). The command is the leader of its own process group."""
        if self.stopping.is_set():
            return 'STOPPED', ''
        run_env = dict(self.env)
        for k, v in (env or {}).items():           # an item pins the variables its result depends on; null unsets one
            if v is None:
                run_env.pop(k, None)
            else:
                run_env[k] = os.path.expanduser(os.path.expandvars(v))
        with open(log, 'ab') as fh:
            fh.write(('\n$ %s   (cwd %s)\n' % (' '.join(argv), os.path.relpath(cwd, REPO))).encode())
            fh.flush()
            start = fh.tell()
            p = subprocess.Popen(argv, cwd=cwd, env=run_env, stdout=fh, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL,
                                 start_new_session=True)
            with self.lock:
                self.procs.add(p)
            try:
                rc = p.wait(timeout=max(0.1, deadline - time.monotonic()))
            except subprocess.TimeoutExpired:
                kill(p)
                rc = 'TIMEOUT'
            finally:
                with self.lock:
                    self.procs.discard(p)
            if self.stopping.is_set():
                rc = 'STOPPED'
        with open(log, 'rb') as fh:
            fh.seek(start)
            return rc, fh.read().decode('utf-8', 'replace')


def kill(p):
    try:
        os.killpg(p.pid, signal.SIGKILL)
    except (ProcessLookupError, PermissionError):
        pass
    try:
        p.wait(timeout=10)
    except subprocess.TimeoutExpired:
        pass


def python_for(name):
    if name in (None, 'system'):
        return sys.executable
    if name == 'models-venv':
        return os.path.expanduser(os.environ.get('ODYS_MODELS_PYTHON', '~/odys-venvs/models/bin/python'))
    raise Stop('unknown python %r in the manifest' % name)


def absent(item):
    """(status, reason) of an item that cannot run on this host, None when it can: NOT RUN, or UNAVAILABLE when every absent
    requirement declares "when_absent": "UNAVAILABLE" (a third-party tool this host may lack; the reason names its fix)."""
    soft = None
    for r in item.get('requires', []):
        why = _requirement_absent(r)
        if why and r.get('when_absent') == 'UNAVAILABLE':
            soft = soft or ('UNAVAILABLE', '%s; fix: %s' % (why, r['fix']))
        elif why:
            return 'NOT RUN', why
    if item.get('python') and not os.path.exists(python_for(item['python'])):
        return 'NOT RUN', 'requires %s' % python_for(item['python'])
    return soft


def _requirement_absent(r):
    """Why the requirement `r` is not met on this host (None = it is)."""
    if 'path' in r and not os.path.exists(os.path.expanduser(os.path.expandvars(r['path']))):
        return 'requires %s (%s)' % (r['path'], r.get('why', 'absent on this host'))
    if 'exe' in r and shutil.which(r['exe'], path=expand_path(r.get('path_add'))) is None:
        return 'requires the %s executable (%s)' % (r['exe'], r.get('why', 'not on PATH'))
    if 'env' in r and not os.environ.get(r['env']):
        return 'requires $%s (%s)' % (r['env'], r.get('why', 'not set'))
    if 'model_artifact' in r and not os.path.exists(os.path.join(model_root(), r['model_artifact'])):
        return 'requires the model artifact %s under the model root %s (%s)' % (
            r['model_artifact'], model_root(), r.get('why', 'not installed: odys setup --models PATH'))
    if 'git_ref' in r and subprocess.run(['git', '-C', REPO, 'rev-parse', '-q', '--verify', r['git_ref'] + '^{commit}'],
                                         capture_output=True).returncode != 0:
        return 'requires the git ref %s (%s)' % (r['git_ref'], r.get('why', 'absent in this clone'))
    return None


def model_root():
    """Where the model artifacts are read from, by the rule of apps/odys-models/odys_models/common.model_root: $ODYS_MODEL_ROOT,
    else this checkout when it holds research/, else ~/.odys/models (where `odys setup --models PATH` installs them)."""
    env = os.environ.get('ODYS_MODEL_ROOT')
    if env:
        return os.path.abspath(os.path.expanduser(env))
    if os.path.isdir(os.path.join(REPO, 'research', 'manifests')):
        return REPO
    return os.path.abspath(os.path.expanduser('~/.odys/models'))


def expand_path(extra):
    base = os.environ.get('PATH', '')
    return (os.path.expanduser(extra) + os.pathsep + base) if extra else base


DURATION = re.compile(r'^(\d+\.\d+)s\s+\S+ \(([^)]+)\)$', re.M)      # a line of unittest's --durations listing


def unittest_durations(text, module):
    """[(seconds, test id)] from the 'Slowest test durations' listing of unittest --durations (Python 3.12 and later);
    the id is module.Class.test, as a profile declares it."""
    out = []
    for block in text.split('Slowest test durations')[1:]:
        for secs, tid in DURATION.findall(block.split('\nRan ')[0]):
            out.append((float(secs), (module + tid[len('__main__'):]) if module and tid.startswith('__main__.') else tid))
    return out


def go_durations(text):
    """[(seconds, <package directory>:<TestName>)] of the top-level tests in `go test -json` output."""
    out = []
    for line in text.splitlines():
        if line.startswith('{'):
            try:
                e = json.loads(line)
            except ValueError:
                continue
            t, pkg = e.get('Test'), e.get('Package') or ''
            if t and '/' not in t and e.get('Action') in ('pass', 'fail') and 'Elapsed' in e:
                out.append((float(e['Elapsed']), '%s:%s' % (pkg, t)))
    return out


def go_summary(text):
    """(tests run, tests skipped) from `go test -json` output."""
    ran = skipped = 0
    for line in text.splitlines():
        if not line.startswith('{'):
            continue
        try:
            e = json.loads(line)
        except ValueError:
            continue
        if e.get('Test') and e.get('Action') in ('pass', 'fail'):
            ran += 1
        elif e.get('Test') and e.get('Action') == 'skip':
            skipped += 1
    return ran, skipped


def label_of(c):
    """The name of a command in reasons, and the key a profile declares an UNAVAILABLE command by."""
    return c.get('unittest') or c.get('discover') or ' '.join(c.get('go_test') or c.get('run') or [])


def module_of(c):
    """The module name of the tests of a `unittest` command, the first part of their declared ids (None: no such command)."""
    return os.path.splitext(os.path.basename(c['unittest']))[0] if 'unittest' in c else None


def declaration_problem(items, profile, unavailable, replace, excluded):
    """Why the UNAVAILABLE declarations or replacements of a profile are malformed (None = well formed). The ones that
    are well formed but match nothing fail their item when it runs: that is a property of the tests, not of the file."""
    ids = {i['id'] for i in items}
    for key, decl in (('unavailable', unavailable), ('replace', replace)):
        if not isinstance(decl, dict):
            return 'profile %s: %s must be an object' % (profile, key)
        for k in decl:
            if k not in ids:
                return 'profile %s declares %s for the unknown item %s' % (profile, key, k)
            if k in excluded:
                return 'profile %s both excludes item %s and declares %s for it' % (profile, k, key)
    for k, r in replace.items():
        if not isinstance(r, dict) or not r or set(r) - set(REPLACEABLE):
            return 'profile %s: replace of item %s may set only %s' % (profile, k, ', '.join(REPLACEABLE))
    for k, d in unavailable.items():
        if not isinstance(d, dict) or not d or set(d) - {'reason', 'commands', 'tests'} or ('reason' in d and len(d) > 1):
            return ('profile %s: UNAVAILABLE item %s is either {"reason": ...} (the whole item) or {"commands": {label: reason}, '
                    '"tests": {id: reason}}' % (profile, k))
        reasons = [d['reason']] if 'reason' in d else []
        for part in ('commands', 'tests'):
            if part in d:
                if not isinstance(d[part], dict) or not d[part]:
                    return 'profile %s: UNAVAILABLE %s of item %s must be a non-empty object' % (profile, part, k)
                reasons += list(d[part].values())
        if any(not isinstance(r, str) or not r.strip() for r in reasons):
            return 'profile %s: every UNAVAILABLE declaration of item %s needs its reason' % (profile, k)
        for t in d.get('tests', {}):
            if not (re.match(r'^[A-Za-z_]\w*(\.[A-Za-z_]\w*){2,}$', t) or
                    (t.count(':') == 1 and re.match(r'^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$', t.split(':')[0]) and '..' not in t.split(':')[0].split('/')
                     and GO_NAME.match(t.split(':')[1]))):
                return ('profile %s: item %s declares the test %r: a unittest id is module.Class.test, a Go test is '
                        '<package directory>:<TestName>' % (profile, k, t))
    for i in items:
        d = unavailable.get(i['id']) or {}
        cmds = (replace.get(i['id']) or {}).get('commands', i.get('commands'))
        if d.get('commands') and cmds and {label_of(c) for c in cmds} <= set(d['commands']):
            return 'profile %s declares every command of item %s UNAVAILABLE: declare the item itself, with its reason' % (profile, i['id'])
    return None


def not_run_problem(items, profile, not_run):
    """Why the `unavailable_not_run` declarations of a profile are malformed (None = well formed). Each names, with its
    reason, a test (`<path>::<name>`, a Go test as `<package dir>::<TestName>`) or a whole suite (`<path> (whole suite)`)
    that no item of the profile runs; a test an item runs must be declared on that item instead."""
    if not isinstance(not_run, dict):
        return 'profile %s: unavailable_not_run must be an object' % profile
    for k, r in not_run.items():
        if not isinstance(r, str) or not r.strip():
            return 'profile %s: unavailable_not_run %s needs its reason' % (profile, k)
        if '::' in k:
            path = k.split('::')[0]
        elif k.endswith(' (whole suite)'):
            path = k[:-len(' (whole suite)')]
        else:
            return 'profile %s: unavailable_not_run %r is neither <path>::<name> nor <path> (whole suite)' % (profile, k)
        for i in items:
            for c in i['commands']:
                cwd = c.get('cwd', '')
                ran = c.get('unittest') == path or ('discover' in c and (path + '/').startswith(os.path.join(cwd, c['discover']).rstrip('/') + '/'))
                if 'go_test' in c and (path + '/').startswith(cwd + '/'):
                    rel = path[len(cwd) + 1:] if cwd else path
                    ran = any(x == './' + rel or x == './...' or (x.endswith('/...') and (rel + '/').startswith(x[2:-3])) for x in c['go_test'])
                if ran:
                    return 'profile %s: %s is run by item %s: declare it UNAVAILABLE on that item instead' % (profile, k, i['id'])
    return None


def go_listing(text, names=None):
    """{(package, test)} of the top-level tests that `go test -json -list` output names (only those in `names`, if given)."""
    listed = set()
    for line in text.splitlines():
        if line.startswith('{'):
            try:
                e = json.loads(line)
            except ValueError:
                continue
            out = (e.get('Output') or '').strip()
            if e.get('Action') == 'output' and e.get('Package') and GO_NAME.match(out) and (names is None or out in names):
                listed.add((e['Package'], out))
    return listed


def go_selection(go_tests, listed):
    """How declared UNAVAILABLE Go tests ({(package directory, test)}) select among listed ones ({(package, test)}):
    (the names to skip, the declarations that matched, the undeclared tests the skip pattern would remove as well).
    A Go package is reported by its import path and declared by its directory: the path ends with it. `go test -skip`
    matches a name in every package, so a listed test of a declared name in an undeclared package is collateral."""
    held = {(pkg, t): {d for d in go_tests if d[1] == t and (pkg == d[0] or pkg.endswith('/' + d[0]))} for pkg, t in listed}
    mine = set().union(*held.values()) if held else set()
    skip_go = sorted({t for _, t in mine})
    collateral = sorted('%s:%s' % x for x, ds in held.items() if not ds and x[1] in skip_go)
    return skip_go, mine, collateral


def go_toolchain_missing(run, env, wrap, log, deadline):
    """None when the pinned Go toolchain answers offline with its own version; else why the item cannot run (or the
    'TIMEOUT' / 'STOPPED' of the probe). Asked from the output directory, outside every module."""
    rc, text = run.command(wrap(['go', 'env', 'GOVERSION']), run.out, log, deadline, env)
    if rc in ('TIMEOUT', 'STOPPED'):
        return rc
    lines = text.strip().splitlines()
    if rc == 0 and lines and lines[-1].strip() == run.go_toolchain:
        return None
    return ('requires the Go toolchain %s that the manifest pins for Go tests (go_toolchain), offline: it is not in the Go '
            'module cache (`odys setup` fetches it; this check runs with GOPROXY=off)' % run.go_toolchain)


def go_listed(run, env, wrap, c, names, cwd, log, deadline):
    """(rc, {(package, test)}) for the top-level tests of a go_test command whose names are among `names`."""
    argv = wrap(['go', 'test', '-count=1', '-json', '-list', '^(%s)$' % '|'.join(sorted(names))] + c['go_test'])
    rc, text = run.command(argv, cwd, log, deadline, env)
    return rc, go_listing(text, names)


def run_item(run, item, decl=None):
    res = {'id': item['id'], 'title': item.get('title', item['id']), 'status': 'PASS', 'wall_s': 0.0, 'tests': 0, 'skipped': 0,
           'reason': None, 'log': os.path.join(run.out, item['id'] + '.log'), 'commands': len(item['commands'])}
    if run.durations:
        res['slowest'] = []
    if decl:
        res['unavailable'] = {'commands': len(decl.get('commands') or {}), 'tests': len(decl.get('tests') or {})}
    got = absent(item)
    if got:
        return dict(res, status=got[0], reason=got[1])
    if item.get('mutex'):                     # items that share a mutex never overlap (see the manifest for why)
        with run.lock:
            mutex = run.mutexes.setdefault(item['mutex'], threading.Lock())
        with mutex:
            return run_commands(run, item, res, decl)
    return run_commands(run, item, res, decl)


def run_commands(run, item, res, decl=None):
    if run.stopping.is_set():
        return dict(res, status='NOT RUN', reason='the run was stopped before this item started')
    t0 = time.monotonic()
    deadline = t0 + item['timeout_s']
    py = python_for(item.get('python'))
    path_add = item.get('path_add')

    def wrap(argv):
        if path_add:                              # after the refusing stand-ins, never before them
            return ['env', 'PATH=%s' % os.pathsep.join([run.shims, os.path.expanduser(path_add), os.environ.get('PATH', '')])] + argv
        return argv

    decl = decl or {}
    gone_cmds = decl.get('commands') or {}
    py_tests = {t: r for t, r in (decl.get('tests') or {}).items() if ':' not in t}
    go_tests = {tuple(t.split(':')): r for t, r in (decl.get('tests') or {}).items() if ':' in t}
    go_found, go_checked = set(), False
    stale = sorted(x for x in gone_cmds if x not in {label_of(c) for c in item['commands']})
    stale += sorted(t for t in py_tests if not any(module_of(c) == t.split('.')[0] for c in item['commands']))
    if not go_tests or not any('go_test' in c for c in item['commands']):
        stale += sorted('%s:%s' % t for t in go_tests)
    twice = sorted({module_of(c) for c in item['commands'] if module_of(c) and sum(module_of(x) == module_of(c) for x in item['commands']) > 1}
                   & {t.split('.')[0] for t in py_tests})
    if stale or twice:
        res.update(status='FAIL', reason=('UNAVAILABLE declaration(s) match no command of the item (stale): %s' % ', '.join(stale)) if stale else
                   'UNAVAILABLE tests of module(s) %s cannot be placed: two commands of the item run a file of that name' % ', '.join(twice))
        res['wall_s'] = round(time.monotonic() - t0, 1)
        return res
    for n, c in enumerate(item['commands'], 1):
        cwd = os.path.join(REPO, c.get('cwd', ''))
        label = label_of(c)
        if label in gone_cmds:
            with open(res['log'], 'a') as fh:
                fh.write('\n$ %s   (UNAVAILABLE, not run: %s)\n' % (label, gone_cmds[label]))
            continue
        excl = sorted(t for t in py_tests if module_of(c) == t.split('.')[0])
        skip_go = []
        dur = ['--durations=%d' % run.durations] if run.durations else []     # unittest of Python 3.12 and later
        if 'unittest' in c and excl:              # the declared tests are removed from the suite: they do not run at all
            argv, kind = [py, '-I', '-B', os.path.join(HERE, 'unittest_excluding.py')] + [x for t in excl for x in ('--exclude', t)] + dur + [c['unittest']], 'unittest'
        elif 'unittest' in c:
            argv, kind = [py, '-I', '-B', c['unittest']] + dur, 'unittest'
        elif 'discover' in c:
            argv, kind = [py, '-I', '-B', '-m', 'unittest', 'discover'] + dur + ['-s', c['discover'], '-p', c.get('pattern', 'test_*.py')], 'unittest'
        elif 'go_test' in c:
            if run.go_toolchain and not go_checked:   # once per item, before its first Go command: never another Go
                go_checked = True
                why = go_toolchain_missing(run, item.get('env'), wrap, res['log'], deadline)
                if why:
                    res.update(status={'STOPPED': 'NOT RUN', 'TIMEOUT': 'TIMEOUT'}.get(why, 'NOT RUN'),
                               reason={'STOPPED': 'the run was stopped while the Go toolchain was asked for its version',
                                       'TIMEOUT': 'the Go toolchain did not answer within the item limit'}.get(why, why))
                    break
            if go_tests:                          # which declared tests this command holds, and that the pattern takes no other
                names = {t for _, t in go_tests}
                rc, listed = go_listed(run, item.get('env'), wrap, c, names, cwd, res['log'], deadline)
                if rc != 0:
                    res.update(status={'STOPPED': 'NOT RUN', 'TIMEOUT': 'TIMEOUT'}.get(rc, 'FAIL'),
                               reason='listing the declared UNAVAILABLE Go tests of %s ended %s' % (label, rc))
                    break
                skip_go, mine, collateral = go_selection(go_tests, listed)
                if collateral:
                    res.update(status='FAIL', reason='the skip pattern of the UNAVAILABLE Go tests would also remove the undeclared %s' % ', '.join(collateral))
                    break
                go_found |= mine
            argv, kind = (['go', 'test', '-count=1', '-json', '-p=%d' % run.go_p] + (['-run', c['run']] if c.get('run') else []) +
                          (['-skip', '^(%s)$' % '|'.join(skip_go)] if skip_go else []) + c['go_test']), 'go'
        else:
            argv, kind = [py if x == '{python}' else x for x in c['run']], 'run'     # {python}: the interpreter of this item
        rc, text = run.command(wrap(argv), cwd, res['log'], deadline, item.get('env'))
        if excl and STALE.search(text):
            res.update(status='FAIL', reason='UNAVAILABLE declaration(s) match no test of %s (stale): %s' % (label, ', '.join(STALE.findall(text))))
            break
        if rc == 'TIMEOUT':
            res.update(status='TIMEOUT', reason='command %d of %d (%s) was still running after the item limit of %d s' % (n, len(item['commands']), label, item['timeout_s']))
            break
        if rc == 'STOPPED':
            res.update(status='NOT RUN', reason='the run was stopped during command %d of %d (%s)' % (n, len(item['commands']), label))
            break
        ran = skipped = None
        if kind == 'unittest':
            m = RAN.findall(text)
            ran = sum(int(x) for x in m) if m else 0
            skipped = sum(int(x) for x in SKIPPED.findall(text))
            if run.durations:
                res['slowest'] += unittest_durations(text, module_of(c) or label)
        elif kind == 'go':
            ran, skipped = go_summary(text)
            if run.durations:
                res['slowest'] += go_durations(text)
        if rc != c.get('expect_exit', 0):
            res.update(status='FAIL', reason='%s exited %s' % (label, rc))
            break
        if ran is not None:
            if ran == 0:
                res.update(status='FAIL', reason='%s ran no test' % label)
                break
            res['tests'] += ran
            res['skipped'] += skipped
    res['wall_s'] = round(time.monotonic() - t0, 1)
    if res['status'] == 'PASS' and go_tests and set(go_tests) - go_found:
        res.update(status='FAIL', reason='UNAVAILABLE declaration(s) match no Go test of the item (stale): %s' % ', '.join(sorted('%s:%s' % t for t in set(go_tests) - go_found)))
    declared = (item.get('declared_skips') or {}).get('count', 0)
    if res['status'] == 'PASS' and res['skipped'] != declared:
        res.update(status='FAIL', reason='%d test(s) were skipped; the manifest declares %d' % (res['skipped'], declared))
    elif res['status'] == 'PASS' and declared:
        res['reason'] = '%d declared skip(s): %s' % (declared, item['declared_skips'].get('why', 'no reason given'))
    if res['status'] == 'PASS' and decl:
        note = '%d command(s) and %d test(s) UNAVAILABLE, not run (declared in the profile)' % (len(gone_cmds), len(py_tests) + len(go_tests))
        res['reason'] = note + ('; ' + res['reason'] if res['reason'] else '')
    return res


def store_marks():
    """The mode, size, modification time and inode change time of the lab store and of every path below it, by name ({} when
    there is no store). A record or a run written by a test, a file that grew, was rewritten, or changed its mode or owner,
    and anything created or removed change it, and so does a store that appears during the run. It is not a content
    hash, and it does not see a lock that was taken and released: taking a lock changes no file."""
    marks = {}

    def mark(p):
        try:
            st = os.lstat(p)
            marks[p] = (st.st_mode, None if stat.S_ISDIR(st.st_mode) else st.st_size, st.st_mtime_ns, st.st_ctime_ns)
        except OSError:
            marks[p] = None

    if os.path.lexists(STORE):
        mark(STORE)
    for root, dirs, files in os.walk(STORE):
        for name in dirs + files:
            mark(os.path.join(root, name))
    return marks


def busy():
    out = subprocess.run(['ps', '-e', '-ww', '-o', 'args='], capture_output=True, text=True, timeout=20, check=True).stdout.splitlines()
    return [line[:120] for line in out if BUSY.search(line)]


def tail(path, n=25):
    try:
        with open(path, errors='replace') as f:
            return ''.join(f.readlines()[-n:])
    except OSError:
        return ''


def schedule(run, todo, partial):
    """Run the items on run.jobs workers and yield each result as it ends. The longest items (by their limit, timeout_s)
    start first, so that the longest one does not start last, and a worker never waits on a held mutex: it takes the next
    item whose mutex is free (run_item still takes the mutex, so items that share one never overlap)."""
    pending = sorted(todo, key=lambda i: -i['timeout_s'])            # stable: manifest order among equal limits
    held, cond, done = set(), threading.Condition(), queue.Queue()

    def worker():
        while True:
            with cond:
                while True:
                    item = next((i for i in pending if i.get('mutex') not in held), None)
                    if item is not None or not pending:
                        break
                    cond.wait()
                if item is None:
                    return
                pending.remove(item)
                if item.get('mutex'):
                    held.add(item['mutex'])
            try:
                r = run_item(run, item, partial.get(item['id']))
            except BaseException as e:            # a runner error is the item's FAIL, never a lost item
                r = {'id': item['id'], 'title': item.get('title', item['id']), 'status': 'FAIL', 'wall_s': 0.0, 'tests': 0,
                     'skipped': 0, 'reason': 'the runner failed: %r' % e, 'log': None, 'commands': len(item['commands'])}
            finally:
                with cond:
                    held.discard(item.get('mutex'))
                    cond.notify_all()
            done.put(r)

    workers = [threading.Thread(target=worker, daemon=True) for _ in range(max(1, run.jobs))]
    for w in workers:
        w.start()
    for _ in todo:
        yield done.get()
    for w in workers:
        w.join()


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--manifest', default=os.path.join(HERE, 'manifest.json'))
    ap.add_argument('--profile', default='vm')
    ap.add_argument('--only')
    ap.add_argument('--jobs', type=int)
    ap.add_argument('--out')
    ap.add_argument('--list', action='store_true')
    ap.add_argument('--durations', type=int, default=0, metavar='N',
                    help='also list the N slowest tests of the run (unittest --durations, Python 3.12+; go test -json)')
    ap.add_argument('--repo', help='check another checkout with this manifest (default: the checkout this file is in)')
    a = ap.parse_args(argv)
    # One umask for every item, whatever the caller's is: under a group-writable umask (002) temporary directories are
    # group-writable, and the tests of the private-directory rules then refuse them, as those rules are written to.
    os.umask(0o022)
    if a.repo:
        global REPO
        REPO = os.path.realpath(a.repo)
    with open(a.manifest) as f:
        man = json.load(f)
    prof = (man.get('profiles') or {}).get(a.profile)
    # the time budget is the manifest's unless the profile states its own (another machine class, measured separately)
    budget = (prof or {}).get('budget_s', man['budget_s'])
    if prof is None:
        print('refused: the manifest has no profile %r' % a.profile)
        return 2
    excluded = prof.get('exclude') or {}
    unavailable = prof.get('unavailable') or {}      # present only in a profile that declares UNAVAILABLE work (export)
    replace = prof.get('replace') or {}
    add = prof.get('add') or []                       # items only this profile runs (export: the frozen arena module)
    if not isinstance(add, list) or any(not isinstance(i, dict) or 'id' not in i for i in add):
        print('refused: profile %s: add must be a list of items' % a.profile)
        return 2
    items = man['items'] + add
    go_toolchain = man.get('go_toolchain')
    if go_toolchain is not None and not (isinstance(go_toolchain, str) and GO_RELEASE.match(go_toolchain)):
        print('refused: go_toolchain must name an exact Go release such as go1.24.0, not %r' % (go_toolchain,))
        return 2
    ids = [i['id'] for i in items]
    if len(set(ids)) != len(ids) or any(not re.match(r'^[a-z0-9][a-z0-9-]*$', x) for x in ids):
        print('refused: item ids must be unique and file-name safe')
        return 2
    why = declaration_problem(items, a.profile, unavailable, replace, excluded) if (unavailable or replace) else None
    if why:
        print('refused: %s' % why)
        return 2
    if replace:
        items = [dict(i, **replace[i['id']]) if i['id'] in replace else i for i in items]
    not_run = prof.get('unavailable_not_run') or {}  # declared UNAVAILABLE tests that no item of the profile runs
    why = not_run_problem(items, a.profile, not_run) if not_run else None
    if why:
        print('refused: %s' % why)
        return 2
    whole = {k: d['reason'] for k, d in unavailable.items() if 'reason' in d}     # items declared UNAVAILABLE as a whole
    partial = {k: d for k, d in unavailable.items() if 'reason' not in d}
    for i in items:
        if not i.get('commands'):
            print('refused: item %s has no command: an item that runs nothing cannot pass' % i['id'])
            return 2
        for r in i.get('requires', []):
            if ('when_absent' in r or 'fix' in r) and not (r.get('when_absent') == 'UNAVAILABLE' and r.get('fix')):
                print('refused: item %s: a requirement may declare "when_absent": "UNAVAILABLE" only with its one-line "fix"' % i['id'])
                return 2
        if 'PATH' in (i.get('env') or {}):
            print('refused: item %s sets PATH: use path_add, which is placed after the refusing stand-ins' % i['id'])
            return 2
        if go_toolchain and 'GOTOOLCHAIN' in (i.get('env') or {}):
            print('refused: item %s sets GOTOOLCHAIN: the manifest pins the Go toolchain (go_toolchain %s)' % (i['id'], go_toolchain))
            return 2
    if a.only:
        want = a.only.split(',')
        unknown = [x for x in want if x not in ids]
        if unknown:
            print('refused: unknown item(s) %s' % ', '.join(unknown))
            return 2
        items = [i for i in items if i['id'] in want]
    if a.list:
        for i in items:
            print('%-28s %4d s  %s%s' % (i['id'], i['timeout_s'], i.get('title', ''), '   [EXCLUDED in %s: %s]' % (a.profile, excluded[i['id']]) if i['id'] in excluded else
                                          '   [UNAVAILABLE in %s: %s]' % (a.profile, whole[i['id']]) if i['id'] in whole else
                                          '   [%s: %d command(s) and %d test(s) UNAVAILABLE]' % (a.profile, len(partial[i['id']].get('commands') or {}),
                                                                                           len(partial[i['id']].get('tests') or {})) if i['id'] in partial else ''))
        if not_run:
            print('\n%d test(s) or suite(s) declared UNAVAILABLE in %s, not run by any item:' % (len(not_run), a.profile))
            for k in sorted(not_run):
                print('  %s   [%s]' % (k, not_run[k]))
        return 0
    held = [f for f in HOLD_FILES.split(':') if f and os.path.exists(f)]
    if held:
        print('refused: a host hold file is present: %s' % ', '.join(held))
        return 2
    running = busy()
    if running:
        print('refused: a campaign, launch or post-seal process is running: %s' % running)
        return 2
    sys.path.insert(0, os.path.join(os.path.dirname(os.path.dirname(HERE)), 'apps', 'odys-cli'))
    import protected_paths
    out = a.out or os.path.join(tempfile.gettempdir(), 'odys-check-%s-%d' % (time.strftime('%Y%m%dT%H%M%SZ', time.gmtime()), os.getpid()))
    for repo in dict.fromkeys((REPO, protected_paths.REPO)):
        why = protected_paths.problem(out, STORE, repo=repo)
        if why:
            print('refused: the output directory: %s' % why)
            return 2
    before = store_marks()                    # before anything of this run exists; {} when this host has no lab store
    os.makedirs(out, exist_ok=True)
    if os.listdir(out):
        print('refused: the output directory %s is not empty' % out)
        return 2
    run = Run(out, a.jobs or man.get('jobs', 4), max(0, a.durations), go_toolchain)
    signal.signal(signal.SIGTERM, run.stop)
    signal.signal(signal.SIGINT, run.stop)
    todo = [i for i in items if i['id'] not in excluded and i['id'] not in whole]
    started, t0 = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime()), time.monotonic()
    print('odys check: %d item(s), %d worker(s), budget %d s, profile %s, %slogs in %s'
          % (len(todo), run.jobs, budget, a.profile, 'Go tests under %s, ' % go_toolchain if go_toolchain else '', out), flush=True)
    results = {}
    for r in schedule(run, todo, partial):
        results[r['id']] = r
        print('  %-8s %6.1f s  %s%s' % (r['status'], r['wall_s'], r['id'], ('  - ' + r['reason']) if r['reason'] else ''), flush=True)
    total = round(time.monotonic() - t0, 1)
    rows = [results[i['id']] for i in todo]
    store = None                              # the lab store is not an item: it is a condition of the whole run
    after = store_marks()
    if before or after:                       # a store that was not there before the run and is there after it has changed
        changed = sorted(k for k in set(before) | set(after) if before.get(k) != after.get(k))
        store = {'path': STORE, 'untouched': not changed, 'paths_compared': len(set(before) | set(after)), 'changed': changed[:20],
                 'compared': 'mode, size, modification time and inode change time of the store and of every path below it, before the first '
                             'item and after the last'}
    counts = {s: sum(1 for r in rows if r['status'] == s) for s in ('PASS', 'FAIL', 'TIMEOUT', 'NOT RUN')}
    unav = None
    if unavailable or not_run:                # reported apart from PASS and FAIL, and never counted as passed
        sel = [i['id'] for i in items]
        unav = {'items': {k: whole[k] for k in sel if k in whole},
                'commands': {k: partial[k]['commands'] for k in sel if k in partial and partial[k].get('commands')},
                'tests': {k: partial[k]['tests'] for k in sel if k in partial and partial[k].get('tests')}}
        unav['counts'] = {part: (len(unav[part]) if part == 'items' else sum(len(v) for v in unav[part].values())) for part in ('items', 'commands', 'tests')}
        counts['UNAVAILABLE'] = unav['counts']['items']
        if not_run:
            unav['not_run'] = dict(not_run)
            unav['counts']['not_run'] = len(not_run)
    lacking = [r for r in rows if r['status'] == 'UNAVAILABLE']     # a third-party tool absent on this host: never passed
    if lacking:
        counts['UNAVAILABLE'] = counts.get('UNAVAILABLE', 0) + len(lacking)
    ran = [r for r in rows if r['status'] != 'UNAVAILABLE']
    touched = bool(store and not store['untouched'])
    bad = counts['FAIL'] + counts['TIMEOUT'] + counts['NOT RUN'] + (1 if touched else 0) + (0 if ran else 1)     # nothing ran: not green
    over = total > budget
    verdict = 'NOT GREEN' if bad else 'OVER BUDGET' if over else 'GREEN'
    print('\n%-28s %-8s %8s %6s  %s' % ('item', 'status', 'wall s', 'tests', 'note'))
    for r in rows:
        print('%-28s %-8s %8.1f %6s  %s' % (r['id'], r['status'], r['wall_s'], r['tests'] or '-', r['reason'] or ''))
    for i in items:
        if i['id'] in excluded:
            print('%-28s %-8s %8s %6s  %s' % (i['id'], 'EXCLUDED', '-', '-', 'profile %s: %s' % (a.profile, excluded[i['id']])))
    for i in items:
        if i['id'] in whole:
            print('%-28s %-8s %8s %6s  %s' % (i['id'], 'UNAVAILABLE', '-', '-', 'profile %s: %s' % (a.profile, whole[i['id']])))
    if store:
        print('lab store %s: %s' % (STORE, 'not written to (%d paths compared)' % store['paths_compared'] if not touched else
                                    'CHANGED DURING THE RUN: %s' % ', '.join(changed[:5])))
    if not rows:
        print('\nno item was run: every selected item is excluded by profile %s. Nothing was executed, so nothing passed.' % a.profile)
    elif not ran:
        print('\nno item was run: every selected item is UNAVAILABLE on this host. Nothing was executed, so nothing passed.')
    print('\n%s: %d PASS, %d FAIL, %d TIMEOUT, %d NOT RUN%s%s%s%s; %d test(s) executed; wall time %.1f s of a %d s budget (sum of items %.1f s)'
          % (verdict, counts['PASS'], counts['FAIL'], counts['TIMEOUT'], counts['NOT RUN'],
             ', %d UNAVAILABLE on this host (a tool is absent: not run and not passed; the fix is in its note)' % len(lacking) if lacking else '',
             ', %d EXCLUDED by profile %s' % (sum(1 for i in items if i['id'] in excluded), a.profile) if excluded else '',
             '' if unav is None else '; UNAVAILABLE by profile %s, not run and not passed: %d item(s), %d command(s), %d test(s)'
             % (a.profile, unav['counts']['items'], unav['counts']['commands'], unav['counts']['tests']) +
             (', and %d declared that no item runs' % len(not_run) if not_run else ''),
             '' if store is None else '; lab store not written to' if not touched else '; LAB STORE CHANGED',
             sum(r['tests'] for r in rows), total, budget, sum(r['wall_s'] for r in rows)))
    slowest = None
    if run.durations:
        slowest = sorted(([secs, r['id'], tid] for r in rows for secs, tid in r.get('slowest') or []), key=lambda x: -x[0])[:run.durations]
        for r in rows:
            r.pop('slowest', None)
        print('\nthe %d slowest tests of the run:' % len(slowest))
        for secs, item_id, tid in slowest:
            print('  %8.2f s  %-22s %s' % (secs, item_id, tid))
    for r in rows:
        if r['status'] in ('FAIL', 'TIMEOUT') and r['log']:
            print('\n---- %s (%s): last lines of %s\n%s' % (r['id'], r['status'], r['log'], tail(r['log'])))
    quiet = dict(os.environ, GIT_OPTIONAL_LOCKS='0')          # read the checkout without refreshing its index
    git = subprocess.run(['git', '-C', REPO, 'rev-parse', 'HEAD'], capture_output=True, text=True, env=quiet)
    dirty = subprocess.run(['git', '-C', REPO, 'status', '--porcelain', '--untracked-files=no'], capture_output=True, text=True, env=quiet)
    rep = {'schema': SCHEMA, 'verdict': verdict, 'profile': a.profile, 'started_at': started, 'total_wall_s': total, 'budget_s': budget,
           'jobs': run.jobs, 'counts': counts, 'items': rows, 'lab_store': store, 'go_toolchain': go_toolchain,
           'excluded': {k: v for k, v in excluded.items() if k in ids}, 'manifest': os.path.relpath(a.manifest, REPO),
           'source_git_sha': git.stdout.strip() or None, 'tracked_files_modified': bool(dirty.stdout.strip()) if dirty.returncode == 0 else None,
           'stopped': run.stopping.is_set()}
    if unav is not None:
        rep['unavailable'] = unav
    if slowest is not None:
        rep['slowest_tests'] = [{'seconds': x[0], 'item': x[1], 'test': x[2]} for x in slowest]
    with open(os.path.join(out, 'ODYS-CHECK.json'), 'w') as f:
        json.dump(rep, f, indent=1, sort_keys=True)
        f.write('\n')
    shutil.rmtree(run.shims, ignore_errors=True)
    print('\nreport: %s' % os.path.join(out, 'ODYS-CHECK.json'))
    return 1 if bad else 3 if over else 0


if __name__ == '__main__':
    sys.exit(main())
