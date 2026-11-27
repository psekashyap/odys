"""make_stages_c4 (Day 8 final-safety; derived from make_stages_c2 d9686e3d: bad_deploy_allow stages use guard_v4_def010.py
(ownership-chain + container-scoped allowance); STAGES.json names its finalize_tool). make_stages_c2 header follows.
make_stages_c2 (Day 8 cycle 2; versioned copy of the sealed CP-PREP make_stages.py sha256 c292a871...).
Stage definitions for ONE world package of the cycle-2 candidate (DIAGNOSTIC/UNQUALIFIED; offline; nothing live).
Usage: make_stages_c2.py PACKAGE_DIR   (reads PACKAGE_DIR/config/PLAN.json; writes config/STAGES.json + stages/<ID>/*.json)

Changes vs the sealed template, nothing else:
  * every candidate/world identity (revision = generator_sha, image, arena-gate/arena-ctl, helper tools, evidence root,
    world regime/seed/bundle, TargetFacts, roots, gates, episodes) comes from PLAN.json instead of constants;
  * Gate-A driver per root: workload_control -> qual_driver_l1a3.py (byte-identical), kafka -> qual_driver_v6_kafka.py,
    F-BAD-DEPLOY -> qual_driver_v6_def010.py, every other kind -> qual_driver_v5.py (DEF-026 pod binding);
  * a stage named in PLAN.bad_deploy_allow uses guard_v3_def010.py with exactly that allowance; all others guard v2;
  * per-root qual_extra keys (kafka target_topic, F-BAD-DEPLOY bad_deploy) and episode target_extra keys (kafka topic,
    F-BAD-DEPLOY bad_images/bad_deploy/replacement_timeout_sec) are copied verbatim from PLAN.json.
Binding rule unchanged: a Gate-A receipt authorizes only its exact actuator, target service, slot and parameters."""
import hashlib, json, os, sys

PKG = sys.argv[1] if len(sys.argv) > 1 else None
PLAN = None


def load(pkg):
    global PKG, PLAN, V3, REV, DIGEST, REPO, BUNDLE, UID, GATE, CTL, BINDING, WORLD, FACTS, ROOTS, GATES, EPISODES, GATE_OF, EID_NS
    PKG = pkg
    PLAN = json.load(open(os.path.join(pkg, 'config', 'PLAN.json')))
    c, w = PLAN['candidate'], PLAN['world']
    V3 = PLAN['evidence_root']
    REV, DIGEST, REPO, UID = c['revision'], c['image_digest'], c['image_repository'], c['cluster_uid']
    BUNDLE = w['bundle']
    GATE, CTL = c['arena_gate'], c['arena_ctl']
    BINDING = {'executable_sha256': GATE['sha256'], 'go_version': 'go1.22.12', 'vcs_revision': REV, 'kube_context': 'kind-arena-day6', 'cluster_uid': UID}
    WORLD = {'arena_image_digest': DIGEST, 'arena_image_repository': REPO, 'cluster_cpu_milli': 12000, 'cluster_memory_mib': 48128, 'cluster_pods': 165,
             'generation_config_version': 'v4', 'generator_sha': REV, 'load_profile': 'HEALTHY_NORMAL', 'profile_name': 'kind-local', 'regime': w['regime'],
             'seed': w['seed'], 'world_schema_version': 'v1'}
    FACTS = {f['fault_family'] + '/' + f['service'] + '/' + f.get('slot', ''): f for f in json.load(open(os.path.join(pkg, w['facts'])))['facts']}
    ROOTS = PLAN['roots']
    GATES = {g: (v['root'], v.get('optional', False)) for g, v in PLAN['gates'].items()}
    EPISODES = {e: (v['command'], v['roots'], v.get('optional', False), v['purpose']) for e, v in PLAN['episodes'].items()}
    GATE_OF = {r: g for g, (r, _) in GATES.items()}
    EID_NS = PLAN['episode_id_namespace']


def eid(stage):
    return 'd8c2-' + hashlib.sha256((EID_NS + '/' + stage).encode()).hexdigest()[:12]




def ref(stage, root):
    return 'target/%s-%s' % (stage.lower(), root.lower())


def episode_targets(stage, roots):
    faults, targets = {}, {}
    for r in roots:
        x = ROOTS[r]
        rf = ref(stage, r)
        faults[x['actuator']] = {'params': x['params'], 'ref': rf, 'service': x['service'], 'slot': x['slot']}
        t = {'container': 'arena-node', 'deployment': x['service'], 'kind': x['kind'], 'scope': 'episode'}
        if x['slot']:
            t['slot'] = x['slot']
        t.update(x.get('target_extra') or {})
        targets[rf] = t
    return {'episode': {'faults': faults, 'world': WORLD}, 'qualify': {}, 'targets': targets}


def runner_config(stage, live_dir, argv, env, make_dirs, pins, wall):
    allow = (PLAN.get('bad_deploy_allow') or {}).get(stage)
    rc = {'step': 'D8LV3-' + stage + '-A1', 'live': True, 'state_dir': live_dir + '/state', 'namespace': 'arena-' + eid(stage), 'kube_context': 'kind-arena-day6',
            'kubectl': '/usr/local/bin/kubectl', 'prometheus_url': 'http://127.0.0.1:19092',
            'prometheus_portforward': {'namespace': 'arena-observability', 'service': 'svc/arena-prometheus', 'ports': '19092:9090'}, 'front_door_service': 'svc-000',
            'image_reference': REPO + '@' + DIGEST, 'image_digest': DIGEST, 'runtime_containers': ['arena-node', 'arena-traffic', 'arena-trace-sink'],
            'min_running_containers': 20, 'system_namespaces': ['default', 'kube-system', 'kube-public', 'kube-node-lease', 'arena-observability', 'local-path-storage'],
            'interval_s': 15, 'consecutive': 2, 'heartbeat_stale_s': 45, 'guard': guard_path(stage),
            'thresholds': {'ingress_rps_max': 3.0, 'internal_http_rps_max': 300, 'downstream_retry_rps_max': 30, 'queue_depth_max': 500, 'cumulative_http_requests_max': 120000,
                           'trace_max_spans': 400000, 'trace_retained_fraction_max': 0.8, 'wall_clock_s': wall, 'disk_floor_gib': 12, 'mem_available_floor_gib': 4,
                           'startup_timeout_s': 900, 'abort_wait_s': 600, 'cleanup_wait_s': 600, 'teardown_timeout_s': 600},
            'experiment_argv': argv, 'experiment_env': env, 'make_dirs': make_dirs, 'operator_go': '%s/plan/OPERATOR-GO-%s-A1.json' % (V3, stage),
            'preflight': {'cluster_uid': UID, 'nodes': 3, 'file_sha256': pins, 'image_on_nodes': ['arena-day6-control-plane', 'arena-day6-worker', 'arena-day6-worker2'],
                          'disk_free_floor_gib': 40, 'no_other_arena_processes': True},
            'classification': 'DIAGNOSTIC/UNQUALIFIED'}
    if allow:
        rc['bad_deploy_allow'] = allow
    return rc


def guard_path(stage):
    return PKG + ('/tools/guard_v4_def010.py' if (PLAN.get('bad_deploy_allow') or {}).get(stage) else '/tools/guard.py')


def gate_driver_config(stage, root):
    x = ROOTS[root]
    d = '%s/%s-attempt-1' % (V3, stage)
    ns = 'arena-' + eid(stage)
    fact = FACTS.get(x['family'] + '/' + x['service'] + '/' + x['slot'])
    if fact is None:
        # Families outside the production TargetFacts table (POD_CRASH_RESTART, RABBIT/MINIO providers): the
        # service-level fact of the same service from the real TargetFacts (its SERVICE_ERROR row: expected rps,
        # min caller timeout, worst call latency), relabelled with this condition and slot. It only enters the
        # attempt-id digest; strict gatea decoding admits nothing else.
        base = FACTS['SERVICE_ERROR/' + x['service'] + '/']
        fact = dict(base, fault_family=x['family'])
        if x['slot']:
            fact['slot'] = x['slot']
    return {'kubectl': '/usr/local/bin/kubectl', 'kube_context': 'kind-arena-day6', 'out_dir': d + '/qual', 'receipt_dir': d + '/receipts', 'namespace': ns,
            'arena_gate': GATE['path'], 'arena_gate_sha256': GATE['sha256'], 'arena_ctl': CTL['path'], 'arena_ctl_sha256': CTL['sha256'], 'candidate_revision': REV,
            'image_digest': DIGEST, 'expected_world_bundle_sha256': BUNDLE, 'cluster_uid': UID, 'target_deployment': x['service'], 'target_ref': 'target/' + stage.lower() + '-gatea',
            'actuator': x['actuator'], 'params': x['params'], 'phase_sec': 30, 'deploy_timeout_s': 1500, 'destroy_timeout_s': 900, 'ready_polls': 120, 'ready_poll_s': 5,
            'child_unwind_s': 420,
            'deploy_args': ['-seed', str(WORLD['seed']), '-regime', WORLD['regime'], '-generator-sha', REV, '-world-schema-version', 'v1', '-generation-config-version', 'v4',
                            '-load-profile', 'HEALTHY_NORMAL', '-episode-id', eid(stage), '-profile-name', 'kind-local', '-arena-image-repository', REPO,
                            '-arena-image-digest', DIGEST, '-cluster-cpu-milli', '12000', '-cluster-memory-mib', '48128', '-cluster-pods', '165', '-trace-sink',
                            '-episode-load-profile-traffic'],
            'note': 'deploy_args = the L1 attempt-3 Gate-A world template (candidate generator SHA + image digest), episode id = this stage',
            'evidence_root': d, 'gatea_tool': PKG + '/tools/bin/d8lv2-gatea', 'gatea_tool_sha256': hashlib.sha256(open(PKG + '/tools/bin/d8lv2-gatea', 'rb').read()).hexdigest(),
            'gatea_authority_sha256': None,  # filled with the SHA-256 of config/STAGES.json (the frozen diagnostic campaign plan, not an H27 authority)
            'family': x['family'], 'target_fact': fact,
            'image_repository': REPO, 'regime': WORLD['regime'], 'seed': WORLD['seed'],
            'expected_build_provenance': {'schema_version': 'arena.build.provenance.v1', 'generator_revision': REV, 'runtime_revision': REV,
                                          'runtime_image_reference': REPO + '@' + DIGEST, 'runtime_image_digest': DIGEST,
                                          'runtime_image_source': 'https://github.com/psekashyap/odys', 'verification_status': 'verified'}}


def driver_for(x):
    if x['kind'] == 'workload_control':
        return 'qual_driver_l1a3.py'
    if x['kind'] == 'kafka':
        return 'qual_driver_v6_kafka.py'
    if x['actuator'] == 'F-BAD-DEPLOY':
        return 'qual_driver_v6_def010.py'
    return 'qual_driver_v5.py'


def main():
    load(PKG)
    os.makedirs(PKG + '/config/stages', exist_ok=False)
    stages = {'schema': 'day8-c4.stages.v1', 'finalize_tool': 'stage_finalize_c4.py', 'classification': 'DIAGNOSTIC/UNQUALIFIED', 'h27_formal_acceptance': 'NOT_GRANTED',
              'binding_rule': 'a receipt authorizes only its exact actuator, target service, slot and parameters; launcher v2 enforces it',
              'candidate': {'revision': REV, 'image_digest': DIGEST, 'world_bundle': BUNDLE, 'arena_gate': GATE, 'arena_ctl': CTL, 'cluster_uid': UID},
              'world': WORLD, 'evidence_root': V3, 'plan_sha256': hashlib.sha256(open(os.path.join(PKG, 'config', 'PLAN.json'), 'rb').read()).hexdigest(),
              'roots': ROOTS, 'gates': {}, 'episodes': {}}
    for g, (r, opt) in GATES.items():
        x = ROOTS[r]
        driver = driver_for(x)
        stages['gates'][g] = {'root': r, 'optional': opt, 'attempt_id_namespace': 'arena-' + eid(g), 'driver': driver,
                              'provider_opt_in_required': x['actuator'] in ('F-RABBIT-CONSUMER-SLOWDOWN', 'F-MINIO-LATENCY', 'F-KAFKA-CONSUMER-SLOWDOWN'),
                              'probe_mode': {'workload_control': 'pod', 'redis': 'pod', 'rabbitmq': 'pod', 'minio': 'pod', 'kafka': 'pod', 'kubernetes': 'follow', 'postgresql': 'pg'}[x['kind']],
                              'guard': os.path.basename(guard_path(g)),
                              'evidence_dir': '%s/%s-attempt-1' % (V3, g), 'qualifies_roots_for': [e for e, v in EPISODES.items() if r in v[1]]}
    for e, (cmd, roots, opt, purpose) in EPISODES.items():
        stages['episodes'][e] = {'command': cmd, 'roots': roots, 'requires_gates': [GATE_OF[r] for r in roots], 'optional': opt, 'purpose': purpose,
                                 'episode_id': eid(e), 'namespace': 'arena-' + eid(e), 'evidence_dir': '%s/%s-attempt-1' % (V3, e)}
    sp = PKG + '/config/STAGES.json'
    json.dump(stages, open(sp, 'x'), indent=2, sort_keys=True)
    auth = hashlib.sha256(open(sp, 'rb').read()).hexdigest()
    for g, (r, _) in GATES.items():
        d = PKG + '/config/stages/' + g
        os.makedirs(d)
        q = gate_driver_config(g, r)
        q['gatea_authority_sha256'] = auth
        x = ROOTS[r]
        if x['kind'] != 'workload_control':  # qual driver v4 fields (the L1-a3 driver refuses unknown use by ignoring none of them: it never sees this config)
            q.update(target_kind=x['kind'], target_slot=x['slot'], target_container='arena-node', probe_mode=stages['gates'][g]['probe_mode'],
                     provider_opt_in=stages['gates'][g]['provider_opt_in_required'], operator_go='%s/plan/OPERATOR-GO-%s-A1.json' % (V3, g),
                     d8lv3_tool=PKG + '/tools/bin/d8lv3-tool', d8lv3_tool_sha256=hashlib.sha256(open(PKG + '/tools/bin/d8lv3-tool', 'rb').read()).hexdigest(),
                     replacement_timeout_sec=x.get('replacement_timeout_sec', 180 if x['kind'] == 'kubernetes' else 0), pg_service=x.get('pg_service', ''), pg_dsn_env='ARENA_GATEA_PG_DSN' if x['kind'] == 'postgresql' else '')
        for k, v in (x.get('qual_extra') or {}).items():
            q[k] = v
        json.dump(q, open(d + '/QUAL-DRIVER.json', 'x'), indent=2, sort_keys=True)
    for e, (cmd, roots, _, _) in EPISODES.items():
        d = PKG + '/config/stages/' + e
        os.makedirs(d)
        json.dump(episode_targets(e, roots), open(d + '/TARGETS.json', 'x'), indent=2, sort_keys=True)
    print('STAGES_SHA256', auth)


if __name__ == '__main__':
    main()
