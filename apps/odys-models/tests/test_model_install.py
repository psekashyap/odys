"""Installing the model artifacts from a path: every file is checked against the committed manifest, all or nothing (stdlib).

  python3 -I -B apps/odys-models/tests/test_model_install.py
"""
import contextlib
import hashlib
import io
import json
import os
import shutil
import stat
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from odys_models import common, install  # noqa: E402

FILES = {'research/manifests/SIX-STREAM-INVENTORY.json': None,
         'research/ml5/ML2B/artifacts/detector.joblib': b'weights',
         'research/ml5/ML2B/src/model.py': b'def score(x):\n    return x\n',
         'apps/odys-models/parity/m5-shadow-computational/SHA256SUMS': b'evidence\n'}


def sha(b):
    return hashlib.sha256(b).hexdigest()


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-install-')
        self.src = os.path.join(self.d, 'export')
        self.dest = os.path.join(self.d, 'models')
        inv = {'streams': [{'stream': 'M1', 'all_files': {'detector.joblib': {
            'repo_path': 'research/ml5/ML2B/artifacts/detector.joblib', 'sha256': sha(b'weights')}}}]}
        self.content = dict(FILES)
        self.content['research/manifests/SIX-STREAM-INVENTORY.json'] = json.dumps(inv).encode()
        custody = 'repo_path\tsha256\n' + ''.join('%s\t%s\n' % (r, sha(b)) for r, b in self.content.items()
                                                   if r.startswith('research/ml5/'))
        self.content['research/manifests/CUSTODY-MANIFEST.tsv'] = custody.encode()
        for rel, b in self.content.items():
            p = os.path.join(self.src, rel)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, 'wb') as fh:
                fh.write(b)
        self.manifest = os.path.join(self.d, 'model-artifacts.json')
        self.write_manifest({r: sha(b) for r, b in self.content.items()})

    def tearDown(self):
        for root, dirs, files in os.walk(self.d):
            for n in dirs + files:
                os.chmod(os.path.join(root, n), 0o700)
        shutil.rmtree(self.d)

    def write_manifest(self, files):
        with open(self.manifest, 'w') as fh:
            json.dump({'schema': install.SCHEMA, 'files': files}, fh)

    def install(self, **kw):
        return install.install(kw.get('source', self.src), kw.get('dest', self.dest), self.manifest, log=lambda *_: None)

    def installed(self):
        out = []
        for root, _, files in os.walk(self.dest):
            out += [os.path.relpath(os.path.join(root, f), self.dest) for f in files]
        return sorted(out)


class Install(Base):
    def test_every_file_is_copied_read_only_and_the_root_is_ready(self):
        r = self.install()
        self.assertEqual((r['copied'], r['already_installed'], r['ready']), (len(self.content), 0, True))
        self.assertEqual(self.installed(), sorted(self.content))
        for rel, b in self.content.items():
            p = os.path.join(self.dest, rel)
            with open(p, 'rb') as fh:
                self.assertEqual(fh.read(), b)
            self.assertFalse(os.stat(p).st_mode & (stat.S_IWUSR | stat.S_IWGRP | stat.S_IWOTH), rel)
        s = install.status(self.dest, self.manifest)
        self.assertEqual((s['ready'], s['ok'], s['missing'], s['mismatched']), (True, len(self.content), [], []))

    def test_a_second_install_keeps_what_is_right(self):
        self.install()
        r = self.install()
        self.assertEqual((r['copied'], r['already_installed'], r['ready']), (0, len(self.content), True))

    def test_one_differing_file_refuses_the_whole_install(self):
        with open(os.path.join(self.src, 'research/ml5/ML2B/artifacts/detector.joblib'), 'wb') as fh:
            fh.write(b'other weights')
        with self.assertRaisesRegex(install.Refused, '1 of 5 .*nothing was installed'):
            self.install()
        self.assertEqual(self.installed(), [])

    def test_a_missing_file_or_a_symlink_refuses(self):
        os.unlink(os.path.join(self.src, 'research/ml5/ML2B/src/model.py'))
        with self.assertRaisesRegex(install.Refused, 'nothing was installed'):
            self.install()
        os.symlink(os.path.join(self.src, 'research/manifests/CUSTODY-MANIFEST.tsv'),
                   os.path.join(self.src, 'research/ml5/ML2B/src/model.py'))
        self.assertIn(('research/ml5/ML2B/src/model.py', 'MISSING'),
                      install.check_tree(self.src, install.load_manifest(self.manifest)))
        with self.assertRaises(install.Refused):
            self.install()
        self.assertEqual(self.installed(), [])

    def test_a_tampered_installed_file_is_reported_and_replaced(self):
        self.install()
        p = os.path.join(self.dest, 'research/ml5/ML2B/src/model.py')
        os.chmod(p, 0o600)
        with open(p, 'wb') as fh:
            fh.write(b'changed')
        s = install.status(self.dest, self.manifest)
        self.assertEqual((s['ready'], s['mismatched']), (False, ['research/ml5/ML2B/src/model.py']))
        r = self.install()
        self.assertEqual((r['copied'], r['ready']), (1, True))

    def test_files_outside_the_manifest_are_not_copied(self):
        with open(os.path.join(self.src, 'research', 'stray.txt'), 'w') as fh:
            fh.write('not listed')
        self.install()
        self.assertNotIn('research/stray.txt', self.installed())

    def test_the_model_root_is_never_inside_the_checkout(self):
        with self.assertRaisesRegex(install.Refused, 'inside this repository'):
            self.install(dest=os.path.join(common.REPO, 'research'))

    def test_a_protected_destination_is_refused(self):
        for mark in ('STORE.json', 'SHA256SUMS', 'RUN-LEDGER.jsonl'):        # a Factory store, sealed evidence, recorded outputs
            with self.subTest(mark=mark):
                tree = os.path.join(self.d, 'protected-' + mark)
                os.makedirs(tree)
                open(os.path.join(tree, mark), 'w').close()
                with self.assertRaisesRegex(install.Refused, 'protected'):
                    self.install(dest=os.path.join(tree, 'models'))
                self.assertFalse(os.path.exists(os.path.join(tree, 'models')))

    def test_a_symlinked_directory_inside_the_model_root_is_refused(self):
        elsewhere = os.path.join(self.d, 'elsewhere')
        os.makedirs(elsewhere)
        os.makedirs(os.path.join(self.dest, 'research'))
        os.symlink(elsewhere, os.path.join(self.dest, 'research', 'ml5'))
        with self.assertRaisesRegex(install.Refused, 'symbolic link'):
            self.install()
        self.assertEqual(os.listdir(elsewhere), [])
        self.assertEqual(self.installed(), [])

    def test_a_failed_copy_changes_nothing_and_leaves_no_staging(self):
        real, calls = install.shutil.copyfile, []

        def flaky(src, dst):
            calls.append(src)
            if len(calls) == 3:
                raise OSError('disk full')
            return real(src, dst)

        install.shutil.copyfile = flaky
        try:
            with self.assertRaises(OSError):
                self.install()
        finally:
            install.shutil.copyfile = real
        self.assertEqual(self.installed(), [])
        self.assertEqual(self.install()['ready'], True)
        self.assertFalse([n for n in os.listdir(self.dest) if n.startswith('.install')])

    def test_an_empty_manifest_refuses_and_says_how_to_produce_it(self):
        self.write_manifest({})
        with self.assertRaisesRegex(install.Refused, 'lists no artifact yet.*manifest --from'):
            self.install()
        self.assertFalse(install.status(self.dest, self.manifest)['ready'])

    def test_a_malformed_manifest_is_refused(self):
        for files in ({'../escape': sha(b'x')}, {'/abs/path': sha(b'x')}, {'a//b': sha(b'x')}, {'ok/path': 'not-a-hash'}):
            self.write_manifest(files)
            with self.assertRaises(install.Refused, msg=files):
                install.load_manifest(self.manifest)
        with open(self.manifest, 'w') as fh:
            json.dump({'schema': 'other', 'files': {}}, fh)
        with self.assertRaisesRegex(install.Refused, 'is not an'):
            install.load_manifest(self.manifest)
        with open(self.manifest, 'w') as fh:
            json.dump([], fh)
        with self.assertRaisesRegex(install.Refused, 'is not an'):
            install.load_manifest(self.manifest)


class Manifest(Base):
    def test_the_manifest_of_a_tree_lists_what_custody_and_inventory_name_and_installs(self):
        out = os.path.join(self.d, 'produced.json')
        doc = install.write_manifest(self.src, out)
        self.assertEqual(doc['files'], {r: sha(b) for r, b in self.content.items()})
        self.manifest = out
        self.assertTrue(self.install()['ready'])

    def test_a_file_that_differs_from_its_custody_or_inventory_hash_is_refused(self):
        with open(os.path.join(self.src, 'research/ml5/ML2B/src/model.py'), 'ab') as fh:
            fh.write(b'# changed\n')
        with self.assertRaisesRegex(install.Refused, 'differs from its custody hash'):
            install.build_manifest(self.src)

    def test_the_command_reports_refusal_with_exit_2(self):
        self.write_manifest({})
        err = io.StringIO()
        with contextlib.redirect_stderr(err), contextlib.redirect_stdout(io.StringIO()):
            install.MANIFEST, saved = self.manifest, install.MANIFEST
            try:
                rc = install.main(['install', '--from', self.src, '--to', self.dest])
            finally:
                install.MANIFEST = saved
        self.assertEqual(rc, 2)
        self.assertIn('refused:', err.getvalue())


class Committed(unittest.TestCase):
    def test_the_committed_manifest_is_well_formed_and_lists_only_model_data(self):
        files = install.load_manifest()
        roots = ('research/', 'docs/odys-integration/m5-export/', 'apps/odys-models/parity/')
        self.assertEqual([r for r in files if not r.startswith(roots)], [])
        self.assertFalse([r for r in files if r.endswith('GOLDEN-PARITY.json')])   # produced on the scoring host


if __name__ == '__main__':
    unittest.main()
