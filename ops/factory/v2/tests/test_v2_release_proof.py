"""Focused offline tests for ops/factory/v2/release_proof.py (P3A). No build, no Docker, no cluster.

The fixture is a portable-check work dir shaped like the output of
PC_BINS="<V2 executables>" PC_KEEP_RELEASE=1 tools/day9/release/portable-check.sh:
- a temporary git repo holding the REAL guardbridge.go / toolchain.go / guard_v5_def010.py / MODCACHE-MANIFEST bytes at
  a fixed commit date;
- SYNTHETIC binary bytes and build info.
The fixture only exercises the verifier's logic. Its 'VERIFIED' case uses a test-authored approval record and is not
release evidence: no authentic release exists here (VERIFIED RELEASES = 0).

  python3 -I -B ops/factory/v2/tests/test_v2_release_proof.py
"""
import contextlib
import copy
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..'))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))

from v2 import common, release_proof as rp, safety_policy  # noqa: E402

SOURCES = (rp.GUARDBRIDGE_GO, rp.TOOLCHAIN_GO, rp.GUARD_PY, rp.RUNNER_PY, rp.BARRIER_PY, rp.MODCACHE_MANIFEST,
           'day8eng/regress/cp-prep/tools/export_prom_v3.py', 'day8eng/regress/cp-prep/tools/qual_driver_l1a3.py',
           'day8eng/def026/qual_driver_v5.py', 'day8eng/kafka/qual_driver_v6_kafka.py', 'day8eng/def010/qual_driver_v6_def010.py',
           'day8eng/regress/cp-prep/tools/launch_v2.py')
IMAGE = 'golang@sha256:3d699e4d15d0f8f13c9195c0632a16702b8cbdece2955af1c23b37ae5d55a253'
V5 = '4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69'   # guard v5 (literal: the release-pin tests bind it)
V4 = 'bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102'   # superseded guard v4 (kept in the tree, refused)
GUARD_V4_PY = 'day8eng/c4-commander/guard_v4_def010.py'
# a v5-pinned profile for compatibility checks (candidate_policy pins the shipped guard; the r3 profile keeps v4)
V5_POLICY = safety_policy.candidate_policy({'cluster': {'uid': 'u-fixture', 'kubernetes_version': 'v1.34.0', 'node_count': 3},
                                            'context': 'kind-fixture'}, {'mem_total_gib': 64})


def git(cwd, *a):
    env = dict(os.environ, GIT_AUTHOR_NAME='fixture', GIT_AUTHOR_EMAIL='f@x', GIT_COMMITTER_NAME='fixture',
               GIT_COMMITTER_EMAIL='f@x', GIT_AUTHOR_DATE='2026-11-01T00:00:00Z', GIT_COMMITTER_DATE='2026-11-01T00:00:00Z')
    return subprocess.run(['git', '-C', cwd] + list(a), check=True, capture_output=True, env=env).stdout.decode().strip()


def synthetic_elf(name, goarch=None):
    """A SYNTHETIC 64-bit little-endian ELF header for this host's architecture (not a runnable program)."""
    m = {v: k for k, v in rp.ELF_MACHINE.items()}[goarch or rp.host_goarch() or 'amd64']
    return b'\x7fELF\x02\x01\x01' + b'\x00' * 9 + (2).to_bytes(2, 'little') + m.to_bytes(2, 'little') + b'synthetic-' + name.encode()


class Fixture:
    def __init__(self, root, mutate_source=None, linked=('v2-stage-seal',)):
        self.root = root
        self.work = os.path.join(root, 'work')
        clone = os.path.join(self.work, 'clone')
        os.makedirs(clone)
        git(clone, 'init', '-q')
        for rel in SOURCES:
            os.makedirs(os.path.dirname(os.path.join(clone, rel)), exist_ok=True)
            shutil.copyfile(os.path.join(REPO, rel), os.path.join(clone, rel))
        if mutate_source:
            mutate_source(clone)
        git(clone, 'add', '-A')
        git(clone, 'commit', '-q', '-m', 'fixture')
        self.rev, self.tree = git(clone, 'rev-parse', 'HEAD'), git(clone, 'rev-parse', 'HEAD^{tree}')
        self.bins = {}
        for v in ('a', 'b'):
            d = os.path.join(self.work, 'release-' + v)
            os.makedirs(d)
            for n in rp.V2_EXECUTABLES:
                self._put(d, n, synthetic_elf(n))
                self._put(d, n + '.buildinfo', self.buildinfo(n).encode())
                deps = ['fmt', 'example/arena/internal/telemetry'] + (['example/arena/internal/factory/guardbridge'] if n in linked else [])
                self._put(d, n + '.deps', ('\n'.join(deps) + '\n').encode())
        for n in rp.V2_EXECUTABLES:
            self.bins[n] = common.sha256_file(os.path.join(self.work, 'release-a', n))
        self.write_summary()

    @staticmethod
    def _put(d, name, data):
        with open(os.path.join(d, name), 'wb') as f:
            f.write(data)

    def buildinfo(self, n, rev=None, modified='false', extra=''):
        return ('/out/a/%s: go1.22.12\n\tpath\texample/arena/cmd/%s\n\tbuild\t-buildmode=exe\n\tbuild\t-compiler=gc\n'
                '\tbuild\t-trimpath=true\n\tbuild\tCGO_ENABLED=0\n\tbuild\tGOARCH=%s\n\tbuild\tGOOS=linux\n%s\tbuild\tvcs=git\n\tbuild\tvcs.revision=%s\n'
                '\tbuild\tvcs.modified=%s\n' % (n, n, rp.host_goarch() or 'amd64', extra, rev or self.rev, modified))

    def write_summary(self, bins=None, steps=None, tail='REPRODUCIBLE=YES'):
        lines = ['2026-11-01T00:00:00Z PORTABLE_CHECK rev=%s expected_tree=%s host=Linux x86_64 cpus=6 mem=12g image=%s'
                 % (self.rev, self.tree, IMAGE)]
        for s in rp.REQUIRED_STEPS[:6]:
            lines.append('2026-11-01T00:10:00Z STEP %s rc=%s' % (s, (steps or {}).get(s, 0)))
        lines.append('2026-11-01T00:20:00Z ' + tail)
        for n, h in sorted((bins or self.bins).items()):
            lines.append('2026-11-01T00:20:00Z BINARY %s  %s' % (h, n))
        for s in rp.REQUIRED_STEPS[6:]:
            lines.append('2026-11-01T00:30:00Z STEP %s rc=%s' % (s, (steps or {}).get(s, 0)))
        lines.append('2026-11-01T00:30:00Z PORTABLE_CHECK=PASS')
        self._put(self.work, 'SUMMARY.txt', ('\n'.join(lines) + '\n').encode())

    def candidate_file(self, rec=None):
        rec = rec or rp.candidate(self.work, 'ODYS-V2-R1', 'release-engineer')
        p = os.path.join(self.root, 'candidate', 'CANDIDATE.json')
        os.makedirs(os.path.dirname(p), exist_ok=True)
        if os.path.exists(p):
            os.chmod(p, 0o644)
            os.remove(p)
        common.write_once(p, rec)
        return p, rec

    def install(self, alter=None):
        d = os.path.join(self.root, 'installed-bin')
        os.makedirs(d, exist_ok=True)
        for n in rp.V2_EXECUTABLES:
            shutil.copyfile(os.path.join(self.work, 'release-a', n), os.path.join(d, n))
        if alter:
            with open(os.path.join(d, alter), 'ab') as f:
                f.write(b'\x00patched')
        return d

    def approval(self, cand_path, rec, edit=None, where='approved/GO-ODYS-V2-R1.json', mode=0o444):
        go = {'schema': rp.GO_SCHEMA, 'go': 'ODYS-V2-R1-ADOPT', 'approved_by': 'operator (test fixture)',
              'approved_at': '2026-11-02T00:00:00Z', 'approver_is_human': True, 'channel': 'test fixture',
              'decisions': {'decision': 'ADOPT_RELEASE', 'release_id': rec['release_id'],
                            'release_candidate_sha256': common.sha256_file(cand_path),
                            'independent_rebuild': {'built_by': 'operator (test fixture)', 'host': 'Darwin arm64',
                                                    'source_revision': rec['source']['revision'],
                                                    'source_tree': rec['source']['tree'],
                                                    'binaries': {n: b['sha256'] for n, b in rec['binaries'].items()}}}}
        if edit:
            edit(go)
        aroot = os.path.join(self.root, 'operator')
        p = os.path.join(aroot, where)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        if os.path.exists(p):
            os.chmod(p, 0o644)
            os.remove(p)
        with open(p, 'w') as f:
            json.dump(go, f)
        os.chmod(p, mode)
        return aroot, where


class ReleaseProofTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.fx = Fixture(self.tmp.name)

    def tearDown(self):
        for d, _, fs in os.walk(self.tmp.name):
            for f in fs:
                os.chmod(os.path.join(d, f), 0o644)
        self.tmp.cleanup()

    def reset(self):
        self.tearDown()
        self.setUp()

    def full(self, **kw):
        cp, rec = self.fx.candidate_file()
        aroot, rel = self.fx.approval(cp, rec)
        return cp, rec, aroot, rel, self.fx.install()

    def st(self, rep):
        return {c['id']: c['status'] for c in rep['checks']}

    def refused(self, contains):
        with self.assertRaises(rp.ProofRefused) as e:
            rp.candidate(self.fx.work, 'ODYS-V2-R1', 'release-engineer')
        self.assertIn(contains, str(e.exception))

    # ---- the real repository identities the mechanism binds
    def test_real_source_guard_identities(self):
        pin, ceil = rp.parse_guardbridge(open(os.path.join(REPO, rp.GUARDBRIDGE_GO)).read())
        self.assertEqual((pin, rp.GUARD_V5_SHA256, safety_policy.GUARD_PIN), (V5, V5, V5))
        self.assertEqual((rp.GUARD_PY, common.sha256_file(os.path.join(REPO, rp.GUARD_PY))), ('day8eng/c4-commander/guard_v5_def010.py', V5))
        # v4 stays in the tree for reproducibility (the v5 derivation input) and is the r3 profile's historical pin only
        self.assertEqual((common.sha256_file(os.path.join(REPO, GUARD_V4_PY)), safety_policy.R3_GUARD_PIN), (V4, V4))
        self.assertEqual(safety_policy.current_environment_policy()['limits']['guard']['pin_sha256']['value'], V4)
        tc = rp.parse_toolpins(open(os.path.join(REPO, rp.TOOLCHAIN_GO)).read(), pin)
        self.assertEqual(tc['guard'], {'source': rp.GUARD_PY, 'sha256': V5})
        self.assertEqual(rp.policy_ceilings(ceil), safety_policy.adopted_ceilings(safety_policy.current_environment_policy()))

    def test_v2_executables_match_the_smoke_path(self):
        src = open(os.path.join(REPO, 'ops/factory/v2/smoke/f06_smoke.py')).read()
        v2 = eval(src.split("V2_BINARIES = ", 1)[1].split('\n', 1)[0])
        plan = eval(src.split("PLAN_TOOLS = ", 1)[1].split('\n', 1)[0])
        self.assertEqual(rp.V2_EXECUTABLES, v2 + plan)

    # ---- candidate derivation
    def test_candidate_never_approves_itself(self):
        rec = rp.candidate(self.fx.work, 'ODYS-V2-R1', 'release-engineer')
        self.assertEqual((rec['status'], rec['approval']), ('CANDIDATE', None))
        self.assertEqual(rec['source'], {'revision': self.fx.rev, 'tree': self.fx.tree})
        self.assertEqual((rec['guard']['pin_sha256'], rec['guard']['guard_source'], rec['guard']['guard_source_sha256']),
                         (V5, 'day8eng/c4-commander/guard_v5_def010.py', V5))
        self.assertEqual(rec['tools']['guard'], {'source': 'day8eng/c4-commander/guard_v5_def010.py', 'sha256': V5})
        self.assertEqual(rec['guard']['linked_by'], ['v2-stage-seal'])
        self.assertEqual({n: b['sha256'] for n, b in rec['binaries'].items()}, self.fx.bins)
        self.assertEqual(rec['toolchain']['go_version'], 'go1.22.12')
        self.assertTrue(common.verify_stamp(rec))

    def test_adjacent_agreement_alone_is_not_verified(self):
        cp, rec = self.fx.candidate_file()
        rep = rp.verify(cp, bin_dir=self.fx.install())
        self.assertEqual(self.st(rep), {'candidate': 'VERIFIED', 'approval': 'NOT_VERIFIED', 'installed_executables': 'VERIFIED'})
        self.assertEqual(rep['verdict'], 'NOT_VERIFIED', 'synthetic binaries + agreeing evidence + no human GO != VERIFIED')

    def test_full_chain_logic(self):
        cp, rec, aroot, rel, bd = self.full()
        rep = rp.verify(cp, aroot, rel, bd, safety_policy.current_environment_policy())
        self.assertEqual(rep['verdict'], 'VERIFIED', rep['checks'])   # logic only: test-authored approval, synthetic bytes
        # P3B semantics: an artifact verdict is never execution safety, and an unverified policy is not a verified one
        self.assertEqual((rep['claim'], rep['execution_safety']), ('RELEASE_ARTIFACT', 'NOT_VERIFIED'))
        self.assertEqual(rep['claims']['actual_execution'], 'NOT_EXECUTION_VERIFIED')
        self.assertEqual(rep['policy']['status'], 'FAILED', 'the r3 policy is not adoptable for this (no) environment')
        # r3 adopted guard v4: it is not compatible with a v5 release
        self.assertEqual({c['id']: c['status'] for c in rep['policy']['checks']},
                         {'policy_adoption': 'FAILED', 'policy_compatibility': 'FAILED'})
        rep = rp.verify(cp, aroot, rel, bd, V5_POLICY)
        self.assertEqual({c['id']: c['status'] for c in rep['policy']['checks']},
                         {'policy_adoption': 'FAILED', 'policy_compatibility': 'VERIFIED'})

    def test_missing_release(self):
        rep = rp.verify(os.path.join(self.tmp.name, 'none.json'))
        self.assertEqual(rep['verdict'], 'NOT_VERIFIED')
        self.assertEqual(rp.verify(None)['verdict'], 'NOT_VERIFIED')

    # ---- altered binary / evidence
    def test_altered_installed_binary(self):
        cp, rec, aroot, rel, _ = self.full()
        rep = rp.verify(cp, aroot, rel, self.fx.install(alter='arena-gate'))
        self.assertEqual((rep['verdict'], self.st(rep)['installed_executables']), ('FAILED', 'FAILED'))
        os.remove(os.path.join(self.tmp.name, 'installed-bin', 'v2-q01'))
        os.symlink(os.path.join(self.fx.work, 'release-a', 'v2-q01'), os.path.join(self.tmp.name, 'installed-bin', 'v2-q01'))
        self.assertEqual(self.st(rp.verify(cp, aroot, rel, os.path.join(self.tmp.name, 'installed-bin')))['installed_executables'], 'FAILED')

    def test_altered_build_evidence(self):
        with open(os.path.join(self.fx.work, 'release-b', 'arena-gate'), 'ab') as f:
            f.write(b'x')
        self.refused('are not identical')
        self.reset()
        with open(os.path.join(self.fx.work, 'release-b', 'v2-q01.buildinfo'), 'a') as f:
            f.write('\tbuild\textra=1\n')
        self.refused('buildinfo differs')
        self.reset()
        self.fx.write_summary(bins=dict(self.fx.bins, **{'arena-ctl': '0' * 64}))
        self.refused('are not identical')
        self.reset()
        cp, rec = self.fx.candidate_file()
        forged = copy.deepcopy(rec)
        forged['binaries']['arena-gate']['sha256'] = 'f' * 64
        os.chmod(cp, 0o644)
        with open(cp, 'w') as f:
            json.dump(forged, f)
        self.assertEqual(self.st(rp.verify(cp))['candidate'], 'FAILED')

    # ---- wrong source revision / flags
    def test_incorrect_source_revision_and_flags(self):
        for kw, why in (({'rev': '1' * 40}, 'vcs.revision'), ({'modified': 'true'}, 'vcs.modified'),
                        ({'extra': '\tbuild\t-ldflags=-X main.v=1\n'}, '-ldflags')):
            self.reset()
            for v in ('a', 'b'):
                self.fx._put(os.path.join(self.fx.work, 'release-' + v), 'arena-gate.buildinfo', self.fx.buildinfo('arena-gate', **kw).encode())
            self.refused(why)
        self.reset()
        cp, rec = self.fx.candidate_file()
        aroot, rel = self.fx.approval(cp, rec, edit=lambda g: g['decisions']['independent_rebuild'].update(source_revision='2' * 40))
        self.assertEqual(rp.verify(cp, aroot, rel, self.fx.install())['verdict'], 'FAILED')

    def test_clone_must_be_clean(self):
        with open(os.path.join(self.fx.work, 'clone', 'stray.txt'), 'w') as f:
            f.write('x')
        self.refused('not clean')

    # ---- guard mismatch
    def test_guard_mismatch(self):
        def edit_guard(clone):
            with open(os.path.join(clone, rp.GUARD_PY), 'a') as f:
                f.write('# modified\n')
        self.fx = Fixture(os.path.join(self.tmp.name, 'g1'), mutate_source=edit_guard)
        self.refused('guardbridge pins')

        def edit_toolchain(clone):
            p = os.path.join(clone, rp.TOOLCHAIN_GO)
            s = open(p).read().replace('ToolGuard:       guardbridge.GuardV5SHA256,', 'ToolGuard:       "%s",' % ('0' * 64))
            open(p, 'w').write(s)
        self.fx = Fixture(os.path.join(self.tmp.name, 'g2'), mutate_source=edit_toolchain)
        self.refused('ToolPins does not bind')

        def raise_ceiling(clone):
            p = os.path.join(clone, rp.GUARDBRIDGE_GO)
            s = open(p).read().replace('"ingress_rps_max":              3.0,', '"ingress_rps_max":              3.0,\n\t"extra_max": 1,')
            open(p, 'w').write(s)
        self.fx = Fixture(os.path.join(self.tmp.name, 'g3'), mutate_source=raise_ceiling)
        self.refused('Ceilings keys')

    # ---- exactly guard v5: a self-consistent source with another guard is refused (no "either version")
    def test_only_guard_v5_is_accepted(self):
        def ship_v4(clone):   # the v4 bytes at the guard path and guardbridge pinning them: consistent, but not v5
            shutil.copyfile(os.path.join(REPO, GUARD_V4_PY), os.path.join(clone, rp.GUARD_PY))
            p = os.path.join(clone, rp.GUARDBRIDGE_GO)
            s = open(p).read()
            self.assertEqual(s.count('const GuardV5SHA256 = "%s"' % V5), 1)
            open(p, 'w').write(s.replace('const GuardV5SHA256 = "%s"' % V5, 'const GuardV5SHA256 = "%s"' % V4))
        self.fx = Fixture(os.path.join(self.tmp.name, 'v4'), mutate_source=ship_v4)
        self.refused('not the shipped guard v5 %s' % V5)

        def old_const_name(clone):   # the pre-v5 source form: only `const GuardV4SHA256 = ...`
            p = os.path.join(clone, rp.GUARDBRIDGE_GO)
            s = open(p).read().replace('const GuardV5SHA256 = "%s"\n' % V5, '')
            open(p, 'w').write(s)
        self.fx = Fixture(os.path.join(self.tmp.name, 'v4name'), mutate_source=old_const_name)
        self.refused('expected exactly one `const GuardV5SHA256')

        def toolchain_v4(clone):   # ToolPins binding the superseded v4 constant
            p = os.path.join(clone, rp.TOOLCHAIN_GO)
            s = open(p).read().replace('ToolGuard:       guardbridge.GuardV5SHA256,', 'ToolGuard:       guardbridge.GuardV4SHA256,')
            open(p, 'w').write(s)
        self.fx = Fixture(os.path.join(self.tmp.name, 'tcv4'), mutate_source=toolchain_v4)
        self.refused('ToolPins does not bind ToolGuard to guardbridge.GuardV5SHA256')

        # verify() keeps its artifact meaning: a historical guard-v4 candidate record (the installed 72427b7 shape) still
        # re-verifies as an artifact (sealed-episode re-checks, telemetry_quality.release_assurance_of); executing it is
        # refused by launch_prep (test_v2_launch_prep.test_only_guard_v5_is_staged) and by policy compatibility
        self.fx = Fixture(os.path.join(self.tmp.name, 'rec'))
        rec = rp.candidate(self.fx.work, 'ODYS-V2-R1', 'release-engineer')
        old = {k: v for k, v in rec.items() if k != 'content_sha256'}
        old['guard'] = dict(old['guard'], pin_sha256=V4, guard_source=GUARD_V4_PY, guard_source_sha256=V4)
        cp, _ = self.fx.candidate_file(common.stamp(old))
        self.assertEqual(self.st(rp.verify(cp, bin_dir=self.fx.install()))['candidate'], 'VERIFIED')
        self.assertEqual(rp.policy_compatibility(common.read_json(cp), V5_POLICY),
                         ['policy guard.pin_sha256 %s != compiled GuardV5SHA256 %s' % (V5[:12], V4[:12])])

    # ---- untrusted approvals and manifests
    def test_untrusted_approvals(self):
        cp, rec = self.fx.candidate_file()
        bd = self.fx.install()
        cases = {
            'adjacent to the binaries': dict(where='approved/GO.json'),
            'writable': dict(mode=0o644),
            'outside approved/': dict(where='elsewhere/GO.json'),
            'approver is preparer': dict(edit=lambda g: g.update(approved_by='release-engineer')),
            'not human': dict(edit=lambda g: g.update(approver_is_human='<OPERATOR: true>')),
            'draft placeholder': dict(edit=lambda g: g['decisions'].update(decision='<OPERATOR: ADOPT_RELEASE>')),
            'V1 manifest GO': dict(edit=lambda g: g['decisions'].update(release_candidate_sha256=None,
                                                                        release_manifest_sha256=common.sha256_file(cp))),
            'other candidate': dict(edit=lambda g: g['decisions'].update(release_candidate_sha256='e' * 64)),
            'rebuild hashes differ': dict(edit=lambda g: g['decisions']['independent_rebuild']['binaries'].update(
                **{'arena-gate': 'd' * 64})),
            'rebuild by the preparer': dict(edit=lambda g: g['decisions']['independent_rebuild'].update(built_by='release-engineer')),
        }
        for name, kw in cases.items():
            aroot, rel = self.fx.approval(cp, rec, **kw)
            bin_dir = os.path.join(aroot, 'approved') if name == 'adjacent to the binaries' else bd
            if name == 'adjacent to the binaries':
                for n in rp.V2_EXECUTABLES:
                    shutil.copyfile(os.path.join(bd, n), os.path.join(bin_dir, n))
            rep = rp.verify(cp, aroot, rel, bin_dir)
            self.assertEqual(self.st(rep)['approval'], 'FAILED', name)
            self.assertEqual(rep['verdict'], 'FAILED', name)

    def test_candidate_cannot_carry_its_own_approval(self):
        rec = rp.candidate(self.fx.work, 'ODYS-V2-R1', 'release-engineer')
        selfapp = common.stamp(dict({k: v for k, v in rec.items() if k != 'content_sha256'},
                                    approval={'decision': 'ADOPT_RELEASE', 'approver_is_human': True}))
        cp, _ = self.fx.candidate_file(selfapp)
        self.assertEqual(self.st(rp.verify(cp))['candidate'], 'FAILED')

    # ---- missing compiled-runtime evidence
    def test_missing_compiled_runtime_evidence(self):
        os.remove(os.path.join(self.fx.work, 'release-a', 'v2-target.deps'))
        self.refused('compiled-runtime evidence incomplete')
        self.reset()
        self.fx.write_summary(bins={n: h for n, h in self.fx.bins.items() if n != 'episode-inspect'})
        self.refused('V2 executables')
        self.reset()
        self.fx.write_summary(steps={'go-test': 1})
        self.refused('go-test=1')
        self.reset()
        self.fx.write_summary(tail='REPRODUCIBLE=NO')
        self.refused('REPRODUCIBLE=YES')
        self.reset()
        os.remove(os.path.join(self.fx.work, 'SUMMARY.txt'))
        self.refused('SUMMARY.txt missing')

    # ---- policy / release agreement
    def test_policy_release_agreement(self):
        cp, rec, aroot, rel, bd = self.full()
        self.assertEqual(rp.policy_compatibility(rec, safety_policy.current_environment_policy()),
                         ['policy guard.pin_sha256 %s != compiled GuardV5SHA256 %s' % (V4[:12], V5[:12])])
        pol = V5_POLICY
        self.assertEqual(pol['limits']['guard']['pin_sha256']['value'], V5)
        self.assertEqual(rp.policy_compatibility(rec, pol), [])
        tighter = copy.deepcopy(pol)
        tighter['limits']['guard']['ceilings']['ingress']['value'] = 2.0
        self.assertTrue(any('exceeds the policy' in w for w in rp.policy_compatibility(rec, tighter)))
        wrongpin = copy.deepcopy(pol)
        wrongpin['limits']['guard']['pin_sha256']['value'] = '0' * 64
        rep = rp.verify(cp, aroot, rel, bd, wrongpin)
        self.assertEqual(rep['verdict'], 'VERIFIED', 'a policy never changes the artifact verdict')
        self.assertEqual(rep['policy']['status'], 'FAILED')
        self.assertEqual({c['id']: c['status'] for c in rep['policy']['checks']}['policy_compatibility'], 'FAILED')
        # linkage is not enforcement: it neither satisfies nor fails policy compatibility
        self.fx = Fixture(os.path.join(self.tmp.name, 'nolink'), linked=())
        rec2 = rp.candidate(self.fx.work, 'ODYS-V2-R1', 'release-engineer')
        self.assertEqual(rp.policy_compatibility(rec2, pol), [])
        self.assertIn('is not enforcement', rec2['guard']['enforced_by'])
        self.assertEqual(rec2['guard']['compiled_rules']['min_floors'], {'disk_floor_gib': 12.0, 'mem_available_floor_gib': 4.0})

    def test_cli(self):
        out = os.path.join(self.tmp.name, 'cand-cli.json')
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(rp.main(['candidate', self.fx.work, '--release-id', 'ODYS-V2-R1', '--prepared-by', 'release-engineer',
                                      '--out', out]), 0)
        self.assertFalse(os.stat(out).st_mode & 0o222, 'the candidate is written once, read-only')
        buf = io.StringIO()
        with contextlib.redirect_stdout(buf):
            rc = rp.main(['verify', out, '--bin-dir', self.fx.install()])
        self.assertEqual((rc, json.loads(buf.getvalue())['verdict']), (3, 'NOT_VERIFIED'))
        os.remove(os.path.join(self.fx.work, 'release-b', 'arena-ctl'))
        with contextlib.redirect_stdout(io.StringIO()):
            self.assertEqual(rp.main(['candidate', self.fx.work, '--release-id', 'ODYS-V2-R1', '--prepared-by', 'x',
                                      '--out', out + '2']), 3)


if __name__ == '__main__':
    unittest.main(verbosity=2)
