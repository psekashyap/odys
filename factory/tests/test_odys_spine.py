"""Tests of the odys spine: setup -> up -> run on SYNTHETIC inputs. No Docker daemon, kind, cluster or Go build is touched:
every external command goes to a fake that records its argv.

    python3 -I -B factory/tests/test_odys_spine.py

What these tests hold:
  - the build manifest of `odys setup` (build_manifest): built from this checkout, stamped, verified against the installed
    executables, refused when missing or tampered with;
  - the ONE committed, editable default safety policy (policy/safety-policy.json) loads without problems and is never
    looser than the compiled guard ceilings;
  - `odys up --clusters N`: N slots, each with its own home, kubeconfig, writer lock, STOP latch and Prometheus port
    19092+i; the build's runtime image and the Factory topology on every cluster; the provider images loaded;
  - `odys run --profile`: the four run profiles, the scenario profile and the world regime they select, and the exact
    argv of the Factory child (--profile, --mode, --approve-high, --prom-port, --plan-only);
  - the offer: the 14 scenarios, with no approval gate of their own;
  - the removed options are usage errors (exit 64);
  - F02: the screen parameter A is derived, never approved (floor 6.43, raise-only per build and cluster); B is the
    episode's own baseline, measured by the executor;
  - F06 and IC-1: the bad-deploy image is built, loaded and verified automatically (fakes);
  - the cluster capacity comes from one function (cluster_capacity.from_nodes / discover);
  - the store is created on first use (store.ensure).
"""
import hashlib
import importlib.util
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from factory import build_manifest as bm, cluster_capacity as cc, common, executor_config as ec, factory_cli, lab_env  # noqa: E402
from factory import local_env as le, planner, safety_policy as sp, store as store_mod, world_images as wi  # noqa: E402
from factory.rules import f02_screen  # noqa: E402

REPO = os.path.abspath(os.path.join(HERE, '..', '..'))
ODYS_LOCAL = os.path.join(REPO, 'apps', 'odys-cli', 'odys_local.py')
DIGEST = 'sha256:' + 'd' * 64
SCENARIOS = ['F01', 'F02', 'F03', 'F04', 'F05', 'F06', 'F07', 'F08', 'F09', 'DC-1v2', 'DC-2v2', 'IC-1', 'IC-2v2', 'QW-1v2']


class Tmp(unittest.TestCase):
    def setUp(self):
        self.d = os.path.realpath(tempfile.mkdtemp(prefix='odys-spine-'))

    def tearDown(self):
        for r, ds, fs in os.walk(self.d):
            for x in ds + fs:
                try:
                    os.chmod(os.path.join(r, x), 0o700)
                except OSError:
                    pass
        shutil.rmtree(self.d)


def fake_go(revision='a' * 40, modified=False, fail=None):
    """A run(argv, cwd, env, timeout) standing for git and go: `go build -o OUT` writes a small file named after OUT."""
    calls = []

    def run(argv, cwd=None, env=None, timeout=1800):
        calls.append((list(argv), dict(env or {})))
        if argv[:2] == ['git', '-C'] and argv[3:] == ['rev-parse', 'HEAD']:
            return 0, revision + '\n', ''
        if argv[:2] == ['git', '-C'] and argv[3] == 'status':
            return 0, ' M x\n' if modified else '', ''
        if argv[:3] == ['go', 'env', 'GOVERSION']:
            return 0, 'go1.24.7\nlinux\namd64\n', ''
        if argv[:2] == ['go', 'build']:
            out = argv[argv.index('-o') + 1]
            if fail and out.endswith(fail):
                return 1, '', 'compile error'
            with open(out, 'wb') as f:
                f.write(b'\x7fELF fake ' + os.path.basename(out).encode())
            return 0, '', ''
        return 0, '', ''
    return run, calls


def fake_image_build(gomod, repo=None):
    return {'image_id': DIGEST, 'tag': 'localhost/arena-runtime:' + 'a' * 12, 'revision': 'a' * 40}


class BuildManifest(Tmp):
    def build(self, **kw):
        gomod = os.path.join(self.d, 'gomod')
        os.makedirs(gomod, exist_ok=True)
        run, calls = fake_go(**{k: kw.pop(k) for k in ('revision', 'modified', 'fail') if k in kw})
        kw.setdefault('image_build', fake_image_build)
        rec = bm.build(os.path.join(self.d, 'build'), gomod=gomod, run=run, log=lambda m: None, **kw)
        return rec, calls

    def test_the_module_cache_comes_from_the_argument_then_odys_gomod_then_the_default(self):
        """`odys setup` passes no --gomod: ODYS_GOMOD names the verified cache when the default directory is gone, and
        an explicit argument still wins over it."""
        env_cache, arg_cache = os.path.join(self.d, 'env-gomod'), os.path.join(self.d, 'arg-gomod')
        for d in (env_cache, arg_cache):
            os.makedirs(d)
        seen = []

        def image_build(gomod, repo=None):
            seen.append(gomod)
            return fake_image_build(gomod, repo)
        with mock.patch.dict(os.environ, {bm.ENV_GOMOD: env_cache}):
            run, calls = fake_go()
            bm.build(os.path.join(self.d, 'b1'), run=run, image_build=image_build, log=lambda m: None)
            self.assertEqual({c[1].get('GOMODCACHE') for c in calls if c[0][:1] == ['go']}, {env_cache})
            run, calls = fake_go()
            bm.build(os.path.join(self.d, 'b2'), gomod=arg_cache, run=run, image_build=image_build, log=lambda m: None)
            self.assertEqual({c[1].get('GOMODCACHE') for c in calls if c[0][:1] == ['go']}, {arg_cache})
        self.assertEqual(seen, [env_cache, arg_cache])
        with mock.patch.dict(os.environ, {}, clear=False):
            os.environ.pop(bm.ENV_GOMOD, None)
            run, calls = fake_go()
            home = os.path.join(self.d, 'home')
            os.makedirs(os.path.join(home, 'factory-work', 'gomod-build'))
            with mock.patch.dict(os.environ, {'HOME': home}):
                bm.build(os.path.join(self.d, 'b3'), run=run, image_build=image_build, log=lambda m: None)
            self.assertEqual({c[1].get('GOMODCACHE') for c in calls if c[0][:1] == ['go']},
                             {os.path.join(home, 'factory-work', 'gomod-build')})

    def test_a_clean_git_worktree_is_built_from_a_clone_with_a_real_git_directory(self):
        """Go stamps vcs.revision/vcs.modified only when .git is a directory; a clean worktree (.git a file) is built from
        a temporary shared clone of its HEAD, a modified one in place (its executables then say so)."""
        wt = os.path.join(self.d, 'wt')
        os.makedirs(os.path.join(wt, 'arena'))
        with open(os.path.join(wt, '.git'), 'w') as f:
            f.write('gitdir: /elsewhere\n')
        run, calls = fake_go()
        where, tmp = bm.vcs_build_root(wt, {'revision': 'c' * 40, 'modified': False}, run, log=lambda m: None)
        self.assertTrue(tmp and where == os.path.join(tmp, 'src', 'arena'))
        self.assertEqual([c[0][:3] for c in calls], [['git', 'clone', '-q'], ['git', '-C', os.path.join(tmp, 'src')]])
        self.assertIn('c' * 40, calls[1][0])
        shutil.rmtree(tmp)
        self.assertEqual(bm.vcs_build_root(wt, {'revision': 'c' * 40, 'modified': True}, run), (os.path.join(wt, 'arena'), None))
        os.unlink(os.path.join(wt, '.git'))
        os.makedirs(os.path.join(wt, '.git'))
        self.assertEqual(bm.vcs_build_root(wt, {'revision': 'c' * 40, 'modified': False}, run), (os.path.join(wt, 'arena'), None))

    def test_setup_builds_every_executable_of_this_checkout_and_writes_a_stamped_manifest(self):
        rec, calls = self.build()
        p = bm.paths(os.path.join(self.d, 'build'))
        self.assertEqual(sorted(rec['binaries']), sorted(bm.EXECUTABLES))
        self.assertEqual((rec['source'], rec['toolchain']['goos'], rec['toolchain']['goarch']), ({'revision': 'a' * 40, 'modified': False}, 'linux', 'amd64'))
        self.assertEqual(rec['runtime_image'], {'repository': lab_env.RUNTIME_REPOSITORY, 'image_id': DIGEST,
                                                'tag': 'localhost/arena-runtime:' + 'a' * 12, 'revision': 'a' * 40})
        self.assertEqual(bm.load(p['manifest']), rec)
        builds = [a for a, e in calls if a[:2] == ['go', 'build']]
        self.assertEqual(len(builds), len(bm.EXECUTABLES))
        for a, e in calls:
            if a[:2] == ['go', 'build']:
                self.assertIn('-trimpath', a)
                self.assertEqual((e['CGO_ENABLED'], e['GOPROXY']), ('0', 'off'), 'offline, static')
        self.assertEqual(bm.verify(p['manifest'], p['bin'])['verdict'], 'VERIFIED')
        self.assertEqual(bm.release(os.path.join(self.d, 'build')), {'manifest_path': p['manifest'], 'bin_dir': p['bin']})
        self.assertNotIn('pins', rec, 'no release pins: the build is identified by its content hashes')

    def test_a_modified_checkout_is_recorded_as_modified(self):
        rec, _ = self.build(modified=True)
        self.assertTrue(rec['source']['modified'])

    def test_a_failed_build_writes_no_manifest(self):
        with self.assertRaises(bm.BuildRefused):
            self.build(fail='quiescence-eval')
        self.assertFalse(os.path.exists(bm.paths(os.path.join(self.d, 'build'))['manifest']))

    def test_verification_refuses_a_missing_or_tampered_build(self):
        p = bm.paths(os.path.join(self.d, 'build'))
        self.assertEqual(bm.verify(p['manifest'], p['bin'])['verdict'], 'NOT_VERIFIED')
        with self.assertRaises(bm.BuildRefused) as cm:
            bm.load(p['manifest'])
        self.assertIn('run `./odys setup`', str(cm.exception))
        self.build()
        with open(os.path.join(p['bin'], 'arena-gate'), 'ab') as f:
            f.write(b'tampered')
        v = bm.verify(p['manifest'], p['bin'])
        self.assertEqual(v['verdict'], 'FAILED')
        self.assertIn('arena-gate', [c for c in v['checks'] if c['id'] == 'installed_executables'][0]['detail'])
        rec = common.read_json(p['manifest'])
        rec['source']['revision'] = 'b' * 40                               # an edited record no longer verifies its stamp
        with open(p['manifest'], 'w') as f:
            json.dump(rec, f)
        with self.assertRaises(bm.BuildRefused):
            bm.load(p['manifest'])

    def test_the_build_home_is_odys_build_home_or_the_default(self):
        self.assertEqual(bm.home(env={'ODYS_BUILD_HOME': self.d}), self.d)
        self.assertEqual(bm.home(env={}), os.path.abspath(os.path.expanduser('~/.local/state/odys/build')))


class SafetyPolicy(Tmp):
    def test_the_committed_default_policy_loads_without_problems_and_is_the_default(self):
        self.assertEqual(sp.path(env={}), sp.DEFAULT_PATH)
        self.assertEqual(os.path.relpath(sp.DEFAULT_PATH, REPO), os.path.join('factory', 'policy', 'safety-policy.json'))
        p = sp.load()
        self.assertEqual((p['policy_id'], sp.problems(p)), ('ODYS-DEFAULT', []))
        self.assertRegex(sp.policy_sha256(p), r'^[0-9a-f]{64}$')
        self.assertTrue(sp.ceilings(p))

    def test_the_policy_is_an_editable_file_named_by_odys_safety_policy(self):
        p = common.read_json(sp.DEFAULT_PATH)
        mine = os.path.join(self.d, 'mine.json')
        with open(mine, 'w') as f:
            json.dump(p, f)
        self.assertEqual(sp.path(env={'ODYS_SAFETY_POLICY': mine}), mine)
        self.assertEqual(sp.load(mine)['policy_id'], 'ODYS-DEFAULT')
        broken = dict(p, invariants=[i for i in p['invariants'] if i != 'stop_honoured'])
        with open(mine, 'w') as f:
            json.dump(broken, f)
        try:
            self.assertTrue(sp.problems(sp.load(mine)), 'an edit that drops a safety invariant is refused')
        except sp.PolicyRefused:
            pass

    def test_the_default_policy_is_never_looser_than_the_compiled_guard(self):
        _, guard = bm.guard_identity(REPO)
        self.assertEqual(bm.policy_compatibility({'guard': guard}, sp.load()), [])


class ClusterSlots(Tmp):
    def test_each_cluster_has_its_own_home_lock_latch_kubeconfig_and_prometheus_port(self):
        base = os.path.join(self.d, 'local')
        slots = le.cluster_slots(base, 3)
        self.assertEqual([(s['index'], s['name'], s['prom_port']) for s in slots],
                         [(0, 'odys-local', 19092), (1, 'odys-local-2', 19093), (2, 'odys-local-3', 19094)])
        self.assertEqual([s['home'] for s in slots], [base, os.path.join(base, 'clusters', 'odys-local-2'), os.path.join(base, 'clusters', 'odys-local-3')])
        hp = [le.home_paths(s['home']) for s in slots]
        for k in ('kubeconfig', 'lock', 'stop'):
            self.assertEqual(len({h[k] for h in hp}), 3, '%s is per cluster' % k)
        self.assertEqual(le.cluster_slots(base, 8)[-1]['prom_port'], 19099)
        for n in (0, 9, -1, True, '2', None):
            with self.assertRaises(le.LocalRefused) as cm:
                le.cluster_slots(base, n)
            self.assertEqual(cm.exception.code, 64)

    def test_the_recorded_number_of_clusters_is_what_stop_status_and_down_address(self):
        base = os.path.join(self.d, 'local')
        self.assertEqual(len(le.registered_slots(base)), 1, 'no record: the base cluster')
        le._register(base, 4)
        self.assertEqual([s['name'] for s in le.registered_slots(base)], ['odys-local', 'odys-local-2', 'odys-local-3', 'odys-local-4'])
        with open(os.path.join(base, le.CLUSTERS_FILE), 'w') as f:
            f.write('not json')
        self.assertEqual(len(le.registered_slots(base)), 1)

    def test_up_brings_every_slot_up_with_the_build_image_and_the_factory_topology_then_loads_the_provider_images(self):
        base, build = os.path.join(self.d, 'local'), os.path.join(self.d, 'build')
        with self.assertRaises(le.LocalRefused) as cm:
            le.up_clusters(base, 2, build_home=build, images={}, log=lambda m: None)
        self.assertEqual(cm.exception.code, le.EXIT_PREREQUISITE)
        self.assertIn('run `./odys setup`', str(cm.exception))
        self.assertFalse(os.path.exists(base), 'refused before anything is created or recorded')
        gomod = os.path.join(self.d, 'gomod')
        os.makedirs(gomod)
        bm.build(build, gomod=gomod, run=fake_go()[0], image_build=fake_image_build, log=lambda m: None)
        ups, loads = [], []

        def fake_up(home, name, limits, ttl_h, observability, sh=None, now=None, lab_cls=None, topology=None, runtime_image_digest=None,
                    mode=None):
            ups.append((home, name, topology, runtime_image_digest, limits, mode))
            return {'status': 'UP', 'cluster': name}

        def fake_preload(cluster, refs, sh=None, log=None):
            loads.append((cluster, list(refs)))
            return list(refs)
        images = {'kafka': 'k@sha256:' + '1' * 64, 'minio': 'm@sha256:' + '2' * 64}
        with mock.patch.object(le, 'up', fake_up), mock.patch.object(wi, 'preload', fake_preload):
            r = le.up_clusters(base, 2, build_home=build, images=images, log=lambda m: None,
                               capacity=lambda: {'ok': True, 'cpus': 64, 'memory_bytes': 256 * le.GIB, 'server_version': '27'})
        self.assertEqual(r['status'], 'UP')
        self.assertEqual([(u[0], u[1], u[2], u[3]) for u in ups], [(base, 'odys-local', le.TOPOLOGY_FACTORY, DIGEST),
                                                                   (os.path.join(base, 'clusters', 'odys-local-2'), 'odys-local-2', le.TOPOLOGY_FACTORY, DIGEST)])
        self.assertEqual(ups[0][4], le.EXECUTION_LIMITS, 'the execution caps')
        self.assertEqual([u[5] for u in ups], ['auto', 'auto'], 'the session mode, auto by default')
        self.assertEqual(loads, [('odys-local', sorted(images.values())), ('odys-local-2', sorted(images.values()))])
        self.assertEqual(len(le.registered_slots(base)), 2)

    def built(self):
        base, build = os.path.join(self.d, 'local'), os.path.join(self.d, 'build')
        gomod = os.path.join(self.d, 'gomod')
        os.makedirs(gomod, exist_ok=True)
        bm.build(build, gomod=gomod, run=fake_go()[0], image_build=fake_image_build, log=lambda m: None)
        ups = []

        def fake_up(home, name, limits, ttl_h, observability, sh=None, now=None, lab_cls=None, topology=None, runtime_image_digest=None,
                    mode=None):
            ups.append(name)
            return {'status': 'UP', 'cluster': name}
        return base, build, ups, fake_up

    def test_three_clusters_that_each_fit_alone_but_not_together_are_refused_before_anything_is_created(self):
        """Rule 5: the caps of every cluster that will run (the registered ones that still exist plus the new ones) are added up
        and checked against what the container runtime has, less the memory reserve; one cluster's caps alone are not the test."""
        base, build, ups, fake_up = self.built()
        lim = le.EXECUTION_LIMITS
        one = {'ok': True, 'cpus': lim['cpus'] * 2 + 1, 'memory_bytes': (lim['memory_gib'] * 2 + le.MEMORY_HEADROOM_GIB) * le.GIB,
               'server_version': '27'}
        with mock.patch.object(le, 'up', fake_up), mock.patch.object(wi, 'preload', lambda *a, **k: []):
            with self.assertRaises(le.LocalRefused) as cm:
                le.up_clusters(base, 3, build_home=build, images={}, log=lambda m: None, capacity=lambda: one)
            self.assertIn('3 clusters', str(cm.exception))
            self.assertEqual(cm.exception.code, le.EXIT_REFUSED)
            self.assertEqual(ups, [], 'nothing is created')
            self.assertFalse(os.path.exists(os.path.join(base, le.CLUSTERS_FILE)), 'nothing is registered')
            self.assertEqual(le.up_clusters(base, 2, build_home=build, images={}, log=lambda m: None, capacity=lambda: one)['status'], 'UP')
            self.assertEqual(ups, ['odys-local', 'odys-local-2'])
            # an existing cluster outside the asked set counts too: up --clusters 1 while cluster 2 runs is refused (below)
            with self.assertRaises(le.LocalRefused):
                le.up_clusters(base, 3, build_home=build, images={}, log=lambda m: None,
                               capacity=lambda: {'ok': False, 'error': 'docker info failed'})

    def test_a_smaller_n_never_deregisters_a_cluster_that_still_exists(self):
        base, build, ups, fake_up = self.built()
        big = {'ok': True, 'cpus': 256, 'memory_bytes': 1024 * le.GIB, 'server_version': '27'}
        with mock.patch.object(le, 'up', fake_up), mock.patch.object(wi, 'preload', lambda *a, **k: []):
            le.up_clusters(base, 3, build_home=build, images={}, log=lambda m: None, capacity=lambda: big)
            alive = {'odys-local', 'odys-local-3'}
            with mock.patch.object(le, 'cluster_exists', lambda sl, **k: sl['name'] in alive):
                with self.assertRaises(le.LocalRefused) as cm:
                    le.up_clusters(base, 1, build_home=build, images={}, log=lambda m: None, capacity=lambda: big)
                self.assertIn('odys-local-3', str(cm.exception))
                self.assertIn('odys down', str(cm.exception))
                self.assertEqual(len(le.registered_slots(base)), 3, 'still registered: down, stop and status reach it')
                alive.discard('odys-local-3')            # `odys down --cluster 2` removed it
                le.up_clusters(base, 1, build_home=build, images={}, log=lambda m: None, capacity=lambda: big)
                self.assertEqual(len(le.registered_slots(base)), 1)
        self.assertFalse(le.cluster_exists(le.cluster_slots(os.path.join(self.d, 'nothing'), 1)[0]), 'no session: no cluster')


class ProviderImages(Tmp):
    def test_the_provider_images_are_the_pinned_constants_of_the_deployer(self):
        imgs = wi.provider_images()
        self.assertEqual(sorted(imgs), sorted(wi.PROVIDER_CONSTS))
        for ref in imgs.values():
            self.assertRegex(ref, wi.PINNED)
        bad = os.path.join(self.d, 'deploy_cli.go')
        with open(bad, 'w') as f:
            f.write('const currentPostgresImage = "postgres:latest"\n')
        with self.assertRaises(wi.ImagesRefused):
            wi.provider_images(bad)

    def test_preload_pulls_only_what_docker_lacks_and_loads_each_image_on_the_cluster(self):
        calls = []
        present = {'a@sha256:' + '1' * 64}

        def sh(argv, timeout_s=None):
            calls.append(list(argv))
            if argv[:3] == ['docker', 'image', 'inspect']:
                return (0, '', '') if argv[3] in present else (1, '', 'no such image')
            return 0, '', ''
        refs = ['a@sha256:' + '1' * 64, 'b@sha256:' + '2' * 64]
        self.assertEqual(wi.preload('odys-local-2', refs, sh=sh, log=lambda m: None), refs)
        self.assertEqual([c for c in calls if c[:2] == ['docker', 'pull']], [['docker', 'pull', refs[1]]])
        self.assertEqual([c for c in calls if c[0] == 'kind'], [['kind', 'load', 'docker-image', r, '--name', 'odys-local-2'] for r in refs])

        def failing(argv, timeout_s=None):
            return (1, '', 'boom') if argv[0] == 'kind' else (0, '', '')
        with self.assertRaises(wi.ImagesRefused):
            wi.preload('odys-local', refs, sh=failing, log=lambda m: None)

    def test_an_image_kind_cannot_load_is_pulled_by_every_node_under_its_pinned_reference(self):
        """Docker's containerd image store saves a pulled multi-platform image with platforms it never pulled, and the
        node's import rejects it: each node's runtime then pulls the pinned reference itself and must resolve it."""
        calls, ref = [], 'apache/kafka@sha256:' + '7' * 64

        def sh(argv, timeout_s=None):
            calls.append(list(argv))
            if argv[:3] == ['kind', 'load', 'docker-image']:
                return 1, '', 'ctr: content digest sha256:c2b5: not found'
            if argv[:3] == ['kind', 'get', 'nodes']:
                return 0, 'odys-local-control-plane\nodys-local-worker\nodys-local-worker2\n', ''
            return 0, '', ''
        self.assertEqual(wi.preload('odys-local', [ref], sh=sh, log=lambda m: None), [ref])
        nodes = ('odys-local-control-plane', 'odys-local-worker', 'odys-local-worker2')
        self.assertEqual([c for c in calls if c[:2] == ['docker', 'exec']],
                         [['docker', 'exec', n, 'crictl', verb, ref] for n in nodes for verb in ('pull', 'inspecti')])

        def unresolved(argv, timeout_s=None):
            if argv[:3] == ['kind', 'load', 'docker-image']:
                return 1, '', 'ctr: content digest not found'
            if argv[:3] == ['kind', 'get', 'nodes']:
                return 0, 'odys-local-worker\n', ''
            return (1, '', 'no such image') if 'inspecti' in argv else (0, '', '')
        with self.assertRaises(wi.ImagesRefused):
            wi.preload('odys-local', [ref], sh=unresolved, log=lambda m: None)


class F06Images(Tmp):
    """F06 and IC-1 need the bad-deploy image on every node: built from arena/Dockerfile.bad-deploy offline, loaded with
    kind and verified, before the episode; no record or approval is asked of anyone."""

    def setUp(self):
        super().setUp()
        self.store = os.path.join(self.d, 'store')
        store_mod.ensure(self.store)
        self.manifest = {'source': {'revision': 'a' * 40},
                         'runtime_image': {'repository': lab_env.RUNTIME_REPOSITORY, 'image_id': DIGEST, 'tag': 'localhost/arena-runtime:aaaa'}}
        self.good = '%s@%s' % (lab_env.RUNTIME_REPOSITORY, DIGEST)
        self.calls = []

    def sh(self, argv, timeout_s=None):
        self.calls.append(list(argv))
        if argv[:3] == ['kind', 'get', 'nodes']:
            return 0, 'n1\nn2\n', ''
        return 0, '', ''

    def verifier(self, bad_digest='e' * 64, uid='uid-1'):
        store = self.store

        class V:
            class Refused(Exception):
                pass

            @staticmethod
            def verify_images(store_, good_, tag, sh=None):
                d = os.path.join(store, planner.F06_DIR)
                os.makedirs(d, exist_ok=True)
                rec = {'verdict': 'PASS', 'recipe_sha256': common.sha256_file(planner.F06_RECIPE), 'variant': planner.F06_VARIANT,
                       'source_revision': 'a' * 40, 'good_image': good_, 'bad_image': '%s@sha256:%s' % (tag, bad_digest)}
                with open(os.path.join(d, 'IMAGE-VERIFY.json'), 'w') as f:
                    json.dump(rec, f)
                return rec   # as the real verify_images: the record it wrote

            @staticmethod
            def verify_nodes(store_, context, kubectl=None, kubeconfig=None):
                d = os.path.join(store, planner.F06_DIR)
                with open(os.path.join(d, 'IMAGE-VERIFY.json'), 'rb') as f:
                    iv = hashlib.sha256(f.read()).hexdigest()
                with open(os.path.join(d, 'NODES-VERIFY.json'), 'w') as f:
                    json.dump({'verdict': 'PASS', 'image_verify_sha256': iv, 'nodes': {'n1': 'ok', 'n2': 'ok'}, 'cluster_uid': uid}, f)
        return V

    def prepare(self, **kw):
        return wi.prepare_f06(self.store, 'odys-local', 'kind-odys-local', os.path.join(self.d, 'kubeconfig'), self.manifest, ['n1', 'n2'],
                              'uid-1', sh=self.sh, log=lambda m: None, await_nodes=lambda *a: [], **kw)

    def test_the_bad_image_is_built_offline_loaded_and_verified_once_per_build_and_cluster(self):
        self.assertTrue(wi.needs_f06(['F03', 'F06']) and wi.needs_f06(['IC-1']) and not wi.needs_f06(['F03', 'DC-1v2']))
        b = self.prepare(verifier=self.verifier())
        self.assertEqual((b['good_image'], b['bad_digest'], b['source_revision']), (self.good, 'sha256:' + 'e' * 64, 'a' * 40))
        build = [c for c in self.calls if 'build' in c and 'docker' in c]
        self.assertEqual(len(build), 1)
        self.assertIn('--network', build[0])
        self.assertEqual(build[0][build[0].index('--network') + 1], 'none')
        self.assertIn('GOOD_IMAGE=localhost/arena-runtime:aaaa', build[0])
        self.assertIn(['kind', 'load', 'docker-image', wi.bad_tag('a' * 40), '--name', 'odys-local'], self.calls)
        for node in ('n1', 'n2'):
            self.assertIn(['docker', 'exec', node, 'ctr', '-n', 'k8s.io', 'images', 'tag', '--force', wi.bad_tag('a' * 40),
                           '%s@sha256:%s' % (wi.bad_tag('a' * 40), 'e' * 64)], self.calls)
        n = len(self.calls)
        self.assertEqual(self.prepare(verifier=self.verifier()), b, 'verified records of this build on this cluster are reused')
        self.assertEqual(len(self.calls), n, 'nothing is rebuilt')

    def test_records_of_another_cluster_are_set_aside_and_the_image_rebuilt(self):
        self.prepare(verifier=self.verifier())
        n = len(self.calls)
        b = wi.prepare_f06(self.store, 'odys-local', 'kind-odys-local', os.path.join(self.d, 'kubeconfig'), self.manifest, ['n1', 'n2'],
                           'uid-OTHER', sh=self.sh, log=lambda m: None, verifier=self.verifier(uid='uid-OTHER'),
                           await_nodes=lambda *a: [])
        self.assertEqual(b['good_image'], self.good)
        self.assertGreater(len(self.calls), n, 'built and loaded again for this cluster')
        moved = [x for x in os.listdir(os.path.join(self.store, planner.F06_DIR)) if x.startswith('superseded-')]
        self.assertEqual(len(moved), 1, 'the records of the other cluster are kept aside, never deleted')

    def test_a_build_without_a_runtime_image_is_refused(self):
        self.manifest['runtime_image'] = None
        with self.assertRaises(wi.ImagesRefused):
            self.prepare(verifier=self.verifier())
        self.assertEqual(self.calls, [])


class RunProfiles(Tmp):
    def test_the_offer_is_the_fourteen_scenarios_and_the_five_profiles(self):
        self.assertEqual(list(planner.OFFERED), SCENARIOS)
        self.assertEqual(le.scenario_ids(), SCENARIOS)
        self.assertEqual(sorted(planner.RUN_PROFILES), ['large-dense', 'large-sparse', 'medium', 'small-dense', 'small-sparse'])
        self.assertEqual(planner.DEFAULT_RUN_PROFILE, 'small-sparse')

    def test_odys_scenarios_lists_name_alias_and_what_each_injects(self):
        spec = importlib.util.spec_from_file_location('odys_local_names', ODYS_LOCAL)
        ol = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(ol)
        out = io.StringIO()
        with mock.patch('sys.stdout', out):
            self.assertEqual(ol.main(['scenarios', '--json']), 0)
        s = json.loads(out.getvalue())
        # the 14 scenarios, then the 3 healthy controls (kind control, run by name only, never by --all)
        self.assertEqual([e['alias'] for e in s['scenario_details']], SCENARIOS + ['HC-1', 'HC-2', 'HC-3'])
        self.assertEqual([e['kind'] for e in s['scenario_details']][-3:], ['control'] * 3)
        self.assertEqual(s['scenarios'], [e['name'] for e in s['scenario_details']])
        self.assertEqual(s['scenarios'][:2], ['pod-crash', 'service-latency'])
        out = io.StringIO()
        with mock.patch('sys.stdout', out):
            self.assertEqual(ol.main(['scenarios']), 0)
        text = out.getvalue()
        for e in s['scenario_details']:
            self.assertRegex(text, r'(?m)^%s +%s +%s +%s$' % (re.escape(e['name']), re.escape(e['alias']), e['kind'], re.escape(e['injects'])))


class RunByName(Tmp):
    """`odys run <NAME>`: odys_local resolves a plain name or its code to the code before anything is launched; an unknown
    name is a usage error (64) that lists the names. --all is unchanged: the 14 codes, in order."""

    def setUp(self):
        super().setUp()
        spec = importlib.util.spec_from_file_location('odys_local_run_name', ODYS_LOCAL)
        self.ol = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.ol)
        self.home = os.path.join(self.d, 'local')
        os.makedirs(os.path.join(self.home, 'sessions'), mode=0o700)
        le.issue_session(self.home, 'odys-local', dict(le.EXECUTION_LIMITS), time.time(), topology=le.TOPOLOGY_FACTORY,
                         runtime_image_digest=DIGEST, mode='auto')
        self.launched = []
        env = mock.patch.dict(os.environ, {'ODYS_LOCAL_HOME': self.home})
        env.start()
        self.addCleanup(env.stop)

    def main(self, *argv, as_json=True):
        def execute(home, store, scenarios, name, **kw):
            self.launched.append(scenarios)
            return {'status': 'PLANNED', 'campaign_id': 'c', 'resumed': False, 'execution': 'PLAN_ONLY', 'clusters': [name],
                    'profile': kw.get('profile'), 'mode': kw.get('mode'), 'approve_high': None, 'reason': '',
                    'results': [{'scenario': s, 'outcome': 'PLANNED', 'result': None, 'cleanup': None, 'exit': 0, 'record': 'r',
                                 'reason': ''} for s in scenarios], 'not_launched': [], 'campaign': 'CAMPAIGN.json'}
        out, err = io.StringIO(), io.StringIO()
        with mock.patch.object(le, 'execute', execute), mock.patch('sys.stdout', out), mock.patch('sys.stderr', err):
            rc = self.ol.main(list(argv) + ['--store', os.path.join(self.d, 'store')] + (['--json'] if as_json else []))
        return rc, out.getvalue() + err.getvalue()

    def test_a_name_and_its_code_launch_the_same_code(self):
        for given, code in (('pod-crash', 'F01'), ('F01', 'F01'), ('chained-latency-pod-crash', 'DC-1v2'), ('DC-1v2', 'DC-1v2'),
                            ('errors-plus-bad-deploy', 'IC-1'), ('IC-1', 'IC-1'), ('chained-kafka-lag-pod-crash', 'QW-1v2')):
            with self.subTest(given):
                self.assertEqual(self.main('run', given, '--plan')[0], 0)
                self.assertEqual(self.launched[-1], [code])
        self.assertEqual(self.main('run', '--all', '--plan')[0], 0)
        self.assertEqual(self.launched[-1], SCENARIOS)

    def test_an_unknown_name_is_refused_before_anything_is_launched(self):
        for given in ('pod-crashes', 'f01', 'F10', 'DC-1', 'IC-2', 'chained-latency', 'POD-CRASH'):
            with self.subTest(given):
                rc, out = self.main('run', given)
                self.assertEqual(rc, 64, out)
                self.assertIn('unknown scenario', json.loads(out)['reason'])
                self.assertIn('chained-errors-pod-crash', json.loads(out)['reason'])
        self.assertEqual(self.launched, [])

    def test_the_run_summary_shows_names(self):
        rc, out = self.main('run', 'DC-2v2', '--plan', as_json=False)
        self.assertEqual(rc, 0, out)
        self.assertIn('chained-errors-pod-crash', out)
        self.assertNotIn('DC-2v2', out)

    def test_a_profile_selects_the_scenario_profile_and_the_world_regime(self):
        self.assertEqual(planner.run_profile(None), ('small-sparse', 'small_sparse'))
        self.assertEqual(planner.run_profile('small-dense'), ('small-dense', 'small_dense'))
        self.assertEqual(planner.run_profile('medium'), ('medium-mixed', 'medium_mixed'))
        self.assertEqual(planner.run_profile('large-sparse'), ('large-dense', 'large_sparse'))
        self.assertEqual(planner.run_profile('large-dense'), ('large-dense', 'large_dense'))
        with self.assertRaises(planner.PlannerRefused):
            planner.run_profile('huge')
        for name, (pid, regime) in planner.RUN_PROFILES.items():
            lab = {'run_profile': name}
            self.assertEqual(factory_cli.run_profile(lab), (pid, regime))
            self.assertEqual(factory_cli._profile(lab)['profile_id'] if 'profile_id' in factory_cli._profile(lab) else pid, pid)

    def test_the_world_block_takes_the_regime_and_the_discovered_capacity(self):
        cap = cc.from_nodes(NODES)
        auth = cc.judge_authority(cap, os.path.join(self.d, 'auth'))
        self.assertEqual(cc.judge_authority(cap, os.path.join(self.d, 'auth')), auth, 'content addressed, written once')
        block = planner.world_block({'source': {'revision': 'a' * 40}}, lab_env.RUNTIME_REPOSITORY, DIGEST, auth, regime='large_dense')
        self.assertEqual((block['regime'], block['cluster_cpu_milli'], block['cluster_memory_mib'], block['cluster_pods']),
                         ('large_dense', cap['cluster_cpu_milli'], cap['cluster_memory_mib'], cap['cluster_pods']))
        self.assertEqual((block['generator_sha'], block['arena_image_digest']), ('a' * 40, DIGEST))

    def test_the_factory_child_takes_the_profile_mode_and_approve_high(self):
        argv = ['--local-home', self.d, 'run', '--family', 'F03', '--profile', 'large-sparse', '--mode', 'observe', '--approve-high', 'auto']
        seen = []

        def stop(*a, **kw):
            seen.append((os.environ.get(factory_cli.MODE_ENV), os.environ.get('ODYS_APPROVE_HIGH')))
            raise factory_cli.FactoryRefused('stop here')
        with mock.patch.object(factory_cli, 'launch_children_problem', lambda: ''), mock.patch.object(factory_cli, 'ensure_docker', stop), \
                mock.patch.dict(os.environ, {'ODYS_APPROVE_HIGH': 'manual'}, clear=False):
            factory_cli.main(argv)
            factory_cli.main(['--local-home', self.d, 'run', '--family', 'F03'])
        self.assertEqual(seen, [('observe', 'manual'), ('auto', 'manual')],
                         'the mode reaches the remediation side; --approve-high never goes into the environment, and the '
                         "caller's ODYS_APPROVE_HIGH is neither changed nor read; the default mode is auto")
        self.assertFalse(hasattr(factory_cli, 'APPROVE_HIGH_ENV'))
        for bad in (['--profile', 'huge'], ['--mode', 'remediate'], ['--approve-high', 'yes'], ['--authorize'], ['--i-state', 'x']):
            with self.subTest(bad), self.assertRaises(SystemExit) as cm, mock.patch('sys.stderr'):
                factory_cli.main(['--local-home', self.d, 'run', '--family', 'F03'] + bad)
            self.assertEqual(cm.exception.code, 2)


NODES = {'items': [
    {'metadata': {'name': 'cp'}, 'spec': {'taints': [{'effect': 'NoSchedule', 'key': 'node-role.kubernetes.io/control-plane'}]},
     'status': {'conditions': [{'type': 'Ready', 'status': 'True'}], 'allocatable': {'cpu': '4', 'memory': '8Gi', 'pods': '110'}}},
    {'metadata': {'name': 'w1'}, 'spec': {}, 'status': {'conditions': [{'type': 'Ready', 'status': 'True'}],
                                                     'allocatable': {'cpu': '4', 'memory': '8Gi', 'pods': '110'}}},
    {'metadata': {'name': 'w2'}, 'spec': {}, 'status': {'conditions': [{'type': 'Ready', 'status': 'True'}],
                                                     'allocatable': {'cpu': '3500m', 'memory': '6Gi', 'pods': '110'}}},
    {'metadata': {'name': 'w3'}, 'spec': {}, 'status': {'conditions': [{'type': 'Ready', 'status': 'False'}],
                                                     'allocatable': {'cpu': '4', 'memory': '8Gi', 'pods': '110'}}}]}


class Capacity(unittest.TestCase):
    def test_the_capacity_is_the_ready_schedulable_untainted_nodes(self):
        cap = cc.from_nodes(NODES)
        self.assertEqual(cap, {'cluster_cpu_milli': 7500, 'cluster_memory_mib': 14 * 1024, 'cluster_pods': 220, 'nodes': ['w1', 'w2']})
        self.assertEqual(cc.deployment(cap)['profile_name'], cc.PROFILE_NAME)
        with self.assertRaises(cc.CapacityRefused):
            cc.from_nodes({'items': NODES['items'][:1] + NODES['items'][3:]})
        with self.assertRaises(cc.CapacityRefused):
            cc.from_nodes({})

    def test_discover_reads_the_nodes_read_only(self):
        class K:
            calls = []

            def json(self, *a):
                self.calls.append(a)
                return NODES
        k = K()
        self.assertEqual(cc.discover(k)['cluster_pods'], 220)
        self.assertEqual(K.calls, [('get', 'nodes', '-o', 'json')])


class Execute(Tmp):
    """local_env.execute: each scenario is one Factory child with a fixed argv, on the cluster of its home and port."""

    def setUp(self):
        super().setUp()
        self.home = os.path.join(self.d, 'clusters', 'odys-local-3')
        os.makedirs(self.home, mode=0o700)
        self.store = os.path.join(self.d, 'store')     # absent: execute creates it (a fresh host)
        self.cstore = os.path.join(self.store, 'clusters', 'odys-local-3')
        self.runs = []

    def runner(self, argv, env=None, cwd=None):
        self.runs.append((argv, env))
        return 0

    def execute(self, scenarios, **kw):
        with mock.patch.object(le, '_launch_problem', lambda *a, **k: ('', {'content_sha256': 'x' * 64}, None)):
            return le.execute(self.home, self.store, scenarios, name='odys-local-3', tools=('/usr/bin/kubectl', '/tmp/gomod'), runner=self.runner,
                              now=1_800_000_000, prepare=lambda *a: {'f06': 'prepared'}, **kw)

    def test_the_child_argv_carries_profile_mode_approve_high_and_the_port_of_the_cluster(self):
        r = self.execute(['F03', 'F06'], profile='large-dense', mode='auto', approve_high='auto', prom_port=19094)
        self.assertEqual([a[a.index('--family') + 1] for a, _ in self.runs], ['F03', 'F06'])
        for argv, env in self.runs:
            self.assertEqual(argv[argv.index('--prom-port') + 1], '19094')
            self.assertEqual(argv[argv.index('--local-name') + 1], 'odys-local-3')
            self.assertEqual(argv[argv.index('--local-home') + 1], self.home)
            self.assertEqual(argv[argv.index('--store') + 1], self.cstore, 'cluster 2 has its own store subtree')
            self.assertEqual(argv[argv.index('run'):][3:], ['--mode', 'auto', '--profile', 'large-dense', '--approve-high', 'auto'])
            self.assertEqual(env['KUBECONFIG'], os.path.join(self.home, 'kubeconfig'))
            for word in ('--authorize', '--i-state', '--i-am-the-human-operator', '--provider-opt-in', '--seed'):
                self.assertNotIn(word, argv)
        self.assertEqual((r['profile'], r['mode'], r['approve_high'], r['prom_port'], r['prepared']), ('large-dense', 'auto', 'auto', 19094, {'f06': 'prepared'}))
        self.assertEqual(r['execution'], 'BOUNDED')

    def test_each_cluster_has_its_own_store_and_cluster_1_leaves_cluster_0s_f06_records_intact(self):
        """Clusters run at once: each gets its own store (writer lock, f06 records, run dirs). Cluster 0 keeps the base store,
        cluster i uses <store>/clusters/<name>. Preparing F06 on another cluster sets aside only that cluster's records."""
        self.assertEqual(le.cluster_store(self.store, 'odys-local'), os.path.abspath(self.store))
        self.assertEqual(le.cluster_store(self.store, 'odys-local-3'), self.cstore)
        store_mod.ensure(self.store)
        f06 = os.path.join(self.store, planner.F06_DIR)
        os.makedirs(f06, mode=0o700)
        for n in ('IMAGE-VERIFY.json', 'NODES-VERIFY.json'):
            with open(os.path.join(f06, n), 'w') as f:
                f.write('{"cluster": 0}')
        seen = []

        def prepare(home, store, name, sc):            # what world_images.prepare_f06 does first with records that do not verify
            seen.append(store)
            os.makedirs(os.path.join(store, planner.F06_DIR), mode=0o700, exist_ok=True)
            with open(os.path.join(store, planner.F06_DIR, 'IMAGE-VERIFY.json'), 'w') as f:
                f.write('{"stale": true}')
            wi._set_aside(store, 'stale', lambda m: None)
            return {'f06': 'b'}
        with mock.patch.object(le, '_launch_problem', lambda *a, **k: ('', {'content_sha256': 'x' * 64}, None)):
            le.execute(self.home, self.store, ['F06'], name='odys-local-3', tools=('/usr/bin/kubectl', '/tmp/gomod'), runner=self.runner,
                       now=1_800_000_000, prepare=prepare)
        self.assertEqual(seen, [self.cstore])
        self.assertEqual(sorted(os.listdir(f06)), ['IMAGE-VERIFY.json', 'NODES-VERIFY.json'], 'cluster 0 records untouched')
        self.assertEqual(store_mod.problems(self.cstore), [])
        self.assertTrue(os.path.isdir(os.path.join(self.cstore, 'factory')), 'the run dirs are under the cluster store')
        self.assertFalse(os.path.lexists(os.path.join(self.store, 'factory')))

    def test_the_base_store_stop_stops_every_cluster(self):
        store_mod.ensure(self.store)
        open(store_mod.paths(self.store)['stop'], 'w').close()
        why, _, _ = le._launch_problem(self.home, self.cstore, 'odys-local-3', 1_800_000_000, global_store=self.store, busy=None)
        self.assertIn('STOP latch %s' % store_mod.paths(self.store)['stop'], why)
        with self.assertRaisesRegex(le.LocalRefused, 'STOP'):
            le.execute(self.home, self.store, ['F01'], name='odys-local-3', tools=('/usr/bin/kubectl', '/tmp/gomod'), runner=self.runner,
                       now=1_800_000_000, prepare=lambda *a: {}, busy=None)
        self.assertEqual(self.runs, [])

    def test_the_defaults_and_plan_only(self):
        r = self.execute(['QW-1v2'], plan_only=True)
        argv = self.runs[0][0]
        self.assertEqual(argv[argv.index('run'):], ['run', '--family', 'QW-1v2', '--mode', 'auto', '--plan-only'])
        self.assertEqual((r['profile'], r['mode'], r['execution'], r['prepared']), ('small-sparse', 'auto', 'PLAN_ONLY', {}))

    def test_a_plain_name_runs_as_its_code_and_the_record_keeps_the_code(self):
        """scenario_names: `chained-kafka-lag-pod-crash` is QW-1v2. The Factory child, the seed stream and the campaign record
        get the code, never the name; an unknown name is a usage error."""
        r = self.execute(['chained-kafka-lag-pod-crash'], plan_only=True)
        argv = self.runs[0][0]
        self.assertEqual(argv[argv.index('run'):], ['run', '--family', 'QW-1v2', '--mode', 'auto', '--plan-only'])
        self.assertEqual([x['scenario'] for x in r['results']], ['QW-1v2'])
        with open(r['campaign']) as f:
            self.assertEqual(json.load(f)['scenarios'], ['QW-1v2'])
        with self.assertRaises(le.LocalRefused) as cm:
            self.execute(['chained-kafka-lag'])
        self.assertEqual(cm.exception.code, 64)
        self.assertIn('chained-kafka-lag-pod-crash (QW-1v2)', str(cm.exception))

    def test_a_refused_scenario_does_not_stop_the_next_one(self):
        r = self.execute(list(SCENARIOS))
        self.assertEqual(len(self.runs), 14, 'every scenario is launched in order, none waits for an approval')
        self.assertEqual(r['not_launched'], [])

    def test_usage_errors(self):
        for kw in ({'scenarios': ['F99']}, {'scenarios': []}, {'scenarios': ['F03'], 'profile': 'huge'}, {'scenarios': ['F03'], 'mode': 'remediate'},
                   {'scenarios': ['F03'], 'approve_high': 'yes'}):
            with self.subTest(kw), self.assertRaises(le.LocalRefused) as cm:
                self.execute(**kw)
            self.assertEqual(cm.exception.code, 64)
        self.assertEqual(self.runs, [])


class MultiCluster(Tmp):
    """`odys run --clusters N`: the episodes are spread over the clusters in waves, one episode per cluster at a time, each
    cluster with its own writer lock, store and Prometheus port; every cluster is admitted again before every wave."""

    def setUp(self):
        super().setUp()
        self.base = os.path.join(self.d, 'local')
        self.slots = le.cluster_slots(self.base, 2)
        for sl in self.slots:
            os.makedirs(sl['home'], mode=0o700, exist_ok=True)
        self.store = os.path.join(self.d, 'store')
        self.runs, self.admitted = [], []

    def runner(self, argv, env=None, cwd=None):
        self.runs.append((argv, env))
        return 0

    def execute(self, scenarios, runner=None, **kw):
        def admit(home, store, name, now, session_sha=None, **k):
            self.admitted.append(name)
            return '', {'content_sha256': 'x' * 64}, None
        with mock.patch.object(le, '_launch_problem', admit):
            return le.execute(self.slots[0]['home'], self.store, scenarios, tools=('/usr/bin/kubectl', '/tmp/gomod'),
                              runner=runner or self.runner, now=1_800_000_000, prepare=lambda *a: {}, clusters=self.slots, **kw)

    def test_episodes_are_spread_in_waves_and_never_two_on_one_cluster(self):
        out = self.execute(['F01', 'F03', 'F05', 'F07', 'F09'])
        got = [(a[a.index('--family') + 1], a[a.index('--local-name') + 1], a[a.index('--store') + 1], a[a.index('--prom-port') + 1],
                e['KUBECONFIG']) for a, e in self.runs]
        names = [sl['name'] for sl in self.slots]
        stores = [le.cluster_store(self.store, n) for n in names]
        kube = [os.path.join(sl['home'], 'kubeconfig') for sl in self.slots]
        self.assertEqual(got, [('F01', names[0], stores[0], '19092', kube[0]), ('F03', names[1], stores[1], '19093', kube[1]),
                               ('F05', names[0], stores[0], '19092', kube[0]), ('F07', names[1], stores[1], '19093', kube[1]),
                               ('F09', names[0], stores[0], '19092', kube[0])])
        self.assertEqual(self.admitted, names * 4, 'both clusters admitted before the campaign and again right before each wave')
        self.assertEqual((out['clusters'], out['status']), (names, 'FAILED'), 'the doubles write no records: not a success')
        rec = common.read_json(out['campaign'])
        self.assertEqual([c['name'] for c in rec['clusters']], names)
        self.assertEqual([e['cluster'] for e in rec['episodes']], [names[0], names[1], names[0], names[1], names[0]])

    def test_the_writer_lock_of_every_cluster_is_held_throughout(self):
        held = []

        def runner(argv, env=None, cwd=None):
            for sl in self.slots:
                try:
                    with le.Writer(sl['home']):
                        held.append(False)
                except le.LocalRefused:
                    held.append(True)
            return 0
        self.execute(['F01', 'F03'], runner=runner)
        self.assertEqual(held, [True] * 4)

    def test_an_interruption_stops_the_wave_and_the_rest_is_recorded_not_launched(self):
        def runner(argv, env=None, cwd=None):
            raise le.ChildInterrupted(130)
        out = self.execute(['F01', 'F03', 'F05'], runner=runner)
        self.assertEqual((out['status'], out['not_launched']), ('INTERRUPTED', ['F03', 'F05']))
        rec = common.read_json(out['campaign'])
        self.assertEqual([e['outcome'] for e in rec['episodes']], ['INTERRUPTED', 'NOT_LAUNCHED', 'NOT_LAUNCHED'])

    def test_the_production_launcher_starts_the_whole_wave_before_waiting(self):
        events = []

        class Child:
            def __init__(self, argv):
                self.argv = argv
                events.append(('start', argv[0]))

            def wait(self):
                events.append(('wait', self.argv[0]))
                return 0
        with mock.patch.object(le.subprocess, 'Popen', lambda argv, env, cwd, stdout: Child(argv)):
            self.assertEqual(le._launch_many([(['a'], {}, '/'), (['b'], {}, '/')]), [0, 0])
        self.assertEqual(events, [('start', 'a'), ('start', 'b'), ('wait', 'a'), ('wait', 'b')])

    def test_a_cluster_named_twice_is_refused(self):
        with self.assertRaisesRegex(le.LocalRefused, 'named twice'):
            le.execute(self.slots[0]['home'], self.store, ['F01'], clusters=[self.slots[0], self.slots[0]], runner=self.runner)
        self.assertEqual(self.runs, [])

    # ---- children with their own records
    @staticmethod
    def record(argv, result='VALID_EPISODE', cleanup='CLEAN'):
        """The RESULT.json a Factory child leaves in the invocation directory it claimed."""
        d = factory_cli.invocation_dir(argv[argv.index('--store') + 1], argv[argv.index('--invocation-dir') + 1])
        fam = argv[argv.index('--family') + 1]
        common.write_once(os.path.join(d, 'RESULT.json'), {'family': fam, 'attempts': [
            {'attempt': 1, 'episode_id': 'ep-' + fam, 'result': result, 'cleanup': cleanup}]}, mode=0o444)

    def children(self, plan):
        """A runner whose child for scenario S does plan[S]: 'valid', 'residue' (VALID_EPISODE, cleanup FAILED_RESIDUE),
        'interrupt' (ChildInterrupted), 'oserror' (could not start); default valid."""
        def runner(argv, env=None, cwd=None):
            fam = argv[argv.index('--family') + 1]
            what = plan.get(fam, 'valid')
            if what == 'interrupt':
                raise le.ChildInterrupted(130)
            if what == 'oserror':
                raise OSError(24, 'Too many open files')
            self.runs.append((argv, env))
            self.record(argv, cleanup='FAILED_RESIDUE' if what == 'residue' else 'CLEAN')
            return 0
        return runner

    def post_sealer(self, side=None):
        calls = []

        def ps(base, cstore, record, cid, ep, root, approve_high=None, mode=None):
            calls.append((ep, mode, common.read_json(record)['status']))
            if side:
                side(ep)
            return {'status': 'DONE'}
        return ps, calls

    def test_an_interrupted_wave_keeps_the_outcome_of_a_child_that_finished_with_its_own_record(self):
        root = os.path.join(self.d, 'post-seal')
        ps, calls = self.post_sealer()
        out = self.execute(['F01', 'F03', 'F05'], runner=self.children({'F03': 'interrupt'}), post_seal_root=root, post_seal_fn=ps)
        rec = common.read_json(out['campaign'])
        self.assertEqual(out['status'], 'INTERRUPTED')
        self.assertTrue(out['reason'].startswith('F03 ') and 'F01' not in out['reason'], out['reason'])
        self.assertEqual([e['outcome'] for e in rec['episodes']], ['VALID', 'INTERRUPTED', 'NOT_LAUNCHED'])
        self.assertEqual(rec['episodes'][0]['post_seal']['status'], 'NOT_RUN', 'no post-seal inside an interruption')
        self.assertEqual(calls, [])
        self.runs.clear()
        again = self.execute(None, runner=self.children({}), resume=out['campaign_id'], post_seal_root=root, post_seal_fn=ps)
        self.assertEqual([a[a.index('--family') + 1] for a, _ in self.runs], ['F03', 'F05'], 'the finished F01 is not launched again')
        self.assertEqual(([c[0] for c in calls], again['status']), (['ep-F01', 'ep-F03', 'ep-F05'], 'COMPLETE'))

    def test_a_stop_set_during_a_wave_is_seen_before_the_next_wave_prepares_its_images(self):
        self.stop, prepared = False, []

        def admit(home, store, name, now, session_sha=None, **k):
            return ('the STOP latch is set' if self.stop else ''), {'content_sha256': 'x' * 64}, None

        def runner(argv, env=None, cwd=None):
            self.stop = True                             # touched while wave 1 runs
            return self.children({})(argv, env, cwd)
        with mock.patch.object(le, '_launch_problem', admit):
            out = le.execute(self.slots[0]['home'], self.store, ['F01', 'F03', 'F06'], tools=('/usr/bin/kubectl', '/tmp/gomod'),
                             runner=runner, now=1_800_000_000, prepare=lambda *a: prepared.append(a) or {}, clusters=self.slots)
        self.assertEqual((out['status'], prepared, out['not_launched']), ('REFUSED', [], ['F06']), 'no image build after the STOP')
        self.assertIn('STOP', out['reason'])

    def test_every_wave_is_admitted_again_right_before_its_launch(self):
        self.stop = False

        def admit(home, store, name, now, session_sha=None, **k):
            self.admitted.append(name)
            return ('the STOP latch is set' if self.stop else ''), {'content_sha256': 'x' * 64}, None

        def prepare(*a):
            self.stop = True                             # set while the world images were being prepared
            return {}
        with mock.patch.object(le, '_launch_problem', admit):
            out = le.execute(self.slots[0]['home'], self.store, ['F06', 'F01'], tools=('/usr/bin/kubectl', '/tmp/gomod'),
                             runner=self.children({}), now=1_800_000_000, prepare=prepare, clusters=self.slots)
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], self.runs), ('REFUSED', []), 'nothing launches after the STOP')
        self.assertIn('STOP', out['reason'])
        self.assertEqual([e['outcome'] for e in rec['episodes']], ['NOT_LAUNCHED', 'NOT_LAUNCHED'])
        self.assertEqual(out['not_launched'], ['F06', 'F01'])

    def test_a_resumed_post_seal_is_followed_by_admission_before_the_first_wave(self):
        root = os.path.join(self.d, 'post-seal')
        ps, _ = self.post_sealer()
        out = self.execute(['F01', 'F03', 'F05'], runner=self.children({'F03': 'interrupt'}), post_seal_root=root, post_seal_fn=ps)
        self.stop = False

        def admit(home, store, name, now, session_sha=None, **k):
            return ('the STOP latch is set' if self.stop else ''), {'content_sha256': 'x' * 64}, None
        ps2, calls = self.post_sealer(side=lambda ep: setattr(self, 'stop', True))
        self.runs.clear()
        with mock.patch.object(le, '_launch_problem', admit):
            again = le.execute(self.slots[0]['home'], self.store, None, tools=('/usr/bin/kubectl', '/tmp/gomod'), runner=self.children({}),
                               now=1_800_000_000, prepare=lambda *a: {}, clusters=self.slots, resume=out['campaign_id'],
                               post_seal_root=root, post_seal_fn=ps2)
        self.assertEqual(([c[0] for c in calls], self.runs, again['status']), (['ep-F01'], [], 'REFUSED'))

    def test_an_unclean_cleanup_is_recorded_failed_before_the_post_seal_and_a_ctrl_c_there_keeps_it(self):
        root = os.path.join(self.d, 'post-seal')
        seen = []

        def cut(base, cstore, record, cid, ep, root_, approve_high=None, mode=None):
            seen.append(common.read_json(record)['status'])
            raise KeyboardInterrupt
        out = self.execute(['F01', 'F03', 'F05'], runner=self.children({'F03': 'residue'}), post_seal_root=root, post_seal_fn=cut)
        rec = common.read_json(out['campaign'])
        self.assertEqual(seen, ['FAILED'], 'the campaign was FAILED before any post-seal ran')
        self.assertEqual((out['status'], rec['status']), ('FAILED', 'FAILED'), 'exit 3, not 130')
        self.assertIn('F03', out['reason'])
        self.assertEqual([e['outcome'] for e in rec['episodes']], ['VALID', 'FAILED', 'NOT_LAUNCHED'])
        self.assertEqual(rec['episodes'][0]['post_seal']['status'], 'NOT_RUN')

    def test_a_child_that_cannot_start_ends_the_campaign_failed_with_the_launched_ones_examined(self):
        out = self.execute(['F01', 'F03', 'F05'], runner=self.children({'F03': 'oserror'}))
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], rec['status']), ('FAILED', 'FAILED'))
        self.assertIn('OSError', rec['reason'])
        self.assertEqual([e['outcome'] for e in rec['episodes']], ['VALID', 'NOT_LAUNCHED', 'NOT_LAUNCHED'])

    def test_the_production_launcher_waits_for_the_started_children_when_one_cannot_start(self):
        started = []

        class Child:
            def __init__(self, argv):
                started.append(argv[0])

            def wait(self):
                return 0

        def popen(argv, env, cwd, stdout):
            if argv[0] == 'b':
                raise OSError(24, 'Too many open files')
            return Child(argv)
        with mock.patch.object(le.subprocess, 'Popen', popen):
            with self.assertRaises(le.WaveFailed) as e:
                le._launch_many([(['a'], {}, '/'), (['b'], {}, '/'), (['c'], {}, '/')])
        self.assertEqual((started, e.exception.rcs), (['a'], [0]))
        self.assertIn('Too many open files', str(e.exception))

    def test_a_ctrl_c_while_a_wave_is_built_leaves_nothing_running(self):
        def prepare(*a):
            raise KeyboardInterrupt
        with mock.patch.object(le, '_launch_problem', lambda *a, **k: ('', {'content_sha256': 'x' * 64}, None)):
            out = le.execute(self.slots[0]['home'], self.store, ['F01', 'F06'], tools=('/usr/bin/kubectl', '/tmp/gomod'),
                             runner=self.children({}), now=1_800_000_000, prepare=prepare, clusters=self.slots)
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], self.runs), ('INTERRUPTED', []))
        self.assertEqual([(e['outcome'], 'earlier' in e) for e in rec['episodes']], [('NOT_LAUNCHED', False)] * 2)

    def test_any_other_error_still_finishes_the_record(self):
        def prepare(*a):
            raise RuntimeError('disk on fire')
        with mock.patch.object(le, '_launch_problem', lambda *a, **k: ('', {'content_sha256': 'x' * 64}, None)):
            out = le.execute(self.slots[0]['home'], self.store, ['F06', 'F01'], tools=('/usr/bin/kubectl', '/tmp/gomod'),
                             runner=self.children({}), now=1_800_000_000, prepare=prepare, clusters=self.slots)
        rec = common.read_json(out['campaign'])
        self.assertEqual((out['status'], rec['status']), ('FAILED', 'FAILED'))
        self.assertIn('RuntimeError: disk on fire', rec['reason'])
        self.assertNotIn('RUNNING', [e['outcome'] for e in rec['episodes']])


class RemovedOptions(Tmp):
    def test_the_removed_options_are_usage_errors_of_the_local_runner(self):
        env = dict(os.environ, ODYS_LOCAL_HOME=os.path.join(self.d, 'local'), ODYS_BUILD_HOME=os.path.join(self.d, 'build'))
        for argv in (['run', 'F01', '--authorize'], ['run', 'F01', '--i-am-the-human-operator'], ['run', 'F01', '--i-state', 'I approve'],
                     ['run', 'F01', '--provider-opt-in', 'op'], ['run', 'F01', '--execute'], ['run', 'F01', '--seed', '5'],
                     ['run', 'F01', '--reuse-seed'], ['up', '--topology', 'factory'], ['up', '--runtime-image', DIGEST], ['up', '--authorize']):
            with self.subTest(' '.join(argv)):
                p = subprocess.run([sys.executable, '-I', '-B', ODYS_LOCAL] + argv, capture_output=True, text=True, env=env, timeout=120)
                self.assertEqual(p.returncode, 64, p.stdout + p.stderr)
        self.assertFalse(os.path.exists(os.path.join(self.d, 'local')))

    def test_no_approval_variable_is_read(self):
        for rel in ('local_env.py', 'factory_cli.py', 'factory_episode.py', 'admission.py', 'preflight.py', 'planner.py', 'lab_env.py',
                    'store.py', 'host_capacity.py', 'launch_prep.py'):
            with open(os.path.join(REPO, 'factory', rel)) as f:
                src = f.read()
            for word in ('ARENA_FACTORY_PROVIDER_OPT_IN', 'ARENA_FACTORY_F04_BOUNDED_LOCK_APPROVAL', 'LAB-SCOPE', 'release_proof', 'f04_governance'):
                self.assertNotIn(word, src, '%s in %s' % (word, rel))

    def test_the_f04_approval_variable_is_gone(self):
        # arena-gate no longer has the F04 bounded-lock approval gate: nothing names its variable or the Go constant
        for rel in ('rules/f04_bounded_lock.py', 'family_inputs.py', 'planner.py'):
            with open(os.path.join(REPO, 'factory', rel)) as f:
                src = f.read()
            for word in ('F04BoundedLockApproval', 'F04_BOUNDED_LOCK_APPROVAL', 'approval variable'):
                self.assertNotIn(word, src, '%s in %s' % (word, rel))

    def test_no_lift_or_adoption_record_gates_a_family(self):
        # Rule 4: the held-family rules run directly; no lift, adoption or hold record is read anywhere on the family path
        from factory import admission
        from factory.families import base as fb, registry as freg
        from factory.rules import f01_visibility, f02_gate_evidence, f02_mta1, f02_path_a, f02_path_b, f03_c4_band
        for gone in ('lift.py', 'f02_bootstrap.py', 'f02_lane.py'):
            self.assertFalse(os.path.exists(os.path.join(REPO, 'factory', 'rules', gone)), gone)
        for m, gone in ((f01_visibility, ('adoption', 'record_path', 'HOLD_TEXT', 'RECORD_SCHEMA')),
                        (f02_mta1, ('adoption', 'LIFT_ID', 'HOLD_TEXT')), (f03_c4_band, ('adoption', 'LIFT_ID', 'HOLD_TEXT')),
                        (f02_path_a, ('activation', 'dc1_activation', '_lift_lines', 'DECISION_LINE', 'DC1_DECISION_LINE',
                                      'CONTRACT', 'DC1_CONTRACT', 'RELEASE_REVISION', 'release_problem')),
                        (f02_path_b, ('activation', 'DECISION_LINE', 'CONTRACT', 'RELEASE_REVISION')),
                        (f02_gate_evidence, ('activation', 'DECISION_LINE', 'DECISION_LINE_A', 'CONTROL', 'CONTROL_A', 'AUTH_FILE',
                                    '_gate_hook_problems')),
                        (admission, ('held_lifts',)), (fb.FamilyAdapter, ('hold_problems', 'holds'))):
            for n in gone:
                self.assertFalse(hasattr(m, n), '%s.%s' % (m.__name__, n))
        for code, ad in freg.ADAPTERS.items():
            self.assertFalse(hasattr(ad, 'holds') or hasattr(ad, 'hold_problems'), code)
        for dirpath, _, names in os.walk(os.path.join(REPO, 'factory')):
            if '/tests' in dirpath or '__pycache__' in dirpath:
                continue
            for n in names:
                if n.endswith('.py'):
                    with open(os.path.join(dirpath, n)) as f:
                        src = f.read()
                    for word in ('holds_lifted', 'rules import lift', 'lift.verify', 'held_lifts'):
                        self.assertNotIn(word, src, '%s in %s' % (word, n))


class SessionMode(Tmp):
    """INTERFACES §2: `odys up --mode auto|observe` issues the session in that mode (default auto); `odys run` follows the
    session's mode, may lower it (--mode observe) and is refused (exit 2, naming the session) when it asks auto of an
    observe session, also on --resume of an auto campaign."""

    def setUp(self):
        super().setUp()
        spec = importlib.util.spec_from_file_location('odys_local_mode', ODYS_LOCAL)
        self.ol = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(self.ol)
        self.home = os.path.join(self.d, 'local')
        os.makedirs(os.path.join(self.home, 'sessions'), mode=0o700)
        self.calls = []
        env = mock.patch.dict(os.environ, {'ODYS_LOCAL_HOME': self.home})
        env.start()
        self.addCleanup(env.stop)

    def session(self, mode):
        le.issue_session(self.home, 'odys-local', dict(le.EXECUTION_LIMITS), time.time(), topology=le.TOPOLOGY_FACTORY,
                         runtime_image_digest=DIGEST, mode=mode)

    def main(self, *argv):
        def execute(home, store, scenarios, name, **kw):
            self.calls.append(kw)
            return {'status': 'PLANNED'}

        def up_clusters(base, n, **kw):
            self.calls.append(kw)
            return {'status': 'UP', 'clusters': []}
        out = io.StringIO()
        with mock.patch.object(le, 'execute', execute), mock.patch.object(le, 'up_clusters', up_clusters), \
                mock.patch.object(le, 'load_campaign', lambda store, cid: {'mode': 'auto'}), mock.patch('sys.stdout', out):
            rc = self.ol.main(list(argv) + ['--json'])
        return rc, json.loads(out.getvalue())

    def test_up_takes_the_mode(self):
        self.assertEqual(self.main('up')[0], 0)
        self.assertEqual(self.main('up', '--mode', 'observe')[0], 0)
        self.assertEqual([c['mode'] for c in self.calls], ['auto', 'observe'])
        self.assertEqual(self.main('up', '--mode', 'remediate')[0], 64)

    def test_run_follows_an_observe_session_and_refuses_auto(self):
        self.session('observe')
        store = os.path.join(self.d, 'store')
        self.assertEqual(self.main('run', 'F01', '--store', store)[0], 0)
        self.assertEqual(self.main('run', 'F01', '--store', store, '--mode', 'observe')[0], 0)
        self.assertEqual([c['mode'] for c in self.calls], ['observe', 'observe'])
        rc, out = self.main('run', 'F01', '--store', store, '--mode', 'auto')
        self.assertEqual(rc, 2)
        self.assertIn('observe', out['reason'])
        self.assertIn(os.path.join(self.home, 'sessions', 'SESSION-'), out['reason'], 'the reason names the session')
        rc, out = self.main('run', '--resume', 'campaign-20270115T080005Z', '--store', store)
        self.assertEqual(rc, 2, 'an auto campaign does not resume on an observe session')
        self.assertEqual(len(self.calls), 2, 'nothing is launched when refused')

    def test_run_on_an_auto_session_may_lower_it(self):
        self.session('auto')
        store = os.path.join(self.d, 'store')
        for argv in ((), ('--mode', 'observe'), ('--mode', 'auto')):
            self.assertEqual(self.main('run', 'F01', '--store', store, *argv)[0], 0)
        self.assertEqual(self.main('run', '--resume', 'campaign-20270115T080005Z', '--store', store)[0], 0)
        self.assertEqual([c['mode'] for c in self.calls], ['auto', 'observe', 'auto', 'auto'])


class StopReachesTheConnectorStore(Tmp):
    """`odys stop` sets the STOP latch of the store the cluster's connector config names (connector_init factory_store:
    cluster_store(factory_store_base(), name)), the one the Engine reads before any action, beside the cluster home's."""

    def test_stop_sets_the_latch_the_engine_reads(self):
        spec = importlib.util.spec_from_file_location('odys_local_stop', ODYS_LOCAL)
        ol = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(ol)
        home, store = os.path.join(self.d, 'local'), os.path.join(self.d, 'store')
        store_mod.init(store, 'test')
        with mock.patch.dict(os.environ, {'ODYS_LOCAL_HOME': home, 'ODYS_FACTORY_STORE': store}), mock.patch('sys.stdout', io.StringIO()):
            self.assertEqual(ol.main(['stop', '--json']), 0)
        self.assertTrue(os.path.lexists(store_mod.paths(le.cluster_store(store, 'odys-local'))['stop']))
        self.assertTrue(os.path.lexists(os.path.join(home, 'STOP')))


class NoCampaignRunner(Tmp):
    """The one multi-episode path is `odys run --all` (local_env.execute -> one factory_cli child per scenario -> fe.run).
    campaign.py keeps only the helpers that path uses (entry_seed, episode_id, gate_kwargs, guard_safety_abort) and the
    episode classification; the approved-campaign runner, its approval chain and its F02 lane launch check are gone."""

    def test_the_approved_campaign_runner_and_its_approval_chain_are_gone(self):
        from factory import campaign as cm
        for gone in ('Campaign', 'approval_problems', 'scope_problems', 'lab_invocation_problems', 'LAB_INVOCATION_KIND',
                     'APPROVAL_SCHEMA', 'PLAN_SCHEMA', 'load_plan', 'prepare', 'catalogue', 'main', 'episode_readiness',
                     'readiness', 'safety_block_reason', 'classify', 'CLEAN_CLEANUP'):
            self.assertFalse(hasattr(cm, gone), gone)
        with open(cm.__file__) as f:
            src = f.read()
        for word in ('f02_lane', 'APPROVE_CAMPAIGN', 'approver_is_human', 'factory_episode as fe', 'run_fn'):
            self.assertNotIn(word, src)
        for kept in ('entry_seed', 'episode_id', 'gate_kwargs', 'guard_safety_abort'):
            self.assertTrue(callable(getattr(cm, kept)), kept)

    def test_no_entry_point_offers_a_campaign(self):
        with self.assertRaises(SystemExit) as e:
            factory_cli.main(['--local-home', os.path.join(self.d, 'h'), 'campaign'])
        self.assertEqual(e.exception.code, 2)


class F02Screen(Tmp):
    """F02-MTA-1 without records or approvals: B x A x stress < ceiling. B is the episode's own baseline (the executor's
    pre-injection gate measures it); A is derived here."""

    def test_a_starts_at_the_floor_and_only_rises_with_what_this_build_measures_on_this_cluster(self):
        store = os.path.join(self.d, 'store')
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-1'), 6.43)
        self.assertIsNotNone(f02_screen.record(store, 'b1', 'uid-1', 'ep-1', 4.0, 'synthetic'))
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-1'), 6.43, 'a lower measurement never lowers A')
        f02_screen.record(store, 'b1', 'uid-1', 'ep-2', 7.1234, 'synthetic')
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-1'), 7.124, 'raised, rounded up')
        self.assertEqual(f02_screen.amplification(store, 'b2', 'uid-1'), 6.43, 'per build')
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-2'), 6.43, 'per cluster')
        for bad in (0, -1, True, None, 'x'):
            self.assertIsNone(f02_screen.record(store, 'b1', 'uid-1', 'ep-x', bad, 'synthetic'))
        path = os.path.join(f02_screen.cache_dir(store, 'b1', 'uid-1'), 'ep-2.json')
        rec = common.read_json(path)
        os.chmod(path, 0o600)
        with open(path, 'w') as f:
            json.dump(dict(rec, amplification=1000.0), f)                  # an edited record does not verify its stamp
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-1'), 6.43)

    def test_the_planner_gate_needs_a_store_and_never_writes_a_cwd_relative_cache(self):
        cwd = os.getcwd()
        os.chdir(self.d)
        self.addCleanup(os.chdir, cwd)
        for empty in (None, ''):
            with self.assertRaises(planner.PlannerRefused):
                planner.f02_gate(empty, 'uid-1', 'b1')
        self.assertEqual(os.listdir(self.d), [], 'nothing written in the working directory')
        self.assertEqual(planner.f02_gate(os.path.join(self.d, 'store'), 'uid-1', 'b1')['amplification'], 6.43)

    def test_the_docs_say_a_is_the_floor_until_a_measured_value_exists(self):
        for path in (f02_screen.__file__, os.path.join(REPO, 'docs', 'SCENARIOS.md'), os.path.join(REPO, 'docs', 'SAFETY.md')):
            text = ' '.join(open(path).read().split())
            self.assertNotIn('only rises with what this build measured', text, path)
            self.assertIn('until a measured value exists', text, path)

    # ---- the measurement of a finished F02 episode (record_episode, called by factory_episode.run)
    EP = 'ep-f02-0001'

    def stage(self, b=10.0, rps=(10, 12, 80.0, 30, 11), verdict='SCREEN_ADMITTED', retry_bound=None, removed=True,
              seal=True, journals=1):
        """A finished F02 run dir: the executor's manifest (its pre-injection gate record carries B), the latency fault journal
        and the guard ledger (one RUNNING tick every 15 s from 12:00:00; the fault is applied 12:00:30, removed 12:01:00),
        sealed like arena_episode.seal does."""
        from factory.evaluator import seal as sealmod
        run_dir = os.path.join(self.d, 'runs', self.EP)
        st = os.path.join(run_dir, 'state')
        os.makedirs(os.path.join(st, 'run', 'dataset'))
        rec = {'metric': 'internal_http_rps', 'baseline_median_rps': b, 'verdict': verdict, 'amplification': 6.43}
        if retry_bound is not None:
            rec['retry_bound'] = retry_bound
        with open(os.path.join(st, 'run', 'dataset', self.EP + '.json'), 'w') as f:
            json.dump({'episode_id': self.EP, 'pre_injection_gate': {'schema': 'arena.factory.pre-injection-screen.v1', 'record': rec}}, f)
        for i in range(journals):
            jd = os.path.join(st, 'run', 'journal', self.EP if i == 0 else 'ep-other')
            os.makedirs(jd)
            j = {'episode_id': self.EP, 'fault_id': f02_screen.ACTUATOR, 'actuation': 'APPLIED', 'applied_at': '2026-12-05T12:00:29.9999999Z'}
            if removed:
                j['removed_at'] = '2026-12-05T12:01:00Z'
            with open(os.path.join(jd, f02_screen.ACTUATOR + '.json'), 'w') as f:
                json.dump(j, f)
        with open(os.path.join(st, 'GUARD-LEDGER.jsonl'), 'w') as f:
            f.write(json.dumps({'stage': 'GUARD_STARTED', 'at': '2026-12-05T11:59:59Z', 'data': {'interval_s': 15}}) + '\n')
            for i, v in enumerate(rps):
                f.write(json.dumps({'stage': 'TICK', 'at': '2026-12-05T12:%02d:%02dZ' % divmod(i * 15, 60),
                                    'data': {'phase': 'RUNNING', 'observed': {'metrics': {'internal_http_rps': v}}}}) + '\n')
            f.write(json.dumps({'stage': 'TICK', 'at': '2026-12-05T12:01:40Z',      # after the tail: not in the fault window
                                'data': {'phase': 'RUNNING', 'observed': {'metrics': {'internal_http_rps': 999.0}}}}) + '\n')
        if seal:
            rels = sorted((os.path.relpath(os.path.join(r, n), st) for r, _, fs in os.walk(st) for n in fs), key=str.encode)
            with open(os.path.join(st, sealmod.MANIFEST), 'w') as f:
                f.write(''.join('%s  %s\n' % (sealmod.sha256_file(os.path.join(st, x)), x) for x in rels))
        return run_dir

    def test_a_finished_f02_episode_records_its_peak_over_its_own_baseline_and_a_rises_only_with_it(self):
        store = os.path.join(self.d, 'store')
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-1'), 6.43, 'the floor before any measurement')
        run_dir = self.stage(b=10.0, rps=(10, 12, 80.0, 30, 11))
        obs, why = f02_screen.measure(run_dir, self.EP)
        self.assertEqual(why, [])
        # fault window [12:00:30, 12:01:00 + 2 x 15 s]: ticks 80, 30, 11 (12:00:30 .. 12:01:00); the 12:01:40 tick is outside
        self.assertEqual((obs['baseline_rps'], obs['fault_window_max_rps'], obs['amplification']), (10.0, 80.0, 8.0))
        out = f02_screen.record_episode(store, 'b1', 'uid-1', run_dir, self.EP)
        self.assertEqual((out['status'], out['amplification']), ('RECORDED', 8.0))
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-1'), 8.0, 'later F02 plans of this build on this cluster use it')
        self.assertEqual(f02_screen.gate(store, 'b1', 'uid-1')['amplification'], 8.0)
        self.assertEqual(f02_screen.amplification(store, 'b2', 'uid-1'), 6.43, 'another build is not raised')
        saved = common.read_json(out['path'])
        self.assertTrue(common.verify_stamp(saved))
        self.assertEqual(saved['source']['kind'], 'measured')
        self.assertNotIn('approved', json.dumps(saved), 'data from this build on this cluster, not an approval')

    def test_the_episode_run_records_it_for_the_build_and_cluster_the_planner_reads_a_for(self):
        from factory import factory_episode as fe
        store = os.path.join(self.d, 'store')
        run_dir = self.stage(b=10.0, rps=(10, 12, 90.0, 30, 11))
        plan = {'expected_episode': {'episode_id': self.EP}}
        with mock.patch.object(fe.build_manifest, 'load', lambda p: {'build_id': 'b1'} if p == '/m.json' else {}):
            out = fe.record_f02_amplification(store, {'cluster': {'uid': 'uid-1'}}, {'manifest_path': '/m.json'}, plan,
                                              os.path.join(run_dir, 'PLAN.json'))
        self.assertEqual((out['status'], out['a_now']), ('RECORDED', 9.0))
        self.assertEqual(planner.f02_gate(store, 'uid-1', 'b1')['amplification'], 9.0, 'the next F02 plan carries the measured A')
        self.assertEqual(common.read_json(os.path.join(run_dir, 'F02-AMPLIFICATION.json'))['status'], 'RECORDED')
        with mock.patch.object(fe.build_manifest, 'load', mock.Mock(side_effect=fe.build_manifest.BuildRefused('gone'))):
            out = fe.record_f02_amplification(store, {}, {'manifest_path': '/m.json'}, plan, os.path.join(self.d, 'x', 'PLAN.json'))
        self.assertEqual(out['status'], 'NOT_MEASURED', 'never raises')

    def test_a_measurement_below_the_floor_is_recorded_but_never_lowers_a(self):
        store = os.path.join(self.d, 'store')
        out = f02_screen.record_episode(store, 'b1', 'uid-1', self.stage(b=10.0, rps=(10, 10, 20.0, 15, 10)), self.EP)
        self.assertEqual((out['status'], out['amplification']), ('RECORDED', 2.0))
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-1'), 6.43)

    def test_nothing_is_recorded_without_a_measurable_sealed_f02_e2_episode(self):
        store = os.path.join(self.d, 'store')
        for name, kw in (('the screen refused: nothing was injected', {'verdict': 'SCREEN_REFUSED'}),
                         ('no baseline', {'b': 0}),
                         ('a DC-1 v2 compound (K >= 1) is not a plain F02 amplification', {'retry_bound': 2}),
                         ('the fault was never removed', {'removed': False}),
                         ('the stage is not sealed', {'seal': False}),
                         ('two latency journals', {'journals': 2})):
            with self.subTest(name):
                shutil.rmtree(os.path.join(self.d, 'runs'), ignore_errors=True)
                out = f02_screen.record_episode(store, 'b1', 'uid-1', self.stage(**kw), self.EP)
                self.assertEqual(out['status'], 'NOT_MEASURED')
                self.assertTrue(out['problems'])
        shutil.rmtree(os.path.join(self.d, 'runs'))
        run_dir = self.stage()
        with open(os.path.join(run_dir, 'state', 'GUARD-LEDGER.jsonl'), 'a') as f:
            f.write('{"stage": "TICK"}\n')                                       # changed after the seal
        self.assertEqual(f02_screen.record_episode(store, 'b1', 'uid-1', run_dir, self.EP)['status'], 'NOT_MEASURED')
        self.assertFalse(os.path.isdir(f02_screen.cache_dir(store, 'b1', 'uid-1')), 'no record was written')
        self.assertEqual(f02_screen.amplification(store, 'b1', 'uid-1'), 6.43)

    def test_the_gate_document_is_staged_and_admitted_without_any_record_of_a_person(self):
        store = os.path.join(self.d, 'store')
        doc = f02_screen.gate(store, 'b1', 'uid-1')
        self.assertEqual((doc['amplification'], doc['stress'], doc['ceiling_rps']), (6.43, 1.25, 300.0))
        staged = f02_screen.write_gate(os.path.join(self.d, 'exp'), doc)
        plan = {'experiment': {'files': {ec.GATE_FILE: {'path': staged['path'], 'sha256': staged['sha256']}}}}
        self.assertEqual(f02_screen.admission_causes({'step_id': 's1'}, f02_screen.admission_inputs(plan)), [])
        self.assertTrue(f02_screen.admission_causes({'step_id': 's1'}, f02_screen.admission_inputs({})), 'no staged gate: refused')
        wrong = {'experiment': {'files': {ec.GATE_FILE: {'path': staged['path'], 'sha256': '0' * 64}}}}
        self.assertTrue(f02_screen.admission_causes({'step_id': 's1'}, f02_screen.admission_inputs(wrong)), 'a pin that does not match: refused')
        with self.assertRaises(ec.ExecutorConfigError):
            ec.pre_injection_gate({'amplification': 5.0, 'stress': 1.25, 'ceiling_rps': 300.0})

    def test_dc1_presign_uses_the_same_screen(self):
        screen = f02_screen.gate(os.path.join(self.d, 'store'), 'b1', 'uid-1')
        rec, why = f02_screen.dc1_presign(10.0, 2, screen)
        self.assertEqual((rec['projected_rps'], why), (round(10.0 * 6.43 * 2 * 1.25, 6), []))
        rec, why = f02_screen.dc1_presign(20.0, 2, screen)
        self.assertTrue(why, '20 x 6.43 x 2 x 1.25 = 321.5 >= 300')


class Store(Tmp):
    def test_the_store_is_created_on_first_use_and_must_verify_afterwards(self):
        root = os.path.join(self.d, 'store')
        p = store_mod.ensure(root)
        self.assertTrue(os.path.isdir(p['root']))
        for x in store_mod.LAYOUT:
            self.assertTrue(os.path.isdir(os.path.join(root, x)), x)
        self.assertEqual(store_mod.ensure(root)['root'], p['root'], 'idempotent')
        other = os.path.join(self.d, 'not-a-store')
        os.makedirs(other)
        with open(os.path.join(other, 'something'), 'w') as f:
            f.write('x')
        with self.assertRaises(store_mod.StoreRefused):
            store_mod.ensure(other)
        for gone in ('propose_policy', 'adopt_policy', 'go_problems', 'adoption_problems'):
            self.assertFalse(hasattr(store_mod, gone), gone)


class RepoRootAfterTheMove(unittest.TestCase):
    """Every moved module that derives the repository root from its own path finds this checkout's root (the move
    ops/factory/v2 -> factory/ made each such computation two levels shallower)."""

    MODULES = ('factory.build_manifest', 'factory.connector.policy', 'factory.f06_image_verify', 'factory.factory_episode',
               'factory.governance', 'factory.lab_env', 'factory.planner', 'factory.topology', 'factory.tools.dataset_provider')

    def test_every_repo_root_is_the_checkout_root(self):
        import importlib
        import importlib.util
        root = os.path.realpath(REPO)
        for marker in ('odys', os.path.join('arena', 'go.mod'), os.path.join('factory', 'cli.py'), 'contracts'):
            self.assertTrue(os.path.exists(os.path.join(root, marker)), marker)
        for name in self.MODULES:
            self.assertEqual(os.path.realpath(importlib.import_module(name).REPO), root, name)
        spec = importlib.util.spec_from_file_location('odys_spine_f06_smoke', os.path.join(root, 'factory', 'smoke', 'f06_smoke.py'))
        smoke = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(smoke)
        self.assertEqual(os.path.realpath(smoke.REPO), root, 'factory/smoke/f06_smoke.py')
        self.assertEqual(os.path.realpath(le.FACTORY_CLI), os.path.join(root, 'factory', 'cli.py'))



class TestBadImageIsNamedOnEveryNode(unittest.TestCase):
    """Live cycle F06/IC-1 (campaign-20261207T180145Z): `kind load docker-image` carried bad-v1 to the nodes under its tag
    only (Docker's containerd image store: the image ID is the manifest digest), so NODES-VERIFY refused 'node ... does not
    hold localhost/arena-runtime@sha256:8b73...'. prepare_f06 names the pinned bad reference on every node before it."""

    def test_the_pinned_bad_reference_is_tagged_on_every_node_before_the_node_verification(self):
        bad_pinned = 'localhost/arena-runtime@sha256:' + 'b' * 64
        calls = []

        def sh(argv, timeout_s=None):
            calls.append(list(argv))
            if argv[:3] == ['kind', 'get', 'nodes']:
                return 0, 'odys-local-control-plane\nodys-local-worker\n', ''
            return 0, '', ''

        class Verifier:
            Refused = RuntimeError

            def verify_images(self, store, good, tag, sh=None):
                calls.append(['VERIFY_IMAGES', tag])
                return {'bad_image': bad_pinned}

            def verify_nodes(self, store, context, kubectl=None, kubeconfig=None):
                calls.append(['VERIFY_NODES'])

        manifest = {'runtime_image': {'repository': 'localhost/arena-runtime', 'image_id': DIGEST, 'tag': 'localhost/arena-runtime:x'},
                    'source': {'revision': 'e' * 40}}
        answers = iter([(None, ['no records']), ({'bound': True}, [])])
        with tempfile.TemporaryDirectory() as store, mock.patch.object(planner, 'f06_problems', lambda *a, **k: next(answers)):
            got = wi.prepare_f06(store, 'odys-local', 'kind-odys-local', None, manifest, ['n1', 'n2'], 'uid', sh=sh,
                                 log=lambda *a: None, verifier=Verifier(),
                                 await_nodes=lambda ctx, kc, k, refs, log: calls.append(['AWAIT_NODES'] + refs) or [])
        self.assertEqual(got, {'bound': True})
        tags = [c for c in calls if c[:2] == ['docker', 'exec'] and 'tag' in c]
        self.assertEqual([c[2] for c in tags], ['odys-local-control-plane', 'odys-local-worker'])
        for c in tags:
            self.assertEqual(c[3:], ['ctr', '-n', 'k8s.io', 'images', 'tag', '--force', wi.bad_tag('e' * 40), bad_pinned])
        order = [c[0] for c in calls if c[0] in ('VERIFY_IMAGES', 'VERIFY_NODES')]
        self.assertEqual(order, ['VERIFY_IMAGES', 'VERIFY_NODES'])
        self.assertLess(calls.index(tags[-1]), calls.index(['VERIFY_NODES']))
        wait = [c for c in calls if c[0] == 'AWAIT_NODES']
        self.assertEqual(wait, [['AWAIT_NODES', 'localhost/arena-runtime@' + DIGEST, bad_pinned]])
        self.assertLess(calls.index(tags[-1]), calls.index(wait[0]))
        self.assertLess(calls.index(wait[0]), calls.index(['VERIFY_NODES']))

    def node_list(self, reported):
        return json.dumps({'items': [{'metadata': {'name': n}, 'status': {
            'conditions': [{'type': 'Ready', 'status': 'True'}], 'images': [{'names': names}]}} for n, names in reported.items()]})

    def test_the_node_wait_returns_once_every_kubelet_reports_the_pinned_references(self):
        ref = 'localhost/arena-runtime@sha256:' + 'b' * 64
        reads = iter([{'cp': [], 'w': [ref]}, {'cp': [], 'w': [ref]}, {'cp': [ref], 'w': [ref]}])
        kube = mock.Mock()
        kube.run.side_effect = lambda *a: self.node_list(next(reads))
        slept = []
        self.assertEqual(wi._await_node_status('ctx', None, 'kubectl', [ref], lambda *a: None, sleep=slept.append,
                                               clock=lambda: 0.0, kube=kube), [])
        self.assertEqual(len(slept), 2)

    def test_the_node_wait_is_bounded_and_returns_what_is_still_missing(self):
        ref = 'localhost/arena-runtime@sha256:' + 'b' * 64
        kube = mock.Mock()
        kube.run.side_effect = lambda *a: self.node_list({'cp': []})
        t = [0.0]

        def sleep(s):
            t[0] += s
        why = wi._await_node_status('ctx', None, 'kubectl', [ref], lambda *a: None, wait_s=20, poll_s=5, sleep=sleep,
                                    clock=lambda: t[0], kube=kube)
        self.assertEqual(why, ['node cp does not hold %s' % ref])
        self.assertEqual(t[0], 20)

if __name__ == '__main__':
    unittest.main(verbosity=0)
