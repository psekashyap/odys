"""Release assets: the model bundle and the dataset are fetched from the release (gh or plain HTTPS), verified against the
committed manifests (sha256 and size) before use, then installed file by file (stdlib, no network: a local HTTP server
on 127.0.0.1 and a fake gh on PATH).

  python3 -I -B apps/odys-models/tests/test_release_download.py
"""
import functools
import hashlib
import http.server
import io
import json
import os
import shutil
import stat
import sys
import tarfile
import tempfile
import threading
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from odys_models import common, install, release  # noqa: E402

ASSET = 'odys-models-v1.0.0.tar.gz'
FILES = {'research/manifests/SIX-STREAM-INVENTORY.json': b'{"streams": []}',
         'research/ml5/ML2B/artifacts/detector.joblib': b'weights'}


def sha(b):
    return hashlib.sha256(b).hexdigest()


def tar_gz(members):
    """The bytes of a .tar.gz holding {name: bytes} as regular files."""
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode='w:gz') as t:
        for name, b in members.items():
            ti = tarfile.TarInfo(name)
            ti.size = len(b)
            t.addfile(ti, io.BytesIO(b))
    return buf.getvalue()


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-release-')
        self.dest = os.path.join(self.d, 'models')
        self.served = os.path.join(self.d, 'served')
        self.fixtures = os.path.join(self.d, 'fixtures')       # fake gh, its asset, local copies: never leftovers
        os.makedirs(os.path.join(self.served, 'download', 'v1.0.0'))
        os.makedirs(self.fixtures)
        self.archive = tar_gz(FILES)
        self.manifest = os.path.join(self.d, 'model-artifacts.json')
        self.write_manifest()
        self.env = mock.patch.dict(os.environ, {'no_proxy': '127.0.0.1,localhost', 'NO_PROXY': '127.0.0.1,localhost'})
        self.env.start()
        for k in ('GH_TOKEN', 'GITHUB_TOKEN', release.RELEASE_URL_ENV):
            os.environ.pop(k, None)
        os.environ['GH_CONFIG_DIR'] = os.path.join(self.d, 'gh-config')     # no gh login unless a test makes one

    def tearDown(self):
        self.env.stop()
        for root, dirs, files in os.walk(self.d):
            for n in dirs + files:
                os.chmod(os.path.join(root, n), 0o700)
        shutil.rmtree(self.d)

    def write_manifest(self, status='published', asset_bytes=None, files=None, **over):
        b = self.archive if asset_bytes is None else asset_bytes
        rel = {'status': status, 'asset': ASSET, 'sha256': sha(b), 'size': len(b)}
        if status != 'published':
            rel.update(sha256=None, size=None)
        rel.update(over)
        with open(self.manifest, 'w') as fh:
            json.dump({'schema': install.SCHEMA, 'release': rel,
                       'files': files if files is not None else {r: sha(b) for r, b in FILES.items()}}, fh)

    def serve(self, body):
        with open(os.path.join(self.served, 'download', 'v1.0.0', ASSET), 'wb') as fh:
            fh.write(body)
        handler = functools.partial(QuietHandler, directory=self.served)
        srv = http.server.ThreadingHTTPServer(('127.0.0.1', 0), handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        return 'http://127.0.0.1:%d/download/v1.0.0' % srv.server_address[1]

    def download(self, url, log=None):
        return release.download_and_install(self.manifest, self.dest, url=url, log=(log.append if log is not None else lambda *_: None))

    def installed(self):
        out = []
        for root, _, files in os.walk(self.dest):
            out += [os.path.relpath(os.path.join(root, f), self.dest) for f in files]
        return sorted(out)

    def leftovers(self):
        """Every file under the test directory outside the served copy and the model root (partial downloads, staging)."""
        out = []
        for root, _, files in os.walk(self.d):
            if root.startswith((self.served, self.dest, self.fixtures)):
                continue
            out += [os.path.join(root, f) for f in files if os.path.join(root, f) != self.manifest]
        return out


class QuietHandler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *_):
        pass


class Manifests(Base):
    def test_an_unpublished_manifest_refuses_before_anything_is_fetched(self):
        self.write_manifest(status='unpublished')
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Unpublished) as cm:          # a Refused that setup reports as not downloaded
                self.download('http://127.0.0.1:9/never')
        self.assertIsInstance(cm.exception, release.Refused)
        self.assertIn('unpublished', str(cm.exception))
        self.assertIn('owner', str(cm.exception))
        self.assertFalse(os.path.exists(self.dest))

    def test_a_published_entry_without_a_hash_or_size_is_refused(self):
        for over in ({'sha256': 'abc'}, {'size': -1}, {'size': '12'}, {'asset': '../x.tar.gz'}):
            self.write_manifest(**over)
            with self.assertRaises(release.Refused, msg=over):
                release.release_asset(self.manifest)

    def test_the_committed_manifests_name_no_invented_hash(self):
        for path in (install.MANIFEST, release.DATASET_MANIFEST):
            with open(path) as fh:
                rel = json.load(fh)['release']
            self.assertEqual((rel['status'], rel['sha256'], rel['size']), ('unpublished', None, None), path)
            self.assertTrue(rel['asset'].endswith('.tar.gz'), path)
            with self.assertRaises(release.Refused) as cm:
                release.release_asset(path)
            self.assertIn('owner', str(cm.exception))

    def test_the_dataset_manifest_has_the_shape_of_the_model_manifest(self):
        with open(release.DATASET_MANIFEST) as fh:
            doc = json.load(fh)
        with open(install.MANIFEST) as fh:
            model = json.load(fh)
        self.assertEqual(sorted(doc), sorted(model))
        self.assertEqual(sorted(doc), ['files', 'release', 'schema', 'statement'])
        self.assertEqual(install.load_manifest(release.DATASET_MANIFEST), {})      # no dataset file hash is invented

    def test_the_release_url_is_one_configurable_value(self):
        self.assertEqual(release.release_url(), 'https://github.com/psekashyap/odys/releases/download/v1.0.0')
        os.environ[release.RELEASE_URL_ENV] = 'https://mirror.example/odys/v9/'
        self.assertEqual(release.release_url(), 'https://mirror.example/odys/v9')
        self.assertEqual(release.github_release('https://github.com/psekashyap/odys/releases/download/v1.0.0'), ('psekashyap/odys', 'v1.0.0'))
        self.assertIsNone(release.github_release('https://mirror.example/odys/v9'))

    def test_write_manifest_keeps_the_release_entry(self):
        src = os.path.join(self.d, 'tree')
        inv = os.path.join(src, install.INVENTORY_REL)
        os.makedirs(os.path.dirname(inv))
        with open(inv, 'w') as fh:
            fh.write('{"streams": []}')
        with open(os.path.join(src, install.CUSTODY_REL), 'w') as fh:
            fh.write('repo_path\tsha256\n')
        install.write_manifest(src, self.manifest)
        with open(self.manifest) as fh:
            self.assertEqual(json.load(fh)['release']['asset'], ASSET)


class Https(Base):
    def test_a_download_is_verified_extracted_and_installed(self):
        log = []
        r = self.download(self.serve(self.archive), log)
        self.assertTrue(r['ready'])
        self.assertEqual(self.installed(), sorted(FILES))
        self.assertTrue(any('https' in x.lower() or 'http' in x for x in log), log)
        self.assertEqual(self.leftovers(), [])

    def test_an_archive_packed_with_tar_c_dot_installs(self):
        import subprocess
        tree = os.path.join(self.fixtures, 'tree')
        for rel, b in FILES.items():
            os.makedirs(os.path.dirname(os.path.join(tree, rel)), exist_ok=True)
            with open(os.path.join(tree, rel), 'wb') as fh:
                fh.write(b)
        asset = os.path.join(self.fixtures, 'packed.tar.gz')
        subprocess.run(['tar', '-C', tree, '-czf', asset, '.'], check=True)
        with open(asset, 'rb') as fh:
            body = fh.read()
        names = tarfile.open(asset).getnames()
        self.assertIn('.', names)                                      # the root entry and './' names, as tar writes them
        self.assertTrue(all(n == '.' or n.startswith('./') for n in names), names)
        self.write_manifest(asset_bytes=body)
        self.assertTrue(self.download(self.serve(body))['ready'])
        self.assertEqual(self.installed(), sorted(FILES))

    def test_a_dot_dot_after_a_dot_slash_is_still_refused(self):
        evil = tar_gz({'./../escape': b'x'})
        self.write_manifest(asset_bytes=evil)
        with self.assertRaises(release.Refused):
            self.download(self.serve(evil))

    def test_a_protected_model_root_is_refused_before_anything_is_fetched(self):
        os.makedirs(os.path.join(self.dest, '.git'))                   # a Git checkout: never written into
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Refused) as cm:
                self.download('http://127.0.0.1:9/never')
        self.assertIn('protected', str(cm.exception))
        self.assertEqual(self.leftovers(), [])

    def test_a_link_in_the_model_root_is_refused_before_anything_is_fetched(self):
        os.makedirs(self.dest)
        os.symlink(self.fixtures, os.path.join(self.dest, 'research'))
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Refused):
                self.download('http://127.0.0.1:9/never')

    def test_an_os_error_while_staging_is_a_refusal(self):
        with mock.patch.object(release.tempfile, 'mkdtemp', side_effect=PermissionError(13, 'Permission denied')):
            with self.assertRaises(release.Refused) as cm:
                self.download(self.serve(self.archive))
        self.assertIn('PermissionError', str(cm.exception))

    def test_a_hash_mismatch_refuses_and_deletes_the_partial_file(self):
        bad = bytearray(self.archive)
        bad[-1] ^= 0xFF                              # same size, other bytes
        with self.assertRaises(release.Refused) as cm:
            self.download(self.serve(bytes(bad)))
        self.assertIn('sha256', str(cm.exception))
        self.assertFalse(os.path.exists(self.dest))
        self.assertEqual(self.leftovers(), [])

    def test_a_larger_file_is_refused_at_the_committed_size(self):
        with self.assertRaises(release.Refused) as cm:
            self.download(self.serve(self.archive + b'more'))
        self.assertIn('size', str(cm.exception))
        self.assertEqual(self.leftovers(), [])

    def test_an_archive_whose_files_differ_from_the_manifest_installs_nothing(self):
        other = tar_gz(dict(FILES, **{'research/ml5/ML2B/artifacts/detector.joblib': b'other weights'}))
        self.write_manifest(asset_bytes=other)       # the asset is the published one, its content is not
        with self.assertRaises(install.Refused):
            self.download(self.serve(other))
        self.assertFalse(os.path.exists(os.path.join(self.dest, 'research')))
        self.assertEqual(self.leftovers(), [])

    def test_an_archive_member_outside_the_tree_is_refused(self):
        for name in ('../escape', '/abs/path', 'a/../../b'):
            evil = tar_gz({name: b'x'})
            self.write_manifest(asset_bytes=evil)
            with self.assertRaises(release.Refused, msg=name):
                self.download(self.serve(evil))
            self.assertFalse(os.path.exists(os.path.join(self.d, 'escape')))

    def test_a_link_in_the_archive_is_refused(self):
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode='w:gz') as t:
            ti = tarfile.TarInfo('research/link')
            ti.type, ti.linkname = tarfile.SYMTYPE, '/etc/passwd'
            t.addfile(ti)
        self.write_manifest(asset_bytes=buf.getvalue())
        with self.assertRaises(release.Refused):
            self.download(self.serve(buf.getvalue()))


class Gh(Base):
    def fake_gh(self, body, write=None):
        """A gh on PATH that records its arguments and writes `body` as the asset into --dir (or runs `write`, a shell
        command with $out set to the asset path)."""
        bindir = os.path.join(self.fixtures, 'bin')
        os.makedirs(bindir)
        src = os.path.join(self.fixtures, 'gh-asset')
        with open(src, 'wb') as fh:
            fh.write(body)
        self.gh_args = os.path.join(self.fixtures, 'gh-args')
        script = os.path.join(bindir, 'gh')
        with open(script, 'w') as fh:
            fh.write('#!/bin/sh\nprintf "%%s\\n" "$@" > %s\ndir=.\nwhile [ $# -gt 0 ]; do [ "$1" = --dir ] && dir=$2; shift; done\n'
                     'out="$dir/%s"\n%s\n' % (self.gh_args, ASSET, write or 'cp %s "$out"' % src))
        os.chmod(script, 0o755)
        os.environ['PATH'] = bindir + os.pathsep + os.environ.get('PATH', '')

    def test_gh_downloads_when_it_holds_a_login(self):
        self.fake_gh(self.archive)
        os.environ['GH_TOKEN'] = 'not-a-real-token'
        log = []
        r = release.download_and_install(self.manifest, self.dest, url='https://github.com/psekashyap/odys/releases/download/v1.0.0',
                                         log=log.append)
        self.assertTrue(r['ready'])
        with open(self.gh_args) as fh:
            args = fh.read().split('\n')
        self.assertEqual(args[:4], ['release', 'download', '--repo', 'psekashyap/odys'])
        self.assertEqual(args[-3:-1], ['--', 'v1.0.0'])                # the tag is positional, after --
        self.assertIn(ASSET, args)
        self.assertEqual(self.leftovers(), [])

    def test_a_url_part_that_would_be_a_gh_flag_is_refused(self):
        self.fake_gh(self.archive)
        os.environ['GH_TOKEN'] = 'not-a-real-token'
        for url in ('https://github.com/psekashyap/odys/releases/download/--output=x',
                    'https://github.com/-owner/odys/releases/download/v1.0.0',
                    'https://github.com/psekashyap/-repo/releases/download/v1.0.0'):
            with self.assertRaises(release.Refused, msg=url):
                release.download_and_install(self.manifest, self.dest, url=url, log=lambda *_: None)
        self.assertFalse(os.path.exists(self.gh_args))

    def test_gh_is_stopped_once_it_writes_past_the_committed_size(self):
        import time
        # 1 MB, far past the committed size, then a gh that does not exit on its own (bounded, so a missing cap cannot fill a disk)
        self.fake_gh(self.archive, write='head -c 1000000 /dev/zero > "$out"\nexec sleep 60')
        os.environ['GH_TOKEN'] = 'not-a-real-token'
        t0 = time.monotonic()
        with mock.patch.object(release, 'https_fetch', side_effect=AssertionError('no fallback after an oversize file')):
            with self.assertRaises(release.Refused) as cm:
                release.download_and_install(self.manifest, self.dest, url='https://github.com/psekashyap/odys/releases/download/v1.0.0',
                                             log=lambda *_: None)
        self.assertLess(time.monotonic() - t0, 30, 'gh was not stopped')
        self.assertIn('size', str(cm.exception))
        self.assertEqual(self.leftovers(), [])

    def test_a_gh_download_with_the_wrong_bytes_is_refused(self):
        self.fake_gh(self.archive + b'x')
        os.environ['GH_TOKEN'] = 'not-a-real-token'
        with mock.patch.object(release, 'https_fetch', side_effect=AssertionError('no fallback for a wrong file')):
            with self.assertRaises(release.Refused):
                release.download_and_install(self.manifest, self.dest, url='https://github.com/psekashyap/odys/releases/download/v1.0.0',
                                             log=lambda *_: None)
        self.assertEqual(self.leftovers(), [])

    def test_gh_without_a_login_is_not_used(self):
        self.fake_gh(self.archive)
        self.assertFalse(release.gh_usable())
        os.makedirs(os.environ['GH_CONFIG_DIR'])
        with open(os.path.join(os.environ['GH_CONFIG_DIR'], 'hosts.yml'), 'w') as fh:
            fh.write('github.com:\n    user: someone\n')
        self.assertTrue(release.gh_usable())

    def test_a_url_that_is_not_a_github_release_uses_plain_https_even_with_gh(self):
        self.fake_gh(self.archive)
        os.environ['GH_TOKEN'] = 'not-a-real-token'
        self.assertTrue(self.download(self.serve(self.archive))['ready'])
        self.assertFalse(os.path.exists(self.gh_args))


class LocalArchive(Base):
    def test_a_local_copy_of_the_asset_is_verified_like_a_download(self):
        p = os.path.join(self.fixtures, ASSET)
        with open(p, 'wb') as fh:
            fh.write(self.archive)
        self.assertTrue(release.install_archive(p, self.manifest, self.dest, log=lambda *_: None)['ready'])
        self.assertEqual(self.installed(), sorted(FILES))
        with open(p, 'ab') as fh:
            fh.write(b'x')
        shutil.rmtree(self.dest)
        with self.assertRaises(release.Refused):
            release.install_archive(p, self.manifest, self.dest, log=lambda *_: None)
        self.assertTrue(os.path.isfile(p), 'a local copy the caller owns is never deleted')
        self.assertFalse(os.path.exists(self.dest))

    def test_a_local_copy_in_a_read_only_directory_is_staged_elsewhere(self):
        ro = os.path.join(self.fixtures, 'read-only')
        os.makedirs(ro)
        p = os.path.join(ro, ASSET)
        with open(p, 'wb') as fh:
            fh.write(self.archive)
        real = tempfile.mkdtemp

        def mkdtemp(*a, **kw):                                       # root ignores modes, so the refusal is simulated
            if os.path.abspath(kw.get('dir') or '') == ro:
                raise PermissionError(13, 'Permission denied', ro)
            return real(*a, **kw)
        with mock.patch.object(release.tempfile, 'mkdtemp', side_effect=mkdtemp):
            self.assertTrue(release.install_archive(p, self.manifest, self.dest, log=lambda *_: None)['ready'])
        self.assertEqual(os.listdir(ro), [ASSET])


if __name__ == '__main__':
    unittest.main()
