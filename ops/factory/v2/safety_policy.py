"""World-specific safety policy profiles (odys.factory.v2.safety-policy.v1). Operator direction ec5a4996 item 1.

Three layers are kept apart:
  A  INVARIANTS: environment-independent and always enforced. They form a closed list (INVARIANTS below). A profile cannot drop one;
     it only supplies the numbers that parameterize it (layer B). Two invariants take their number from elsewhere: the
     running-container floor comes from the world plan (derived per world), and the grant wall-clock bound comes from the grant.
  B  ENVIRONMENT LIMITS: the numerical safety limits ADOPTED for one environment, such as the host gate, guard ceilings, floors
     and timeouts, and the wall-clock bounds.
     They are bound to that environment by a fingerprint (cluster uid, Kubernetes version, node count). For the current
     kind-arena-day9 environment the values are exactly V2-SC-1 r3 class (S), which GO-ADOPT-V2-SC-1-r3 8f7bb533 adopted:
     see `current_environment_policy()`. As in r3, anything that is not explicitly a planning value (layer C) defaults to (S).
  C  PLANNING/SCIENCE: derived per experiment (contract_builder / derive). A planner request is merged with
     `effective_limits()`, which is TIGHTEN-ONLY. Any weakening is refused with PLANNER_MAY_NOT_WEAKEN, and the merged result is
     validated again.

A different world gets its own layer-B profile. `candidate_policy()` derives one from measured host and cluster facts. Each value is
labelled MEASURED, DECLARED or ESTIMATE, and the profile's status is CANDIDATE.

`live_admissible(policy, environment, store)` admits a profile only when ALL of the following hold:
  * the status is ADOPTED, a store is given, and the profile's environment fingerprint equals the one discovered;
  * for BY_REFERENCE adoption (the r3 profile only): the fingerprint is the r3 environment, the r3 contract and its GO re-hash
    in full in the store, and every limit compares SAME or STRICTER against the r3 profile;
  * for RECORD adoption (any other profile): the adoption record re-hashes in full and names this profile's content sha256;
  * the validation names evidence files that exist in the store (a path plus a full sha256, except for the r3 reference evidence).
Nothing in this module adopts a profile.

The runtime guard ceilings are compiled into the release (guardbridge.go). A profile whose ceilings differ from those constants
also needs a release built with them; contract admission alone never changes what the runtime enforces.
"""
import math
import os
import re
import sys

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from v2 import common  # noqa: E402
else:
    from . import common

SCHEMA = common.schema('safety-policy')
STATUSES = ('CANDIDATE', 'ADOPTED', 'RETIRED')
PROVENANCE = ('MEASURED', 'DECLARED', 'ESTIMATE', 'V1_REFERENCE', 'ADOPTED_RECORD')
HEX64 = re.compile(r'^[0-9a-f]{64}$')

INVARIANTS = {
    'host_gate_at_every_case_start': ('host_gate.mem_available_min_gib', 'host_gate.balloon_kb_max', 'host_gate.nodes_ready',
                                      'host_gate.disk_free_min_gib', 'host_gate.max_hold_s', 'host_gate.poll_s',
                                      'host_gate.auto_recover', 'host_gate.settle_s', 'host_gate.settle_min_samples'),
    'no_git_lock_in_protected_repos': (),
    'guard_active_with_pinned_version': ('guard.pin_sha256',),
    'guard_ceilings_enforced': ('guard.ceilings.ingress', 'guard.ceilings.internal', 'guard.ceilings.retry',
                                'guard.ceilings.cumulative', 'guard.ceilings.trace', 'guard.ceilings.queue'),
    'guard_host_floors_enforced': ('guard.floors.mem_available_min_gib', 'guard.floors.disk_free_min_gib'),
    'guard_running_container_floor_world_derived': (),   # number = the world plan's derived min_running_containers
    'guard_startup_teardown_bounds': ('guard.startup_timeout_s', 'guard.teardown_timeout_s'),
    'resource_admission_floored_at_prior_envelope': (),
    'image_pins_verified': (),
    'remediation_allowlist_and_episode_namespace_scope': (),
    'per_step_wallclock_bounds': ('wallclock.gate_a_max_s', 'wallclock.episode_max_s', 'wallclock.gate_a_gap_min_s',
                                  'wallclock.gate_a_gap_max_s'),
    'grant_wallclock_bound': (),                         # number = the grant record's max wall clock
    'mandatory_cleanup_namespace_destroy': (),
    'stop_honoured': (),
    'single_kubernetes_writer': (),
    'seed_protection_one_seed_per_episode': (),
    'planner_tighten_only': (),
}

# 'min' = floor (tighten by raising), 'max' = ceiling (tighten by lowering), 'eq' = exact.
DIRECTION = {
    'host_gate.mem_available_min_gib': 'min', 'host_gate.balloon_kb_max': 'max', 'host_gate.nodes_ready': 'eq',
    'host_gate.disk_free_min_gib': 'min', 'host_gate.max_hold_s': 'max', 'host_gate.poll_s': 'max',
    'host_gate.auto_recover': 'eq', 'host_gate.settle_s': 'min', 'host_gate.settle_min_samples': 'min',
    'guard.pin_sha256': 'eq',
    'guard.ceilings.ingress': 'max', 'guard.ceilings.internal': 'max', 'guard.ceilings.retry': 'max',
    'guard.ceilings.cumulative': 'max', 'guard.ceilings.trace': 'max', 'guard.ceilings.queue': 'max',
    'guard.floors.mem_available_min_gib': 'min', 'guard.floors.disk_free_min_gib': 'min',
    'guard.startup_timeout_s': 'max', 'guard.teardown_timeout_s': 'max',
    'wallclock.gate_a_max_s': 'max', 'wallclock.episode_max_s': 'max', 'wallclock.gate_a_gap_min_s': 'min',
    'wallclock.gate_a_gap_max_s': 'max',
}
BOOL_KEYS = {'host_gate.auto_recover'}
HEX_KEYS = {'guard.pin_sha256'}
INT_KEYS = {'host_gate.nodes_ready', 'host_gate.settle_min_samples'}

# The shipped guard: v5 (day8eng/c4-commander/guard_v5_def010.py = guardbridge.GuardV5SHA256 = release_proof.GUARD_V5_SHA256).
GUARD_PIN = '4e42f9c691fbc1971974cdbb119fa421f5d849885156402256fe39d9a1a30d69'
# The guard V2-SC-1 r3 adopted (v4). The historical r3 profile keeps it: r3 never adopted v5, so a v5 release is not
# compatible with the r3 profile (release_proof.policy_compatibility) and needs a newly adopted profile.
R3_GUARD_PIN = 'bdaf7c99ef3580ee55430c0d5fab3f59ed567b5fcb6d14a9c54ce07ad1ea0102'
R3_ENV = {'cluster_uid': '5e5e0004-0000-4000-8000-5e5e00000004', 'kubernetes_version': 'v1.34.0', 'node_count': 3,
          'context': 'kind-arena-day9'}
R3 = {'record': 'approved/V2-SC-1-r3.md', 'sha256': '5f8fbe73d9bddc0ab2fc40919075709badd7e7fa3882facb2a566715aab2f748',
      'go': 'approved/GO-ADOPT-V2-SC-1-r3.json', 'go_sha256': '8f7bb533245c5b07256823d5325fd9a31cb5a335d333870fa567b18798d92dcc'}
R3_EVIDENCE = ('reports/REVIEW-V2-SC-1-r3-delta.md',)
V2_ROOT = os.path.expanduser('~/day9-ops/factory-v2')


class PolicyRefused(RuntimeError):
    pass


def lim(value, provenance, source):
    if provenance not in PROVENANCE:
        raise ValueError('provenance %r' % provenance)
    return {'value': value, 'provenance': provenance, 'source': source}


def _get(d, dotted):
    for k in dotted.split('.'):
        if not isinstance(d, dict) or k not in d:
            return None
        d = d[k]
    return d


def _set(d, dotted, v):
    ks = dotted.split('.')
    for k in ks[:-1]:
        d = d.setdefault(k, {})
    d[ks[-1]] = v


def _num(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)


def _value_ok(k, v):
    if k in BOOL_KEYS:
        return isinstance(v, bool)
    if k in HEX_KEYS:
        return isinstance(v, str) and bool(HEX64.match(v))
    if k in INT_KEYS:
        return isinstance(v, int) and not isinstance(v, bool) and v >= 1
    return _num(v) and v >= 0


def fingerprint(environment):
    c = (environment or {}).get('cluster') or {}
    return {'cluster_uid': c.get('uid'), 'kubernetes_version': c.get('kubernetes_version'), 'node_count': c.get('node_count'),
            'context': (environment or {}).get('context')}


def _r3_limits():
    s = 'V2-SC-1 r3 section 0 (S) = installed V1 HOST_GATE_DEFAULTS (arena_factory.py 6b65663c)'
    g = 'guard v4 (guardbridge.go Ceilings/MinFloors, pin bdaf7c99); V2-SC-1 r3 section 0 (S)'
    w = 'V2-SC-1 r3 section 0 (S) per-step wall-clock bounds'
    A = 'ADOPTED_RECORD'
    return {
        'host_gate': {'mem_available_min_gib': lim(50, A, s), 'balloon_kb_max': lim(0, A, s), 'nodes_ready': lim(3, A, s),
                      'disk_free_min_gib': lim(50, A, s), 'max_hold_s': lim(1800, A, s + ' (hold_max_minutes 30)'),
                      'poll_s': lim(30, A, s), 'auto_recover': lim(False, A, s),
                      'settle_s': lim(120, A, 'R-5 E3 HOST_GATE_SETTLE_S'),
                      'settle_min_samples': lim(3, A, 'R-5 E3 HOST_GATE_SETTLE_MIN_SAMPLES')},
        'guard': {'pin_sha256': lim(R3_GUARD_PIN, A, g),
                  'ceilings': {k: lim(v, A, g) for k, v in
                               (('ingress', 3.0), ('internal', 300.0), ('retry', 30.0), ('cumulative', 120000.0),
                                ('trace', 320000.0), ('queue', 500.0))},
                  'floors': {'mem_available_min_gib': lim(4, A, g + ' MinFloors mem_available_floor_gib'),
                             'disk_free_min_gib': lim(12, A, g + ' MinFloors disk_floor_gib')},
                  'startup_timeout_s': lim(900, A, g + ' startup_timeout_s'),
                  'teardown_timeout_s': lim(600, A, g + ' teardown_timeout_s')},
        'wallclock': {'gate_a_max_s': lim(4196, A, w), 'episode_max_s': lim(3599, A, w),
                      'gate_a_gap_min_s': lim(125, A, w), 'gate_a_gap_max_s': lim(1800, A, w)},
    }


def current_environment_policy():
    """The layer-B profile of the kind-arena-day9 environment. It equals V2-SC-1 r3 class (S) value for value and is ADOPTED
    BY_REFERENCE to the adopted r3 contract, so it adds no authority. Its binding is fixed and it is never re-bound."""
    return {'schema': SCHEMA, 'policy_id': 'ENV-KIND-ARENA-DAY9-S1', 'status': 'ADOPTED', 'environment': dict(R3_ENV),
            'environment_source': 'environments/ENV-kind-arena-day9-2026-11-03T193050Z.json',
            'default_class': 'S (anything not a layer-C planning value)', 'invariants': sorted(INVARIANTS),
            'limits': _r3_limits(),
            'adoption': {'kind': 'BY_REFERENCE', 'record': R3['record'], 'sha256': R3['sha256'], 'go': R3['go'],
                         'go_sha256': R3['go_sha256'],
                         'note': 'the values are r3 class (S); this record re-expresses them and adds no authority'},
            'validation': {'verdict': 'PASS', 'evidence': [{'path': p} for p in R3_EVIDENCE],
                           'basis': 'V2-SC-1 r3 reviews; V1 production under these limits'}}


def _coherence(v):
    why = []
    lo, hi = v.get('wallclock.gate_a_gap_min_s'), v.get('wallclock.gate_a_gap_max_s')
    if _num(lo) and _num(hi) and lo > hi:
        why.append('wallclock gap min %s > max %s' % (lo, hi))
    for k in ('guard.ceilings.ingress', 'guard.ceilings.internal', 'guard.ceilings.queue', 'guard.ceilings.cumulative',
              'guard.ceilings.retry', 'wallclock.episode_max_s', 'wallclock.gate_a_max_s'):
        if _num(v.get(k)) and v[k] <= 0:
            why.append('%s %s leaves no admissible operation' % (k, v[k]))
    return why


def validate(p):
    """Structural problems (empty = well formed)."""
    why = []
    if not isinstance(p, dict) or p.get('schema') != SCHEMA:
        return ['not a %s record' % SCHEMA]
    if p.get('status') not in STATUSES:
        why.append('status %r' % p.get('status'))
    missing = sorted(set(INVARIANTS) - set(p.get('invariants') or ()))
    if missing:
        why.append('invariants missing (layer A is a closed list; a profile cannot drop one): %s' % missing)
    extra = sorted(set(p.get('invariants') or ()) - set(INVARIANTS))
    if extra:
        why.append('unknown invariants %s (layer A changes need a V2-SC-1 revision)' % extra)
    L = p.get('limits') or {}
    for k in DIRECTION:
        e = _get(L, k)
        if not isinstance(e, dict) or 'value' not in e:
            why.append('limit %s missing' % k)
            continue
        if e.get('provenance') not in PROVENANCE or not e.get('source'):
            why.append('%s: provenance/source missing' % k)
        if not _value_ok(k, e['value']):
            why.append('%s: %r is not a valid value' % (k, e['value']))
    why += _coherence({k: (_get(L, k) or {}).get('value') for k in DIRECTION})
    if not (p.get('environment') or {}).get('cluster_uid'):
        why.append('environment binding has no cluster_uid')
    return why


def effective_limits(policy, request=None):
    """Layer-C merge, TIGHTEN-ONLY. Raises PolicyRefused on any weakening, invalid value or incoherent result."""
    why = validate(policy)
    if why:
        raise PolicyRefused('policy %s invalid: %s' % (policy.get('policy_id'), '; '.join(why)))
    eff = {k: _get(policy['limits'], k)['value'] for k in DIRECTION}
    bad, applied = [], {}
    for k, v in (request or {}).items():
        if k not in DIRECTION:
            bad.append('%s: not a layer-B limit' % k)
            continue
        cur, d = eff[k], DIRECTION[k]
        if not _value_ok(k, v):
            ok = False
        elif d == 'eq':
            ok = v == cur
        elif d == 'min':
            ok = v >= cur
        else:
            ok = v <= cur
        if not ok:
            bad.append('%s: %r would weaken or invalidate the adopted %r (%s)' % (k, v, cur, d))
        elif v != cur:
            applied[k] = {'from': cur, 'to': v}
            eff[k] = v
    if bad:
        raise PolicyRefused('PLANNER_MAY_NOT_WEAKEN: ' + '; '.join(bad))
    coh = _coherence(eff)
    if coh:
        raise PolicyRefused('PLANNER_MAY_NOT_WEAKEN: incoherent result: ' + '; '.join(coh))
    return {'policy_id': policy['policy_id'], 'limits': eff, 'tightened': applied}


def compare(policy, reference):
    """Per-limit comparison with a reference profile: SAME / STRICTER / WEAKER / DIFFERENT / MISSING."""
    out = {}
    for k, d in DIRECTION.items():
        a, b = _get(policy.get('limits') or {}, k), _get(reference['limits'], k)
        if a is None or b is None:
            out[k] = 'MISSING'
            continue
        a, b = a.get('value'), b['value']
        if a == b and type(a) is type(b):
            out[k] = 'SAME'
        elif d == 'eq' or not (_num(a) and _num(b)):
            out[k] = 'DIFFERENT'
        elif (d == 'min') == (a > b):
            out[k] = 'STRICTER'
        else:
            out[k] = 'WEAKER'
    return out


def policy_sha256(policy):
    """The profile's identity for adoption: everything except the adoption block and the stamp (no circularity, D-m1)."""
    return common.sha256_obj({k: v for k, v in policy.items() if k not in ('content_sha256', 'adoption')})


def _rehash(store, rel, want):
    if not (isinstance(want, str) and HEX64.match(want)):
        return 'record %r: a full 64-hex sha256 is required (got %r)' % (rel, want)
    path = os.path.join(store, rel or '')
    if not rel or not os.path.isfile(path):
        return 'record %s missing' % path
    h = common.sha256_file(path)
    return None if h == want else 'record %s sha %s != %s' % (rel, h, want)


def _operator_store():
    if __package__ in (None, ''):
        from v2 import store as s   # noqa: E402
    else:
        from . import store as s
    return s


def live_admissible(policy, environment, store):
    """Reasons a profile may NOT be used live in `environment` (empty = admissible).

    The store is either the legacy V2 root (legacy callers, unchanged) or a valid operator-owned store (store.py, P4). In an
    operator store a RECORD adoption must also name the human GO and the candidate it adopted, and both re-verify
    (store.adoption_problems); historical BY_REFERENCE approvals are never accepted there."""
    why = list(validate(policy))
    if not store or not os.path.isdir(store):
        return why + ['a V2 store is required to verify the adoption and validation records']
    operator = False
    if os.path.realpath(store) != os.path.realpath(V2_ROOT):
        sp = _operator_store().problems(store)
        if sp:
            why.append('store %s is not the V2 root %s, and not a valid operator store: %s' % (store, V2_ROOT, '; '.join(sp)))
        else:
            operator = True
    if policy.get('status') != 'ADOPTED':
        why.append('policy %s is %s: only an ADOPTED policy may be used live' % (policy.get('policy_id'), policy.get('status')))
    fp, want = fingerprint(environment), policy.get('environment') or {}
    for k in ('cluster_uid', 'kubernetes_version', 'node_count'):
        if want.get(k) is None or want.get(k) != fp.get(k):
            why.append('environment binding %s: policy %r != discovered %r' % (k, want.get(k), fp.get(k)))
    a = policy.get('adoption') or {}
    if a.get('kind') == 'BY_REFERENCE' and operator:
        why.append('historical BY_REFERENCE (r3) approvals are never adoption in an operator store: adopt a candidate for '
                   'this environment with a human GO')
    elif a.get('kind') == 'BY_REFERENCE':
        if any(want.get(k) != R3_ENV[k] for k in ('cluster_uid', 'kubernetes_version', 'node_count')):
            why.append('BY_REFERENCE adoption is valid only for the r3 environment %s' % R3_ENV['cluster_uid'])
        if (a.get('record'), a.get('sha256'), a.get('go'), a.get('go_sha256')) != (R3['record'], R3['sha256'], R3['go'],
                                                                                 R3['go_sha256']):
            why.append('BY_REFERENCE adoption must name exactly V2-SC-1 r3 and its GO (full sha256)')
        for rel, h in ((R3['record'], R3['sha256']), (R3['go'], R3['go_sha256'])):
            w = _rehash(store, rel, h)
            if w:
                why.append(w)
        off = sorted(k for k, c in compare(policy, current_environment_policy()).items() if c not in ('SAME', 'STRICTER'))
        if off:
            why.append('BY_REFERENCE profile departs from r3 class (S) (only SAME/STRICTER allowed): %s' % off)
    elif a.get('kind') == 'RECORD':
        w = _rehash(store, a.get('record'), a.get('sha256'))
        if not w and not str(a.get('record')).startswith('approved/'):
            w = 'adoption record %s is not under approved/' % a.get('record')
        if not w and os.stat(os.path.join(store, a['record'])).st_mode & 0o222:
            w = 'adoption record %s is writable (must be 0444)' % a.get('record')
        if w:
            why.append(w)
        else:
            rec = common.read_json(os.path.join(store, a['record']))
            rv = rec.get('review') or {}
            rw = _rehash(store, rv.get('path'), rv.get('sha256'))
            if rw or not common.read_text(os.path.join(store, rv['path'])).startswith('VERDICT: NO BLOCKER'):
                why.append('adoption record names no NO BLOCKER review (%s)' % (rw or 'verdict'))
            if rec.get('decision') != 'ADOPT_SAFETY_POLICY' or rec.get('policy_sha256') != policy_sha256(policy):
                why.append('adoption record does not adopt this profile (decision / policy_sha256 mismatch)')
            if operator:
                why += _operator_store().adoption_problems(store, policy, rec)
    else:
        why.append('adoption kind %r (BY_REFERENCE for the r3 profile only, otherwise RECORD)' % a.get('kind'))
    v = policy.get('validation') or {}
    if v.get('verdict') != 'PASS':
        why.append('policy validation %r (needs PASS with evidence)' % v.get('verdict'))
    ev = v.get('evidence') or []
    if not ev:
        why.append('validation names no evidence')
    for e in ev:
        if a.get('kind') == 'BY_REFERENCE' and 'sha256' not in e and e.get('path') in R3_EVIDENCE:
            if not os.path.isfile(os.path.join(store, e['path'])):
                why.append('validation evidence %s missing' % e['path'])
            continue
        w = _rehash(store, e.get('path'), e.get('sha256'))
        if w:
            why.append('validation evidence: ' + w)
    return why


def adopted_ceilings(policy):
    return {m: _get(policy['limits'], 'guard.ceilings.' + m)['value']
            for m in ('ingress', 'internal', 'retry', 'cumulative', 'trace', 'queue')}


def contract_safety(policy, environment, store, request=None):
    """The contract_builder `safety` input for an ADMISSIBLE policy (layer B, optionally tightened by a layer-C request).
    Refuses unless live_admissible() is empty; contract_builder re-checks the policy_record itself."""
    why = live_admissible(policy, environment, store)
    if why:
        raise PolicyRefused('policy %s not admissible: %s' % (policy.get('policy_id'), '; '.join(why)))
    eff = effective_limits(policy, request)
    L = eff['limits']
    src = 'safety policy %s (ADOPTED)' % policy['policy_id']
    ceil = {m: {'value': L['guard.ceilings.' + m], 'provenance': 'DECLARED', 'source': src} for m in adopted_ceilings(policy)}
    return {'ceilings': ceil, 'policy_record': policy, 'environment': environment, 'store': store,
            'invariants': sorted(INVARIANTS), 'tightened': eff['tightened'],
            'abort_policy': 'guard v4 RUNNING breach on 2 consecutive 15 s ticks -> abort + cleanup'}


# The host-gate disk floor a CANDIDATE profile proposes for a newly discovered host. It applies to candidates derived from
# now on; an adopted profile keeps the value it was adopted with, and a candidate becomes usable only through adoption.
HOST_GATE_DISK_FREE_MIN_GIB = 6


def candidate_policy(environment, host, declared=None):
    """A CANDIDATE layer-B profile for a newly discovered world, derived from measured facts.

    host is {'mem_total_gib', 'disk_total_gib'} (MEASURED); declared is {limit: {'value', 'source'}} (DECLARED). The derivation
    rules are conservative ESTIMATES. The result never becomes live usable here: it is a CANDIDATE with no adoption and
    PENDING validation."""
    declared = declared or {}
    fp = fingerprint(environment)
    limits = _r3_limits()
    for k in DIRECTION:   # inherited from another environment: a reference, not an adoption here
        e = _get(limits, k)
        e['provenance'], e['source'] = 'V1_REFERENCE', 'inherited from ENV-KIND-ARENA-DAY9-S1: ' + e['source']
    _set(limits, 'guard.pin_sha256', lim(GUARD_PIN, 'DECLARED', 'shipped guard v5 (day8eng/c4-commander/guard_v5_def010.py, '
                                         'guardbridge.GuardV5SHA256; IC1-GUARD-ADJUDICATION.md section 6), replacing the r3 '
                                         'guard v4 pin bdaf7c99'))
    nodes, mem, disk = fp.get('node_count'), host.get('mem_total_gib'), host.get('disk_total_gib')
    if _num(mem) and mem > 0:
        _set(limits, 'host_gate.mem_available_min_gib',
             lim(max(8, round(0.8 * mem)), 'ESTIMATE', '80 %% of measured MemTotal %.1f GiB (r3 adopted 50 of 62 = 0.81)' % mem))
    if _num(disk) and disk > 0:
        _set(limits, 'host_gate.disk_free_min_gib',
             lim(HOST_GATE_DISK_FREE_MIN_GIB, 'DECLARED', 'public Factory default %d GiB (owner decision 2026-11-29; before: '
                 'min(50, 25 %% of the measured disk)); measured disk %.0f GiB. The guard\'s own disk floor '
                 '(guard.floors.disk_free_min_gib) is separate, unchanged and still enforced' % (HOST_GATE_DISK_FREE_MIN_GIB, disk)))
    if isinstance(nodes, int) and not isinstance(nodes, bool) and nodes >= 1:
        _set(limits, 'host_gate.nodes_ready', lim(nodes, 'MEASURED', 'discovered node_count (all nodes Ready required)'))
    for k, v in declared.items():
        if k not in DIRECTION:
            raise PolicyRefused('declared %s is not a layer-B limit' % k)
        _set(limits, k, lim(v['value'], 'DECLARED', v.get('source') or 'operator declaration'))
    return {'schema': SCHEMA, 'policy_id': 'ENV-%s-CANDIDATE' % (fp.get('context') or 'unknown').upper(), 'status': 'CANDIDATE',
            'environment': fp, 'environment_source': 'discovery record %s' % str((environment or {}).get('content_sha256'))[:16],
            'default_class': 'S (anything not a layer-C planning value)', 'invariants': sorted(INVARIANTS), 'limits': limits,
            'adoption': None,
            'validation': {'verdict': 'PENDING', 'evidence': [],
                           'needs': ['independent review', 'operator adoption record (decision ADOPT_SAFETY_POLICY naming '
                                     'policy_sha256)', 'a healthy-only envelope run under the profile with 0 guard breaches',
                                     'a release whose compiled guard ceilings equal the profile']}}


def main(argv=None):
    import argparse
    import json
    ap = argparse.ArgumentParser(prog='odys-factory-safety-policy')
    sub = ap.add_subparsers(dest='cmd', required=True)
    sub.add_parser('current', help='print the current environment profile (= V2-SC-1 r3 class S)')
    c = sub.add_parser('check', help='live admissibility of a profile against a discovery environment record')
    c.add_argument('policy')
    c.add_argument('environment')
    c.add_argument('--store', default=os.path.expanduser('~/day9-ops/factory-v2'))
    k = sub.add_parser('candidate', help='derive a CANDIDATE profile for a discovered world')
    k.add_argument('environment')
    k.add_argument('--mem-total-gib', type=float, required=True)
    k.add_argument('--disk-total-gib', type=float)
    a = ap.parse_args(argv)
    if a.cmd == 'current':
        print(json.dumps(common.stamp(current_environment_policy()), indent=1, sort_keys=True))
        return 0
    if a.cmd == 'check':
        why = live_admissible(common.read_json(a.policy), common.read_json(a.environment), a.store)
        print(json.dumps({'admissible': not why, 'reasons': why}, indent=1))
        return 0 if not why else 3
    p = candidate_policy(common.read_json(a.environment), {'mem_total_gib': a.mem_total_gib, 'disk_total_gib': a.disk_total_gib})
    print(json.dumps(common.stamp(p), indent=1, sort_keys=True))
    return 0


if __name__ == '__main__':
    sys.exit(main())
