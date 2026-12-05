#!/usr/bin/env python3
"""DEF-010 F-BAD-DEPLOY: verify the derived bad-v1 image and its presence on every lab node (stdlib, read-only).

The public equivalent of the DEF-010 verifier the records name (day8eng/def010/verify_bad_image_v1.py, not part of the
public repository): the same two record schemas, checked by the same consumers.

  python3 -I -B ops/factory/v2/f06_image_verify.py images --store STORE --good-image REPO@sha256:<ID> --bad-tag TAG
  python3 -I -B ops/factory/v2/f06_image_verify.py nodes  --store STORE --context CTX [--kubectl K] [--kubeconfig F]

The producer of the two records that planner.f06_problems, the qualification driver (qual_driver_v6_def010.py) and the
F06 admission read: <store>/f06/IMAGE-VERIFY.json and <store>/f06/NODES-VERIFY.json. It builds nothing, loads nothing
and writes nothing to a cluster or to Docker; world_images.prepare_f06 builds the image from arena/Dockerfile.bad-deploy-v1
and loads it onto the nodes first, then calls it. A record is written only when every check passes, exactly once (common.write_once:
an existing record is never replaced), so a record of this tool is evidence of what it observed, never a declaration.

images: the identity predicate of arena/Dockerfile.bad-deploy-v1, from `docker image inspect` and `docker image
history` of the two local images:
  - the good image is the pinned one (its image ID is the digest of --good-image) and carries the revision label of
    the build of this checkout (build_manifest source.revision);
  - the bad image is another image ID, with rootfs layers identical to the good image's;
  - env(bad) == env(good) + [ARENA_DEPLOY_VARIANT=bad-v1]; labels(bad) == labels(good) + {arena.aiops/deploy-variant:
    bad-v1} (so the same revision label);
  - entrypoint, cmd, user, working directory, ports, volumes and platform unchanged;
  - the history entries the bad image adds are all empty (no layer);
  - the recipe sha256 recorded is that of the recipe file in this checkout (planner.F06_RECIPE).
nodes: every node of the explicit context is Ready and holds both references (factory_episode.node_image_problems, the
check the Factory itself runs at the GO), and there is at least one node; the record names every node with its UID and
the image names the kubelet reports, and binds the sha256 of the IMAGE-VERIFY it checked and the cluster's kube-system
UID.

Exit: 0 verified and recorded | 1 a check failed or the record exists (nothing written) | 2 usage error.
"""
import argparse
import hashlib
import json
import os
import re
import sys

REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__)))))
sys.path.insert(0, os.path.join(REPO, 'ops', 'factory'))

from v2 import common, factory_episode, lab_env, planner  # noqa: E402

SCHEMA_IMAGE = 'day8-eng.def010.image-verify.v1'
SCHEMA_NODES = 'day8-eng.def010.nodes-verify.v1'
VARIANT = planner.F06_VARIANT
VARIANT_ENV = 'ARENA_DEPLOY_VARIANT=%s' % VARIANT
VARIANT_LABEL = 'arena.aiops/deploy-variant'
REVISION_LABEL = 'org.opencontainers.image.revision'
PINNED_REF = re.compile(r'^([^@\s]+)@(sha256:[0-9a-f]{64})$')
REVISION = re.compile(r'^[0-9a-f]{40}$')
UNCHANGED = ('Entrypoint', 'Cmd', 'User', 'WorkingDir', 'ExposedPorts', 'Volumes')
PLATFORM = ('Os', 'Architecture', 'Variant')


class Refused(Exception):
    def __init__(self, why, checks=None):
        super().__init__(why)
        self.checks = checks or []


def record_paths(store):
    d = os.path.join(os.path.abspath(store), planner.F06_DIR)
    return d, os.path.join(d, 'IMAGE-VERIFY.json'), os.path.join(d, 'NODES-VERIFY.json')


def release_revision(store, build_home=None):
    """The source revision of the build of this checkout (`odys setup`, build_manifest), which the bad image is built from."""
    from v2 import build_manifest
    try:
        rev = (build_manifest.load(build_manifest.paths(build_home)['manifest']).get('source') or {}).get('revision')
    except (build_manifest.BuildRefused, OSError, ValueError, AttributeError) as e:
        raise Refused('no readable build manifest (`odys setup`): %s' % e)
    if not isinstance(rev, str) or not REVISION.match(rev):
        raise Refused('the build manifest names no 40-hex source revision (%r)' % (rev,))
    return rev


def _inspect(sh, ref):
    rc, out, err = sh(['docker', 'image', 'inspect', ref], timeout_s=60)
    try:
        doc = json.loads(out) if rc == 0 else None
    except ValueError:
        doc = None
    if not isinstance(doc, list) or len(doc) != 1 or not isinstance(doc[0], dict):
        raise Refused('docker image inspect %s failed: %s' % (ref, (err or out or 'rc %s' % rc).strip()[:300]))
    return doc[0]


def _history(sh, ref):
    rc, out, err = sh(['docker', 'image', 'history', '--no-trunc', '--format', '{{json .}}', ref], timeout_s=60)
    if rc != 0:
        raise Refused('docker image history %s failed: %s' % (ref, (err or out).strip()[:300]))
    try:
        return [json.loads(ln) for ln in out.splitlines() if ln.strip()]
    except ValueError as e:
        raise Refused('docker image history %s is not JSON lines: %s' % (ref, e))


def _empty(size):
    return str(size).strip() in ('0', '0B', '0 B')


def image_checks(good_image, revision, good, bad, good_hist, bad_hist):
    """The identity predicate, one check per clause: [{'id', 'status', 'detail'}]."""
    checks = []

    def add(cid, ok, detail):
        checks.append({'id': cid, 'status': 'PASS' if ok else 'FAIL', 'detail': detail})

    m = PINNED_REF.match(good_image or '')
    gc, bc = good.get('Config') or {}, bad.get('Config') or {}
    gl, bl = gc.get('Labels') or {}, bc.get('Labels') or {}
    add('good_pinned', bool(m) and good.get('Id') == m.group(2),
        'good image ID %s, pinned %s' % (good.get('Id'), m.group(2) if m else '(not a <repo>@sha256:<64 hex> reference)'))
    add('good_revision', gl.get(REVISION_LABEL) == revision,
        'good image revision label %r, build revision %s' % (gl.get(REVISION_LABEL), revision))
    add('bad_distinct', isinstance(bad.get('Id'), str) and re.match(r'^sha256:[0-9a-f]{64}$', bad['Id']) is not None
        and bad.get('Id') != good.get('Id'), 'bad image ID %s, good %s' % (bad.get('Id'), good.get('Id')))
    gls, bls = (good.get('RootFS') or {}).get('Layers') or [], (bad.get('RootFS') or {}).get('Layers') or []
    add('layers', bool(gls) and gls == bls, '%d good layers, %d bad layers, identical: %s' % (len(gls), len(bls), gls == bls))
    genv, benv = list(gc.get('Env') or []), list(bc.get('Env') or [])
    add('env', not any(e.startswith('ARENA_DEPLOY_VARIANT=') for e in genv) and benv == genv + [VARIANT_ENV],
        'bad env adds %s to the good env' % [e for e in benv if e not in genv])
    add('labels', VARIANT_LABEL not in gl and bl == dict(gl, **{VARIANT_LABEL: VARIANT}),
        'bad labels add %s to the good labels' % sorted(set(bl.items()) - set(gl.items())))
    diff = [k for k in UNCHANGED if gc.get(k) != bc.get(k)] + [k for k in PLATFORM if good.get(k) != bad.get(k)]
    add('config', not diff, 'changed: %s' % (diff or 'nothing'))
    n = len(bad_hist) - len(good_hist)
    same = n >= 1 and [h.get('CreatedBy') for h in bad_hist[n:]] == [h.get('CreatedBy') for h in good_hist]
    add('history', same and all(_empty(h.get('Size')) for h in bad_hist[:n]),
        '%d entries added to the good history (all empty: %s)' % (n, same and all(_empty(h.get('Size')) for h in bad_hist[:n])))
    return checks


def verify_images(store, good_image, bad_tag, sh=None, now=None):
    """IMAGE-VERIFY: check the predicate, then record it once. Refused (nothing written) on any failed check."""
    sh = sh or lab_env.Sh()
    d, iv_path, _ = record_paths(store)
    if os.path.lexists(iv_path):
        raise Refused('%s exists: a verification record is never replaced (move it aside to verify another build)' % iv_path)
    revision = release_revision(store)
    m = PINNED_REF.match(good_image or '')
    if not m:
        raise Refused('--good-image %r is not a pinned <repo>@sha256:<64 hex> reference' % good_image)
    good, bad = _inspect(sh, m.group(2)), _inspect(sh, bad_tag)
    checks = image_checks(good_image, revision, good, bad, _history(sh, m.group(2)), _history(sh, bad_tag))
    failed = [c for c in checks if c['status'] != 'PASS']
    if failed:
        raise Refused('the bad image is not the bad-v1 derivation of the pinned good image: %s' % '; '.join(
            '%s (%s)' % (c['id'], c['detail']) for c in failed), checks)
    rec = {'schema': SCHEMA_IMAGE, 'verdict': 'PASS', 'variant': VARIANT, 'source_revision': revision,
           'recipe': os.path.relpath(planner.F06_RECIPE, REPO), 'recipe_sha256': common.sha256_file(planner.F06_RECIPE),
           'good_image': good_image, 'bad_image': '%s@%s' % (m.group(1), bad['Id']), 'bad_tag': bad_tag,
           'checks': checks, 'verified_at': now or common.utcnow(), 'tool': 'ops/factory/v2/f06_image_verify.py images'}
    os.makedirs(d, mode=0o700, exist_ok=True)
    try:
        common.write_once(iv_path, rec)
    except FileExistsError:
        raise Refused('%s appeared during the verification: not replaced' % iv_path)
    return rec


def _held(names, ref):
    """The kubelet image names that are ref: the exact reference, or the same repository at the same digest (S10's rule)."""
    repo, _, dig = ref.partition('@')
    return [x for x in names if x == ref or (x.split('@')[0] == repo and x.endswith('@' + dig))]


class _OneRead:
    """The node list already read, given to factory_episode.node_image_problems in place of a second `get nodes`."""

    def __init__(self, raw):
        self.raw = raw

    def run(self, *args):
        if args[:2] != ('get', 'nodes'):
            raise ValueError('only the node list was read: %r' % (args,))
        return self.raw


def verify_nodes(store, context, kubectl='kubectl', kubeconfig=None, kube=None, now=None):
    """NODES-VERIFY: every Ready node of the context holds both images of the PASS IMAGE-VERIFY; recorded once."""
    d, iv_path, nv_path = record_paths(store)
    if os.path.lexists(nv_path):
        raise Refused('%s exists: a verification record is never replaced (move it aside to verify again)' % nv_path)
    try:
        iv_raw = open(iv_path, 'rb').read()
        iv = json.loads(iv_raw)
    except (OSError, ValueError) as e:
        raise Refused('no readable IMAGE-VERIFY at %s (run `images` first): %s' % (iv_path, e))
    if iv.get('schema') != SCHEMA_IMAGE or iv.get('verdict') != 'PASS' or not PINNED_REF.match(str(iv.get('good_image'))) \
            or not PINNED_REF.match(str(iv.get('bad_image'))):
        raise Refused('IMAGE-VERIFY %s is not a PASS record of %s with pinned good and bad images' % (iv_path, SCHEMA_IMAGE))
    kube = kube or common.Kubectl(context, kubectl=kubectl, kubeconfig=kubeconfig, timeout_s=60)
    refs = [iv['good_image'], iv['bad_image']]
    try:
        raw = kube.run('get', 'nodes', '-o', 'json')
        items = json.loads(raw).get('items') or []
        uid = kube.run('get', 'namespace', 'kube-system', '-o', 'jsonpath={.metadata.uid}')
        uid = (uid.decode() if isinstance(uid, bytes) else uid).strip()
    except (common.KubectlError, ValueError, AttributeError) as e:
        raise Refused('the nodes of %s could not be read: %s' % (context, e))
    # the S10 node-image check of factory_episode, on this one node list: what is checked is what is recorded
    why = factory_episode.node_image_problems(_OneRead(raw), refs)
    if not items:
        why = why or ['no nodes']
    if not uid:
        why.append('the kube-system UID of %s could not be read' % context)
    if why:
        raise Refused('the bad-v1 image is not verified on every node of %s: %s' % (context, '; '.join(why)))
    nodes = {}
    for n in items:
        names = sorted({x for im in (n.get('status') or {}).get('images') or [] for x in im.get('names') or []})
        nodes[n['metadata']['name']] = {
            'uid': n['metadata'].get('uid'),
            'good': {'ref': refs[0], 'names': _held(names, refs[0])}, 'bad': {'ref': refs[1], 'names': _held(names, refs[1])}}
    rec = {'schema': SCHEMA_NODES, 'verdict': 'PASS', 'image_verify_sha256': hashlib.sha256(iv_raw).hexdigest(),
           'context': context, 'cluster_uid': uid, 'nodes': nodes, 'verified_at': now or common.utcnow(),
           'tool': 'ops/factory/v2/f06_image_verify.py nodes'}
    try:
        common.write_once(nv_path, rec)
    except FileExistsError:
        raise Refused('%s appeared during the verification: not replaced' % nv_path)
    return rec


def main(argv=None):
    ap = argparse.ArgumentParser(prog='f06_image_verify.py', description=__doc__.split('\n\n')[0],
                                 allow_abbrev=False)
    sub = ap.add_subparsers(dest='cmd', required=True)
    i = sub.add_parser('images', allow_abbrev=False, help='verify the bad-v1 derivation and record IMAGE-VERIFY')
    i.add_argument('--store', required=True)
    i.add_argument('--good-image', required=True, help='the pinned runtime image, <repo>@sha256:<image ID>')
    i.add_argument('--bad-tag', required=True, help='the local tag of the image built from arena/Dockerfile.bad-deploy-v1')
    n = sub.add_parser('nodes', allow_abbrev=False, help='verify both images on every node and record NODES-VERIFY')
    n.add_argument('--store', required=True)
    n.add_argument('--context', required=True, help='the explicit kube context of the lab (never the current context)')
    n.add_argument('--kubectl', default='kubectl')
    n.add_argument('--kubeconfig')
    a = ap.parse_args(argv)
    try:
        if a.cmd == 'images':
            rec = verify_images(a.store, a.good_image, a.bad_tag)
        else:
            rec = verify_nodes(a.store, a.context, kubectl=a.kubectl, kubeconfig=a.kubeconfig)
    except Refused as e:
        print(json.dumps({'verdict': 'REFUSED', 'reason': str(e), 'checks': e.checks}, indent=1, sort_keys=True))
        return 1
    print(json.dumps(rec, indent=1, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
