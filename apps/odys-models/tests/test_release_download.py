"""Release assets: the model bundle and the dataset are fetched from the release (gh through the API for a draft, plain
HTTPS for a public release), verified against the committed values (size and sha256, and the release's SHA256SUMS)
before extraction, then installed: the models into the model root, the dataset into its own root (stdlib, no network:
a local HTTP server on 127.0.0.1 and a fake gh on PATH; every archive here is a fake with the real layouts).

  python3 -I -B apps/odys-models/tests/test_release_download.py
"""
import functools
import hashlib
import http.server
import io
import json
import os
import shutil
import subprocess
import sys
import tarfile
import tempfile
import threading
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from odys_models import common, install, release  # noqa: E402

TAG = 'data-v1'
MODELS, DATASET, SUMS = 'odys-models-v1.tar.gz', 'odys-dataset-day9-v1.tar.gz', 'SHA256SUMS'
TOP, DS_TOP = 'odys-models-v1', 'DAY9-ML-RICH-V1-v0077-20261107T1950Z'
MODEL_FILES = {'research/manifests/SIX-STREAM-INVENTORY.json': b'{"streams": []}',
               'research/ml5/ML2B/artifacts/detector.joblib': b'weights'}
CSV_REL = 'apps/odys-models/parity/inputs/DAY9-ML-RICH-FEATURES.csv'
EXPORT = 'docs/odys-integration/m5-export/M5-REFERENCE-EXPORT/'
ACCEPT = 'docs/odys-integration/m5-export/acceptance/ACCEPTANCE.md'
DATASET_FILES = {'README.md': b'readme\n',
                 'dataset/DAY9-ML-RICH-FEATURES.csv': b'episode_key,window_index,service,http_rps\n',
                 'original/dataset-v0077/labels.csv': b'episode_key,window_index,service,arm,phase,anomaly_label\n',
                 'original/dataset-v0077/grouped-splits.json': b'{"partitions": {}}\n'}     # fake label and split files


def sha(b):
    return hashlib.sha256(b).hexdigest()


def sums_text(files):
    return ''.join('%s  %s\n' % (sha(b), n) for n, b in sorted(files.items())).encode()


def tar_gz(members, top=None):
    """The bytes of a .tar.gz holding {name: bytes} as regular files, under `top/` when given."""
    buf = io.BytesIO()
    with tarfile.open(fileobj=buf, mode='w:gz') as t:
        if top:
            ti = tarfile.TarInfo(top)
            ti.type = tarfile.DIRTYPE
            t.addfile(ti)
        for name, b in members.items():
            ti = tarfile.TarInfo('%s/%s' % (top, name) if top else name)
            ti.size = len(b)
            t.addfile(ti, io.BytesIO(b))
    return buf.getvalue()


def model_extras():
    export = {'EXPORT-HEADER.json': b'{}\n', 'M5-D01-REFERENCE-SCORES.jsonl': b'[1]\n', 'M5-D02-REFERENCE-SCORES.jsonl': b'[2]\n'}
    out = {CSV_REL: b'episode_key,window_index,service,http_rps\nep,0,a,1\n', ACCEPT: b'# acceptance\n'}
    out.update({EXPORT + n: b for n, b in export.items()})
    out[EXPORT + 'SHA256SUMS'] = sums_text(export)
    return out


class Base(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.mkdtemp(prefix='odys-release-')
        self.home = os.path.join(self.d, 'home')
        self.dest = os.path.join(self.home, 'models')
        self.ds_dest = os.path.join(self.home, 'datasets', 'day9-v1')
        self.served = os.path.join(self.d, 'served')
        self.fixtures = os.path.join(self.d, 'fixtures')       # fake gh, manifests, local copies: never leftovers
        os.makedirs(os.path.join(self.served, 'download', TAG))
        os.makedirs(self.fixtures)
        self.extras = model_extras()
        self.models = tar_gz(dict(MODEL_FILES, **self.extras), TOP)
        ds = dict(DATASET_FILES)
        ds['SHA256SUMS'] = sums_text(DATASET_FILES)
        self.dataset = tar_gz(ds, DS_TOP)
        self.write_manifests()
        self.env = mock.patch.dict(os.environ, {'no_proxy': '127.0.0.1,localhost', 'NO_PROXY': '127.0.0.1,localhost'})
        self.env.start()
        for k in ('GH_TOKEN', 'GITHUB_TOKEN', release.RELEASE_URL_ENV):
            os.environ.pop(k, None)
        os.environ['GH_CONFIG_DIR'] = os.path.join(self.d, 'gh-config')     # no gh login unless a test makes one

    def tearDown(self):
        self.env.stop()
        for root, dirs, files in os.walk(self.d):
            for n in dirs + files:
                p = os.path.join(root, n)
                if not os.path.islink(p):
                    os.chmod(p, 0o700)
        shutil.rmtree(self.d)

    def write_manifests(self, status='published-pending', models=None, dataset=None, sums=None, csv_sha=None, **over):
        """Test manifests over the test archives, in the fixtures directory (never the committed ones)."""
        models = self.models if models is None else models
        dataset = self.dataset if dataset is None else dataset
        listed = {MODELS: sha(models), DATASET: sha(dataset)}
        self.sums = sums if sums is not None else sums_text({}).decode() + ''.join(
            '%s  %s\n' % (h, n) for n, h in listed.items())
        self.sums = self.sums.encode() if isinstance(self.sums, str) else self.sums
        self.model_manifest = os.path.join(self.fixtures, 'model-artifacts.json')
        with open(self.model_manifest, 'w') as fh:
            json.dump({'schema': install.SCHEMA, 'statement': 'test', 'files': {r: sha(b) for r, b in MODEL_FILES.items()}}, fh)
        self.dataset_manifest = os.path.join(self.fixtures, 'dataset-artifacts.json')
        with open(self.dataset_manifest, 'w') as fh:
            json.dump({'schema': install.DATASET_SCHEMA, 'statement': 'test', 'files': {},
                       'release': {'asset': DATASET, 'size': len(dataset), 'sha256': sha(dataset), 'top_dir': DS_TOP}}, fh)
        doc = {'schema': release.SCHEMA, 'statement': 'test', 'repository': 'psekashyap/odys', 'tag': TAG, 'status': status,
               'assets': {'models': {'name': MODELS, 'size': len(models), 'sha256': sha(models), 'top_dir': TOP,
                                     'files': 'model-artifacts.json',
                                     'extras': {CSV_REL: csv_sha or sha(self.extras[CSV_REL]), ACCEPT: 'archive',
                                                EXPORT + 'EXPORT-HEADER.json': 'export', EXPORT + 'M5-D01-REFERENCE-SCORES.jsonl': 'export',
                                                EXPORT + 'M5-D02-REFERENCE-SCORES.jsonl': 'export', EXPORT + 'SHA256SUMS': 'export'}},
                          'sums': {'name': SUMS, 'size': len(self.sums), 'sha256': sha(self.sums)},
                          'dataset': {'manifest': 'dataset-artifacts.json'}}}
        for k, v in over.items():
            doc['assets'][k].update(v)
        self.release_file = os.path.join(self.fixtures, 'release-assets.json')
        with open(self.release_file, 'w') as fh:
            json.dump(doc, fh)

    def serve(self, models=None, dataset=None, sums=None):
        for name, body in ((MODELS, models), (DATASET, dataset), (SUMS, sums)):
            body = body if body is not None else {MODELS: self.models, DATASET: self.dataset, SUMS: self.sums}[name]
            with open(os.path.join(self.served, 'download', TAG, name), 'wb') as fh:
                fh.write(body)
        handler = functools.partial(QuietHandler, directory=self.served)
        srv = http.server.ThreadingHTTPServer(('127.0.0.1', 0), handler)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        self.addCleanup(srv.server_close)
        self.addCleanup(srv.shutdown)
        return 'http://127.0.0.1:%d/download/%s' % (srv.server_address[1], TAG)

    def rel(self, url, log=None):
        return release.Release(url=url, log=(log.append if log is not None else lambda *_: None), release_path=self.release_file)

    def files_under(self, root):
        out = []
        for r, _, files in os.walk(root):
            out += [os.path.relpath(os.path.join(r, f), root) for f in files]
        return sorted(out)

    def leftovers(self):
        """Every file under the test directory outside the served copy, the fixtures and the two install roots."""
        out = []
        for root, _, files in os.walk(self.d):
            if root.startswith((self.served, self.dest, self.ds_dest, self.fixtures)):
                continue
            out += [os.path.join(root, f) for f in files]
        return out


class QuietHandler(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *_):
        pass


class Manifests(Base):
    def test_the_committed_release_names_tag_data_v1_and_three_assets(self):
        spec = release.load_release()
        self.assertEqual((spec['repository'], spec['tag'], spec['status']), ('psekashyap/odys', 'data-v1', 'published-pending'))
        self.assertEqual((spec['models']['name'], spec['dataset']['name'], spec['sums']['name']),
                         ('odys-models-v1.tar.gz', 'odys-dataset-day9-v1.tar.gz', 'SHA256SUMS'))
        for a in (spec['models'], spec['dataset'], spec['sums']):
            self.assertRegex(a['sha256'], '^[0-9a-f]{64}$')
            self.assertGreater(a['size'], 0)
        self.assertEqual((spec['models']['top_dir'], spec['dataset']['top_dir']), ('odys-models-v1', 'DAY9-ML-RICH-V1-v0077-20261107T1950Z'))
        self.assertEqual(spec['models']['manifest'], install.MANIFEST)
        self.assertEqual(spec['dataset']['manifest'], release.DATASET_MANIFEST)

    def test_no_release_value_is_written_twice(self):
        with open(release.RELEASE_ASSETS) as fh:
            rel = fh.read()
        with open(release.DATASET_MANIFEST) as fh:
            ds = json.load(fh)['release']
        self.assertNotIn(ds['sha256'], rel)                  # the dataset asset's values live in its own manifest only
        self.assertNotIn(str(ds['size']), rel)
        with open(install.MANIFEST) as fh:
            self.assertNotIn('release', json.load(fh))      # the owner's per-file manifest is not touched

    def test_the_six_archive_extras_are_exactly_the_parity_inputs_and_the_m5_export(self):
        extras = release.load_release()['models']['extras']
        self.assertEqual(sorted(extras), sorted([CSV_REL, ACCEPT] + [EXPORT + n for n in (
            'EXPORT-HEADER.json', 'M5-D01-REFERENCE-SCORES.jsonl', 'M5-D02-REFERENCE-SCORES.jsonl', 'SHA256SUMS')]))
        self.assertRegex(extras[CSV_REL], '^[0-9a-f]{64}$')

    def test_a_release_that_is_not_published_refuses_before_anything_is_fetched(self):
        self.write_manifests(status='unpublished')
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Unpublished):
                self.rel('http://127.0.0.1:9/never').models(self.dest)

    def test_the_release_url_is_one_configurable_value(self):
        self.assertEqual(release.release_url(), 'https://github.com/psekashyap/odys/releases/download/data-v1')
        os.environ[release.RELEASE_URL_ENV] = 'https://mirror.example/odys/v9/'
        self.assertEqual(release.release_url(), 'https://mirror.example/odys/v9')
        self.assertEqual(release.github_release('https://github.com/psekashyap/odys/releases/download/data-v1'), ('psekashyap/odys', 'data-v1'))
        self.assertIsNone(release.github_release('https://mirror.example/odys/v9'))

    def test_the_dataset_root_is_its_own_directory(self):
        self.assertEqual(release.dataset_root(), os.path.expanduser('~/.odys/datasets/day9-v1'))
        os.environ[release.DATASET_ROOT_ENV] = self.ds_dest
        self.assertEqual(release.dataset_root(), self.ds_dest)

    def test_a_dataset_root_without_a_datasets_component_is_refused_with_the_reason(self):
        for bad in (os.path.join(self.d, 'odys-truth-v1'), os.path.join(self.d, 'dataset', 'day9')):
            os.environ[release.DATASET_ROOT_ENV] = bad
            with self.assertRaises(release.Refused) as cm:
                release.dataset_root()
            self.assertIn("'datasets'", str(cm.exception))
            self.assertIn(release.DATASET_ROOT_ENV, str(cm.exception))
        os.makedirs(self.d + '/real-truth')
        os.makedirs(self.home)
        os.symlink(self.d + '/real-truth', os.path.join(self.home, 'datasets'))   # the Brain guard judges the real path
        os.environ[release.DATASET_ROOT_ENV] = os.path.join(self.home, 'datasets', 'day9-v1')
        with self.assertRaises(release.Refused):
            release.dataset_root()

    def test_an_explicit_dataset_destination_without_a_datasets_component_is_refused_before_anything_is_fetched(self):
        dest = os.path.join(self.d, 'truth', 'day9-v1')
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Refused) as cm:
                self.rel('http://127.0.0.1:9/never').dataset(dest, self.dest)
        self.assertIn("'datasets'", str(cm.exception))
        archive = os.path.join(self.fixtures, DATASET)
        with open(archive, 'wb') as fh:
            fh.write(self.dataset)
        with self.assertRaises(release.Refused):
            release.install_dataset_archive(archive, dest, self.dest, log=lambda *_: None, release_path=self.release_file)
        self.assertFalse(os.path.exists(dest))

    def test_an_overlap_that_differs_only_in_case_is_refused_where_names_ignore_case(self):
        model_root, ds_root = os.path.join(self.home, 'models'), os.path.join(self.home, 'Models', 'datasets', 'day9')
        release.check_roots(model_root, ds_root)                        # distinct names on a case-sensitive Linux disk
        for platform in ('darwin', 'win32'):
            with mock.patch.object(release.sys, 'platform', platform):
                with self.assertRaises(release.Refused, msg=platform):
                    release.check_roots(model_root, ds_root)
                with self.assertRaises(release.Refused, msg=platform):
                    release.check_roots(ds_root.upper(), model_root)

    def test_the_same_directory_reached_by_another_name_is_an_overlap(self):
        os.makedirs(self.dest)
        real_samefile = os.path.samefile
        alias = os.path.join(self.home, 'MODELS')                        # what a case-insensitive disk resolves to self.dest
        os.makedirs(os.path.join(alias, 'datasets'))
        with mock.patch.object(release.os.path, 'samefile', side_effect=lambda a, b: real_samefile(
                self.dest if a == alias else a, self.dest if b == alias else b)):
            with self.assertRaises(release.Refused):
                release.check_roots(self.dest, os.path.join(alias, 'datasets', 'day9'))

    def test_write_manifest_keeps_the_owner_shape(self):
        src = os.path.join(self.d, 'tree')
        inv = os.path.join(src, install.INVENTORY_REL)
        os.makedirs(os.path.dirname(inv))
        with open(inv, 'w') as fh:
            fh.write('{"streams": []}')
        with open(os.path.join(src, install.CUSTODY_REL), 'w') as fh:
            fh.write('repo_path\tsha256\n')
        out = os.path.join(self.d, 'written.json')
        install.write_manifest(src, out)
        with open(out) as fh:
            self.assertEqual(sorted(json.load(fh)), ['files', 'schema', 'statement'])


class Https(Base):
    def test_both_assets_install_into_their_own_roots(self):
        url = self.serve()
        r = self.rel(url)
        self.assertTrue(r.models(self.dest)['ready'])
        self.assertTrue(r.dataset(self.ds_dest, self.dest)['ready'])
        self.assertEqual(self.files_under(self.dest), sorted(list(MODEL_FILES) + list(self.extras)))     # the top dir is stripped
        self.assertEqual(self.files_under(self.ds_dest), sorted(list(DATASET_FILES) + ['SHA256SUMS']))
        self.assertEqual(self.leftovers(), [])

    def test_running_again_over_an_exact_install_changes_nothing(self):
        url = self.serve()
        for _ in range(2):                                   # a fresh Release each time, like a second setup run
            r = self.rel(url)
            m, d = r.models(self.dest), r.dataset(self.ds_dest, self.dest)
        self.assertEqual((m['copied'], m['already_installed'], m['ready']), (0, m['files'], True))
        self.assertEqual((d['copied'], d['already_installed'], d['ready']), (0, d['files'], True))
        self.assertEqual(self.leftovers(), [])

    def test_a_dataset_root_holding_a_different_dataset_is_refused_and_left_as_it_is(self):
        self.assertTrue(self.rel(self.serve()).dataset(self.ds_dest, self.dest)['ready'])
        p = os.path.join(self.ds_dest, sorted(DATASET_FILES)[0])
        os.chmod(p, 0o644)
        with open(p, 'ab') as fh:                            # no longer the archive's dataset
            fh.write(b'x')
        before = self.files_under(self.ds_dest)
        with self.assertRaises(release.Refused) as cm:
            self.rel(self.serve()).dataset(self.ds_dest, self.dest)
        self.assertIn('protected', str(cm.exception))
        self.assertEqual(self.files_under(self.ds_dest), before)

    def test_a_dataset_root_that_is_sealed_evidence_of_something_else_is_refused_before_anything_is_fetched(self):
        os.makedirs(self.ds_dest)
        with open(os.path.join(self.ds_dest, 'pack.json'), 'w') as fh:
            fh.write('{}')
        with open(os.path.join(self.ds_dest, 'SHA256SUMS'), 'w') as fh:
            fh.write('%s  pack.json\n' % ('0' * 64))
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Refused) as cm:
                self.rel('http://127.0.0.1:9/never').dataset(self.ds_dest, self.dest)
        self.assertIn('protected', str(cm.exception))

    def test_an_archive_hash_mismatch_refuses_and_deletes_the_partial_file(self):
        bad = bytearray(self.models)
        bad[-1] ^= 0xFF                                      # same size, other bytes
        url = self.serve(models=bytes(bad))
        with self.assertRaises(release.Refused) as cm:
            self.rel(url).models(self.dest)
        self.assertIn('sha256', str(cm.exception))
        self.assertFalse(os.path.exists(self.dest))
        self.assertEqual(self.leftovers(), [])

    def test_a_larger_archive_is_refused_at_the_committed_size(self):
        url = self.serve(models=self.models + b'more')
        with self.assertRaises(release.Refused) as cm:
            self.rel(url).models(self.dest)
        self.assertIn('size', str(cm.exception))
        self.assertEqual(self.leftovers(), [])

    def test_a_sha256sums_that_differs_from_its_committed_hash_refuses_before_any_archive(self):
        url = self.serve(sums=self.sums.replace(b'  ', b'  x', 1)[:len(self.sums)])
        with mock.patch.object(release, 'verify_asset', wraps=release.verify_asset) as v:
            with self.assertRaises(release.Refused):
                self.rel(url).models(self.dest)
        self.assertEqual([c.args[1]['name'] for c in v.call_args_list], [SUMS])
        self.assertEqual(self.leftovers(), [])

    def test_a_sha256sums_that_disagrees_with_the_committed_archive_hash_refuses(self):
        self.write_manifests(sums=('%s  %s\n%s  %s\n' % ('0' * 64, MODELS, sha(self.dataset), DATASET)))
        url = self.serve()
        with self.assertRaises(release.Refused) as cm:
            self.rel(url).models(self.dest)
        self.assertIn('SHA256SUMS', str(cm.exception))
        self.assertTrue(self.rel(url).dataset(self.ds_dest, self.dest)['ready'])     # the other asset is unaffected

    def test_an_archive_packed_with_tar_from_its_parent_installs(self):
        parent = os.path.join(self.fixtures, 'pack')
        for rel, b in dict(MODEL_FILES, **self.extras).items():
            p = os.path.join(parent, TOP, rel)
            os.makedirs(os.path.dirname(p), exist_ok=True)
            with open(p, 'wb') as fh:
                fh.write(b)
        asset = os.path.join(self.fixtures, 'packed.tar.gz')
        subprocess.run(['tar', '-C', parent, '-czf', asset, './' + TOP], check=True)    # './odys-models-v1/...' names
        with open(asset, 'rb') as fh:
            body = fh.read()
        self.assertTrue(all(n.startswith('./' + TOP) for n in tarfile.open(asset).getnames()))
        self.write_manifests(models=body)
        self.assertTrue(self.rel(self.serve(models=body)).models(self.dest)['ready'])
        self.assertEqual(self.files_under(self.dest), sorted(list(MODEL_FILES) + list(self.extras)))

    def refused_models(self, members, top=TOP):
        body = tar_gz(members, top)
        self.write_manifests(models=body)
        with self.assertRaises(release.Refused) as cm:
            self.rel(self.serve(models=body)).models(self.dest)
        self.assertFalse(os.path.exists(os.path.join(self.dest, 'research')))
        self.assertEqual(self.leftovers(), [])
        return str(cm.exception)

    def test_a_file_outside_the_top_directory_is_refused(self):
        self.refused_models(dict(MODEL_FILES, **self.extras), top=None)
        for name in ('../escape', '/abs/path', 'a/../../b', './../escape'):
            self.refused_models(dict(MODEL_FILES, **dict(self.extras, **{name: b'x'})))
        self.assertFalse(os.path.exists(os.path.join(self.d, 'escape')))

    def test_an_unlisted_file_other_than_the_extras_is_refused(self):
        why = self.refused_models(dict(MODEL_FILES, **dict(self.extras, **{'research/stray.txt': b'x'})))
        self.assertIn('research/stray.txt', why)

    def test_a_missing_extra_is_refused(self):
        ex = dict(self.extras)
        del ex[CSV_REL]
        self.assertIn(CSV_REL, self.refused_models(dict(MODEL_FILES, **ex)))

    def test_a_features_csv_that_is_not_the_documented_one_is_refused(self):
        self.write_manifests(csv_sha='0' * 64)
        with self.assertRaises(release.Refused) as cm:
            self.rel(self.serve()).models(self.dest)
        self.assertIn('DAY9-ML-RICH-FEATURES.csv', str(cm.exception))

    def test_an_m5_export_file_that_differs_from_its_sha256sums_is_refused(self):
        self.assertIn('M5-D01-REFERENCE-SCORES.jsonl', self.refused_models(
            dict(MODEL_FILES, **dict(self.extras, **{EXPORT + 'M5-D01-REFERENCE-SCORES.jsonl': b'[9]\n'}))))

    def test_a_listed_model_file_that_differs_from_the_manifest_installs_nothing(self):
        body = tar_gz(dict(MODEL_FILES, **dict(self.extras, **{'research/ml5/ML2B/artifacts/detector.joblib': b'other'})), TOP)
        self.write_manifests(models=body)
        with self.assertRaises(install.Refused):
            self.rel(self.serve(models=body)).models(self.dest)
        self.assertFalse(os.path.exists(os.path.join(self.dest, 'research')))

    def test_a_link_in_the_archive_is_refused(self):
        buf = io.BytesIO()
        with tarfile.open(fileobj=buf, mode='w:gz') as t:
            ti = tarfile.TarInfo(TOP + '/research/link')
            ti.type, ti.linkname = tarfile.SYMTYPE, '/etc/passwd'
            t.addfile(ti)
        self.write_manifests(models=buf.getvalue())
        with self.assertRaises(release.Refused):
            self.rel(self.serve(models=buf.getvalue())).models(self.dest)

    def test_a_dataset_file_that_differs_from_its_own_sha256sums_is_refused(self):
        ds = dict(DATASET_FILES)
        ds['SHA256SUMS'] = sums_text(DATASET_FILES)
        ds['README.md'] = b'changed\n'
        body = tar_gz(ds, DS_TOP)
        self.write_manifests(dataset=body)
        with self.assertRaises(release.Refused) as cm:
            self.rel(self.serve(dataset=body)).dataset(self.ds_dest, self.dest)
        self.assertIn('README.md', str(cm.exception))
        self.assertFalse(os.path.exists(self.ds_dest))

    def test_a_dataset_file_its_sha256sums_does_not_list_is_refused(self):
        ds = dict(DATASET_FILES)
        ds['SHA256SUMS'] = sums_text(DATASET_FILES)
        ds['extra.csv'] = b'x\n'
        body = tar_gz(ds, DS_TOP)
        self.write_manifests(dataset=body)
        with self.assertRaises(release.Refused):
            self.rel(self.serve(dataset=body)).dataset(self.ds_dest, self.dest)

    def test_the_dataset_never_goes_inside_the_model_root_nor_the_models_inside_the_dataset_root(self):
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            for ds_root, model_root in ((os.path.join(self.dest, 'datasets'), self.dest), (self.dest, self.dest),
                                        (self.ds_dest, os.path.join(self.ds_dest, 'models'))):
                with self.assertRaises(release.Refused, msg=(ds_root, model_root)):
                    self.rel('http://127.0.0.1:9/never').dataset(ds_root, model_root)
        os.makedirs(self.home)
        os.symlink(self.dest, os.path.join(self.home, 'alias'))           # realpath, not the spelling
        with self.assertRaises(release.Refused):
            release.check_roots(self.dest, os.path.join(self.home, 'alias', 'datasets'))

    def test_the_models_never_go_around_an_existing_dataset_root(self):
        self.assertTrue(self.rel(self.serve()).dataset(self.ds_dest, self.dest)['ready'])
        os.environ[release.DATASET_ROOT_ENV] = self.ds_dest
        before = self.files_under(self.home)
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Refused) as cm:
                self.rel('http://127.0.0.1:9/never').models(self.home)      # the parent of the dataset root
        self.assertIn('overlap', str(cm.exception))
        archive = os.path.join(self.fixtures, MODELS)
        with open(archive, 'wb') as fh:
            fh.write(self.models)
        for dest in (self.home, os.path.join(self.ds_dest, 'models')):
            with self.assertRaises(release.Refused, msg=dest):
                release.install_models_archive(archive, dest, log=lambda *_: None, release_path=self.release_file)
        self.assertEqual(self.files_under(self.home), before)

    def test_a_misconfigured_dataset_root_still_keeps_the_models_out_of_it(self):
        bad = os.path.join(self.d, 'truth')                               # no 'datasets' component: the dataset is refused,
        os.environ[release.DATASET_ROOT_ENV] = bad                        # and the models may still not go around it
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Refused) as cm:
                self.rel('http://127.0.0.1:9/never').models(self.d)
        self.assertIn('overlap', str(cm.exception))

    def test_a_protected_destination_is_refused_before_anything_is_fetched(self):
        os.makedirs(os.path.join(self.dest, '.git'))                       # a version-controlled tree: never written into
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Refused) as cm:
                self.rel('http://127.0.0.1:9/never').models(self.dest)
        self.assertIn('protected', str(cm.exception))
        self.assertEqual(self.leftovers(), [])

    def test_a_link_in_the_model_root_is_refused_before_anything_is_fetched(self):
        os.makedirs(self.dest)
        os.symlink(self.fixtures, os.path.join(self.dest, 'research'))
        with mock.patch.object(release, 'fetch', side_effect=AssertionError('fetched')):
            with self.assertRaises(release.Refused):
                self.rel('http://127.0.0.1:9/never').models(self.dest)

    def test_an_os_error_while_staging_is_a_refusal(self):
        url = self.serve()
        with mock.patch.object(release.tempfile, 'mkdtemp', side_effect=PermissionError(13, 'Permission denied')):
            with self.assertRaises(release.Refused) as cm:
                self.rel(url).models(self.dest)
        self.assertIn('PermissionError', str(cm.exception))


class Gh(Base):
    def fake_gh(self, release_json=None, oversize=False):
        """A gh on PATH that answers `gh api` like the GitHub API for a draft release: the release list, and each asset by
        id with Accept: application/octet-stream. Its arguments are recorded, one call per line."""
        bindir = os.path.join(self.fixtures, 'bin')
        os.makedirs(bindir)
        assets = {11: (MODELS, self.models), 12: (DATASET, self.dataset), 13: (SUMS, self.sums)}
        for i, (_, body) in assets.items():
            with open(os.path.join(self.fixtures, 'asset-%d' % i), 'wb') as fh:
                fh.write(body)
        rel = release_json if release_json is not None else [
            {'id': 1, 'tag_name': 'other', 'draft': False, 'assets': []},
            {'id': 470841744, 'tag_name': TAG, 'draft': True, 'assets': [{'id': i, 'name': n} for i, (n, _) in assets.items()]}]
        with open(os.path.join(self.fixtures, 'releases.json'), 'w') as fh:
            json.dump(rel, fh)
        self.gh_calls = os.path.join(self.fixtures, 'gh-calls')
        script = os.path.join(bindir, 'gh')
        with open(script, 'w') as fh:
            fh.write('#!%s -I\nimport json, os, sys, time\nfx = %r\n'
                     'open(os.path.join(fx, "gh-calls"), "a").write(json.dumps(sys.argv[1:]) + "\\n")\n'
                     'ep = sys.argv[-1]\n'
                     'if ep.endswith("/releases?per_page=100"):\n    sys.stdout.write(open(os.path.join(fx, "releases.json")).read())\n'
                     'elif "/releases/assets/" in ep:\n'
                     '    if %r:\n        sys.stdout.buffer.write(b"0" * 1000000); sys.stdout.flush(); time.sleep(60)\n'
                     '    sys.stdout.buffer.write(open(os.path.join(fx, "asset-" + ep.rsplit("/", 1)[1]), "rb").read())\n'
                     'else:\n    sys.exit(1)\n' % (sys.executable, self.fixtures, oversize))
        os.chmod(script, 0o755)
        os.environ['PATH'] = bindir + os.pathsep + os.environ.get('PATH', '')
        os.environ['GH_TOKEN'] = 'not-a-real-token'

    def calls(self):
        with open(self.gh_calls) as fh:
            return [json.loads(line) for line in fh]

    GH_URL = 'https://github.com/psekashyap/odys/releases/download/data-v1'

    def test_a_draft_release_is_found_by_tag_through_the_api_and_fetched_by_asset_id(self):
        self.fake_gh()
        r = self.rel(self.GH_URL)
        self.assertTrue(r.models(self.dest)['ready'])
        self.assertTrue(r.dataset(self.ds_dest, self.dest)['ready'])
        calls = self.calls()
        self.assertEqual(calls[0][:2], ['api', '-X'])
        self.assertEqual(calls[0][-2:], ['--', 'repos/psekashyap/odys/releases?per_page=100'])
        self.assertEqual(sum(c[-1].endswith('/releases?per_page=100') for c in calls), 1)       # listed once
        fetched = [c for c in calls if '/releases/assets/' in c[-1]]
        self.assertEqual(sorted(c[-1] for c in fetched), ['repos/psekashyap/odys/releases/assets/%d' % i for i in (11, 12, 13)])
        for c in fetched:
            self.assertEqual(c[:3], ['api', '-H', 'Accept: application/octet-stream'])
            self.assertEqual(c[-2], '--')
        self.assertEqual(self.leftovers(), [])

    def test_gh_is_stopped_once_it_writes_past_the_committed_size(self):
        self.fake_gh(oversize=True)
        t0 = time.monotonic()
        with mock.patch.object(release, 'https_fetch', side_effect=AssertionError('no fallback after an oversize file')):
            with self.assertRaises(release.Refused) as cm:
                self.rel(self.GH_URL).models(self.dest)
        self.assertLess(time.monotonic() - t0, 30, 'gh was not stopped')
        self.assertIn('size', str(cm.exception))
        self.assertEqual(self.leftovers(), [])

    def test_a_release_list_without_the_tag_falls_back_to_plain_https(self):
        self.fake_gh(release_json=[{'id': 1, 'tag_name': 'other', 'draft': False, 'assets': []}])
        url = self.serve()
        with mock.patch.object(release, 'github_release', return_value=('psekashyap/odys', TAG)):
            self.assertTrue(self.rel(url).models(self.dest)['ready'])
        self.assertFalse([c for c in self.calls() if '/releases/assets/' in c[-1]])

    def test_a_url_part_that_would_be_a_gh_option_is_refused(self):
        self.fake_gh()
        for url in ('https://github.com/psekashyap/odys/releases/download/--output=x',
                    'https://github.com/-owner/odys/releases/download/data-v1',
                    'https://github.com/psekashyap/-repo/releases/download/data-v1'):
            with self.assertRaises(release.Refused, msg=url):
                self.rel(url).models(self.dest)
        self.assertFalse(os.path.exists(self.gh_calls))

    def test_gh_without_a_login_is_not_used(self):
        self.fake_gh()
        del os.environ['GH_TOKEN']
        self.assertFalse(release.gh_usable())
        os.makedirs(os.environ['GH_CONFIG_DIR'])
        with open(os.path.join(os.environ['GH_CONFIG_DIR'], 'hosts.yml'), 'w') as fh:
            fh.write('github.com:\n    user: someone\n')
        self.assertTrue(release.gh_usable())

    def test_a_url_that_is_not_a_github_release_uses_plain_https_even_with_gh(self):
        self.fake_gh()
        self.assertTrue(self.rel(self.serve()).models(self.dest)['ready'])
        self.assertFalse(os.path.exists(self.gh_calls))


class LocalArchive(Base):
    def local(self, name, body, where=None):
        where = where or self.fixtures
        os.makedirs(where, exist_ok=True)
        p = os.path.join(where, name)
        with open(p, 'wb') as fh:
            fh.write(body)
        return p

    def test_a_local_models_archive_is_verified_like_a_download(self):
        p = self.local(MODELS, self.models)
        self.assertTrue(release.install_models_archive(p, self.dest, log=lambda *_: None, release_path=self.release_file)['ready'])
        self.assertEqual(self.files_under(self.dest), sorted(list(MODEL_FILES) + list(self.extras)))
        with open(p, 'ab') as fh:
            fh.write(b'x')
        shutil.rmtree(self.dest)
        with self.assertRaises(release.Refused):
            release.install_models_archive(p, self.dest, log=lambda *_: None, release_path=self.release_file)
        self.assertTrue(os.path.isfile(p), 'a local copy the caller owns is never deleted')
        self.assertFalse(os.path.exists(self.dest))

    def test_a_local_dataset_archive_installs_into_the_dataset_root(self):
        p = self.local(DATASET, self.dataset)
        self.assertTrue(release.install_dataset_archive(p, self.ds_dest, self.dest, log=lambda *_: None, release_path=self.release_file)['ready'])
        self.assertEqual(self.files_under(self.ds_dest), sorted(list(DATASET_FILES) + ['SHA256SUMS']))
        self.assertFalse(os.path.exists(self.dest))

    def test_a_local_dataset_archive_installed_again_is_already_installed(self):
        p = self.local(DATASET, self.dataset)
        for _ in range(2):
            r = release.install_dataset_archive(p, self.ds_dest, self.dest, log=lambda *_: None, release_path=self.release_file)
        self.assertEqual((r['copied'], r['already_installed'], r['ready']), (0, r['files'], True))

    def test_a_local_copy_in_a_read_only_directory_is_staged_elsewhere(self):
        ro = os.path.join(self.fixtures, 'read-only')
        p = self.local(MODELS, self.models, ro)
        real = tempfile.mkdtemp

        def mkdtemp(*a, **kw):                                         # root ignores modes, so the refusal is simulated
            if os.path.abspath(kw.get('dir') or '') == ro:
                raise PermissionError(13, 'Permission denied', ro)
            return real(*a, **kw)
        with mock.patch.object(release.tempfile, 'mkdtemp', side_effect=mkdtemp):
            self.assertTrue(release.install_models_archive(p, self.dest, log=lambda *_: None, release_path=self.release_file)['ready'])
        self.assertEqual(os.listdir(ro), [MODELS])


if __name__ == '__main__':
    unittest.main()
