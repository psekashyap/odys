"""Release assets: fetch the model bundle and the dataset from the GitHub release, verify, install (stdlib).

Each asset is one .tar.gz named, with its sha256 and size, in the `release` entry of a manifest committed in the
repository: apps/odys-models/model-artifacts.json (the model bundle) and apps/odys-models/dataset-artifacts.json (the
dataset). The same manifest lists, under `files`, the content hash of every file inside the asset. Nothing is used
before both checks pass:

  1. the asset file: its size and sha256 equal the `release` entry. A download that grows past the committed size is
     stopped; a file that differs is deleted and refused;
  2. the files inside: the archive holds regular files and directories only, each below the archive root; they are
     extracted into a staging directory and installed by install.install, which copies them only when every listed file
     hashes to its committed value (all or nothing).

A manifest whose `release.status` is not `published` names no asset hash: the download is refused before anything is
fetched, and the owner fills `sha256` and `size` when publishing the release. No hash is ever guessed.

Where the asset comes from: the release URL, one config value ($ODYS_RELEASE_URL, default DEFAULT_RELEASE_URL), with
the asset name appended. For a github.com release URL, `gh release download` is used when gh holds a login (GH_TOKEN or
GITHUB_TOKEN, or a github.com entry in gh's hosts.yml; nothing is asked of the network to decide); otherwise, or when gh
fails, plain HTTPS through urllib (the system CA bundle, the proxy of the environment). A local copy of an asset
(`odys setup --models <file>`) goes through the same two checks.
"""
import os
import re
import shutil
import ssl
import subprocess
import tarfile
import tempfile
import urllib.parse
import urllib.request

from . import common, install

RELEASE_URL_ENV = 'ODYS_RELEASE_URL'
DEFAULT_RELEASE_URL = 'https://github.com/psekashyap/odys/releases/download/v1.0.0'
DATASET_MANIFEST = os.path.join(common.APP_DIR, 'dataset-artifacts.json')
DATASET_ROOT_ENV = 'ODYS_DATASET_ROOT'
DEFAULT_DATASET_ROOT = '~/.odys/dataset'
_GITHUB = re.compile(r'https://github\.com/([A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+)/releases/download/([^/]+)')
_ASSET = re.compile(r'[A-Za-z0-9][A-Za-z0-9._+-]*')
CHUNK = 1 << 20


class Refused(install.Refused):
    pass


class Unpublished(Refused):
    """The manifest's release entry names no asset hash yet: nothing was fetched."""


def release_url():
    """The base URL the asset names are appended to."""
    return (os.environ.get(RELEASE_URL_ENV) or DEFAULT_RELEASE_URL).rstrip('/')


def dataset_root():
    return os.path.abspath(os.path.expanduser(os.environ.get(DATASET_ROOT_ENV) or DEFAULT_DATASET_ROOT))


def github_release(url):
    """('owner/repo', tag) of a github.com release download URL, or None."""
    m = _GITHUB.fullmatch(url.rstrip('/'))
    return (m.group(1), urllib.parse.unquote(m.group(2))) if m else None


def release_asset(manifest):
    """{'asset', 'sha256', 'size'} of a manifest's published release entry, or Refused (nothing fetched)."""
    install.load_manifest(manifest)                 # the manifest is one, whatever its release entry says
    doc = common.read_json(manifest)
    rel = doc.get('release') if isinstance(doc.get('release'), dict) else {}
    name = os.path.relpath(manifest, common.REPO)
    if rel.get('status') != 'published':
        raise Unpublished('the release entry of %s is %s: no asset hash is committed yet, so nothing is downloaded. The hashes '
                      'come from the owner\'s packaging run: the owner fills release.sha256 and release.size (and the hash '
                      'of every file under `files`) when publishing the release; until then install a local copy (odys '
                      'setup --models <path>)' % (name, rel.get('status') or 'missing'))
    asset, sha, size = rel.get('asset'), rel.get('sha256'), rel.get('size')
    if not (isinstance(asset, str) and _ASSET.fullmatch(asset)):
        raise Refused('%s: release.asset %r is not a plain file name' % (name, asset))
    if not (isinstance(sha, str) and re.fullmatch('[0-9a-f]{64}', sha)):
        raise Refused('%s: release.sha256 is not a sha256' % name)
    if not (type(size) is int and size > 0):
        raise Refused('%s: release.size is not a positive integer' % name)
    return {'asset': asset, 'sha256': sha, 'size': size}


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


def gh_fetch(repo, tag, asset, into, log):
    argv = ['gh', 'release', 'download', tag, '--repo', repo, '--pattern', asset, '--dir', into]
    log('  $ ' + ' '.join(argv))
    try:
        p = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, timeout=3600)
    except (OSError, subprocess.SubprocessError) as e:
        log('  gh: %s' % type(e).__name__)
        return False
    for line in p.stdout.splitlines()[-5:]:
        log('    ' + line)
    return p.returncode == 0 and os.path.isfile(os.path.join(into, asset))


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


def fetch(base, asset, into, size, log):
    """The path of the fetched asset file in `into` (not yet verified)."""
    path = os.path.join(into, asset)
    gh = github_release(base)
    if gh and gh_usable():
        if gh_fetch(gh[0], gh[1], asset, into, log):
            return path
        log('  gh could not download %s; trying plain HTTPS' % asset)
        if os.path.exists(path):
            os.remove(path)
    try:
        https_fetch(base + '/' + urllib.parse.quote(asset), path, size, log)
    except Refused:
        raise
    except (OSError, ValueError) as e:            # urllib.error.URLError is an OSError
        raise Refused('%s could not be downloaded from %s (%s: %s)' % (asset, base, type(e).__name__, e)) from None
    return path


def verify_asset(path, want, delete=True):
    """Refused unless the file has the committed size and sha256. A refused download is deleted (`delete`)."""
    size = os.path.getsize(path)
    why = None
    if size != want['size']:
        why = 'size %d, the manifest says %d' % (size, want['size'])
    elif common.sha256_file(path) != want['sha256']:
        why = 'sha256 differs from the manifest'
    if why:
        if delete:
            os.remove(path)
        raise Refused('%s: %s: refused%s' % (want['asset'], why, ', the file was deleted' if delete else ''))


def extract(archive, into):
    """Extract regular files and directories, each below `into`; anything else (a link, a device, a path outside) is
    refused before a byte is written."""
    try:
        _extract(archive, into)
    except (tarfile.TarError, EOFError, OSError) as e:
        raise Refused('the archive cannot be read (%s: %s)' % (type(e).__name__, e)) from None


def _extract(archive, into):
    with tarfile.open(archive, 'r:gz') as t:
        members = t.getmembers()
        for m in members:
            if not (m.isreg() or m.isdir()) or not install._safe_rel(m.name.rstrip('/')):
                raise Refused('the archive holds %r, which is not a regular file or directory below its root' % m.name)
        for m in members:
            target = os.path.join(into, m.name)
            if m.isdir():
                os.makedirs(target, exist_ok=True)
                continue
            os.makedirs(os.path.dirname(target), exist_ok=True)
            with t.extractfile(m) as src, open(target, 'wb') as out:
                shutil.copyfileobj(src, out, CHUNK)


def _install_verified(path, manifest, dest, log):
    work = tempfile.mkdtemp(prefix='.odys-release-', dir=os.path.dirname(path))
    try:
        extract(path, work)
        return install.install(work, dest, manifest, log=log)
    finally:
        shutil.rmtree(work, ignore_errors=True)


def install_archive(path, manifest, dest, log=print):
    """A local copy of a release asset: the same checks as a download; the caller's file is never deleted."""
    want = release_asset(manifest)
    verify_asset(path, want, delete=False)
    return _install_verified(os.path.abspath(path), manifest, dest, log)


def download_and_install(manifest, dest, url=None, log=print):
    """Fetch the manifest's release asset, verify it, install its files into `dest`. Refused (or install.Refused) on any
    difference; nothing downloaded is left behind."""
    want = release_asset(manifest)
    base = (url or release_url()).rstrip('/')
    dest = os.path.abspath(os.path.expanduser(dest))
    parent = os.path.dirname(dest)
    os.makedirs(parent, exist_ok=True)
    stage = tempfile.mkdtemp(prefix='.odys-download-', dir=parent)
    try:
        path = fetch(base, want['asset'], stage, want['size'], log)
        verify_asset(path, want)
        log('  %s: size and sha256 match %s' % (want['asset'], os.path.relpath(manifest, common.REPO)))
        return _install_verified(path, manifest, dest, log)
    finally:
        shutil.rmtree(stage, ignore_errors=True)
