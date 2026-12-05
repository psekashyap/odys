"""Tests of the release builder's module-cache and Python steps (tools/day9/release/portable-check.sh).

    python3 -I -B ops/factory/v2/tests/test_v2_release_builder.py

What is real here and what is not. The module-cache verification is real: the script's own verifier runs on module
caches built in a temporary directory (zips, go.mod files, extracted trees), and its hash is checked against a line of
this repository's arena/go.sum that the Go toolchain wrote. The script as a whole runs against a small fixture
repository with a STAND-IN container runtime (PC_DOCKER) that compiles nothing: these runs show the order of the
steps, what each is given and that a failing step fails the check. They are not a build. No Go build, no container
and no network is used; whether the pinned image builds this tree is shown only by running the script for real.
"""
import base64
import hashlib
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
import zipfile

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import release_proof as rp  # noqa: E402

SCRIPT = os.path.join(REPO, 'tools/day9/release/portable-check.sh')
MOD, VER = 'example.test/Mixed/m', 'v1.0.0'
ESC = 'example.test/!mixed/m'                       # the module cache writes an upper-case letter as !lower
FILES = {'go.mod': b'module example.test/Mixed/m\n\ngo 1.22\n', 'm.go': b'package m\n\nconst A = 1\n',
         'sub/n.go': b'package sub\n'}


def h1(pairs):
    """dirhash.Hash1, written independently of the script: sha256 over sorted '<sha256>  <name>\\n' lines, base64."""
    lines = ''.join('%s  %s\n' % (hashlib.sha256(data).hexdigest(), name) for name, data in sorted(pairs))
    return 'h1:' + base64.b64encode(hashlib.sha256(lines.encode()).digest()).decode()


def rd(path, mode='r'):
    with open(path, mode) as f:
        return f.read()


def script_text():
    return rd(SCRIPT)


def embedded_verifier():
    s = script_text()
    start = s.index("<<'PY' || return 4\n") + len("<<'PY' || return 4\n")
    return s[start:s.index('\nPY\n', start)]


def make_cache(root, files=FILES, extract=True):
    """A module cache holding one module, as `go mod download` leaves it. Returns the go.sum text that lists it."""
    pre = '%s@%s/' % (MOD, VER)
    v = os.path.join(root, 'cache', 'download', ESC, '@v')
    os.makedirs(v)
    with zipfile.ZipFile(os.path.join(v, VER + '.zip'), 'w') as z:
        for name, data in files.items():
            z.writestr(pre + name, data)
    zh = h1([(pre + n, d) for n, d in files.items()])
    for name, data in ((VER + '.ziphash', zh.encode()), (VER + '.mod', files['go.mod']), (VER + '.info', b'{"Version":"v1.0.0"}'),
                       (VER + '.lock', b''), ('list', b'v1.0.0\n')):
        with open(os.path.join(v, name), 'wb') as f:
            f.write(data)
    with open(os.path.join(root, 'cache', 'lock'), 'w'):
        pass
    if extract:
        for name, data in files.items():
            p = os.path.join(root, ESC + '@' + VER, name)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, 'wb') as f:
                f.write(data)
    return '%s %s %s\n%s %s/go.mod %s\n' % (MOD, VER, zh, MOD, VER, h1([('go.mod', files['go.mod'])]))


class Verifier(unittest.TestCase):
    """The verifier embedded in the script, run on its own."""

    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix='odys-release-builder-')
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.cache = os.path.join(self.tmp, 'gomod')
        self.gosum = os.path.join(self.tmp, 'go.sum')
        with open(self.gosum, 'w') as f:
            f.write(make_cache(self.cache))
        self.tree = os.path.join(self.cache, ESC + '@' + VER)
        self.v = os.path.join(self.cache, 'cache', 'download', ESC, '@v')

    def verify(self):
        r = subprocess.run([sys.executable, '-I', '-B', '-', self.cache, self.gosum], input=embedded_verifier(),
                           capture_output=True, text=True, timeout=60)
        return r.returncode, r.stdout + r.stderr

    def refused(self, why):
        rc, out = self.verify()
        self.assertEqual(rc, 4, out)
        self.assertIn('MODCACHE_REFUSED', out)
        self.assertIn(why, out)
        self.assertNotIn('MODCACHE_CONTENT_OK', out)

    def test_the_hash_is_the_one_the_go_toolchain_writes(self):
        # A go.mod whose bytes are public and fixed, against the line `go mod tidy` wrote into this repository's go.sum.
        want = dict((ln.split()[0] + ' ' + ln.split()[1], ln.split()[2]) for ln in rd(os.path.join(REPO, 'arena/go.sum')).splitlines())
        self.assertEqual(h1([('go.mod', b'module github.com/felixge/httpsnoop\n\ngo 1.13\n')]),
                         want['github.com/felixge/httpsnoop v1.0.4/go.mod'])

    def test_a_cache_that_matches_go_sum_passes_and_says_what_it_did_not_verify(self):
        rc, out = self.verify()
        self.assertEqual(rc, 0, out)
        self.assertRegex(out, r'MODCACHE_CONTENT_OK go.sum=%s zips=1 trees=1 gomods=1 unextracted_zips=0 metadata_files_not_compiled=3'
                         % hashlib.sha256(rd(self.gosum, 'rb')).hexdigest())

    def test_download_metadata_may_differ(self):
        with open(os.path.join(self.v, 'list'), 'w') as f:
            f.write('v1.0.0\nv1.1.0\n')
        with open(os.path.join(self.v, VER + '.info'), 'w') as f:
            f.write('{"Version":"v1.0.0","Origin":{"VCS":"git"}}')
        os.makedirs(os.path.join(self.cache, 'cache/download/sumdb/sum.golang.org/tile/8/0'))
        with open(os.path.join(self.cache, 'cache/download/sumdb/sum.golang.org/tile/8/0/001'), 'wb') as f:
            f.write(b'\0' * 32)
        self.assertEqual(self.verify()[0], 0)

    def test_a_changed_file_in_an_extracted_tree_is_refused(self):
        with open(os.path.join(self.tree, 'm.go'), 'ab') as f:
            f.write(b'// changed\n')
        self.refused('is not the content go.sum lists')

    def test_an_added_and_a_removed_file_in_an_extracted_tree_are_refused(self):
        with open(os.path.join(self.tree, 'extra.go'), 'w') as f:
            f.write('package m\n')
        self.refused('is not the content go.sum lists')
        os.unlink(os.path.join(self.tree, 'extra.go'))
        self.assertEqual(self.verify()[0], 0)
        os.unlink(os.path.join(self.tree, 'sub/n.go'))
        self.refused('is not the content go.sum lists')

    def test_a_zip_tree_and_ziphash_changed_together_are_refused_by_go_sum(self):
        shutil.rmtree(self.cache)
        make_cache(self.cache, dict(FILES, **{'m.go': b'package m\n\nconst A = 2\n'}))   # consistent with itself, not with go.sum
        self.refused('zip is not the one go.sum lists')

    def test_a_rewritten_ziphash_is_refused(self):
        with open(os.path.join(self.v, VER + '.ziphash'), 'w') as f:
            f.write('h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=')
        self.refused('ziphash file does not match')
        os.unlink(os.path.join(self.v, VER + '.ziphash'))
        self.refused('ziphash file does not match')

    def test_a_changed_go_mod_is_refused(self):
        with open(os.path.join(self.v, VER + '.mod'), 'ab') as f:
            f.write(b'require example.test/other v1.0.0\n')
        self.refused('go.mod is not the one go.sum lists')

    def test_a_module_go_sum_does_not_list_is_refused(self):
        with open(self.gosum, 'w') as f:
            f.write('example.test/other v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n')
        self.refused('zip is not the one go.sum lists')

    def test_an_extracted_tree_without_its_zip_is_refused(self):
        shutil.copytree(self.tree, os.path.join(self.cache, 'example.test', 'unlisted@v9.9.9'))
        self.refused('has no verified zip')

    def test_unknown_files_are_refused_wherever_they_are(self):
        for rel in ('stray.txt', 'cache/stray', 'cache/download/stray', 'cache/download/example.test/stray',
                    'cache/download/%s/@v/v1.0.0.partial' % ESC, 'example.test/stray.go', 'cache/download/%s/@v/v2.ziphash' % ESC):
            p = os.path.join(self.cache, rel)
            with open(p, 'w') as f:
                f.write('x')
            rc, out = self.verify()
            self.assertEqual(rc, 4, (rel, out))
            os.unlink(p)
        self.assertEqual(self.verify()[0], 0)

    def test_links_are_refused(self):
        for rel in ('linked', ESC + '@' + VER + '/linked.go', 'cache/download/linked'):
            p = os.path.join(self.cache, rel)
            os.symlink(os.path.join(self.tree, 'm.go'), p)
            rc, out = self.verify()
            self.assertEqual(rc, 4, (rel, out))
            os.unlink(p)
        real = self.cache + '-real'
        os.rename(self.cache, real)
        os.symlink(real, self.cache)
        self.refused('link')

    def test_an_empty_cache_and_an_unextracted_cache_are_refused(self):
        shutil.rmtree(self.cache)
        os.makedirs(os.path.join(self.cache, 'cache', 'download'))
        self.refused('no module in the cache')
        shutil.rmtree(self.cache)
        make_cache(self.cache, extract=False)
        self.refused('no module in the cache')

    def test_a_corrupt_zip_and_a_bad_go_sum_are_refused(self):
        with open(os.path.join(self.v, VER + '.zip'), 'wb') as f:
            f.write(b'not a zip')
        self.refused('zip is not the one go.sum lists')
        with open(self.gosum, 'a') as f:
            f.write('%s %s h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\n' % (MOD, VER))    # a second, different sum
        self.refused('go.sum line')


FAKE_DOCKER = r'''#!/usr/bin/env bash
# Stand-in for the container runtime in the release-builder tests: records each call and prints what the step expects.
# It compiles nothing.
printf '%s\n' "$*" >> "$FAKE_LOG"
cmd="${!#}"
case "$cmd" in
  *'go mod download'*)
    dst=$(printf '%s\n' "$@" | sed -n 's|^\(.*\):/gomod:rw$|\1|p')
    [ -z "${FAKE_FETCH_FROM:-}" ] || cp -r "$FAKE_FETCH_FROM"/. "$dst"/
    echo MODFETCH_OK ;;
  *'go mod verify'*)
    echo 'go version go1.22.12 linux/amd64'
    case "${FAKE_VERIFY:-ok}" in ok) echo 'all modules verified' ;; silent) : ;; *) echo 'example.test/m v1.0.0: dir has been modified'; exit 1 ;; esac ;;
  *'go build ./...'*) echo BUILD_VET_OK ;;
  *'go test '*) exec python3 -I -B "$FAKE_GO" "$FAKE_WORLD" "$cmd" ;;
  *'-trimpath'*)
    for b in $FAKE_BINS; do
      x=$b; case "$cmd" in *' b') [ "${FAKE_REPRO:-yes}" = yes ] || x=$b-differs ;; esac
      printf '%s  %s\n' "$(printf '%s' "$x" | sha256sum | cut -c1-64)" "$b"
    done ;;
  *) echo "unexpected command: $cmd"; exit 99 ;;
esac
'''

FAKE_GO = r'''import json, os, re, sys
# Stand-in for `go test -json` in the release-builder tests. The "world" file maps a package to its tests and what each
# does when it runs: pass | fail | skip | norun (listed, but the run says nothing about it). It runs no Go test.
world, cmd = json.load(open(sys.argv[1])), sys.argv[2]
ev = lambda **k: print(json.dumps(k))
if os.environ.get('FAKE_GO_SILENT') == ('list' if ' -list ' in cmd else 'run'):
    sys.exit(0)
if ' -list ' in cmd:
    for pkg, tests in world.items():
        for t in tests:
            ev(Action='output', Package=pkg, Output=t + '\n')
        ev(Action='output', Package=pkg, Output='ok  \t%s\t0.01s\n' % pkg)
    sys.exit(int(os.environ.get('FAKE_LIST_RC', '0')))
m = re.search(r" -skip '([^']*)' ", cmd)
skip = re.compile(m.group(1)) if m and not os.environ.get('FAKE_GO_IGNORES_SKIP') else None
rc = 0
for pkg, tests in world.items():
    bad = False
    for t, what in tests.items():
        if what == 'norun' or (skip and skip.search(t)):
            continue
        ev(Action='run', Package=pkg, Test=t)
        ev(Action='output', Package=pkg, Test=t, Output='    x_test.go:1: output of %s\n' % t)
        if what == 'skip-sub':
            ev(Action='skip', Package=pkg, Test=t + '/case')
            what = 'pass'
        ev(Action=what, Package=pkg, Test=t)
        bad |= what == 'fail'
    ev(Action='fail' if bad else 'pass', Package=pkg)
    rc |= bad
if os.environ.get('FAKE_GO_EXTRA'):
    pkg, t = os.environ['FAKE_GO_EXTRA'].split(':')
    ev(Action='run', Package=pkg, Test=t)
    ev(Action='pass', Package=pkg, Test=t)
sys.exit(int(os.environ.get('FAKE_TEST_RC', rc)))
'''

PKG = 'example.test/arena/'
WORLD = {PKG + 'cmd/gate': {'TestGoldenPrivate': 'fail', 'TestPublic': 'pass'},
         PKG + 'internal/w': {'TestSealed': 'fail', 'TestOther': 'pass', 'TestNeedsRoot': 'skip'},
         PKG + 'internal/x': {'TestX': 'pass', 'ExampleX': 'pass'}}
DECLARED = {'cmd/gate:TestGoldenPrivate': 'the golden pins a private identity', 'internal/w:TestSealed': 'reads sealed lab evidence'}


def fixture_manifest(tests=DECLARED, **item):
    arena = dict({'id': 'arena-go', 'timeout_s': 3600, 'commands': [{'go_test': ['-timeout', '30m', './...'], 'cwd': 'arena'}],
                  'declared_skips': {'count': 1, 'why': 'one test needs root'}}, **item)
    return {'schema': 'fixture', 'budget_s': 300, 'items': [{'id': 'imports', 'timeout_s': 10, 'commands': [{'run': ['true']}]}],
            'profiles': {'export': {'add': [arena], 'unavailable': {'arena-go': {'tests': tests}} if tests is not None else {}}}}


PIN = 'tools/day9/release/GO-TEST-SELECTION'


def sha(b):
    return hashlib.sha256(b if isinstance(b, bytes) else b.encode()).hexdigest()


def pin_text(tests=DECLARED, skips=1, helper=None, helper_import=None):
    """A fixture's GO-TEST-SELECTION: the frozen pin of the selection helper, of the module it imports (the fixture's own
    fast_check.py) and of what the release may leave out."""
    helper = helper or sha(rd(os.path.join(REPO, 'tools/check/go_selection.py'), 'rb'))
    helper_import = helper_import or sha(runner_with_stub_main())
    return ('# fixture pin\nhelper tools/check/go_selection.py %s\nhelper tools/check/fast_check.py %s\nitem export arena-go\n'
            'go_test -timeout 30m ./...\ncwd arena\ndeclared_skips %d\n%s'
            % (helper, helper_import, skips, ''.join('unavailable %s\n' % t for t in sorted(tests or {}))))


def runner_with_stub_main():
    # The fixture's tools/check/fast_check.py: the real module (go_selection.py imports its functions), with the stub
    # below in place of its main, so that the py step of these runs starts no real check.
    real = rd(os.path.join(REPO, 'tools/check/fast_check.py'))
    tail = "if __name__ == '__main__':\n    sys.exit(main())\n"
    assert real.endswith(tail)
    return real[:-len(tail)] + "if __name__ == '__main__':\n" + ''.join('    %s\n' % l for l in STUB_CHECK.splitlines())


STUB_CHECK = r'''import os, sys
print('STUB_CHECK ' + ' '.join(sys.argv[1:]))
out = sys.argv[sys.argv.index('--out') + 1]
os.makedirs(out)
open(os.path.join(out, 'ran'), 'w').close()
sys.exit(int(os.environ.get('STUB_CHECK_RC', '0')))
'''


class Fixture(unittest.TestCase):
    """A fixture repository and the stand-in runtime for portable-check.sh (no build and no Go test is performed)."""

    def setUp(self):
        self.tmp = os.path.realpath(tempfile.mkdtemp(prefix='odys-release-builder-'))
        self.addCleanup(lambda: subprocess.run(['chmod', '-R', 'u+w', self.tmp]) and None or shutil.rmtree(self.tmp, True))
        self.gomod = os.path.join(self.tmp, 'gomod')
        self.src = os.path.join(self.tmp, 'src')
        gosum = make_cache(self.gomod)
        for rel, body in (('arena/go.sum', gosum), ('arena/go.mod', 'module example.test/arena\n\ngo 1.22\n'),
                          ('tools/check/fast_check.py', runner_with_stub_main()),
                          ('tools/check/go_selection.py', rd(os.path.join(REPO, 'tools/check/go_selection.py'))),
                          ('tools/check/manifest.json', json.dumps(fixture_manifest())), (PIN, pin_text())):
            self.put(rel, body)
        os.makedirs(os.path.join(self.src, 'tools/day9/release'), exist_ok=True)
        for n in ('modcache.sh', 'MODCACHE-MANIFEST.sha256'):
            shutil.copy(os.path.join(REPO, 'tools/day9/release', n), os.path.join(self.src, 'tools/day9/release', n))
        self.git('init', '-q')
        self.commit()
        self.docker = os.path.join(self.tmp, 'fake-docker')
        with open(self.docker, 'w') as f:
            f.write(FAKE_DOCKER)
        os.chmod(self.docker, 0o755)
        self.fake_go = os.path.join(self.tmp, 'fake-go.py')
        with open(self.fake_go, 'w') as f:
            f.write(FAKE_GO)
        self.world = os.path.join(self.tmp, 'world.json')
        self.set_world(WORLD)
        self.log = os.path.join(self.tmp, 'docker.log')
        self.n = 0

    def put(self, rel, body):
        p = os.path.join(self.src, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, 'w') as f:
            f.write(body)

    def set_world(self, world):
        with open(self.world, 'w') as f:
            json.dump(world, f)

    def git(self, *args):
        return subprocess.run(['git', '-C', self.src, '-c', 'user.name=test', '-c', 'user.email=test@example.invalid',
                               '-c', 'commit.gpgsign=false', *args], check=True, capture_output=True, text=True).stdout.strip()

    def commit(self):
        self.git('add', '-A')
        self.git('commit', '-q', '-m', 'fixture')
        self.rev, self.tree = self.git('rev-parse', 'HEAD'), self.git('rev-parse', 'HEAD^{tree}')

    def run_check(self, gomod=None, **env):
        self.n += 1
        work = os.path.join(self.tmp, 'work%d' % self.n)
        if os.path.exists(self.log):
            os.unlink(self.log)
        # the caller's own PC_* settings are not this run's: these tests also run inside the py step of a real check
        e = dict({k: v for k, v in os.environ.items() if not k.startswith(('PC_', 'FAKE_', 'STUB_'))}, PC_DOCKER=self.docker, FAKE_LOG=self.log, FAKE_BINS='arena-gate arena-ctl', PC_BINS='arena-gate arena-ctl',
                 FAKE_GO=self.fake_go, FAKE_WORLD=self.world)
        e.update(env)
        r = subprocess.run(['bash', SCRIPT, self.src, self.rev, self.tree, gomod or self.gomod, work],
                           capture_output=True, text=True, env=e, timeout=120)
        summary = rd(os.path.join(work, 'SUMMARY.txt')) if os.path.exists(os.path.join(work, 'SUMMARY.txt')) else ''
        calls = rd(self.log).splitlines() if os.path.exists(self.log) else []
        return r, summary, calls, work

    def steps(self, summary):
        return dict(re.findall(r' STEP (\S+) rc=(\d+)$', summary, re.M))



class WholeScript(Fixture):
    """portable-check.sh from end to end on a fixture repository, with the stand-in runtime (no build is performed)."""

    def test_every_step_passes_and_the_summary_is_what_the_candidate_reads(self):
        r, summary, calls, work = self.run_check()
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr + summary)
        self.assertEqual(self.steps(summary), dict.fromkeys(rp.REQUIRED_STEPS, '0'))
        self.assertRegex(summary, r' MODCACHE_CONTENT_OK go\.sum=%s zips=1 trees=1 gomods=1 .* MODCACHE_VERIFIED mode=go\.sum manifest=none '
                                  r'go_mod_verify=passed ' % sha(rd(os.path.join(self.src, 'arena/go.sum'), 'rb')))
        self.assertRegex(summary, r'(?m) MODULE_FETCH ran=no$', 'no fetch: the record says so')
        self.assertRegex(summary, r'(?m) PORTABLE_CHECK_SCRIPT sha256=%s$' % sha(rd(SCRIPT, 'rb')), 'the script that ran is named by its bytes')
        got = rp._summary(work)
        self.assertEqual((got['revision'], got['tree'], sorted(got['binaries'])), (self.rev, self.tree, ['arena-ctl', 'arena-gate']))
        ev = rp._evidence(got)
        self.assertEqual((ev['script_sha256'], ev['module_fetch'], ev['modules']['mode'], ev['modules']['modcache_manifest_sha256'],
                          ev['modules']['go_mod_verify']), (sha(rd(SCRIPT, 'rb')), None, 'go.sum', None, 'passed'))
        self.assertEqual(len(calls), 6, 'go mod verify, build+vet, test listing, test, release a, release b')
        self.assertTrue(all(' --network none ' in c and 'GOPROXY=off' in c and '/gomod:ro' in c for c in calls), calls)
        self.assertIn('go mod verify', calls[0])
        self.assertIn('STUB_CHECK --profile export --only imports,pins,factory-contracts --out %s/py-check' % work,
                      rd(os.path.join(work, 'py.log')))
        self.assertTrue(os.path.exists(os.path.join(work, 'py-check', 'ran')), 'the check writes outside the clone')

    def test_a_tampered_cache_stops_the_check_before_any_build(self):
        with open(os.path.join(self.gomod, ESC + '@' + VER, 'm.go'), 'a') as f:
            f.write('// changed\n')
        r, summary, calls, work = self.run_check()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('PORTABLE_CHECK=FAIL (modcache)', summary)
        self.assertNotIn('PORTABLE_CHECK=PASS', summary)
        self.assertEqual(calls, [], 'nothing was run in a container')
        with self.assertRaises(rp.ProofRefused):
            rp._summary(work)

    def test_a_cache_identical_to_the_committed_manifest_is_verified_in_manifest_mode(self):
        # the cache file list as modcache.sh writes it: `find . -type f | LC_ALL=C sort | sha256sum` lines
        names = sorted(('./' + os.path.relpath(os.path.join(d, n), self.gomod) for d, _, fs in os.walk(self.gomod) for n in fs),
                       key=lambda p: p.encode())
        manifest = ''.join('%s  %s\n' % (sha(rd(os.path.join(self.gomod, p[2:]), 'rb')), p) for p in names)
        self.put('tools/day9/release/MODCACHE-MANIFEST.sha256', manifest)
        self.commit()
        r, summary, calls, work = self.run_check()
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr + summary)
        self.assertRegex(summary, r' MODCACHE_CONTENT_OK go\.sum=[0-9a-f]{64} .* MODCACHE_VERIFIED mode=manifest manifest=%s '
                                  r'go_mod_verify=not-run ' % sha(manifest))
        self.assertFalse(any('go mod verify' in c for c in calls), 'the committed manifest is the proof: go mod verify does not run')
        ev = rp._evidence(rp._summary(work))
        self.assertEqual((ev['modules']['mode'], ev['modules']['modcache_manifest_sha256'], ev['modules']['go_mod_verify']),
                         ('manifest', sha(manifest), 'not-run'))

    def test_go_mod_verify_must_pass_and_must_say_so(self):
        for mode in ('fail', 'silent'):
            r, summary, calls, work = self.run_check(FAKE_VERIFY=mode)
            self.assertNotEqual(r.returncode, 0, mode)
            self.assertIn('PORTABLE_CHECK=FAIL (modcache)', summary)
            self.assertEqual(len(calls), 1, 'no build after a failed verification')
            self.assertIn('MODCACHE_GO_MOD_VERIFY_FAILED', rd(os.path.join(work, 'modcache.log')))

    def test_a_missing_cache_or_go_sum_fails_closed(self):
        r, summary, calls, _ = self.run_check(gomod=os.path.join(self.tmp, 'absent'))
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('PORTABLE_CHECK=FAIL (modcache)', summary)
        os.unlink(os.path.join(self.src, 'arena/go.sum'))
        self.commit()
        r, summary, calls, _ = self.run_check()
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(calls, [])

    def test_a_failed_python_check_fails_the_release(self):
        r, summary, calls, work = self.run_check(STUB_CHECK_RC='1')
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(self.steps(summary)['py'], '1')
        self.assertRegex(summary, r' PORTABLE_CHECK=FAIL$')
        with self.assertRaises(rp.ProofRefused):
            rp._summary(work)
        r, summary, _, _ = self.run_check(STUB_CHECK_RC='3')
        self.assertNotEqual(r.returncode, 0, 'passed but over its time budget is not a pass')

    def test_a_tree_without_the_check_runner_fails_the_python_step(self):
        os.unlink(os.path.join(self.src, 'tools/check/fast_check.py'))
        self.commit()
        r, summary, _, _ = self.run_check()
        self.assertNotEqual(r.returncode, 0)
        self.assertNotEqual(self.steps(summary)['py'], '0')

    def test_builds_that_differ_and_failing_go_tests_fail_as_before(self):
        r, summary, _, _ = self.run_check(FAKE_REPRO='no')
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('REPRODUCIBLE=NO', summary)
        r, summary, _, _ = self.run_check(FAKE_TEST_RC='1')
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(self.steps(summary)['go-test'], '1')

    def test_another_tree_or_revision_is_refused(self):
        self.tree = '0' * 40
        r, summary, calls, _ = self.run_check()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('PORTABLE_CHECK=FAIL (clone)', summary)
        self.assertEqual(calls, [])

    def test_the_fetch_is_the_only_step_with_network_and_what_it_fetched_is_verified(self):
        filled = self.gomod
        r, summary, calls, work = self.run_check(gomod=os.path.join(self.tmp, 'new-cache'), PC_MODFETCH='1', FAKE_FETCH_FROM=filled)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr + summary)
        self.assertEqual(self.steps(summary)['modfetch'], '0')
        fetch = [c for c in calls if 'go mod download' in c]
        self.assertEqual(len(fetch), 1)
        self.assertEqual(calls.index(fetch[0]), 0)
        for want in ('GOFLAGS=-mod=readonly', 'GOPROXY=https://proxy.golang.org', 'GOSUMDB=sum.golang.org', ':/src:ro', 'GOTOOLCHAIN=local'):
            self.assertIn(want, fetch[0])
        self.assertNotIn('--network none', fetch[0])
        self.assertTrue(all(' --network none ' in c and 'GOPROXY=off' in c for c in calls[1:]), calls)
        self.assertIn(rp.re.search(r'image=(\S+)', summary).group(1), fetch[0], 'the same pinned image')
        self.assertRegex(summary, r'(?m) MODULE_FETCH ran=yes goproxy=https://proxy\.golang\.org gosumdb=sum\.golang\.org$')
        self.assertEqual(rp._evidence(rp._summary(work))['module_fetch'], {'goproxy': 'https://proxy.golang.org', 'gosumdb': 'sum.golang.org'},
                         'the fetch and the network it used are on the record')
        # what the fetch left is not trusted: an empty or a wrong download is refused by the same verification
        r, summary, calls, _ = self.run_check(gomod=os.path.join(self.tmp, 'empty-cache'), PC_MODFETCH='1')
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('PORTABLE_CHECK=FAIL (modcache)', summary)
        self.assertEqual(len(calls), 1)

    def test_the_fetch_never_writes_into_an_existing_cache(self):
        r, summary, calls, work = self.run_check(PC_MODFETCH='1')
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('REFUSED', r.stdout)
        self.assertEqual((summary, calls), ('', []))
        self.assertFalse(os.path.exists(work))

    def test_relative_paths_are_refused(self):
        r = subprocess.run(['bash', SCRIPT, self.src, self.rev, self.tree, 'gomod', 'work'], capture_output=True, text=True,
                           cwd=self.tmp, timeout=30)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('absolute', r.stdout)
        self.assertFalse(os.path.exists(os.path.join(self.tmp, 'work')))


class GoTestSelection(Fixture):
    """The go-test step of portable-check.sh: which tests it leaves out, and that it cannot pass without running the rest.
    The Go tests are the stand-in's (a described set of packages and tests); the selection code and the script are real."""

    def go_calls(self, calls):
        return [c for c in calls if 'go test ' in c]

    def assert_go_test_failed(self, r, summary, work, said, ran_tests=None):
        self.assertNotEqual(r.returncode, 0)
        self.assertNotEqual(self.steps(summary)['go-test'], '0')
        self.assertRegex(summary, r' PORTABLE_CHECK=FAIL$')
        self.assertIn(said, rd(os.path.join(work, 'go-test.log')))
        with self.assertRaises(rp.ProofRefused):
            rp._summary(work)

    def remanifest(self, man, pin=None):
        self.put('tools/check/manifest.json', man if isinstance(man, str) else json.dumps(man))
        if pin is not None:
            self.put(PIN, pin)
        self.commit()

    def test_the_declared_tests_are_left_out_by_name_and_every_other_test_runs(self):
        r, summary, calls, work = self.run_check()
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr + summary)
        listing, run = self.go_calls(calls)
        self.assertIn("go test -count=1 -json -list '.*' ./...", listing)
        self.assertIn("go test -count=1 -json -timeout 30m -skip '^(TestGoldenPrivate|TestSealed)$' ./...", run)
        sel = json.loads(rd(os.path.join(work, 'go-test-selection/selection.json')))
        self.assertEqual([u['declared'] for u in sel['unavailable']], sorted(DECLARED))
        every = {(pkg, t) for pkg, tests in WORLD.items() for t in tests}
        gone = {(PKG + 'cmd/gate', 'TestGoldenPrivate'), (PKG + 'internal/w', 'TestSealed')}
        self.assertEqual({tuple(x) for x in sel['eligible']}, every - gone, 'every test that is not declared stays eligible')
        self.assertRegex(summary, r' GO_TEST_SELECTION listed=7 unavailable=2 eligible=5 profile=export item=arena-go manifest_sha256=[0-9a-f]{64} '
                                  r'GO_TEST_RAN eligible=5 passed=4 failed=0 self_skipped=1 skipped_with_subtests=1 declared_skips=1 unavailable_not_run=2 ')
        log = rd(os.path.join(work, 'go-test.log'))
        for d, why in DECLARED.items():
            self.assertIn('GO_TEST_UNAVAILABLE %s -- %s' % (d, why), log, 'each test left out is named with its reason')
        self.assertEqual(sel['manifest_sha256'], hashlib.sha256(rd(os.path.join(self.src, 'tools/check/manifest.json'), 'rb')).hexdigest())
        # the record names the actual files of this run (kept in the work dir) and the pinned helper and pin, by their bytes
        files = {k: sha(rd(os.path.join(work, rel), 'rb')) for k, rel in (
            ('pin', 'clone/' + PIN), ('helper', 'clone/tools/check/go_selection.py'), ('helper_import', 'clone/tools/check/fast_check.py'),
            ('selection', 'go-test-selection/selection.json'),
            ('listing', 'go-test-selection/listing.json'), ('skip_pattern', 'go-test-selection/skip-pattern'), ('events', 'go-test.json'))}
        self.assertRegex(summary, r' GO_TEST_RAN [^\n]* GO_TEST_EVIDENCE pin_sha256={pin} helper_sha256={helper} helper_import_sha256={helper_import} '
                                  r'selection_sha256={selection} '
                                  r'listing_sha256={listing} skip_pattern_sha256={skip_pattern} events_sha256={events} \n'.format(**files))
        ev = rp._evidence(rp._summary(work))
        self.assertEqual({k: ev['go_tests'][k + '_sha256'] for k in files}, files)
        self.assertEqual(ev['go_tests']['ran'], {'eligible': 5, 'passed': 4, 'failed': 0, 'self_skipped': 1, 'skipped_with_subtests': 1,
                                                 'declared_skips': 1, 'unavailable_not_run': 2, 'packages_ok': 3})

    def test_with_nothing_declared_no_test_is_left_out(self):
        self.set_world({PKG + 'internal/x': {'TestX': 'pass', 'TestNeedsRoot': 'skip'}})
        self.remanifest(fixture_manifest(tests=None), pin=pin_text(tests={}))
        r, summary, calls, work = self.run_check()
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr + summary)
        self.assertNotIn('-skip', self.go_calls(calls)[1])
        self.assertIn('GO_TEST_SELECTION listed=2 unavailable=0 eligible=2', summary)

    def test_a_failing_test_that_is_not_declared_fails_the_release(self):
        world = json.loads(json.dumps(WORLD))
        world[PKG + 'internal/x']['TestX'] = 'fail'
        self.set_world(world)
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED 1 test(s) failed: %sinternal/x:TestX' % PKG)
        self.assertIn('output of TestX', rd(os.path.join(work, 'go-test.log')), 'what the failed test printed is in the step log')
        self.assertEqual(self.steps(summary)['go-test'], '1')
        # a failure the events do not show still fails: the exit status of go test is checked on its own
        self.set_world(WORLD)
        r, summary, calls, work = self.run_check(FAKE_TEST_RC='1')
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED go test exited 1')
        # and a declared test is not a licence for its package: the undeclared test beside it still fails the release
        world = json.loads(json.dumps(WORLD))
        world[PKG + 'cmd/gate']['TestPublic'] = 'fail'
        self.set_world(world)
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, 'cmd/gate:TestPublic')

    def test_a_declaration_that_matches_no_test_is_refused_before_any_test_runs(self):
        self.remanifest(fixture_manifest(tests=dict(DECLARED, **{'internal/x:TestGone': 'was removed'})))
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, 'match no Go test of the item (stale): internal/x:TestGone')
        self.assertEqual(len(self.go_calls(calls)), 1, 'only the listing ran')
        self.assertEqual(self.steps(summary)['go-test'], '6')
        # the right name in the wrong package is no match either
        self.remanifest(fixture_manifest(tests={'internal/x:TestSealed': 'x', 'cmd/gate:TestGoldenPrivate': 'x'}))
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, '(stale): internal/x:TestSealed')
        self.assertEqual(len(self.go_calls(calls)), 1)

    def test_a_name_that_would_also_remove_a_test_of_another_package_is_refused(self):
        world = json.loads(json.dumps(WORLD))
        world[PKG + 'internal/x']['TestSealed'] = 'pass'            # same name, not declared
        self.set_world(world)
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, 'would also remove the undeclared %sinternal/x:TestSealed' % PKG)
        self.assertEqual(len(self.go_calls(calls)), 1)

    def test_a_malformed_manifest_or_declaration_is_refused_before_any_test_runs(self):
        whole = fixture_manifest()
        whole['profiles']['export']['unavailable'] = {'arena-go': {'reason': 'none of it runs'}}
        by_command = fixture_manifest()
        by_command['profiles']['export']['unavailable'] = {'arena-go': {'commands': {'-timeout 30m ./...': 'x'}, 'tests': DECLARED}}
        excluded = fixture_manifest(tests=None)
        excluded['profiles']['export']['exclude'] = {'arena-go': 'switched off'}
        no_profile = fixture_manifest()
        no_profile['profiles'] = {'vm': {}}
        no_item = fixture_manifest(tests=None)
        no_item['profiles']['export']['add'] = []
        cases = [('{"items": [', 'not JSON'),
                 (fixture_manifest(tests={'cmd/gate:TestGoldenPrivate': ''}), 'needs its reason'),
                 (fixture_manifest(tests={'cmd/gate:TestGoldenPrivate': None}), 'needs its reason'),
                 (fixture_manifest(tests={'cmd/gate:Test.*': 'x'}), 'declares the test'),
                 (fixture_manifest(tests={'cmd/gate:TestA|TestPublic': 'x'}), 'declares the test'),
                 (fixture_manifest(tests={'../gate:TestGoldenPrivate': 'x'}), 'declares the test'),
                 (fixture_manifest(tests={'cmd/gate': 'x'}), 'declares the test'),
                 (fixture_manifest(tests={}), 'must be a non-empty object'),
                 (fixture_manifest(tests={'mod.Class.test_x': 'a unittest id'}), 'not Go tests'),
                 (fixture_manifest(tests=['cmd/gate:TestGoldenPrivate']), 'must be a non-empty object'),
                 (whole, 'UNAVAILABLE as a whole'), (by_command, 'declares every command of item arena-go UNAVAILABLE'), (excluded, 'excludes item arena-go'),
                 (no_profile, "no profile 'export'"), (no_item, 'has no item arena-go'),
                 (fixture_manifest(commands=[{'go_test': ['./internal/x'], 'cwd': 'arena'}]), 'does not run exactly'),
                 (fixture_manifest(commands=[{'go_test': ['-timeout', '30m', './...'], 'cwd': 'arena', 'run': 'TestX'}]), 'does not run exactly'),
                 (fixture_manifest(commands=[{'go_test': ['-timeout', '30m', './...'], 'cwd': 'apps'}]), 'does not run exactly')]
        for man, said in cases:
            self.remanifest(man)
            r, summary, calls, work = self.run_check()
            self.assert_go_test_failed(r, summary, work, said)
            self.assertEqual(self.steps(summary)['go-test'], '6', said)
            self.assertEqual(len(self.go_calls(calls)), 1, 'only the listing ran: ' + said)
            self.assertFalse(os.path.exists(os.path.join(work, 'go-test-selection/skip-pattern')), said)

    def test_a_tree_without_the_manifest_or_the_selection_code_fails_the_step(self):
        for rel in ('tools/check/manifest.json', 'tools/check/go_selection.py'):
            body = rd(os.path.join(self.src, rel))
            os.unlink(os.path.join(self.src, rel))
            self.commit()
            r, summary, calls, work = self.run_check()
            self.assertNotEqual(r.returncode, 0, rel)
            self.assertEqual(self.steps(summary)['go-test'], '6', rel)
            self.assertEqual(len(self.go_calls(calls)), 1, rel)
            self.put(rel, body)

    def test_a_weakened_manifest_cannot_pass_unless_the_frozen_pin_is_changed_too(self):
        failing = json.loads(json.dumps(WORLD))
        failing[PKG + 'internal/x']['TestX'] = 'fail'
        self.set_world(failing)
        hide = dict(DECLARED, **{'internal/x:TestX': 'a failure declared away in the ordinary manifest'})
        # 1. declaring a failing test unavailable in the ordinary manifest alone: refused before any test runs
        self.remanifest(fixture_manifest(tests=hide))
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED the selection differs from %s' % PIN)
        self.assertIn('GO_TEST_PIN_DIFF +unavailable internal/x:TestX', rd(os.path.join(work, 'go-test.log')))
        self.assertEqual(len(self.go_calls(calls)), 1, 'only the listing ran')
        self.assertEqual(self.steps(summary)['go-test'], '6')
        # 2. raising the skip count alone, so that a test skipping itself is no longer noticed
        skipping = json.loads(json.dumps(WORLD))
        skipping[PKG + 'internal/x']['TestX'] = 'skip'
        self.set_world(skipping)
        self.remanifest(fixture_manifest(declared_skips={'count': 2, 'why': 'raised'}))
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_PIN_DIFF +declared_skips 2')
        self.assertEqual(len(self.go_calls(calls)), 1)
        # 3. control: the same change made to the frozen pin as well (a visible frozen change) is what passes
        self.remanifest(fixture_manifest(declared_skips={'count': 2, 'why': 'raised'}), pin=pin_text(skips=2))
        r, summary, calls, work = self.run_check()
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr + summary)

    def test_a_changed_selection_helper_is_refused_before_it_runs(self):
        helper = rd(os.path.join(self.src, 'tools/check/go_selection.py'))
        failing = json.loads(json.dumps(WORLD))
        failing[PKG + 'internal/x']['TestX'] = 'fail'
        self.set_world(failing)
        # a helper whose `ran` accepts anything: today it would turn the failing run into a passing step
        lax = helper.replace('    return 1 if problems else 0\n', '    return 0\n')
        self.assertNotEqual(lax, helper)
        for body, what in ((lax, 'accepts failures'), (helper + '\n# an edit\n', 'any edit')):
            self.put('tools/check/go_selection.py', body)
            self.commit()
            r, summary, calls, work = self.run_check()
            self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED tools/check/go_selection.py (sha256 %s) is not the helper %s pins'
                                       % (sha(body), PIN))
            self.assertEqual(len(self.go_calls(calls)), 1, what)
            self.assertFalse(os.path.exists(os.path.join(work, 'go-test-selection/selection.json')), 'the changed helper never ran: ' + what)
        # a helper that matches the pin, but a pin that names no helper, only one of the two files, a third file, or is
        # absent: refused the same way
        self.put('tools/check/go_selection.py', helper)
        third = 'helper tools/check/manifest.json %s\n' % sha(rd(os.path.join(self.src, 'tools/check/manifest.json'), 'rb'))
        for pin in ('none', 'one', 'third', None):
            if pin is None:
                os.unlink(os.path.join(self.src, PIN))
            else:
                self.put(PIN, {'none': pin_text().replace('helper ', 'helpers '), 'third': pin_text() + third,
                               'one': re.sub(r'(?m)^helper tools/check/fast_check\.py .*\n', '', pin_text())}[pin])
            self.commit()
            r, summary, calls, work = self.run_check()
            self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED %s is missing or does not name exactly the two helper files' % PIN)
            self.assertEqual(len(self.go_calls(calls)), 1, pin)

    def test_a_record_forged_through_a_manifest_reason_is_refused_by_the_candidate_reader(self):
        # A declaration's reason is free text and not part of the pin; one with a line break prints a forged record line.
        forged = 'x\nGO_TEST_SELECTION listed=999 unavailable=0 eligible=999 profile=export item=arena-go manifest_sha256=' + 'f' * 64
        self.remanifest(fixture_manifest(tests=dict(DECLARED, **{'cmd/gate:TestGoldenPrivate': forged})))
        r, summary, calls, work = self.run_check()
        self.assertEqual(r.returncode, 0, 'the selection is the pinned one; only the record is corrupted: ' + r.stdout + summary)
        self.assertEqual(len(re.findall(r'(?<!\S)GO_TEST_SELECTION ', summary)), 2)
        with self.assertRaises(rp.ProofRefused) as e:
            rp._evidence(rp._summary(work))
        self.assertIn('expected exactly one GO_TEST_SELECTION record', str(e.exception), 'two records: neither is taken')

    def test_a_tampered_dependency_of_the_helper_cannot_hide_a_test(self):
        # go_selection.py imports fast_check.py when it loads, so fast_check's code runs inside `select` and `ran`: it is
        # pinned beside the helper. Two changed copies, each of which would otherwise pass a release that must fail:
        #   hide: drops a failing test from the listing and adds its name to the skip pattern (hides it from `ran`);
        #   lax:  makes `ran` exit 0 whatever it found (here: one test skips itself that the manifest does not declare).
        fc = rd(os.path.join(self.src, 'tools/check/fast_check.py'))
        hide = fc + ('\n_listing, _selection = go_listing, go_selection\n'
                     'go_listing = lambda text: {t for t in _listing(text) if t[1] != "TestX"}\n'
                     'def go_selection(decl, listed):\n    skip, mine, coll = _selection(decl, listed)\n    return skip + ["TestX"], mine, coll\n')
        lax = fc + ('\nif "ran" in sys.argv[1:2]:\n    _exit = sys.exit\n'
                    '    sys.exit = lambda code=0: _exit(0)\n')
        failing, skipping = json.loads(json.dumps(WORLD)), json.loads(json.dumps(WORLD))
        failing[PKG + 'internal/x']['TestX'] = 'fail'
        skipping[PKG + 'internal/x']['TestX'] = 'skip'
        for evil, world, without_pin in ((hide, failing, 'GO_TEST_REFUSED the skip pattern does not name exactly the pinned tests'),
                                         (lax, skipping, None)):
            self.set_world(world)
            self.put('tools/check/fast_check.py', evil)
            self.commit()
            r, summary, calls, work = self.run_check()
            self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED tools/check/fast_check.py (sha256 %s) is not the helper %s pins'
                                       % (sha(evil), PIN))
            self.assertEqual(len(self.go_calls(calls)), 1, 'refused before the selection and before the run')
            self.assertFalse(os.path.exists(os.path.join(work, 'go-test-selection/selection.json')), 'the changed import never ran')
            if evil is hide:
                # with the pin re-made for this copy (itself a frozen change), the pinned selection still refuses the
                # hidden test. A lax `ran` with a re-made pin would pass: the frozen pin is where trust in this code starts.
                self.put(PIN, pin_text(helper_import=sha(evil)))
                self.commit()
                r, summary, calls, work = self.run_check()
                self.assert_go_test_failed(r, summary, work, without_pin)
                self.assertEqual(len(self.go_calls(calls)), 1, 'refused before the run')
            self.put('tools/check/fast_check.py', fc)
            self.put(PIN, pin_text())
            self.commit()

    def test_the_step_cannot_pass_without_running_every_eligible_test(self):
        def world(**change):
            w = json.loads(json.dumps(WORLD))
            for k, v in change.items():
                pkg, t = k.split('__')
                w[PKG + pkg.replace('_', '/')][t] = v
            return w
        # 1. a test that was listed and never reported: named, and the step fails although go test exited 0
        self.set_world(world(internal_x__TestX='norun'))
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED 1 eligible test(s) did not run to an end: %sinternal/x:TestX' % PKG)
        # 2. a run that printed nothing and exited 0
        self.set_world(WORLD)
        r, summary, calls, work = self.run_check(FAKE_GO_SILENT='run')
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED 5 eligible test(s) did not run to an end')
        self.assertIn('GO_TEST_RAN eligible=5 passed=0 ', summary)
        # 3. a listing that names no test, and a listing that failed: nothing is selected, nothing runs
        r, summary, calls, work = self.run_check(FAKE_GO_SILENT='list')
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED the listing names no test')
        self.assertEqual(len(self.go_calls(calls)), 1)
        r, summary, calls, work = self.run_check(FAKE_LIST_RC='1')
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED listing every test failed')
        self.assertEqual(len(self.go_calls(calls)), 1)
        # 4. everything declared: no test would be left
        self.set_world({PKG + 'cmd/gate': {'TestGoldenPrivate': 'fail'}, PKG + 'internal/w': {'TestSealed': 'fail'}})
        r, summary, calls, work = self.run_check()
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED the selection leaves no test to run')
        # 5. a declared test that ran after all (the pattern was not honoured) is refused, even when it passes
        self.set_world(world(cmd_gate__TestGoldenPrivate='pass', internal_w__TestSealed='pass'))
        r, summary, calls, work = self.run_check(FAKE_GO_IGNORES_SKIP='1')
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED declared UNAVAILABLE test(s) ran: ')
        # 6. a test that skips itself beyond the skips the manifest declares (whole test or subtest)
        for what in ('skip', 'skip-sub'):
            self.set_world(world(internal_x__TestX=what))
            r, summary, calls, work = self.run_check()
            self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED 2 test(s) were skipped; the manifest declares 1')
        # 7. a test that ran and was in no listing: the listing was not every test
        self.set_world(WORLD)
        r, summary, calls, work = self.run_check(FAKE_GO_EXTRA=PKG + 'internal/y:TestUnlisted')
        self.assert_go_test_failed(r, summary, work, 'GO_TEST_REFUSED test(s) outside the listing ran: %sinternal/y:TestUnlisted' % PKG)
        r, summary, calls, work = self.run_check()
        self.assertEqual(r.returncode, 0, 'control: the unchanged fixture passes')

    def test_no_test_name_and_no_switch_is_in_the_script(self):
        code = '\n'.join(l for l in script_text().splitlines() if not l.lstrip().startswith('#'))
        self.assertEqual(re.findall(r'\bTest[A-Z]\w*', code), [], 'the script holds no test name: the manifest does')
        self.assertEqual(code.count('-skip'), 1)
        self.assertNotRegex(code, r'PC_(SKIP|NO_?TEST|GO_?TEST|EXCLUDE)\w*', 'no environment switch selects or omits tests')
        self.assertNotRegex(code, r'\$\{?PC_[A-Z_]*\}?[^\n]*go test', 'no environment value reaches the go test command')
        body = code[code.index('do_gotest() {'):code.index('step go-test do_gotest')]
        for want in ('--manifest "$clone/tools/check/manifest.json" --profile export --item arena-go', 'sc=$clone/tools/check/go_selection.py',
                     '"$sc" ran --selection "$sel" --events "$work/go-test.json" --rc "$rc" || return 1', '[ "$rc" -eq 0 ]',
                     "go test -count=1 -json -list '.*' ./...", '[[ "$pat" =~ $ok ]]'):
            self.assertIn(want, body)
        self.assertNotIn('./...', body.replace("-list '.*' ./...", '').replace("}./...", '').replace("'--go-test=-timeout 30m ./...'", ''),
                         'the packages are every package, in the listing and in the run')
        tool = rd(os.path.join(REPO, 'tools/check/go_selection.py'))
        self.assertEqual(re.findall(r'\bTest[A-Z]\w*', tool), ['TestName'] * tool.count('TestName'), 'nor does the selection code')
        self.assertLess(body.index('is not the helper'), body.index('"$sc" select'), 'the helper is checked against the pin before it runs')
        self.assertLess(body.index('"$sc" select'), body.index('the selection differs from'), 'and what it selected, before any test runs')
        self.assertLess(body.index('the selection differs from'), body.index('gorun 3600'))


class PublicExclusions(unittest.TestCase):
    """The declarations of THIS repository (tools/check/manifest.json, profile export, item arena-go) against its arena
    source: read without Go. Whether the remaining tests pass is shown only by running them in the pinned image."""

    SIX = ('cmd/arena-gate:TestFactoryHandoffGeneratedInputs', 'cmd/arena-gate:TestF04EdgePolicyHandoffFactoryRunAdmitsAndRefuses',
           'cmd/arena-gate:TestDefaultV1WorldBundleAndMaterializedIdentity', 'cmd/factory-plan:TestEpisodeTrafficMatchesExecutorRecords',
           'cmd/factory-target:TestGoldenLRD4P14P000002', 'cmd/factory-target:TestF04BoundedLockWorldJudgedWithItsOverrides')

    @classmethod
    def setUpClass(cls):
        sys.path.insert(0, os.path.join(REPO, 'tools/check'))
        import go_selection
        cls.gs = go_selection
        cls.man = json.loads(rd(os.path.join(REPO, 'tools/check/manifest.json')))
        cls.item, cls.decl = go_selection.item_of(cls.man, 'export', 'arena-go')
        cls.tests = {}                                  # {(package directory, name)} of every top-level test in arena/
        for d, _, files in os.walk(os.path.join(REPO, 'arena')):
            for n in files:
                if n.endswith('_test.go'):
                    for t in re.findall(r'^func ((?:Test|Example|Fuzz)[A-Za-z0-9_]*)\(', rd(os.path.join(d, n)), re.M):
                        if t != 'TestMain':
                            cls.tests.setdefault((os.path.relpath(d, os.path.join(REPO, 'arena')), t), []).append(n)

    def test_the_builder_and_the_export_check_read_the_same_declarations(self):
        declared = self.man['profiles']['export']['unavailable']['arena-go']['tests']
        self.assertEqual({'%s:%s' % k: v for k, v in self.decl.items()}, declared)
        self.assertEqual(len(declared), 15)
        self.assertTrue(set(self.SIX) <= set(declared), 'the six tests of cmd/arena-gate, cmd/factory-plan and cmd/factory-target')
        self.assertTrue(all(isinstance(r, str) and len(r) > 40 and ('private' in r.lower()) for r in declared.values()), 'each with its reason')
        self.assertEqual(self.item['commands'], [{'go_test': ['-timeout', '30m', './...'], 'cwd': 'arena'}], 'the command the builder runs')

    def test_the_frozen_pin_is_this_manifest_selection_and_this_helper(self):
        # An ordinary change to the arena-go declarations fails here (and the release builder refuses it) until the frozen
        # tools/day9/release/GO-TEST-SELECTION says the same: what a release may leave out is a frozen change.
        pin = [l for l in rd(os.path.join(REPO, 'tools/day9/release/GO-TEST-SELECTION')).splitlines() if l.strip() and not l.startswith('#')]
        doc = {'profile': 'export', 'item': 'arena-go', 'go_test': self.item['commands'][0]['go_test'], 'cwd': self.item['commands'][0]['cwd'],
               'declared_skips': self.item['declared_skips']['count'], 'unavailable': [{'declared': '%s:%s' % d} for d in self.decl]}
        self.assertEqual(pin[0], 'helper tools/check/go_selection.py ' + sha(rd(os.path.join(REPO, 'tools/check/go_selection.py'), 'rb')))
        # the module the helper imports, pinned by its bytes: an edit to fast_check.py fails here (and the release builder
        # refuses it) until the pin is re-made, a frozen change
        self.assertEqual(pin[1], 'helper tools/check/fast_check.py ' + sha(rd(os.path.join(REPO, 'tools/check/fast_check.py'), 'rb')),
                         'tools/check/fast_check.py differs from the bytes tools/day9/release/GO-TEST-SELECTION pins')
        self.assertEqual(pin[2:], rp.go_test_selection_lines(doc))
        self.assertEqual(doc['declared_skips'], 90)
        frozen = rd(os.path.join(REPO, 'tools/integration/frozen-paths.txt'))
        self.assertRegex(frozen, r'(?m)^[0-9a-f]{40} tools/check/go_selection\.py$', 'the helper is a frozen path too')

    def test_each_declaration_names_exactly_one_test_of_the_source_and_removes_no_other(self):
        self.assertGreater(len(self.tests), 1000)
        for d in self.decl:
            self.assertEqual(len(self.tests.get(d, [])), 1, 'declared %s:%s' % d)
            same_name = [k for k in self.tests if k[1] == d[1]]
            self.assertEqual(same_name, [d], 'no other package has a test of this name')
        listed = {('github.com/psekashyap/odys/arena/' + pkg, t) for pkg, t in self.tests}
        skip, mine, collateral = self.gs.fc.go_selection(self.decl, listed)
        self.assertEqual((len(skip), mine, collateral), (15, set(self.decl), []))
        eligible = listed - {('github.com/psekashyap/odys/arena/' + p, t) for p, t in self.decl}
        self.assertEqual(len(eligible), len(listed) - 15, 'every other test of the source stays eligible')

    def test_the_selection_is_by_test_and_which_package_it_leaves_without_a_test(self):
        # Selection is by test name, never by package. One package has a single test, and that test is declared:
        # cmd/factory-plan then runs no test (it is still built and vetted). Every other package keeps tests that run.
        left = {pkg: [k for k in self.tests if k[0] == pkg and k not in self.decl] for pkg in {p for p, _ in self.decl}}
        self.assertEqual(sorted(p for p, rest in left.items() if not rest), ['cmd/factory-plan'])
        self.assertEqual([k for k in self.tests if k[0] == 'cmd/factory-plan'], [('cmd/factory-plan', 'TestEpisodeTrafficMatchesExecutorRecords')])
        self.assertEqual(len(left), 9)


class Static(unittest.TestCase):
    """What the script must still say: the guarantees that were there before are there, and it names nothing unpublished."""

    def setUp(self):
        self.sh = script_text()
        self.code = '\n'.join(l for l in self.sh.splitlines() if not l.lstrip().startswith('#'))

    def test_every_step_the_candidate_requires_is_run(self):
        ran = set(re.findall(r'^\s*(?:if .*; then )?step ([a-z-]+) ', self.code, re.M))
        self.assertEqual(ran - {'modfetch'}, set(rp.REQUIRED_STEPS))

    def test_the_build_and_comparison_are_unchanged(self):
        for want in ("GOIMG='golang@sha256:3d699e4d15d0f8f13c9195c0632a16702b8cbdece2955af1c23b37ae5d55a253'",
                     'CGO_ENABLED=0 go build -trimpath -buildvcs=true -o /out/$0/$b ./cmd/$b',
                     'grep -q "vcs.revision=\'"$rev"\'" /out/$0/$b.buildinfo', 'grep -q "vcs.modified=false" /out/$0/$b.buildinfo',
                     "step go-buildvet gorun 2400 'go version && go build ./... && go vet ./... && echo BUILD_VET_OK'",
                     'gorun 3600 "go test -count=1 -json -timeout 30m ${pat:+-skip \'$pat\' }./..."', 'step go-test do_gotest',
                     'step go-release-a gorun 1800 "bash -c \'$REL\' a"', 'step go-release-b gorun 1800 "bash -c \'$REL\' b"',
                     '-e GOFLAGS=-mod=readonly -e GOPROXY=off -e GOTOOLCHAIN=local', '--network none --read-only',
                     '-v "$clone":/src:ro -v "$gomod":/gomod:ro', '[ "$got" = "$want_tree" ]', 'step clean do_clean'):
            self.assertIn(want, self.code)
        self.assertEqual(self.code.count('--network none'), 1, 'one runner for every build, test and verification step')
        self.assertEqual(self.code.count('proxy.golang.org'), 1, 'only the optional fetch names a network')

    def test_nothing_the_export_does_not_hold_is_named(self):
        for gone in ('services/', 'unittest discover', 'test_dq3_portable', 'test_dq4_portable'):
            self.assertNotIn(gone, self.code)
        m = re.search(r'python3 -I -B (\S+) --profile (\S+) --only (\S+) --out', self.code)
        runner, profile, only = m.groups()
        self.assertTrue(os.path.isfile(os.path.join(REPO, runner)))
        man = json.loads(rd(os.path.join(REPO, 'tools/check/manifest.json')))
        self.assertIn(profile, man['profiles'])
        ids = {i['id'] for i in man['items']}
        self.assertEqual(only.split(','), ['imports', 'pins', 'factory-contracts'])
        self.assertTrue(set(only.split(',')) <= ids)
        excluded = set(man['profiles'][profile].get('exclude') or {})
        whole = {k for k, v in (man['profiles'][profile].get('unavailable') or {}).items() if isinstance(v, str)}
        self.assertFalse(set(only.split(',')) & (excluded | whole), 'none of the three is switched off in this profile')

    def test_the_script_is_executable(self):
        self.assertTrue(os.stat(SCRIPT).st_mode & stat.S_IXUSR)


if __name__ == '__main__':
    unittest.main()
