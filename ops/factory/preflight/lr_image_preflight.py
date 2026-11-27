"""LOCAL-RESEARCH-V1 dependency-image preflight (read-only; refuses before any world exists).

Usage: lr_image_preflight.py <run-config.json> <out.json> <d9-gatea|d9-run>

1. lr-plan (C11 code, offline) derives the case's exact epoch-1 schedule and regenerates every non-empty slot's world; every
   regenerated bundle must equal the scheduled world_bundle_sha256 (it is the planned world, not a guess).
2. Every logical image placeholder the planned worlds reference is resolved to its one pinned reference: the arena node and
   traffic images to the config's runtime digest; redis, postgres, rabbitmq, kafka and the otel collector to the frozen
   source's pins (liveworld/deploy_cli.go of the config's source_root, whose sha256 is checked against the GO-1 source
   manifest); MinIO to the image the config's minio_image_contract selects (lr-plan, liveworld.MinIOImageForContract). An F06
   config adds its bad-deploy image. An unknown placeholder refuses.
3. Each resolved digest must be present on every configured kind node under the same repository (crictl repo digests).
4. This process's ARENA_MINIO_IMAGE_CONTRACT must equal the config's minio_image_contract: the controller seals each slot's
   materialized bundle under its own environment (liveworld deploy_executor), the stages deploy under the config's contract
   (d9live stage.go), and arena-gate's episode admission requires the two digests to agree (GO-1A review MAJOR-1). The unit
   sets it for both the preflight (lr-plan inherits it) and the controller.
5. Guard workload (GO-1B): the slots the step runs (d9-gatea: the CONTROLLED_FAULT slots; d9-run: every non-empty slot)
   must each deploy the trace sink and count >= 1 planned runtime containers (lr-plan: replicas x main containers named in
   stage.runtime_containers, the guard's own count, guard_v4_def010.py:285-297), arena-trace-sink must be a runtime
   container name, and stage.min_running_containers must EQUAL the smallest planned count (min_running_required): a
   higher value keeps the guard in STARTING with no trace reading (lr-gatea-02), a lower one would let it enter RUNNING
   before a run world's runtime containers are up. The trace collection itself is proven only after the run, by DQ v4
   TRACE_SPANS_NO_LOSS over the guard's readings (unchanged).
6. Traffic budget (M-1): lr_traffic_budget.evaluate over the same plan and step with the frozen TRAFFIC-FACTORS.json
   (pinned below by sha256; any other file refuses): every stage the step runs must keep the predicted worst front-door,
   namespace, retry and cumulative request load within 90 % of the frozen guard v4 RUNNING ceilings, and every fault slot
   the selector's 1.0 rps target floor.
Exit 0 = PASS; 4 = REFUSED (the evidence file says why); anything else = error (also a refusal).
"""
import hashlib, json, os, re, subprocess, sys

H = os.path.expanduser('~')
LR = H + '/day9-ops/nine-family-v1/LOCAL-RESEARCH-V1'
PLAN = LR + '/tools/lr-inspect-build/bin/lr-plan'
AFP = H + '/day9-ops/nine-family-v1/build/7169c8720587/out-a/bin/arena-factory-production'
TRAFFIC_FACTORS = LR + '/traffic-v2.1/TRAFFIC-FACTORS.json'
TRAFFIC_BUDGET_TOOL_SHA256 = 'aa4674dc20cc244db8c8aaf42d75f98dac7d8af059d9777ee0dcc8ac1fe74344'
TRAFFIC_FACTORS_SHA256 = '8adf0029a1b02011d82c9cb2fcaddac18b25c0056b7036732fff25e17f013dc5'
SRC_PINS = {'__ARENA_REDIS_IMAGE__': 'currentRedisImage', '__ARENA_POSTGRES_IMAGE__': 'currentPostgresImage',
            '__ARENA_RABBITMQ_IMAGE__': 'currentRabbitMQImage', '__ARENA_KAFKA_IMAGE__': 'currentKafkaImage',
            '__ARENA_OTEL_COLLECTOR_IMAGE__': 'currentOTelCollectorImage'}


def sha256f(p):
    return hashlib.sha256(open(p, 'rb').read()).hexdigest()


def source_pins(src_root, manifest):
    rel = 'arena/internal/liveworld/deploy_cli.go'
    p = os.path.join(src_root, rel)
    want = None
    for line in open(manifest):
        h, name = line.rstrip('\n').split('  ', 1)
        if name == rel:
            want = h
    if want is None or sha256f(p) != want:
        raise SystemExit('REFUSED: %s does not match the source manifest' % p)
    s = open(p).read()
    pins = {}
    for name, body in re.findall(r'(current\w+Image)\s*=\s*((?:"[^"]*"\s*\+?\s*)+)', s):
        pins[name] = ''.join(re.findall(r'"([^"]*)"', body))
    return pins, want


def repository(ref):
    """The fully qualified repository of an image reference: the tag is dropped and a short Docker Hub name is expanded the
    way containerd records it (redis -> docker.io/library/redis, apache/kafka -> docker.io/apache/kafka)."""
    repo = ref.split('@', 1)[0]
    head, _, last = repo.rpartition('/')
    repo = (head + '/' if head else '') + last.split(':', 1)[0]
    first = repo.split('/', 1)[0]
    if '/' not in repo:
        return 'docker.io/library/' + repo
    if '.' not in first and ':' not in first and first != 'localhost':
        return 'docker.io/' + repo
    return repo


def node_digests(node):
    r = subprocess.run(['docker', 'exec', node, 'crictl', 'images', '--digests', '-o', 'json'], capture_output=True, text=True, timeout=120)
    if r.returncode != 0:
        raise RuntimeError('crictl on %s: %s' % (node, r.stderr.strip()))
    out = set()
    for i in json.loads(r.stdout)['images']:
        for rd in i.get('repoDigests') or []:
            out.add(rd)
    return out


def running_slots(slots, step):
    """The slots a step runs: d9-gatea runs only the CONTROLLED_FAULT slots' Gate-A (HEALTHY is skipped); d9-run runs all."""
    if step == 'd9-gatea':
        return [s for s in slots if s['episode_mode'] == 'CONTROLLED_FAULT']
    if step == 'd9-run':
        return list(slots)
    raise SystemExit('step must be d9-gatea or d9-run, not %r' % step)


def min_running_required(plan, step):
    """(required stage.min_running_containers, problems) for the planned worlds the step runs."""
    run, why = running_slots(plan['slots'], step), []
    if not run:
        why.append('the plan has no slot that %s runs' % step)
    if 'arena-trace-sink' not in (plan.get('runtime_container_names') or []):
        why.append('arena-trace-sink is not a guard runtime container (stage.runtime_containers)')
    for s in run:
        if not s['bundle_matches']:
            why.append('%s regenerated world is not the scheduled world' % s['production_id'])
        if not s.get('trace_sink_deployed'):
            why.append('%s world deploys no trace sink' % s['production_id'])
        if not isinstance(s.get('runtime_containers_planned'), int) or s['runtime_containers_planned'] < 1:
            why.append('%s has no planned runtime container' % s['production_id'])
    counts = [s['runtime_containers_planned'] for s in run if isinstance(s.get('runtime_containers_planned'), int)]
    return (min(counts) if counts else None), why


def main(cfg_path, out_path, step):
    ev = {'schema': 'lr-image-preflight.v1', 'step': step, 'config': cfg_path, 'config_sha256': sha256f(cfg_path), 'tool_sha256': sha256f(os.path.abspath(__file__)),
          'lr_plan_sha256': sha256f(PLAN), 'verdict': 'REFUSED', 'reasons': []}

    def done(code):
        with open(out_path, 'x') as f:
            json.dump(ev, f, indent=1, sort_keys=True)
            f.write('\n')
        print(json.dumps({'verdict': ev['verdict'], 'reasons': ev['reasons'], 'evidence': out_path}))
        sys.exit(code)
    cfg = json.load(open(cfg_path))
    env_contract = os.environ.get('ARENA_MINIO_IMAGE_CONTRACT')
    ev['env_minio_image_contract'] = env_contract
    if env_contract != cfg.get('minio_image_contract'):
        ev['reasons'].append('ARENA_MINIO_IMAGE_CONTRACT=%r is not the config contract %r (sealed and deployed MinIO worlds would differ)'
                             % (env_contract, cfg.get('minio_image_contract')))
        done(4)
    r = subprocess.run([PLAN, cfg_path, AFP], capture_output=True, text=True, timeout=600)
    if r.returncode != 0:
        ev['reasons'].append('lr-plan: ' + r.stderr.strip())
        done(4)
    plan = json.loads(r.stdout)
    ev['plan'] = {k: plan[k] for k in ('schedule_sha256', 'd9_check_verdict', 'pilot_authority_sha256', 'minio_image_contract', 'minio_image')}
    ev['plan']['slots'] = [{k: s[k] for k in ('production_id', 'episode_mode', 'seed', 'regime', 'scheduled_world_bundle_sha256', 'bundle_matches',
                                               'datastore_kinds', 'logical_images', 'service_count', 'runtime_containers_planned',
                                               'runtime_containers_by_deployment', 'trace_sink_deployed')} for s in plan['slots']]
    try:
        import importlib.util
        spec = importlib.util.spec_from_file_location('lr_traffic_budget', os.path.join(os.path.dirname(os.path.abspath(__file__)), 'lr_traffic_budget.py'))
        ltb = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(ltb)
        if sha256f(spec.origin) != TRAFFIC_BUDGET_TOOL_SHA256:
            ev['reasons'].append('traffic budget tool %s is not the pinned %s' % (spec.origin, TRAFFIC_BUDGET_TOOL_SHA256[:12]))
        elif sha256f(TRAFFIC_FACTORS) != TRAFFIC_FACTORS_SHA256:
            ev['reasons'].append('traffic factors %s are not the pinned %s' % (TRAFFIC_FACTORS, TRAFFIC_FACTORS_SHA256[:12]))
        else:
            tb = ltb.evaluate(plan, json.load(open(TRAFFIC_FACTORS)), step)
            ev['traffic_budget'] = tb
            ev['traffic_budget_tool_sha256'] = sha256f(spec.origin)
            ev['reasons'] += ['traffic budget: ' + x for x in tb['reasons']]
    except Exception as e:  # a budget that cannot be evaluated refuses
        ev['reasons'].append('traffic budget not evaluable: %r' % e)
    need_min, why = min_running_required(plan, step)
    ev['guard_workload'] = {'min_running_containers_config': cfg['stage']['min_running_containers'], 'min_running_containers_required': need_min,
                            'running_slots': [s['production_id'] for s in running_slots(plan['slots'], step)]}
    ev['reasons'] += why
    if need_min is not None and cfg['stage']['min_running_containers'] != need_min:
        ev['reasons'].append('stage.min_running_containers %r is not the planned minimum %d of the worlds %s runs'
                             % (cfg['stage']['min_running_containers'], need_min, step))
    if plan['d9_check_verdict'] != 'PASS':
        ev['reasons'].append('d9-check verdict %s' % plan['d9_check_verdict'])
    for s in plan['slots']:
        if not s['bundle_matches']:
            ev['reasons'].append('%s regenerated world %s is not the scheduled %s' % (s['production_id'], s['regenerated_world_bundle_sha256'],
                                                                                     s['scheduled_world_bundle_sha256']))
    if sha256f(cfg['host']['source_manifest_path']) != cfg['canary']['source_manifest_sha256']:
        ev['reasons'].append('the source manifest is not the one the config pins (canary.source_manifest_sha256)')
        done(4)
    pins, src_sha = source_pins(cfg['host']['source_root'], cfg['host']['source_manifest_path'])
    ev['deploy_cli_sha256'] = src_sha
    rt = cfg['runtime']['arena_image_repository'] + '@' + cfg['runtime']['arena_image_digest']
    need = {}
    for s in plan['slots']:
        for ph in s['logical_images']:
            if ph in ('__ARENA_NODE_IMAGE__', '__ARENA_TRAFFIC_IMAGE__'):
                ref = rt
            elif ph == '__ARENA_MINIO_IMAGE__':
                ref = plan['minio_image']
            elif ph in SRC_PINS and SRC_PINS[ph] in pins:
                ref = pins[SRC_PINS[ph]]
            else:
                ev['reasons'].append('unknown image placeholder %s in %s' % (ph, s['production_id']))
                continue
            need.setdefault(ref, set()).add('%s:%s' % (s['production_id'], ph))
    for fam in cfg['stage']['families'].values():
        bd = fam.get('bad_deploy_allow')
        if bd:
            need.setdefault(bd['image_reference'], set()).add('F06 bad-deploy image')
    nodes = cfg['environment']['image_on_nodes']
    ev['required_images'] = {}
    try:
        have = {n: node_digests(n) for n in nodes}
    except Exception as e:  # a probe that cannot run is a refusal, never a pass
        ev['reasons'].append(str(e))
        done(4)
    for ref, why in sorted(need.items()):
        dig = ref.split('@', 1)[1] if '@' in ref else None
        full = repository(ref)
        row = {'needed_by': sorted(why), 'repository': full, 'nodes': {}}
        for n in nodes:
            # the exact repository and digest (GO-1A review MINOR-2), with docker.io normalisation for short names
            hits = sorted(d for d in have[n] if dig and d == full + '@' + dig)
            row['nodes'][n] = hits
            if not hits:
                ev['reasons'].append('%s (%s) is not present on node %s' % (ref, ', '.join(sorted(why)), n))
        if not dig:
            ev['reasons'].append('%s is not digest-pinned' % ref)
        ev['required_images'][ref] = row
    if not ev['reasons']:
        ev['verdict'] = 'PASS'
        done(0)
    done(4)


if __name__ == '__main__':
    if len(sys.argv) != 4 or sys.argv[3] not in ('d9-gatea', 'd9-run'):
        print(__doc__)
        sys.exit(2)
    main(sys.argv[1], sys.argv[2], sys.argv[3])
