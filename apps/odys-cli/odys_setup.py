"""ODYS setup: prepare this checkout for the default experience and say which modes are ready (stdlib).

The default experience is DEMO: Mission Control over the labelled synthetic records that ship with the repository. It
needs no Factory store, no lab, no authorization record, no signing key, no research data and no network once the
dependencies are fetched. Setup prepares only what that needs:

  1. the Mission Control web dependencies: `npm ci` in apps/odys-mission-control/web (git-ignored node_modules);
  2. the Mission Control Go modules the servers build from: `go list -deps ./cmd/...` (the Go module cache), and the Go
     toolchain the Go tests of `odys check` run under (go_toolchain of tools/check/manifest.json, go1.24.0): fetched into
     the Go module cache, or with --offline only verified there. Not needed by DEMO, so its absence fails no step: the
     Go items of `odys check` are then NOT RUN;
  3. with --models, the pinned model runtime: a Python 3.12 venv from apps/odys-models/runtime-requirements.txt; with
     --models PATH also the model artifacts: every file apps/odys-models/model-artifacts.json lists is copied from PATH
     into the model root (~/.odys/models or $ODYS_MODEL_ROOT, outside every checkout) only when all of them hash to the
     committed values; any difference refuses the install and nothing is copied. PATH is a directory laid out like the
     research tree, or a local copy of the models release asset (checked like a download, below);
  4. with --models and no PATH, the release assets of the draft-or-public release data-v1 ($ODYS_RELEASE_URL, default
     https://github.com/psekashyap/odys/releases/download/data-v1; tag, status and values in
     apps/odys-models/release-assets.json and dataset-artifacts.json). With a gh that holds a login, each asset is fetched
     by id through the GitHub API (which also reaches a draft); otherwise, or when that fails, by plain HTTPS. Each is
     checked against its committed size and sha256 and against the release's SHA256SUMS before it is extracted
     (apps/odys-models/odys_models/release.py). The model bundle goes into the model root; the dataset, which holds
     evaluator truth, into its own root (~/.odys/datasets/day9-v1 or $ODYS_DATASET_ROOT), never inside the model root.
     A release whose status is not downloadable is reported as not downloaded, not as a failure. docs/DATASET.md.

It never writes into a Factory store, recorded outputs or sealed evidence, never touches kind or a cluster, and never creates a record or a key; only --build touches Docker (the offline runtime image build). --check only reports. --offline installs from the local npm cache and Go
module cache only (npm --offline, GOPROXY=off).

It prints the prerequisites first (python, git, go, node, npm, curl, flock: the version found, what is needed and, when
it falls short, what to do; then the optional ones, zstd, docker, kind and kubectl, which DEMO does not
need), then the readiness, then the one truthful next step.

Readiness, one line per mode (DEMO also needs node, npm, curl and flock on PATH, Node at least the version package.json
names, and a Go that is at least the toolchain go.mod names or finds it in the module cache: `odys demo` uses what is on
PATH, and offline Go cannot fetch a toolchain):
  DEMO       Mission Control on labelled synthetic records             `odys demo`
  REPLAY     Mission Control and replays on sealed evidence you hold   `odys replay`, `odys ui up <post-seal dir>`
  SHADOW     M1-M5 scoring, recorded and shown, never acting: the pinned runtime and the installed model artifacts
  LOCAL      disposable kind clusters that odys owns: Docker, kind, kubectl          `odys up`, `odys run --all`
  BUILD      the arena executables and runtime image of this checkout (build manifest)    `odys setup`

With --build (what `odys setup` passes), setup also builds the arena executables and the runtime image of THIS checkout
and writes the build manifest (factory/build_manifest.py): what `odys up` and `odys run` use. Without docker on PATH that
step is skipped and reported, not failed.

    python3 -I -B apps/odys-cli/odys_setup.py [--check] [--offline] [--models [PATH]] [--build] [--json]
Exit 0 when DEMO is ready (or, with --check, always after reporting); 1 when a step failed; 2 when DEMO is not ready.
"""
import argparse
import hashlib
import json
import os
import shutil
import subprocess
import sys

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
sys.path.insert(0, HERE)
import odys_status  # noqa: E402

MC = os.path.join(REPO, 'apps', 'odys-mission-control')
WEB = os.path.join(MC, 'web')
MARK = os.path.join(WEB, 'node_modules', '.odys-setup-lock.sha256')
PKG = os.path.join(WEB, 'package.json')
REQS = os.path.join(REPO, 'apps', 'odys-models', 'runtime-requirements.txt')
MODELS_APP = os.path.join(REPO, 'apps', 'odys-models')


def _sha(p):
    try:
        with open(p, 'rb') as f:
            return hashlib.sha256(f.read()).hexdigest()
    except OSError:
        return None


def node_bin():
    node = shutil.which('node') or os.path.expanduser('~/odys-venvs/node/bin/node')
    return node if os.path.isfile(node) else None


def node_problem():
    """None when `node` and `npm` are on PATH. `odys demo` builds the web bundle with the npm on PATH (scripts/dev.sh), so
    a Node found only at the fallback ~/odys-venvs/node/bin (which setup and the status sheet also look at) is not enough."""
    if shutil.which('node') and shutil.which('npm'):
        return None
    node = node_bin()
    if node:
        return 'node and npm on PATH (found only at %s: export PATH=%s:$PATH)' % (node, os.path.dirname(node))
    return 'node'


def _version_tuple(v):
    t = tuple(int(x) for x in v.lstrip('gov').split('.')[:3] if x.isdigit())
    return t + (0,) * (3 - len(t))                      # 22.12 is 22.12.0


def node_wanted():
    """The oldest Node the web package accepts (package.json engines.node, '>=X.Y.Z'), or None."""
    try:
        with open(PKG) as f:
            v = (json.load(f).get('engines') or {}).get('node') or ''
    except (OSError, ValueError):
        return None
    return v[2:].strip() if v.startswith('>=') else None


def node_too_old(found):
    """Why the Node found is too old for the web package (None = it is not)."""
    want = node_wanted()
    if found and want and _version_tuple(found) < _version_tuple(want):
        return 'Node %s or newer (this node is %s: install a newer Node and put it on PATH)' % (want, found)
    return None


def _first_line(argv, env=None):
    try:
        p = subprocess.run(argv, capture_output=True, text=True, timeout=20, env=env)
        out = p.stdout.strip()
        return out.splitlines()[0] if p.returncode == 0 and out else None
    except (OSError, subprocess.SubprocessError):
        return None


def prerequisites(ts=None):
    """One row per tool the level-1 commands and DEMO need: what this host has, what is needed and, when it falls short,
    what to do (docs/QUICKSTART.md). Only the rows of go, node, npm, curl and flock decide DEMO (readiness)."""
    ts = ts if ts is not None else odys_status.tools()
    have = {t['tool']: t['found'] for t in ts}
    node = node_bin()
    want = node_wanted() or '22.12.0'
    rows = []

    def row(tool, found, need, remedy):
        rows.append({'tool': tool, 'found': found, 'need': need, 'ok': remedy is None, 'remedy': remedy})

    py = have.get('python') or sys.version.split()[0]
    row('python', py, 'Python 3.12 (tested: 3.12.3)', None if _version_tuple(py)[:2] == (3, 12) else
        'only Python 3.12 is tested: install python3.12 and run odys with ODYS_PYTHON=python3.12')
    git = have.get('git')
    row('git', git, 'Git 2.38 or newer (replay, requalification and the pins check)',
        'install Git 2.38 or newer (Ubuntu: sudo apt-get install git)' if not git or _version_tuple(git) < (2, 38) else None)
    go = have.get('go')
    if not go:
        why = 'install Go 1.24 (https://go.dev/dl/) and put its bin directory on PATH'
    elif _version_tuple(go) < (1, 21):
        why = 'this go cannot switch to the toolchain go.mod names: install Go 1.24 (https://go.dev/dl/)'
    else:
        why = go_toolchain_problem()
        why = why and 'needs ' + why
    row('go', go, 'Go 1.21 or newer on PATH and the go1.24.0 toolchain apps/odys-mission-control/go.mod names (Go 1.24.x has it)', why)
    found = have.get('node')
    why = node_problem()
    if why == 'node':
        why = 'install Node %s or newer with npm (https://nodejs.org/) and put its bin directory on PATH' % want
    elif why:
        why = 'put ' + why
    row('node', found, 'Node %s or newer (apps/odys-mission-control/web/package.json), on PATH' % want, node_too_old(found) or why)
    npm = node and os.path.join(os.path.dirname(node), 'npm')
    npm_v = _first_line([npm, '--version'], dict(os.environ, PATH=os.path.dirname(node) + os.pathsep + os.environ.get('PATH', ''))) \
        if npm and os.path.isfile(npm) else None
    row('npm', npm_v, 'the npm of that Node, on PATH (npm ci installs package-lock.json)',
        None if npm_v and shutil.which('npm') else 'comes with Node: install Node as above' if not node else
        'npm is missing beside %s: install a Node distribution that includes npm' % node if not npm_v else
        'put %s on PATH' % os.path.dirname(node))
    row('curl', shutil.which('curl'), 'curl (the demo waits for both servers with it)',
        None if shutil.which('curl') else 'install curl (Ubuntu: sudo apt-get install curl)')
    row('flock', shutil.which('flock'), 'flock from util-linux (the demo builds and starts under the heavy lock)',
        None if shutil.which('flock') else 'install util-linux (Ubuntu: sudo apt-get install util-linux; macOS: brew install flock)')
    # Not needed by DEMO. Listed so that what needs them fails here, with a remedy, and not later with a traceback.
    mac = sys.platform == 'darwin'

    def optional(tool, need, remedy, path=None):
        found = path if path and os.path.isfile(path) else shutil.which(tool)
        rows.append({'tool': tool, 'found': found, 'need': need, 'ok': bool(found), 'optional': True, 'remedy': None if found else remedy})

    optional('zstd', 'zstd (evidence packs of the 5-second telemetry plane: `odys replay`, and their tests in `odys check`)',
             'install zstd (%s)' % ('brew install zstd' if mac else 'Ubuntu: sudo apt-get install zstd'))
    for t, how in (('docker', 'Docker Desktop or Colima' if mac else 'Docker Engine (https://docs.docker.com/engine/install/)'),
                   ('kind', 'brew install kind' if mac else 'kind 0.30 or newer (https://kind.sigs.k8s.io/)'),
                   ('kubectl', 'brew install kubectl' if mac else 'kubectl (https://kubernetes.io/docs/tasks/tools/)')):
        optional(t, '%s (the local cluster: `odys up`)' % t, 'install ' + how)
    return rows


def go_toolchain_problem():
    """None when the Go on PATH can build the Mission Control servers without fetching anything: it is at least the
    toolchain go.mod names, or that toolchain is already in the Go module cache. Otherwise what is missing: Go would
    download it from the Go proxy on first use (`odys setup` does), and offline (GOPROXY=off) it cannot. The probe runs
    outside every module with GOTOOLCHAIN=local, so it downloads nothing itself."""
    want = None
    try:
        with open(os.path.join(MC, 'go.mod')) as f:
            for line in f:
                w = line.split()
                if len(w) == 2 and w[0] == 'toolchain':
                    want = w[1]
                elif len(w) == 2 and w[0] == 'go' and want is None:
                    want = 'go' + w[1] + ('.0' if w[1].count('.') == 1 else '')
    except OSError:
        return 'apps/odys-mission-control/go.mod (absent)'
    if not want:
        return None
    try:
        p = subprocess.run(['go', 'env', 'GOVERSION', 'GOMODCACHE', 'GOHOSTOS', 'GOHOSTARCH'], cwd='/', capture_output=True, text=True,
                           timeout=20, env=dict(os.environ, GOTOOLCHAIN='local'))
        have, cache, goos, goarch = p.stdout.split('\n')[:4] if p.returncode == 0 else (None,) * 4
    except (OSError, subprocess.SubprocessError, ValueError):
        have = None
    if not have:
        return 'a working go (`go env` failed)'
    if _version_tuple(have) >= _version_tuple(want):
        return None
    if os.environ.get('GOTOOLCHAIN') == 'local':
        return 'the %s toolchain go.mod names (this go is %s and GOTOOLCHAIN=local forbids the switch)' % (want, have)
    mod = 'v0.0.1-%s.%s-%s' % (want, goos, goarch)
    if os.path.isfile(os.path.join(cache, 'golang.org', 'toolchain@' + mod, 'bin', 'go')) or \
            os.path.isfile(os.path.join(cache, 'cache', 'download', 'golang.org', 'toolchain', '@v', mod + '.zip')):
        return None
    return ('the %s toolchain go.mod names (this go is %s, and %s is not in the module cache %s: `odys setup` fetches it '
            'from the Go proxy; offline it cannot)' % (want, have, want, cache))


def web_deps_ready():
    lock = _sha(os.path.join(WEB, 'package-lock.json'))
    try:
        with open(MARK) as f:
            return lock is not None and f.read().strip() == lock
    except OSError:
        return False


def run(argv, cwd, env=None, log=print, capture=False):
    """True when the command succeeded. capture=True: its output goes through log (never to the stdout of --json) and the
    result is (ok, output)."""
    log('  $ ' + ' '.join(argv))
    if not capture:
        return subprocess.run(argv, cwd=cwd, env=env).returncode == 0
    p = subprocess.run(argv, cwd=cwd, env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    for line in p.stdout.splitlines():
        log('    ' + line)
    return p.returncode == 0, p.stdout


def prepare_web(offline, log=print):
    node = node_bin()
    if not node:
        log('  web dependencies: SKIPPED (no node: Node 22.12 or newer is needed)')
        return False
    if web_deps_ready():
        log('  web dependencies: already installed for this package-lock.json')
        return True
    npm = os.path.join(os.path.dirname(node), 'npm')
    env = dict(os.environ, PATH=os.path.dirname(node) + os.pathsep + os.environ.get('PATH', ''))
    ok, out = run([npm, 'ci', '--no-audit', '--no-fund'] + (['--offline'] if offline else []), WEB, env, log, capture=True)
    if not ok and offline and 'ENOTCACHED' in out:
        cache = os.environ.get('npm_config_cache') or os.environ.get('NPM_CONFIG_CACHE') or '~/.npm, unless npm is configured otherwise'
        log('  web dependencies: FAILED offline: the npm cache (%s) does not hold every package package-lock.json names '
            '(ENOTCACHED). --offline installs from a filled cache only: run `odys setup` once with access to the npm registry, '
            'or set npm_config_cache to a cache that holds them' % cache)
    if ok:
        with open(MARK, 'w') as f:
            f.write(_sha(os.path.join(WEB, 'package-lock.json')) + '\n')
    return ok


def prepare_go(offline, log=print):
    if not shutil.which('go'):
        log('  Go modules: SKIPPED (no go: Go 1.21 or newer is needed; it fetches the 1.24 toolchain go.mod names)')
        return False
    env = dict(os.environ)
    if offline:
        env.update(GOPROXY='off')                  # go.mod and go.sum are never rewritten (no -mod=mod)
    # the modules the servers build from (go list fetches what is missing unless GOPROXY=off); test-only modules are
    # not needed for the default experience
    log('  $ go list -deps ./cmd/...')
    p = subprocess.run(['go', 'list', '-deps', './cmd/...'], cwd=MC, env=env, stdout=subprocess.DEVNULL)
    if p.returncode != 0 and offline:
        log('  Go modules: FAILED offline (GOPROXY=off): the Go module cache does not hold every module go.sum names, or the '
            'toolchain go.mod names. Run `odys setup` once with access to the Go proxy, or set GOMODCACHE to a cache that holds them')
    prepare_go_test_toolchain(offline, log)      # for `odys check` only, so it fails no step: DEMO does not need it
    return p.returncode == 0


def go_test_toolchain():
    """The Go toolchain `odys check` runs every Go test under (go_toolchain of tools/check/manifest.json), or None."""
    try:
        with open(os.path.join(REPO, 'tools', 'check', 'manifest.json')) as f:
            return json.load(f).get('go_toolchain')
    except (OSError, ValueError):
        return None


def prepare_go_test_toolchain(offline, log=print):
    """Fetch the Go test toolchain into the Go module cache (offline: only verify it is there). True when it answers with
    its own version. Asked outside every module, so no go.mod takes part. The production build is untouched: it builds
    with GOTOOLCHAIN=local."""
    want = go_test_toolchain()
    if not want:
        return True
    if not shutil.which('go'):
        log('  Go test toolchain %s: SKIPPED (no go on PATH)' % want)
        return False
    env = dict(os.environ, GOTOOLCHAIN=want)
    if offline:
        env.update(GOPROXY='off')
    log('  $ GOTOOLCHAIN=%s go env GOVERSION' % want)
    try:
        p = subprocess.run(['go', 'env', 'GOVERSION'], cwd='/', env=env, capture_output=True, text=True, timeout=900)
        got, err = p.stdout.strip(), p.stderr.strip()
    except (OSError, subprocess.SubprocessError) as e:
        got, err = '', str(e)
    if got == want:
        log('  Go test toolchain %s: in the Go module cache (the Go tests of `odys check` run under it)' % want)
        return True
    log('  Go test toolchain %s: NOT AVAILABLE%s (%s): the Go items of `odys check` will be NOT RUN; run `odys setup` once '
        'with access to the Go proxy' % (want, ' offline' if offline else '', (err or got or 'no answer').splitlines()[-1][:200]))
    return False


def prepare_models(log=print):
    target = os.path.expanduser(os.environ.get('ODYS_MODELS_PYTHON', '~/odys-venvs/models/bin/python'))
    venv = os.path.dirname(os.path.dirname(target))
    if os.path.isfile(target):
        log('  model runtime: present (%s)' % target)
        return True
    py = shutil.which('python3.12')
    if not py:
        log('  model runtime: SKIPPED (python3.12 is needed: the streams score only in the runtime their parity was established in)')
        return False
    return run([py, '-m', 'venv', venv], REPO, None, log) and run([os.path.join(venv, 'bin', 'pip'), 'install', '--no-input', '-r', REQS], REPO, None, log)


def prepare_build(log=print, which=shutil.which):
    """The arena executables and the runtime image of this checkout, and the build manifest (build_manifest.build).
    Skipped, not failed, when docker is not on PATH: the runtime image needs it, and only `odys up` and `odys run` use the
    build, which need docker too. DEMO does not use it."""
    if not which('docker'):
        log('  build: skipped: the runtime image needs docker, which is not on PATH (only `odys up` and `odys run` use '
            'the build; the demo does not). Install Docker, then run `odys setup` again')
        return True
    sys.path.insert(0, REPO)
    from factory import build_manifest
    log('  building the arena executables and the runtime image of this checkout (build manifest)')
    try:
        rec = build_manifest.build(log=lambda m: log('    ' + m))
    except Exception as e:   # noqa: BLE001 -- BuildRefused, lab_env.LabRefused (image build): reported, setup fails
        log('  build: FAILED: %s' % e)
        return False
    log('  build %s: manifest %s' % (rec['build_id'], build_manifest.paths()['manifest']))
    return True


def build_ready():
    try:
        sys.path.insert(0, REPO)
        from factory import build_manifest
        p = build_manifest.paths()
        return build_manifest.verify(p['manifest'], p['bin'])['verdict'] == 'VERIFIED'
    except Exception:   # noqa: BLE001 -- readiness reports, it never fails
        return False


def _models():
    """(install, common) of the model runtime package (stdlib parts only)."""
    if MODELS_APP not in sys.path:
        sys.path.insert(0, MODELS_APP)
    from odys_models import common, install
    return install, common


def model_artifacts_state():
    """{'installed', 'verified', 'parity', 'model_root', 'problem'}: whether the artifacts the model runtime reads are in
    the model root (its inventory and custody manifest), whether every file the committed manifest lists is there with
    its committed hash (install.status, hash-verified), and whether golden parity is recorded there."""
    install, common = _models()
    installed = os.path.isfile(common.INVENTORY) and os.path.isfile(common.CUSTODY_MANIFEST)
    st = install.status()
    problem = None
    if not st['ready']:
        bad = st['mismatched'] + st['missing']
        problem = st.get('refused') or '%d of %d files missing or differing from the committed manifest (%s)' % (
            len(bad), st['files'], ', '.join(bad[:3]))
    return {'installed': installed, 'verified': st['ready'], 'parity': os.path.isfile(common.PARITY_FILE),
            'model_root': common.MODEL_ROOT, 'problem': problem}


def _release():
    """The release-asset module of the model runtime package (stdlib only)."""
    _models()
    from odys_models import release
    return release


def install_model_artifacts(path, log=print):
    """`odys setup --models PATH`: install the artifacts from PATH into the model root and refuse on any mismatch. PATH is a
    directory laid out like the research tree (each file checked against model-artifacts.json) or a local copy of the
    models release asset (checked against the committed size and sha256 in release-assets.json, then extracted). Then say
    what golden parity still needs on this host."""
    install, common = _models()
    p = os.path.expanduser(path)
    try:
        if os.path.isfile(p):
            r = _release().install_models_archive(p, common.MODEL_ROOT, log=log)
        else:
            release = _release()
            release.check_roots(common.MODEL_ROOT, release.configured_dataset_root())
            r = install.install(path, log=log)
    except install.Refused as e:
        log('  model artifacts: REFUSED: %s' % e)
        return False
    except OSError as e:                                # a failed copy: reported, never a traceback
        log('  model artifacts: REFUSED: the install failed (%s: %s): nothing was installed' % (type(e).__name__, e))
        return False
    return _installed_models(r, log)


def download_release(log=print):
    """`odys setup --models`: the model bundle into the model root and the dataset into its own root
    (~/.odys/datasets/day9-v1 or $ODYS_DATASET_ROOT), each verified against its committed size and sha256 and the
    release's SHA256SUMS before use. False when an asset fails its download or a check; one asset failing does not skip
    the other. A release whose status is not downloadable is reported as not downloaded and is not a failure."""
    install, common = _models()
    release = _release()
    try:
        url = release.release_url()
        log('  release assets from %s' % url)
        rel = release.Release(log=log)
    except release.Unpublished as e:                    # expected until the owner publishes: not a failure
        for what in ('model bundle', 'dataset'):
            log('  %s: not downloaded (%s)' % (what, e))
        return True
    except install.Refused as e:
        for what in ('model bundle', 'dataset'):
            log('  %s: REFUSED: %s' % (what, e))
        return False
    ok = True
    try:
        if os.path.realpath(common.MODEL_ROOT) == os.path.realpath(REPO):
            log('  model bundle: not downloaded (the model root is this checkout, which holds the research tree; nothing '
                'is written into a checkout)')
        else:
            ok = _installed_models(rel.models(common.MODEL_ROOT), log)
    except release.Unpublished as e:
        log('  model bundle: not downloaded (%s)' % e)
    except install.Refused as e:
        log('  model bundle: REFUSED: %s' % e)
        ok = False
    try:
        r = rel.dataset(release.dataset_root(), common.MODEL_ROOT)
        log('  dataset: %d of %d files installed into %s (%d already there, all hash-verified; evaluator truth, never read '
            'by the Brain or the scorers)' % (r['copied'], r['files'], r['model_root'], r['already_installed']))
        ok = r['ready'] and ok
    except release.Unpublished as e:
        log('  dataset: not downloaded (%s)' % e)
    except install.Refused as e:
        log('  dataset: REFUSED: %s' % e)
        ok = False
    return ok


def _installed_models(r, log):
    _, common = _models()
    log('  model artifacts: %d of %d files installed into %s (%d already there, all hash-verified)' % (
        r['copied'], r['files'], r['model_root'], r['already_installed']))
    if not os.path.isfile(common.PARITY_FILE):
        py = os.path.expanduser(os.environ.get('ODYS_MODELS_PYTHON', '~/odys-venvs/models/bin/python'))
        log('  golden parity: not recorded on this host, so every stream abstains with GOLDEN_VECTOR_PARITY_UNVERIFIED. Record it '
            'in this runtime (the features CSV and the M5 reference export come from the model root): '
            '%s -I -B apps/odys-models/parity.py, then for M5: %s -I -B apps/odys-models/formula_parity.py reference '
            '--negative-control M5-D01=<file> --negative-control M5-D02=<file>' % (py, py))
    return r['ready']


def readiness(ts=None):
    ts = ts if ts is not None else odys_status.tools()
    have = {t['tool']: t['found'] for t in ts}
    store = os.path.expanduser(os.environ.get('ODYS_FACTORY_STORE', '~/factory-store'))
    demo_missing = [n for n, ok in (('go (Go 1.21 or newer on PATH)', have.get('go')), ('node (Node 22.12 or newer with npm, on PATH)', have.get('node')),
                                    ('web dependencies (odys setup)', web_deps_ready()),
                                    ('curl (the demo waits for both servers with it)', shutil.which('curl')),
                                    ('flock (util-linux: the demo builds and starts under the heavy lock)', shutil.which('flock'))) if not ok]
    demo_missing += [x for x in [node_too_old(have.get('node'))] if x]
    if have.get('go'):
        demo_missing += [x for x in [go_toolchain_problem()] if x]
    if have.get('node'):
        demo_missing += [x for x in [node_problem()] if x and x != 'node']
    art = model_artifacts_state()
    local_missing = [x for x in ('docker', 'kind', 'kubectl') if not shutil.which(x)]
    rows = [
        ('DEMO', not demo_missing, 'ready: `odys demo`' if not demo_missing else 'needs ' + ', '.join(demo_missing)),
        ('REPLAY', not demo_missing and os.path.isdir(store),
         'ready on the store %s: `odys replay`, `odys ui up <post-seal dir>`' % store if os.path.isdir(store) and not demo_missing
         else 'needs ' + ' and '.join(x for x, ok in (('DEMO', not demo_missing),
                                                       ('sealed evidence you hold (ODYS_FACTORY_STORE; none at %s)' % store, os.path.isdir(store))) if not ok)),
        ('SHADOW', bool(have.get('model runtime')) and art['verified'],
         ('M1-M5 score in SHADOW (recorded and shown, never acting) from %s, every artifact hash-verified%s' % (
             art['model_root'], '' if art['parity'] else '; golden parity is not recorded on this host yet, so every stream '
             'abstains with GOLDEN_VECTOR_PARITY_UNVERIFIED (apps/odys-models/parity.py)'))
         if have.get('model runtime') and art['verified'] else
         'needs ' + ', '.join(x for x, ok in (('the model runtime (odys setup --models)', have.get('model runtime')),
                                              ('the model artifacts (odys setup --models <path>; private, not in the repository)'
                                               if not art['installed'] else
                                               'the model artifacts verified: installed, not verified (%s; reinstall with odys '
                                               'setup --models <path>)' % art['problem'],
                                               art['verified'])) if not ok)
         + '; without the artifacts model scoring abstains (UNAVAILABLE, no record), without the runtime the streams report NOT_SCOREABLE'),
        ('LOCAL', not local_missing,
         'tools present: `odys up` creates bounded, disposable kind clusters; `odys run --all` runs every scenario there'
         if not local_missing else 'needs ' + ', '.join(local_missing) + ' (docs/QUICKSTART.md)'),
        ('BUILD', build_ready(), 'the build of this checkout is verified' if build_ready() else
         'needs `odys setup` (it builds this checkout)' if shutil.which('docker') else
         'needs docker, then `odys setup` (it builds this checkout)'),
    ]
    return [{'mode': m, 'ready': bool(r), 'detail': d} for m, r, d in rows]


def next_step(demo, check, steps_ok):
    """The one truthful next step for the default experience."""
    if demo['ready']:
        return 'Next: `odys demo` (no Factory, no lab, no keys, no research data). Stop with `odys ui down`.'
    if not steps_ok:
        return 'Next: a setup step failed (its output and the remedy are above). Fix it, then run `odys setup` again.'
    only_deps = demo['detail'] == 'needs web dependencies (odys setup)'
    if check and only_deps:
        return 'Next: `odys setup` (installs the web dependencies), then `odys demo`.'
    return 'Next: DEMO is not ready. Install what the prerequisites above name (docs/QUICKSTART.md), then run `odys setup`%s.' % (
        '' if check else ' again')


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0], allow_abbrev=False)
    ap.add_argument('--check', action='store_true', help='report only; install nothing')
    ap.add_argument('--offline', action='store_true', help='install from the local npm and Go module caches only')
    ap.add_argument('--models', nargs='?', const='', default=None, metavar='PATH',
                    help='also create the pinned model runtime (Python 3.12 venv) and download the model bundle and the dataset '
                         'from the release ($ODYS_RELEASE_URL); with PATH install the model artifacts from PATH (a directory or '
                         'the release asset) instead; everything is verified against the committed manifests')
    ap.add_argument('--build', action='store_true', help='also build the arena executables and the runtime image of this checkout')
    ap.add_argument('--json', action='store_true')
    a = ap.parse_args(argv)
    log = (lambda *_: None) if a.json else print
    ok = True
    if not a.check:
        log('Preparing the default experience (nothing outside this checkout, the npm cache and the Go module cache is written):')
        ok = prepare_web(a.offline, log) and ok
        ok = prepare_go(a.offline, log) and ok
        if a.models is not None:
            ok = prepare_models(log) and ok
            if a.models:
                ok = install_model_artifacts(a.models, log) and ok
            else:
                ok = download_release(log) and ok
        if a.build:
            ok = prepare_build(log) and ok
    ts = odys_status.tools()
    rows, pre = readiness(ts), prerequisites(ts)
    if a.json:
        print(json.dumps({'schema': 'odys.setup.v1', 'steps_ok': ok, 'modes': rows, 'prerequisites': pre}, indent=1, sort_keys=True))
    else:
        log('')
        log('Prerequisites (docs/QUICKSTART.md):')
        for r in pre:
            log('  %-10s %-9s %s' % (r['tool'], 'ok' if r['ok'] else 'optional' if r.get('optional') else 'MISSING' if not r['found'] else 'CHECK',
                                     r['found'] or '-'))
            if not r['ok']:
                log('                    needed: %s' % r['need'])
                log('                    do:     %s' % r['remedy'])
        log('')
        log('Modes:')
        for r in rows:
            log('  %-7s %-9s %s' % (r['mode'], 'READY' if r['ready'] else '-', r['detail']))
        log('')
        log(next_step(rows[0], a.check, ok))
    if a.check:
        return 0
    if not ok:
        return 1
    return 0 if rows[0]['ready'] else 2


if __name__ == '__main__':
    sys.exit(main())
