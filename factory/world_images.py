"""The images a world needs on every node of an ODYS-owned kind cluster, prepared automatically (stdlib).

provider_images(): the pinned datastore and broker images the executor deploys (Kafka, RabbitMQ, MinIO, PostgreSQL,
Redis), read from arena/internal/liveworld/deploy_cli.go so that there is one source of truth. preload() pulls each one
that the local Docker does not hold and loads it on the cluster's nodes (`kind load docker-image`, or, when that cannot carry
the image, each node's runtime pulls the pinned reference), so an episode never waits on a registry and a world never
starts with an image missing.

prepare_f06(): the F06 (DEF-010 bad deploy) prerequisite. It builds the bad-v1 image from arena/Dockerfile.bad-deploy
on top of the build's runtime image (no network, a context holding only that file), loads it on every node, and records
IMAGE-VERIFY and NODES-VERIFY with f06_image_verify (the same checks planner.f06_problems re-runs at admission). Records
that no longer verify for this build and cluster are moved aside (never deleted) before new ones are written.

Only `docker` (and `crictl` inside the nodes, through `docker exec`) and `kind` against the named ODYS-owned cluster are used; the caller (local_env) has verified that
cluster. Nothing here touches a guard, a ceiling or a fault.
"""
import os
import re
import shutil
import tempfile
import time

from . import common, lab_env

DEPLOY_CLI = os.path.join(lab_env.REPO, 'arena', 'internal', 'liveworld', 'deploy_cli.go')
PROVIDER_CONSTS = {'postgresql': 'currentPostgresImage', 'rabbitmq': 'currentRabbitMQImage', 'kafka': 'currentKafkaImage',
                   'redis': 'currentRedisImage', 'minio': 'MinIOImageV2'}
F06_SCENARIOS = ('F06', 'IC-1')
BAD_DOCKERFILE = os.path.join(lab_env.REPO, 'arena', 'Dockerfile.bad-deploy')
PINNED = re.compile(r'^[^@\s]+@sha256:[0-9a-f]{64}$')


class ImagesRefused(RuntimeError):
    pass


def provider_images(path=DEPLOY_CLI):
    """{kind: pinned reference} parsed from deploy_cli.go (a Go string constant, possibly split with +)."""
    src = open(path).read()
    out = {}
    for kind, const in PROVIDER_CONSTS.items():
        m = re.search(r'\b%s\s*=\s*((?:"[^"]*"\s*\+?\s*)+)' % re.escape(const), src)
        if not m:
            raise ImagesRefused('%s is not defined in %s' % (const, path))
        ref = ''.join(re.findall(r'"([^"]*)"', m.group(1)))
        if not PINNED.match(ref):
            raise ImagesRefused('%s = %r is not a pinned reference' % (const, ref))
        out[kind] = ref
    return out


def _ok(sh, argv, what, timeout_s=1800):
    rc, out, err = sh(argv, timeout_s=timeout_s)
    if rc != 0:
        raise ImagesRefused('%s failed (exit %s): %s' % (what, rc, (err or out or '').strip()[-300:]))
    return out


def _node_pull(sh, cluster, ref, log):
    """Pull the pinned reference with each node's own runtime (`crictl pull` on every node of kind cluster `cluster`) and
    check that it resolves there (`crictl inspecti`). Used when `kind load docker-image` cannot carry an image: with Docker's
    containerd image store, a pulled multi-platform image is saved as an index whose other platforms were never pulled,
    and the node's import rejects it (`ctr: content digest ... not found`). The node then holds the image under exactly the
    pinned reference the world deploys."""
    nodes = [n for n in _ok(sh, ['kind', 'get', 'nodes', '--name', cluster], 'kind get nodes %s' % cluster).split() if n]
    if not nodes:
        raise ImagesRefused('kind cluster %s has no nodes' % cluster)
    for node in nodes:
        _ok(sh, ['docker', 'exec', node, 'crictl', 'pull', ref], 'crictl pull %s on %s' % (ref, node))
        _ok(sh, ['docker', 'exec', node, 'crictl', 'inspecti', ref], 'crictl inspecti %s on %s' % (ref, node), timeout_s=60)
    log('%s pulled by the runtime of every node of %s (%s)' % (ref, cluster, ', '.join(nodes)))


def _node_pin(sh, cluster, tag, pinned, log):
    """Name the loaded image by its pinned reference on every node (`ctr -n k8s.io images tag --force <tag> <pinned>`), as
    lab_env.Lab._load_image does for the runtime image: with Docker's containerd image store the Docker image ID is the
    manifest digest, which `kind load docker-image` does not carry to the node, so the node would hold the tag only and the
    world (and NODES-VERIFY) could not resolve repo@digest."""
    nodes = [n for n in _ok(sh, ['kind', 'get', 'nodes', '--name', cluster], 'kind get nodes %s' % cluster).split() if n]
    if not nodes:
        raise ImagesRefused('kind cluster %s has no nodes' % cluster)
    for node in nodes:
        _ok(sh, ['docker', 'exec', node, 'ctr', '-n', 'k8s.io', 'images', 'tag', '--force', tag, pinned],
            'ctr images tag %s on %s' % (pinned, node), timeout_s=120)
    log('%s named %s on every node of %s (%s)' % (tag, pinned, cluster, ', '.join(nodes)))


NODE_STATUS_WAIT_S, NODE_STATUS_POLL_S = 180, 5


def _await_node_status(context, kubeconfig, kubectl, refs, log, wait_s=NODE_STATUS_WAIT_S, poll_s=NODE_STATUS_POLL_S,
                       sleep=time.sleep, clock=time.monotonic, kube=None):
    """Wait until every Ready node's kubelet reports each pinned reference in status.images (the read NODES-VERIFY records
    once). The kubelet refreshes that list on its own schedule, so an image just named on the node is reported up to a
    minute or more later (live cycle: the workers listed bad-v1 within a minute, the control plane later). Returns the
    problems still open after wait_s (empty = reported everywhere); the verification itself still decides."""
    from . import factory_episode
    kube = kube or common.Kubectl(context, kubectl=kubectl, kubeconfig=kubeconfig, timeout_s=60)
    deadline = clock() + wait_s
    while True:
        why = factory_episode.node_image_problems(kube, refs)
        if not why or clock() >= deadline:
            if not why:
                log('every node of %s reports %s' % (context, ', '.join(refs)))
            return why
        sleep(poll_s)


def preload(cluster, images, sh=None, log=print):
    """Pull every image the local Docker lacks, then load each on the nodes of kind cluster `cluster` (`kind load
    docker-image`; when that cannot carry the image, each node pulls the pinned reference itself, _node_pull). Returns the
    list."""
    sh = sh or lab_env.Sh()
    done = []
    for ref in images:
        if sh(['docker', 'image', 'inspect', ref], timeout_s=60)[0] != 0:
            log('pulling %s' % ref)
            _ok(sh, ['docker', 'pull', ref], 'docker pull %s' % ref)
        try:
            _ok(sh, ['kind', 'load', 'docker-image', ref, '--name', cluster], 'kind load %s' % ref)
        except ImagesRefused as e:
            log('%s; the nodes pull it themselves' % e)
            _node_pull(sh, cluster, ref, log)
        done.append(ref)
    return done


def needs_f06(scenarios):
    return any(s in F06_SCENARIOS for s in scenarios)


def bad_tag(revision):
    return 'localhost/arena-runtime:bad-v1-%s' % revision[:12]


def _set_aside(store, why, log):
    from . import planner
    d = os.path.join(store, planner.F06_DIR)
    if not os.path.isdir(d) or not any(n.endswith('.json') for n in os.listdir(d)):
        return None
    dst = os.path.join(d, 'superseded-%s' % time.strftime('%Y%m%dT%H%M%SZ', time.gmtime()))
    os.makedirs(dst, mode=0o700)
    for n in os.listdir(d):
        if n.endswith('.json'):
            os.rename(os.path.join(d, n), os.path.join(dst, n))
    log('F06 records moved aside to %s (%s)' % (dst, why))
    return dst


def prepare_f06(store, cluster, context, kubeconfig, manifest, nodes, cluster_uid, kubectl='kubectl', sh=None, log=print,
                verifier=None, await_nodes=None):
    """Build, load and verify the bad-v1 image for this build on this cluster; returns planner.f06_problems' binding."""
    from . import planner
    if verifier is None:
        import importlib.util
        spec = importlib.util.spec_from_file_location('f06_image_verify', os.path.join(os.path.dirname(__file__), 'f06_image_verify.py'))
        verifier = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(verifier)
    sh = sh or lab_env.Sh()
    rt = manifest.get('runtime_image') or {}
    revision = (manifest.get('source') or {}).get('revision')
    good = '%s@%s' % (rt.get('repository'), rt.get('image_id'))
    if not (PINNED.match(good) and rt.get('tag') and revision):
        raise ImagesRefused('the build manifest names no runtime image (repository, image_id, tag) and revision: `odys setup`')
    ident = {'runtime_image': good, 'revision': revision, 'nodes': nodes, 'cluster_uid': cluster_uid}
    binding, why = planner.f06_problems(store, nodes_required=True, **ident)
    if binding:
        return binding
    _set_aside(store, '; '.join(why)[:200], log)
    tag = bad_tag(revision)
    with tempfile.TemporaryDirectory() as ctx:
        shutil.copyfile(BAD_DOCKERFILE, os.path.join(ctx, 'Dockerfile'))
        log('building %s from %s' % (tag, os.path.relpath(BAD_DOCKERFILE, lab_env.REPO)))
        _ok(sh, ['env', 'DOCKER_BUILDKIT=0', 'docker', 'build', '--network', 'none', '--build-arg', 'GOOD_IMAGE=%s' % rt['tag'],
                 '--build-arg', 'ARENA_REVISION=%s' % revision, '-t', tag, ctx], 'docker build bad-v1')
    preload(cluster, [tag], sh=sh, log=log)
    try:
        iv = verifier.verify_images(store, good, tag, sh=sh)
        _node_pin(sh, cluster, tag, iv['bad_image'], log)
        (await_nodes or _await_node_status)(context, kubeconfig, kubectl, [good, iv['bad_image']], log)
        verifier.verify_nodes(store, context, kubectl=kubectl, kubeconfig=kubeconfig)
    except verifier.Refused as e:
        raise ImagesRefused('F06 image verification: %s' % e)
    binding, why = planner.f06_problems(store, nodes_required=True, **ident)
    if not binding:
        raise ImagesRefused('F06 records do not verify after the build: %s' % '; '.join(why))
    return binding


def cluster_facts(context, kubeconfig, kubectl='kubectl'):
    """(node names, kube-system uid) of the cluster, read-only."""
    k = common.Kubectl(context, kubectl=kubectl, kubeconfig=kubeconfig, timeout_s=60)
    try:
        nodes = [n['metadata']['name'] for n in k.json('get', 'nodes', '-o', 'json').get('items') or []]
        uid = k.run('get', 'namespace', 'kube-system', '-o', 'jsonpath={.metadata.uid}').strip()
    except (common.KubectlError, ValueError, KeyError) as e:
        raise ImagesRefused('cannot read the cluster nodes: %s' % e)
    return nodes, uid
