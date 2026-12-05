"""A SYNTHETIC build of `odys setup` for the tests (no Go, no git, no Docker): build_manifest.build with a fake toolchain that
writes a synthetic ELF header per executable, the guard identities of this checkout, and a fake runtime image.

    fx = Fixture(root)
    fx.release            {'manifest_path', 'bin_dir'}: the `release` input of launch_prep, factory_episode and admission
    fx.manifest           the stamped BUILD-MANIFEST.json record
    fx.bins               {executable: sha256}
    fx.install(alter=None) a copy of the executables in <root>/installed-bin (alter: one of them patched)
    fx.release_with(bin_dir)
"""
import hashlib
import os
import shutil

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.abspath(os.path.join(HERE, '..', '..', '..', '..'))

from v2 import build_manifest as bm, common, lab_env  # noqa: E402

V5 = common.sha256_file(os.path.join(REPO, bm.GUARD_PY))       # the shipped guard (measured, never pinned in source)
RUNNER = common.sha256_file(os.path.join(REPO, bm.RUNNER_PY))
DIGEST = 'sha256:' + 'd' * 64
REVISION = 'f' * 40


def synthetic_elf(name, goarch=None):
    """A SYNTHETIC 64-bit little-endian ELF header for this host's architecture (not a runnable program)."""
    m = {v: k for k, v in bm.ELF_MACHINE.items()}[goarch or bm.host_goarch() or 'amd64']
    return b'\x7fELF\x02\x01\x01' + b'\x00' * 9 + (2).to_bytes(2, 'little') + m.to_bytes(2, 'little') + b'synthetic-' + name.encode()


def sha(b):
    return hashlib.sha256(b).hexdigest()


class Fixture:
    def __init__(self, root, goarch=None, revision=REVISION):
        self.root = root
        self.home = os.path.join(root, 'build')
        gomod = os.path.join(root, 'gomod')
        os.makedirs(gomod, exist_ok=True)
        arch = goarch or bm.host_goarch() or 'amd64'

        def run(argv, cwd=None, env=None, timeout=1800):
            if argv[:2] == ['git', '-C'] and argv[3:] == ['rev-parse', 'HEAD']:
                return 0, revision + '\n', ''
            if argv[:2] == ['git', '-C']:
                return 0, '', ''
            if argv[:3] == ['go', 'env', 'GOVERSION']:
                return 0, 'go1.24.7\nlinux\n%s\n' % arch, ''
            if argv[:2] == ['go', 'build']:
                out = argv[argv.index('-o') + 1]
                with open(out, 'wb') as f:
                    f.write(synthetic_elf(os.path.basename(out), arch))
                return 0, '', ''
            return 0, '', ''

        def image_build(gomod, repo=None):
            return {'image_id': DIGEST, 'tag': '%s:%s' % (lab_env.RUNTIME_REPOSITORY, revision[:12]), 'revision': revision}
        self.manifest = bm.build(self.home, gomod=gomod, run=run, image_build=image_build, log=lambda m: None)
        self.paths = bm.paths(self.home)
        self.bins = {n: b['sha256'] for n, b in self.manifest['binaries'].items()}
        self.release = bm.release(self.home)

    def install(self, alter=None):
        d = os.path.join(self.root, 'installed-bin')
        os.makedirs(d, exist_ok=True)
        for n in bm.EXECUTABLES:
            shutil.copyfile(os.path.join(self.paths['bin'], n), os.path.join(d, n))
        if alter:
            with open(os.path.join(d, alter), 'ab') as f:
                f.write(b'\x00patched')
        return d

    def release_with(self, bin_dir):
        return {'manifest_path': self.paths['manifest'], 'bin_dir': bin_dir}
