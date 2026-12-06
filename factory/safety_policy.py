"""The Factory safety policy (odys.factory.v2.safety-policy.v1): one editable file, loaded by default.

Three layers are kept apart:
  A  INVARIANTS: environment-independent and always enforced. They form a closed list. A policy cannot drop one; it only
     supplies the numbers that parameterize it (layer B). Two invariants take their number from elsewhere: the
     running-container floor comes from the world plan (derived per world), and the grant wall-clock bound from the grant.
  B  LIMITS: the numbers of the host gate, the guard ceilings, floors and timeouts, and the wall-clock bounds. They live in
     factory/policy/safety-policy.json (DEFAULT_PATH), which the operator edits to fit the machine;
     ODYS_SAFETY_POLICY names another file. Nothing adopts or approves it: the file in force is the policy.
  C  PLANNING/SCIENCE: derived per experiment (contract_builder / derive). A planner request is merged with
     `effective_limits()`, which is TIGHTEN-ONLY. Any weakening is refused with PLANNER_MAY_NOT_WEAKEN, and the merged result
     is validated again.

`problems(policy)` is the structural check every user of a policy applies (empty = usable). The guard ceilings are
compiled into the executables (guardbridge.go): build_manifest.policy_compatibility refuses a policy whose ceiling is below
a compiled one, because the executor could not enforce it. The guard floors, the host gate and the wall-clock limits can be
tightened in this file.
"""
import json
import math
import os
import sys

if __package__ in (None, ''):
    sys.path.insert(0, os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
    from factory import common  # noqa: E402
else:
    from . import common

SCHEMA = common.schema('safety-policy')
PROVENANCE = ('MEASURED', 'DECLARED', 'ESTIMATE', 'V1_REFERENCE')
DEFAULT_PATH = os.path.join(os.path.dirname(os.path.abspath(__file__)), 'policy', 'safety-policy.json')
ENV_PATH = 'ODYS_SAFETY_POLICY'

INVARIANTS = {
    'host_gate_at_every_case_start': ('host_gate.mem_available_min_gib', 'host_gate.balloon_kb_max', 'host_gate.nodes_ready',
                                      'host_gate.disk_free_min_gib', 'host_gate.max_hold_s', 'host_gate.poll_s',
                                      'host_gate.auto_recover', 'host_gate.settle_s', 'host_gate.settle_min_samples'),
    'no_git_lock_in_protected_repos': (),
    'guard_active': (),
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
    'guard.ceilings.ingress': 'max', 'guard.ceilings.internal': 'max', 'guard.ceilings.retry': 'max',
    'guard.ceilings.cumulative': 'max', 'guard.ceilings.trace': 'max', 'guard.ceilings.queue': 'max',
    'guard.floors.mem_available_min_gib': 'min', 'guard.floors.disk_free_min_gib': 'min',
    'guard.startup_timeout_s': 'max', 'guard.teardown_timeout_s': 'max',
    'wallclock.gate_a_max_s': 'max', 'wallclock.episode_max_s': 'max', 'wallclock.gate_a_gap_min_s': 'min',
    'wallclock.gate_a_gap_max_s': 'max',
}
# Settings with named choices, strictest first; a policy without one gets its strictest choice.
#   host_gate.balloon_unreported: what admission does on a host whose memory balloon device is present but which does not
#   report the balloon's current size (/proc/vmstat nr_balloon_pages): refuse (default) or admit on the normal budget.
CHOICES = {'host_gate.balloon_unreported': ('refuse', 'admit')}
BOOL_KEYS = {'host_gate.auto_recover'}
INT_KEYS = {'host_gate.nodes_ready', 'host_gate.settle_min_samples'}
CEILINGS = ('ingress', 'internal', 'retry', 'cumulative', 'trace', 'queue')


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


def _num(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)


def _value_ok(k, v):
    if k in BOOL_KEYS:
        return isinstance(v, bool)
    if k in INT_KEYS:
        return isinstance(v, int) and not isinstance(v, bool) and v >= 1
    return _num(v) and v >= 0


def path(env=None):
    """The policy file in force: $ODYS_SAFETY_POLICY, else DEFAULT_PATH."""
    env = os.environ if env is None else env
    return os.path.abspath(os.path.expanduser(env.get(ENV_PATH) or DEFAULT_PATH))


def load(policy_path=None):
    """The policy record of `policy_path` (default: path()). Raises PolicyRefused when it is not a usable policy."""
    p = policy_path or path()
    try:
        with open(p) as f:
            doc = json.load(f)
    except (OSError, ValueError) as e:
        raise PolicyRefused('safety policy %s is not readable JSON: %s' % (p, e))
    why = problems(doc)
    if why:
        raise PolicyRefused('safety policy %s: %s' % (p, '; '.join(why)))
    return doc


def fingerprint(environment):
    """The discovered cluster identity, for records (a policy is not bound to it)."""
    c = (environment or {}).get('cluster') or {}
    return {'cluster_uid': c.get('uid'), 'kubernetes_version': c.get('kubernetes_version'), 'node_count': c.get('node_count'),
            'context': c.get('context')}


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


def problems(p):
    """Structural problems of a policy record (empty = usable)."""
    why = []
    if not isinstance(p, dict) or p.get('schema') != SCHEMA:
        return ['not a %s record' % SCHEMA]
    if not isinstance(p.get('policy_id'), str) or not p['policy_id'].strip():
        why.append('policy_id missing')
    missing = sorted(set(INVARIANTS) - set(p.get('invariants') or ()))
    if missing:
        why.append('invariants missing (layer A is a closed list; a policy cannot drop one): %s' % missing)
    extra = sorted(set(p.get('invariants') or ()) - set(INVARIANTS))
    if extra:
        why.append('unknown invariants %s' % extra)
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
    for k, opts in CHOICES.items():
        e = _get(L, k)
        if e is None:
            continue
        if not isinstance(e, dict) or e.get('provenance') not in PROVENANCE or not e.get('source'):
            why.append('%s: provenance/source missing' % k)
        elif e.get('value') not in opts:
            why.append('%s: %r is not one of %s' % (k, e.get('value'), '|'.join(opts)))
    why += _coherence({k: (_get(L, k) or {}).get('value') for k in DIRECTION})
    return why


def _choice(L, k):
    e = _get(L, k)
    return e.get('value', CHOICES[k][0]) if isinstance(e, dict) else CHOICES[k][0]


def effective_limits(policy, request=None):
    """Layer-C merge, TIGHTEN-ONLY. Raises PolicyRefused on any weakening, invalid value or incoherent result."""
    why = problems(policy)
    if why:
        raise PolicyRefused('policy %s invalid: %s' % ((policy or {}).get('policy_id'), '; '.join(why)))
    eff = {k: _get(policy['limits'], k)['value'] for k in DIRECTION}
    eff.update({k: _choice(policy['limits'], k) for k in CHOICES})
    bad, applied = [], {}
    for k, v in (request or {}).items():
        if k in CHOICES:
            opts = CHOICES[k]
            if v not in opts or opts.index(v) > opts.index(eff[k]):
                bad.append('%s: %r would weaken or invalidate the policy %r' % (k, v, eff[k]))
            elif v != eff[k]:
                applied[k] = {'from': eff[k], 'to': v}
                eff[k] = v
            continue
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
            bad.append('%s: %r would weaken or invalidate the policy %r (%s)' % (k, v, cur, d))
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
    """Per-limit comparison with a reference policy: SAME / STRICTER / WEAKER / DIFFERENT / MISSING."""
    out = {}
    for k, d in DIRECTION.items():
        a, b = (_get((policy or {}).get('limits') or {}, k) or {}).get('value'), \
               (_get((reference or {}).get('limits') or {}, k) or {}).get('value')
        if a is None or b is None:
            out[k] = 'MISSING'
        elif a == b:
            out[k] = 'SAME'
        elif d == 'eq' or not (_num(a) and _num(b)):
            out[k] = 'DIFFERENT'
        else:
            out[k] = 'STRICTER' if (a < b if d == 'max' else a > b) else 'WEAKER'
    for k, opts in CHOICES.items():
        a, b = _choice((policy or {}).get('limits') or {}, k), _choice((reference or {}).get('limits') or {}, k)
        out[k] = 'SAME' if a == b else 'DIFFERENT' if a not in opts or b not in opts else \
            'STRICTER' if opts.index(a) < opts.index(b) else 'WEAKER'
    return out


def policy_sha256(policy):
    """Content hash of a policy record (evidence: which limits a run used)."""
    return common.sha256_obj({k: v for k, v in policy.items() if k != 'content_sha256'})


def ceilings(policy):
    return {m: _get(policy['limits'], 'guard.ceilings.' + m)['value'] for m in CEILINGS}


def contract_safety(policy, environment, store=None, request=None):
    """The contract_builder `safety` input (layer B, optionally tightened by a layer-C request)."""
    why = problems(policy)
    if why:
        raise PolicyRefused('policy %s not usable: %s' % ((policy or {}).get('policy_id'), '; '.join(why)))
    eff = effective_limits(policy, request)
    L = eff['limits']
    src = 'safety policy %s' % policy['policy_id']
    ceil = {m: {'value': L['guard.ceilings.' + m], 'provenance': 'DECLARED', 'source': src} for m in CEILINGS}
    return {'ceilings': ceil, 'policy_record': policy, 'environment': environment, 'store': store,
            'invariants': sorted(INVARIANTS), 'tightened': eff['tightened'],
            'abort_policy': 'guard v5 RUNNING breach on 2 consecutive 15 s ticks -> abort + cleanup'}


def main(argv=None):
    import argparse
    ap = argparse.ArgumentParser(prog='safety_policy', description='show or check the safety policy in force')
    ap.add_argument('cmd', choices=('show', 'check'))
    ap.add_argument('--policy', help='a policy file (default: $ODYS_SAFETY_POLICY, else %s)' % DEFAULT_PATH)
    a = ap.parse_args(argv)
    p = a.policy or path()
    try:
        doc = load(p)
    except PolicyRefused as e:
        print('REFUSED: %s' % e, file=sys.stderr)
        return 3
    if a.cmd == 'show':
        print(json.dumps({'path': p, 'policy_id': doc['policy_id'], 'limits': effective_limits(doc)['limits']}, indent=1,
                         sort_keys=True))
    else:
        print('safety policy %s (%s): usable' % (doc['policy_id'], p))
    return 0


if __name__ == '__main__':
    sys.exit(main())
