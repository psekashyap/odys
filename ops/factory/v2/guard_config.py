"""Guard configuration binding (P3B; odys.factory.v2.guard-config-binding.v1). Read-only, offline, stdlib only.

Enforcement at runtime:
- The process that enforces thresholds while an experiment runs is the Python guard
  day8eng/c4-commander/guard_v5_def010.py (pin guardbridge.GuardV5SHA256). runner.py starts it as
  `python -I <guard> <RUNNER.json>`, so its configuration IS the stage's RUNNER.json.
- It reads exactly GUARD_THRESHOLD_KEYS from RUNNER.json["thresholds"], plus interval_s and consecutive (15 s x 2 when live).
- Nothing in Go enforces at runtime. guardbridge only re-checks a FINISHED guard's GUARD_STARTED thresholds
  (checkThresholds: ceilings == Ceilings, floors >= MinFloors, operational > 0). In the V1 controller, d9live writes RUNNER.json
  thresholds from the compiled guardbridge.Ceilings. The V2 F06 smoke copies them unchanged from a historical template and
  never checks them.

derive() computes the thresholds a guard for one experiment stage must run with, only from:
  - an approved release (release_proof.verify: the candidate, a separate human GO and the installed executables; artifact
    VERIFIED), whose compiled guard identities came from the source at the release revision;
  - an ADOPTED safety policy bound to the discovered environment (safety_policy.live_admissible), with its limits from
    effective_limits().
The rules:
  - ceilings = the compiled Ceilings exactly (guardbridge rule), and they may not exceed the policy;
  - floors = max(compiled MinFloors, policy guard.floors.*);
  - wall_clock_s = policy wallclock.<stage>_max_s; startup_timeout_s / teardown_timeout_s = policy guard.*;
  - abort_wait_s / cleanup_wait_s have no layer-B limit. They are taken from the stage template, must be > 0 (guardbridge)
    and may not exceed the policy guard.teardown_timeout_s, the adopted bound on teardown, of which both waits are a part;
  - interval_s / consecutive = the compiled LiveIntervalS / LiveConsecutive.

Results:
- A template whose thresholds differ from the derived ones is reported (template_conflicts); its values are never used for
  a policy-bounded key.
- check_runner_config() checks a concrete RUNNER.json against a binding: the exact key set, equal values, interval and
  consecutive, namespace, step, and the guard file bytes against the pin.
- Every result carries execution_status NOT_EXECUTION_VERIFIED. Nothing here binds the configuration or the guard bytes to
  the process that is actually exec'd (P3C).
"""
import hashlib
import math

from . import common, release_proof, safety_policy

SCHEMA = common.schema('guard-config-binding')
CEILING_KEYS = release_proof.CEILING_KEYS
FLOOR_POLICY = {'disk_floor_gib': 'guard.floors.disk_free_min_gib', 'mem_available_floor_gib': 'guard.floors.mem_available_min_gib'}
OPERATIONAL_KEYS = ('wall_clock_s', 'startup_timeout_s', 'teardown_timeout_s', 'abort_wait_s', 'cleanup_wait_s')
GUARD_THRESHOLD_KEYS = tuple(sorted(CEILING_KEYS + tuple(FLOOR_POLICY) + OPERATIONAL_KEYS))   # exactly what guard_v5 (= v4) reads
STAGE_WALLCLOCK = {'gate_a': 'wallclock.gate_a_max_s', 'episode': 'wallclock.episode_max_s'}
TEMPLATE_ONLY = ('abort_wait_s', 'cleanup_wait_s')
NOT_EXECUTION_VERIFIED = 'NOT_EXECUTION_VERIFIED'


def _num(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)


def derive(release, policy, environment, policy_store, stage, namespace, experiment_id, step, template_thresholds=None):
    """`release` = {candidate_path, approved_root, approval_rel, bin_dir}. Returns the stamped binding record."""
    reasons, conflicts, missing = [], [], []   # missing: absent evidence (NOT_VERIFIED); any other reason is a FAILED check
    try:
        assurance = release.get('assurance', release_proof.ASSURANCE_INDEPENDENT)
        rv = release_proof.verify(release.get('candidate_path'), release.get('approved_root'), release.get('approval_rel'),
                                  release.get('bin_dir'), environment=environment, assurance=assurance)
    except Exception as e:   # noqa: BLE001 - a verifier error never verifies
        rv = {'verdict': 'FAILED', 'checks': [], 'candidate_sha256': None, 'error': str(e)}
    if stage == 'gate_a' and release.get('assurance', release_proof.ASSURANCE_INDEPENDENT) != release_proof.ASSURANCE_INDEPENDENT:
        reasons.append('Gate-A is QUALIFY research: it needs the INDEPENDENT_REBUILD release, never %s' % release.get('assurance'))
    cand = None
    if rv['verdict'] == 'NOT_VERIFIED':
        missing.append('release')
    if rv['verdict'] != 'VERIFIED':
        reasons.append('release artifact %s: %s' % (rv['verdict'], '; '.join(
            '%s %s' % (c['id'], c['detail']) for c in rv.get('checks', []) if c['status'] != 'VERIFIED') or rv.get('error')))
    else:
        cand = common.read_json(release['candidate_path'])
    try:
        pwhy = safety_policy.live_admissible(policy, environment, policy_store) if policy is not None else ['no safety policy supplied']
    except Exception as e:   # noqa: BLE001
        pwhy = ['policy verifier raised %s: %s' % (type(e).__name__, e)]
    if policy is None:
        missing.append('policy')
    if pwhy:
        reasons.append('safety policy not verified for this environment: %s' % '; '.join(pwhy))
    if stage not in STAGE_WALLCLOCK:
        reasons.append('stage %r is not one of %s' % (stage, sorted(STAGE_WALLCLOCK)))
    for k, v in (('namespace', namespace), ('experiment_id', experiment_id), ('step', step)):
        if not (isinstance(v, str) and v.strip()):
            reasons.append('%s is required' % k)

    thresholds, provenance, rules = None, {}, None
    if cand is not None and not pwhy:
        compat = release_proof.policy_compatibility(cand, policy)
        if compat:
            reasons += compat
        g = cand['guard']
        rules = g.get('compiled_rules') or {}
        L = safety_policy.effective_limits(policy)['limits']
        th = {}
        for k in CEILING_KEYS:
            th[k], provenance[k] = g['compiled_ceilings'][k], 'compiled guardbridge.Ceilings (release %s)' % cand['release_id']
        for k, pk in FLOOR_POLICY.items():
            mf = (rules.get('min_floors') or {}).get(k)
            if not _num(mf):
                reasons.append('compiled MinFloors.%s missing from the release candidate' % k)
                continue
            th[k], provenance[k] = max(mf, L[pk]), 'max(compiled MinFloors %s, policy %s %s)' % (mf, pk, L[pk])
        if stage in STAGE_WALLCLOCK:
            th['wall_clock_s'], provenance['wall_clock_s'] = L[STAGE_WALLCLOCK[stage]], 'policy ' + STAGE_WALLCLOCK[stage]
        for k in ('startup_timeout_s', 'teardown_timeout_s'):
            th[k], provenance[k] = L['guard.' + k], 'policy guard.' + k
        tt = template_thresholds if isinstance(template_thresholds, dict) else {}
        for k in TEMPLATE_ONLY:
            v = tt.get(k)
            if v is None:
                missing.append(k)
                reasons.append('%s: no template value (it has no layer-B limit; the stage template must supply it)' % k)
            elif not _num(v) or v <= 0:
                reasons.append('%s: template value %r is not > 0' % (k, v))
            elif v > L['guard.teardown_timeout_s']:
                reasons.append('%s %s exceeds the policy guard.teardown_timeout_s %s' % (k, v, L['guard.teardown_timeout_s']))
            else:
                th[k], provenance[k] = v, 'template (no layer-B limit; > 0 and <= policy guard.teardown_timeout_s)'
        if set(th) == set(GUARD_THRESHOLD_KEYS):
            thresholds = th
        if template_thresholds is not None:
            conflicts = template_conflicts(template_thresholds, th)
        if rules.get('live_interval_s') is None or rules.get('live_consecutive') is None:
            reasons.append('compiled live tick policy missing from the release candidate')

    if not reasons and thresholds is not None:
        verdict = 'VERIFIED'
    elif missing and len(missing) == len(reasons):
        verdict = 'NOT_VERIFIED'   # only absent evidence
    else:
        verdict = 'FAILED'
    rec = {'schema': SCHEMA, 'verdict': verdict, 'reasons': reasons,
           'execution_status': NOT_EXECUTION_VERIFIED,
           'enforced_by': {'process': 'guard_v5 (Python), started by runner.py with this stage RUNNER.json',
                           'guard_source': release_proof.GUARD_PY,
                           'guard_pin_sha256': (cand or {}).get('guard', {}).get('pin_sha256')},
           'binding': {'experiment_id': experiment_id, 'step': step, 'namespace': namespace, 'stage': stage,
                       'environment_sha256': (environment or {}).get('content_sha256'),
                       'fingerprint': safety_policy.fingerprint(environment)},
           'release': {'release_id': (cand or {}).get('release_id'), 'candidate_sha256': rv.get('candidate_sha256'),
                       'artifact_verdict': rv['verdict'], 'revision': ((cand or {}).get('source') or {}).get('revision'),
                       'assurance': rv.get('assurance') or {'required': release.get('assurance', release_proof.ASSURANCE_INDEPENDENT),
                                                            'achieved': None, 'reduced': False}},
           'policy': {'policy_id': (policy or {}).get('policy_id') if isinstance(policy, dict) else None,
                      'policy_sha256': safety_policy.policy_sha256(policy) if isinstance(policy, dict) else None,
                      'status': 'VERIFIED' if not pwhy else 'NOT_VERIFIED'},
           'thresholds': thresholds if verdict == 'VERIFIED' else None,
           'provenance': provenance if verdict == 'VERIFIED' else {},
           'interval_s': (rules or {}).get('live_interval_s') if verdict == 'VERIFIED' else None,
           'consecutive': (rules or {}).get('live_consecutive') if verdict == 'VERIFIED' else None,
           'thresholds_sha256': common.sha256_obj(thresholds) if verdict == 'VERIFIED' else None,
           'template_conflicts': conflicts,
           'claims': {'source_constants': 'VERIFIED' if cand else 'NOT_VERIFIED', 'compiled_binary_identity': rv['verdict'],
                      'effective_configuration': 'DERIVED' if verdict == 'VERIFIED' else 'NOT_VERIFIED',
                      'actual_execution': NOT_EXECUTION_VERIFIED}}
    return common.stamp(rec)


def template_conflicts(template, derived):
    """Keys where a stage template's thresholds disagree with the derived ones (missing, extra, or different)."""
    out = []
    t = template if isinstance(template, dict) else {}
    for k in sorted(set(t) | set(GUARD_THRESHOLD_KEYS)):
        if k not in GUARD_THRESHOLD_KEYS:
            out.append({'key': k, 'kind': 'UNKNOWN_KEY', 'template': t[k]})
        elif k not in t:
            out.append({'key': k, 'kind': 'MISSING', 'derived': derived.get(k)})
        elif k in derived and (not _num(t[k]) or t[k] != derived[k]):
            weaker = _num(t[k]) and ((k in CEILING_KEYS or k in OPERATIONAL_KEYS) and t[k] > derived[k] or
                                     k in FLOOR_POLICY and t[k] < derived[k])
            out.append({'key': k, 'kind': 'WEAKER' if weaker or not _num(t[k]) else 'DIFFERENT', 'template': t[k], 'derived': derived[k]})
    return out


def check_runner_config(runner_config, binding, guard_bytes=None):
    """Does a concrete RUNNER.json carry exactly the binding's guard configuration? Never an execution proof."""
    why = []
    if not isinstance(binding, dict) or binding.get('schema') != SCHEMA or not common.verify_stamp(binding):
        why.append('not a stamped %s record' % SCHEMA)
        binding = {}
    elif binding.get('verdict') != 'VERIFIED' or not isinstance(binding.get('thresholds'), dict):
        why.append('the binding is %s: no derived configuration to compare against' % binding.get('verdict'))
    cfg = runner_config if isinstance(runner_config, dict) else {}
    th = cfg.get('thresholds') if isinstance(cfg.get('thresholds'), dict) else None
    want = binding.get('thresholds') or {}
    if th is None:
        why.append('RUNNER.json has no thresholds')
    elif want:
        extra, missing = sorted(set(th) - set(GUARD_THRESHOLD_KEYS)), sorted(set(GUARD_THRESHOLD_KEYS) - set(th))
        if extra:
            why.append('unknown threshold keys %s' % extra)
        if missing:
            why.append('missing threshold keys %s' % missing)
        for k in sorted(set(th) & set(want)):
            if not _num(th[k]) or th[k] != want[k]:
                why.append('threshold %s=%r, derived %r' % (k, th[k], want[k]))
    if want:
        for k in ('interval_s', 'consecutive'):
            if cfg.get(k) != binding.get(k):
                why.append('%s=%r, compiled live policy %r' % (k, cfg.get(k), binding.get(k)))
        b = binding.get('binding') or {}
        for k in ('namespace', 'step'):
            if cfg.get(k) != b.get(k):
                why.append('%s %r is not the bound %r' % (k, cfg.get(k), b.get(k)))
        pin = (binding.get('enforced_by') or {}).get('guard_pin_sha256')
        if guard_bytes is None:
            why.append('guard file bytes not supplied: guard pin not checked')
        elif hashlib.sha256(guard_bytes).hexdigest() != pin:
            why.append('guard file does not hash to the pinned guard %s' % str(pin)[:12])
    return {'status': 'CONFIG_MATCHES_BINDING' if not why else 'FAILED', 'problems': why,
            'binding_sha256': (binding or {}).get('content_sha256'), 'execution_status': NOT_EXECUTION_VERIFIED}
