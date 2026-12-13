"""Release assets: fetch the model bundle and the dataset from the GitHub release, verify, install (stdlib).

What is committed (apps/odys-models/):
  release-assets.json     the release (repository, tag, status) and its assets: the models archive (size, sha256, top
                          directory, the per-file manifest model-artifacts.json and the extras it may carry), the
                          release's SHA256SUMS (size, sha256), and a pointer to the dataset manifest
  dataset-artifacts.json  the dataset archive (size, sha256, top directory)
  model-artifacts.json    the sha256 of every model file, by path (the owner's manifest, never edited here)

Nothing is used before it passes, in this order:
  1. SHA256SUMS: its size and sha256 equal the committed values; it must list each archive with its committed sha256;
  2. the archive: its size and sha256 equal the committed values (a download that grows past the committed size is
     stopped; a file that differs is deleted and refused);
  3. the content: regular files and directories only, all below the archive's single top directory (stripped on
     extraction; './' prefixes accepted; '..', absolute paths, links and devices refused);
       models   every file model-artifacts.json lists, checked against it, plus exactly the committed extras: the
                parity features CSV (its documented sha256), the M5 reference export (its own SHA256SUMS) and the M5
                acceptance note (the archive hash); any other file refuses the install;
       dataset  every file is listed in the archive's own SHA256SUMS and matches it.
  Installation is all or nothing (install.install). The models go into the model root (common.MODEL_ROOT); the dataset
  goes into its own root ($ODYS_DATASET_ROOT, default ~/.odys/datasets/day9-v1). The dataset holds evaluator truth
  (labels and splits): it is never put inside the model root, nor the model root inside it (real paths compared).

Where the assets come from. The release URL is one setting, $ODYS_RELEASE_URL, by default
https://github.com/<repository>/releases/download/<tag>. For a github.com release URL and a gh that holds a login
(GH_TOKEN or GITHUB_TOKEN, or a github.com entry in gh's hosts.yml; decided without the network), the release is found
by tag through the API, drafts included (`gh api repos/<repo>/releases`), and each asset is fetched by id with
`gh api -H 'Accept: application/octet-stream' -- repos/<repo>/releases/assets/<id>`: that is how an owner installs from
the draft. Otherwise, or when the tag or an asset is not found that way, plain HTTPS to <release URL>/<asset> through
urllib (the system CA bundle, the proxy of the environment): that is how anyone installs once the release is public.
gh runs in its own process group and is killed as soon as it writes past the committed size. An owner, repository or
tag that starts with '-' is refused, and positional arguments follow '--'.

Before anything is fetched or staged, the destination must be a place ODYS may write (install._protected: not a
checkout, a Factory store or sealed evidence; no symbolic link on the way). Staging lives beside the destination, never
beside a caller's file. A local copy of an asset (`odys setup --models <file>`) goes through steps 2 and 3.

The archives are packed with one top directory, from its parent:
  tar -C <parent> -czf odys-models-v1.tar.gz odys-models-v1
"""
import json
import os
import re
import shutil
import signal
import ssl
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.parse
import urllib.request

from . import common, install

SCHEMA = 'odys.release-assets.v1'
RELEASE_ASSETS = os.path.join(common.APP_DIR, 'release-assets.json')
DATASET_MANIFEST = os.path.join(common.APP_DIR, 'dataset-artifacts.json')
RELEASE_URL_ENV = 'ODYS_RELEASE_URL'
DATASET_ROOT_ENV = 'ODYS_DATASET_ROOT'
DEFAULT_DATASET_ROOT = '~/.odys/datasets/day9-v1'
DATASETS_COMPONENT = 'datasets'      # the Brain's input guard refuses every path under a component of this name
DOWNLOADABLE = ('published', 'published-pending')
EXTRA_RULES = ('export', 'archive')                     # or a sha256
M5_EXPORT_DIR = 'docs/odys-integration/m5-export/M5-REFERENCE-EXPORT/'
_GITHUB = re.compile(r'https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/releases/download/([^/]+)')
_NAME = re.compile(r'[A-Za-z0-9][A-Za-z0-9._+-]*')
_HEX = re.compile('[0-9a-f]{64}')
CHUNK = 1 << 20


class Refused(install.Refused):
    pass


class Unpublished(Refused):
    """The release is not in a downloadable state: nothing was fetched."""


# ---------------------------------------------------------------------------------------------------------- manifests
def _asset(entry, where):
    name, sha, size = entry.get('name'), entry.get('sha256'), entry.get('size')
    if not (isinstance(name, str) and _NAME.fullmatch(name)):
        raise Refused('%s: asset name %r is not a plain file name' % (where, name))
    if not (isinstance(sha, str) and _HEX.fullmatch(sha)):
        raise Refused('%s: the sha256 of %s is not a sha256' % (where, name))
    if not (type(size) is int and size > 0):
        raise Refused('%s: the size of %s is not a positive integer' % (where, name))
    out = {'name': name, 'sha256': sha, 'size': size}
    if 'top_dir' in entry:
        top = entry['top_dir']
        if not (isinstance(top, str) and _NAME.fullmatch(top)):
            raise Refused('%s: top_dir %r is not a plain directory name' % (where, top))
        out['top_dir'] = top
    return out


def load_release(path=None):
    """The committed release: {'repository', 'tag', 'status', 'models', 'dataset', 'sums'}; each asset {'name', 'size',
    'sha256'} (+ 'top_dir', 'manifest'; models + 'extras'). Refused when it is not well formed."""
    path = path or RELEASE_ASSETS
    here = os.path.dirname(os.path.abspath(path))
    try:
        doc = common.read_json(path)
        assets = doc['assets']
        ds_manifest = os.path.join(here, assets['dataset']['manifest'])
        ds = common.read_json(ds_manifest)
        m = assets['models']
    except (OSError, ValueError, KeyError, TypeError) as e:
        raise Refused('the release manifest %s cannot be read (%s)' % (path, type(e).__name__)) from None
    if doc.get('schema') != SCHEMA:
        raise Refused('%s is not an %s manifest' % (path, SCHEMA))
    repo, tag = doc.get('repository'), doc.get('tag')
    if not (isinstance(repo, str) and re.fullmatch(r'[A-Za-z0-9_.][A-Za-z0-9_.-]*/[A-Za-z0-9_.][A-Za-z0-9_.-]*', repo)
            and isinstance(tag, str) and _NAME.fullmatch(tag)):
        raise Refused('%s: repository or tag is malformed' % path)
    models = _asset(m, path)
    models['manifest'] = os.path.join(here, m.get('files') or '')
    extras = m.get('extras')
    if not (isinstance(extras, dict) and all(install._safe_rel(k) and (v in EXTRA_RULES or (isinstance(v, str) and _HEX.fullmatch(v)))
                                             for k, v in extras.items())):
        raise Refused('%s: the models extras are malformed' % path)
    models['extras'] = dict(extras)
    if 'top_dir' not in models:
        raise Refused('%s: the models asset names no top_dir' % path)
    rel = dict(ds.get('release') or {})
    dataset = _asset({'name': rel.get('asset'), 'sha256': rel.get('sha256'), 'size': rel.get('size'), 'top_dir': rel.get('top_dir')},
                     ds_manifest)
    dataset['manifest'] = ds_manifest
    return {'repository': repo, 'tag': tag, 'status': doc.get('status'), 'models': models, 'dataset': dataset,
            'sums': _asset(assets['sums'], path)}


def release_url(spec=None):
    """The base URL the asset names are appended to."""
    env = os.environ.get(RELEASE_URL_ENV)
    if env:
        return env.rstrip('/')
    spec = spec or load_release()
    return 'https://github.com/%s/releases/download/%s' % (spec['repository'], spec['tag'])


def configured_dataset_root():
    """The dataset root as configured ($ODYS_DATASET_ROOT or the default), unchecked: what the model root must stay clear
    of, even when it is not a valid dataset root."""
    return os.path.abspath(os.path.expanduser(os.environ.get(DATASET_ROOT_ENV) or DEFAULT_DATASET_ROOT))


def dataset_root():
    """The dataset root, refused unless check_dataset_root accepts it."""
    return check_dataset_root(configured_dataset_root())


def check_dataset_root(dest):
    """`dest`, refused unless its real path has a component named 'datasets'. The Brain's input guard refuses every path
    under such a component and never names the dataset root itself, so this is what keeps the dataset out of its reach."""
    dest = os.path.abspath(os.path.expanduser(dest))
    if DATASETS_COMPONENT not in os.path.realpath(dest).split(os.sep):
        raise Refused("the dataset root %s (real path %s) has no path component named 'datasets': the Brain refuses every "
                      "input under a 'datasets' directory, so the dataset (evaluator truth) is installed only under one, like "
                      "the default %s. Set %s to such a path" % (dest, os.path.realpath(dest), DEFAULT_DATASET_ROOT,
                                                                  DATASET_ROOT_ENV))
    return dest


def github_release(url):
    """('owner/repo', tag) of a github.com release download URL, or None. Refused when the owner, the repository or the
    tag starts with '-' (it would reach gh as an option)."""
    m = _GITHUB.fullmatch(url.rstrip('/'))
    if not m:
        return None
    repo, tag = m.group(1), urllib.parse.unquote(m.group(2))
    if any(part.startswith('-') for part in repo.split('/') + [tag]) or '\0' in tag:
        raise Refused('the release URL %s names an owner, repository or tag that starts with "-": refused' % url)
    return repo, tag


def _inside(child, parent):
    """True when `child` is `parent` or below it: by real path; ignoring case where file names usually do (darwin, win32);
    and by identity (os.path.samefile) of every existing ancestor of `child`, which also catches a case-insensitive disk
    elsewhere and a directory reached by another name."""
    c, p = os.path.realpath(child), os.path.realpath(parent)
    if sys.platform in ('darwin', 'win32'):
        c, p = c.casefold(), p.casefold()
    if c == p or c.startswith(p.rstrip(os.sep) + os.sep):
        return True
    if not os.path.exists(parent):
        return False
    q = os.path.realpath(child)
    while True:
        try:
            if os.path.exists(q) and os.path.samefile(q, parent):
                return True
        except OSError:
            pass
        up = os.path.dirname(q)
        if up == q:
            return False
        q = up


def check_roots(model_root, dataset_root_):
    """Refused when the dataset root and the model root are the same directory or one is inside the other."""
    if _inside(dataset_root_, model_root) or _inside(model_root, dataset_root_):
        raise Refused('the dataset root %s and the model root %s overlap: the dataset (evaluator truth) is never installed in '
                      'the model root, nor the models in the dataset root' % (dataset_root_, model_root))


# ------------------------------------------------------------------------------------------------------------- fetch
def gh_usable():
    """True when gh is on PATH and holds a login, judged without asking the network: a token in the environment or a
    github.com entry in gh's hosts.yml."""
    if not shutil.which('gh'):
        return False
    if os.environ.get('GH_TOKEN') or os.environ.get('GITHUB_TOKEN'):
        return True
    cfg = os.environ.get('GH_CONFIG_DIR') or os.path.join(os.environ.get('XDG_CONFIG_HOME') or os.path.expanduser('~/.config'), 'gh')
    try:
        with open(os.path.join(cfg, 'hosts.yml')) as fh:
            return any(line.startswith('github.com:') for line in fh)
    except OSError:
        return False


def gh_release_assets(repo, tag, log):
    """{asset name: asset id} of the release whose tag_name is `tag`, drafts included, or {} when gh cannot say."""
    argv = ['gh', 'api', '-X', 'GET', '--', 'repos/%s/releases?per_page=100' % repo]
    log('  $ ' + ' '.join(argv))
    try:
        p = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, timeout=120)
        releases = json.loads(p.stdout) if p.returncode == 0 else []
    except (OSError, subprocess.SubprocessError, ValueError) as e:
        log('  gh: %s' % type(e).__name__)
        return {}
    for r in releases if isinstance(releases, list) else []:
        if isinstance(r, dict) and r.get('tag_name') == tag:
            return {a['name']: a['id'] for a in r.get('assets') or []
                    if isinstance(a, dict) and isinstance(a.get('name'), str) and type(a.get('id')) is int and a['id'] > 0}
    log('  gh: no release with tag %s in %s' % (tag, repo))
    return {}


def gh_download(repo, asset_id, path, size, log, timeout=3600, poll=0.1):
    """True when gh wrote the asset to `path`. gh runs in its own process group; the whole group is killed as soon as the
    file passes `size` bytes (Refused) or the timeout passes."""
    argv = ['gh', 'api', '-H', 'Accept: application/octet-stream', '--', 'repos/%s/releases/assets/%d' % (repo, asset_id)]
    log('  $ ' + ' '.join(argv))
    try:
        with open(path, 'wb') as out:
            p = subprocess.Popen(argv, stdout=out, stderr=subprocess.DEVNULL, start_new_session=True)
    except OSError as e:
        log('  gh: %s' % type(e).__name__)
        return False
    over, deadline = False, time.monotonic() + timeout
    try:
        while p.poll() is None:
            if os.path.getsize(path) > size:
                over = True
                break
            if time.monotonic() > deadline:
                break
            time.sleep(poll)
    finally:
        if p.poll() is None:
            try:
                os.killpg(p.pid, signal.SIGKILL)
            except OSError:
                pass
            p.wait()
    if over or os.path.getsize(path) > size:
        raise Refused('gh wrote more than the committed size %d of asset %d: stopped and refused' % (size, asset_id))
    return p.returncode == 0


def https_fetch(url, path, size, log):
    """Stream `url` into `path`, stopping as soon as it exceeds `size` bytes (Refused)."""
    log('  fetching %s' % url)
    opener = urllib.request.build_opener(urllib.request.HTTPSHandler(context=ssl.create_default_context()))
    got = 0
    with opener.open(url, timeout=60) as r, open(path, 'wb') as out:
        for block in iter(lambda: r.read(CHUNK), b''):
            got += len(block)
            if got > size:
                raise Refused('%s is larger than the committed size %d: refused' % (url, size))
            out.write(block)


def fetch(base, want, into, log, gh_ids=None, repo=None):
    """The path of the fetched asset file in `into` (not yet verified)."""
    path = os.path.join(into, want['name'])
    if gh_ids and want['name'] in gh_ids:
        if gh_download(repo, gh_ids[want['name']], path, want['size'], log):
            return path
        log('  gh could not download %s; trying plain HTTPS' % want['name'])
        os.remove(path)
    try:
        https_fetch(base + '/' + urllib.parse.quote(want['name']), path, want['size'], log)
    except Refused:
        raise
    except (OSError, ValueError) as e:            # urllib.error.URLError is an OSError
        raise Refused('%s could not be downloaded from %s (%s: %s)' % (want['name'], base, type(e).__name__, e)) from None
    return path


def verify_asset(path, want, delete=True):
    """Refused unless the file has the committed size and sha256. A refused download is deleted (`delete`)."""
    size = os.path.getsize(path)
    why = None
    if size != want['size']:
        why = 'size %d, the committed size is %d' % (size, want['size'])
    elif common.sha256_file(path) != want['sha256']:
        why = 'sha256 differs from the committed value'
    if why:
        if delete:
            os.remove(path)
        raise Refused('%s: %s: refused%s' % (want['name'], why, ', the file was deleted' if delete else ''))


def parse_sums(path, what):
    """{relative path: sha256} from a `<sha256>  <path>` file. Refused when a line is malformed or repeated."""
    out = {}
    with open(path, encoding='utf-8') as fh:
        for line in fh.read().splitlines():
            h, sep, name = line.partition('  ')
            name = name[2:] if name.startswith('./') else name
            if not (sep and _HEX.fullmatch(h) and install._safe_rel(name) and name not in out):
                raise Refused('%s: malformed line %r' % (what, line[:120]))
            out[name] = h
    return out


# ----------------------------------------------------------------------------------------------------------- extract
def member_name(name):
    """The archive member's path: a leading './' and a trailing '/' are dropped; '' is the root entry itself."""
    while name.startswith('./'):
        name = name[2:]
    return '' if name in ('.', '') else name.rstrip('/')


def extract(archive, into, top):
    """Extract regular files and directories below the single top directory `top`, with `top/` stripped. Anything else
    (a file outside `top`, a link, a device, '..') is refused before a byte is written."""
    try:
        _extract(archive, into, top)
    except (tarfile.TarError, EOFError, OSError) as e:
        raise Refused('the archive cannot be read (%s: %s)' % (type(e).__name__, e)) from None


def _extract(archive, into, top):
    with tarfile.open(archive, 'r:gz') as t:
        members = []
        for m in t.getmembers():
            name = member_name(m.name)
            if name in ('', top) and m.isdir():
                continue                                   # './' and the top directory itself
            inner = name[len(top) + 1:] if name.startswith(top + '/') else None
            if not (m.isreg() or m.isdir()) or not inner or not install._safe_rel(inner):
                raise Refused('the archive holds %r, which is not a regular file or directory below %s/' % (m.name, top))
            members.append((inner, m))
        for inner, m in members:
            target = os.path.join(into, inner)
            if m.isdir():
                os.makedirs(target, exist_ok=True)
                continue
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with t.extractfile(m) as src, open(target, 'wb') as out:
                shutil.copyfileobj(src, out, CHUNK)


def _tree(root):
    out = []
    for r, _, files in os.walk(root):
        out += [os.path.relpath(os.path.join(r, f), root).replace(os.sep, '/') for f in files]
    return set(out)


def models_extras(work, spec):
    """{path: sha256} of the extras in an extracted models tree, each checked by its rule; Refused when a file is neither
    listed in model-artifacts.json nor a committed extra, or a committed extra is missing or wrong."""
    listed = install.load_manifest(spec['manifest'])
    extras = spec['extras']
    have = _tree(work)
    stray = sorted(have - set(listed) - set(extras))
    if stray:
        raise Refused('the models archive holds files model-artifacts.json does not list and that are not committed extras: %s'
                      % ', '.join(stray[:5]))
    missing = sorted(set(extras) - have)
    if missing:
        raise Refused('the models archive lacks the committed extras %s' % ', '.join(missing))
    export = {k for k, v in extras.items() if v == 'export'}
    sums = {}
    if export:
        sums_rel = M5_EXPORT_DIR + 'SHA256SUMS'
        if sums_rel not in export:
            raise Refused('the M5 reference export extras name no SHA256SUMS')
        sums = parse_sums(os.path.join(work, sums_rel), sums_rel)
        if {M5_EXPORT_DIR + n for n in sums} != export - {sums_rel}:
            raise Refused('%s does not list exactly the export files %s' % (sums_rel, sorted(export - {sums_rel})))
    out = {}
    for rel, rule in sorted(extras.items()):
        got = common.sha256_file(os.path.join(work, rel))
        if _HEX.fullmatch(rule) and got != rule:
            raise Refused('%s is not the documented file (sha256 %s, documented %s)' % (rel, got[:12], rule[:12]))
        if rule == 'export' and rel != M5_EXPORT_DIR + 'SHA256SUMS' and sums.get(rel[len(M5_EXPORT_DIR):]) != got:
            raise Refused('%s differs from the M5 reference export SHA256SUMS' % rel)
        out[rel] = got
    return out


def dataset_files(work):
    """{path: sha256} of an extracted dataset tree, every file checked against the archive's own SHA256SUMS, which must
    list every file but itself."""
    if not os.path.isfile(os.path.join(work, 'SHA256SUMS')):
        raise Refused('the dataset archive has no SHA256SUMS')
    sums = parse_sums(os.path.join(work, 'SHA256SUMS'), 'the dataset SHA256SUMS')
    have = _tree(work) - {'SHA256SUMS'}
    if have != set(sums):
        raise Refused('the dataset SHA256SUMS and the archive differ: unlisted %s, missing %s' % (
            sorted(have - set(sums))[:5], sorted(set(sums) - have)[:5]))
    bad = sorted(rel for rel, h in sums.items() if common.sha256_file(os.path.join(work, rel)) != h)
    if bad:
        raise Refused('dataset files differ from the archive SHA256SUMS: %s' % ', '.join(bad[:5]))
    return dict(sums, SHA256SUMS=common.sha256_file(os.path.join(work, 'SHA256SUMS')))


# ----------------------------------------------------------------------------------------------------------- install
def check_destination(dest, files):
    """Refused unless ODYS may write `files` into `dest` (install._protected, no symbolic link on the way). Run before
    anything is fetched or staged."""
    why = install._protected(dest)
    if why:
        raise Refused('the destination %s is protected, nothing is fetched or written: %s' % (dest, why))
    links = install._links_inside(dest, files)
    if links:
        raise Refused('the destination %s holds a symbolic link on the way to its files (%s): nothing is fetched or written'
                      % (dest, ', '.join(links[:5])))


def check_dataset_destination(dest, files=None):
    """check_destination for the dataset root. Its own SHA256SUMS marks an installed dataset root as sealed evidence, so a
    root that holds exactly a complete dataset install (that SHA256SUMS lists every other file and each one matches) and
    is not itself inside protected ground passes: the identical archive then reports it already installed, and the
    installer refuses any other one (nothing is written into it)."""
    try:
        check_destination(dest, files or {})
    except Refused:
        if install._protected(os.path.dirname(dest)) or os.path.islink(dest) or not _is_dataset_install(dest):
            raise


def _is_dataset_install(dest):
    try:
        dataset_files(dest)
        return True
    except (Refused, OSError):
        return False


def _staging(dest, prefix):
    """A fresh directory beside `dest` (in its parent), never beside a caller's file."""
    parent = os.path.dirname(dest)
    os.makedirs(parent, exist_ok=True)
    return tempfile.mkdtemp(prefix=prefix, dir=parent)


def _install_models(archive, spec, dest, log):
    work = _staging(dest, '.odys-release-')
    try:
        extract(archive, work, spec['top_dir'])
        extra = models_extras(work, spec)
        return install.install(work, dest, spec['manifest'], log=log, extra=extra)
    finally:
        shutil.rmtree(work, ignore_errors=True)


def _install_dataset(archive, spec, dest, log):
    work = _staging(dest, '.odys-release-')
    try:
        extract(archive, work, spec['top_dir'])
        files = dataset_files(work)
        st = install.status(dest, files=files)
        if st['ready']:                                     # already installed exactly (its SHA256SUMS protects the root)
            return {'model_root': dest, 'files': len(files), 'copied': 0, 'already_installed': len(files), 'ready': True}
        why = install._protected(dest)
        if why:                                             # an earlier, different dataset install: never written into
            raise Refused('the dataset root %s is protected and holds a different dataset (%s): nothing was written; '
                          'move it aside to install this release' % (dest, why))
        return install.install(work, dest, None, log=log, files=files)
    finally:
        shutil.rmtree(work, ignore_errors=True)


def _refusing_os_errors(what, fn):
    try:
        return fn()
    except OSError as e:
        raise Refused('%s failed (%s: %s): nothing was installed' % (what, type(e).__name__, e)) from None


def _downloadable(spec):
    if spec['status'] not in DOWNLOADABLE:
        raise Unpublished('the release %s is %s: nothing is downloaded' % (spec['tag'], spec['status'] or 'missing'))


class Release:
    """One setup run against the release: the gh asset listing and the verified SHA256SUMS are read once."""

    def __init__(self, url=None, log=print, release_path=None):
        self.spec = load_release(release_path)
        self.base = (url or release_url(self.spec)).rstrip('/')
        self.log = log
        self.gh = github_release(self.base)           # an option-like owner, repository or tag is refused here
        self._ids = None
        self._sums = None

    def _gh_ids(self):
        if self._ids is None:
            self._ids = gh_release_assets(self.gh[0], self.gh[1], self.log) if self.gh and gh_usable() else {}
        return self._ids

    def _fetch_verified(self, want, stage):
        path = fetch(self.base, want, stage, self.log, self._gh_ids(), self.gh and self.gh[0])
        verify_asset(path, want)
        return path

    def sums(self, stage):
        """The release's SHA256SUMS, verified against its committed size and sha256."""
        if self._sums is None:
            path = self._fetch_verified(self.spec['sums'], stage)
            self._sums = parse_sums(path, 'the release SHA256SUMS')
            os.remove(path)
        return self._sums

    def _download(self, want, dest, install_fn, files, check=check_destination):
        _downloadable(self.spec)
        dest = os.path.abspath(os.path.expanduser(dest))

        def run():
            check(dest, files)
            stage = _staging(dest, '.odys-download-')
            try:
                listed = self.sums(stage).get(want['name'])
                if listed != want['sha256']:
                    raise Refused('the release SHA256SUMS lists %s as %s, not the committed %s: refused' % (
                        want['name'], (listed or 'nothing')[:12], want['sha256'][:12]))
                path = self._fetch_verified(want, stage)
                self.log('  %s: size and sha256 match the committed values and the release SHA256SUMS' % want['name'])
                return install_fn(path, want, dest, self.log)
            finally:
                shutil.rmtree(stage, ignore_errors=True)
        return _refusing_os_errors('downloading %s' % want['name'], run)

    def models(self, dest):
        spec = self.spec['models']
        check_roots(dest, configured_dataset_root())
        return self._download(spec, dest, _install_models, install.load_manifest(spec['manifest']))

    def dataset(self, dest, model_root):
        dest = check_dataset_root(dest)
        check_roots(model_root, dest)
        return self._download(self.spec['dataset'], dest, _install_dataset, {}, check_dataset_destination)


def install_models_archive(archive, dest, log=print, release_path=None):
    """A local copy of the models archive: the same checks as a download; the caller's file is never deleted and nothing
    is written beside it."""
    spec = load_release(release_path)['models']
    dest = os.path.abspath(os.path.expanduser(dest))
    archive = os.path.abspath(os.path.expanduser(archive))

    check_roots(dest, configured_dataset_root())

    def run():
        check_destination(dest, install.load_manifest(spec['manifest']))
        verify_asset(archive, spec, delete=False)
        return _install_models(archive, spec, dest, log)
    return _refusing_os_errors('installing %s' % spec['name'], run)


def install_dataset_archive(archive, dest, model_root, log=print, release_path=None):
    """A local copy of the dataset archive, into the dataset root (never inside the model root)."""
    spec = load_release(release_path)['dataset']
    dest = os.path.abspath(os.path.expanduser(dest))
    archive = os.path.abspath(os.path.expanduser(archive))
    dest = check_dataset_root(dest)
    check_roots(model_root, dest)

    def run():
        check_dataset_destination(dest)
        verify_asset(archive, spec, delete=False)
        return _install_dataset(archive, spec, dest, log)
    return _refusing_os_errors('installing %s' % spec['name'], run)
