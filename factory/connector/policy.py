"""The one remediation policy (odys.remediation-policy.v1): a committed, user-editable, tiered JSON file.

factory/policy/remediation-policy.json is read on every use (ODYS_REMEDIATION_POLICY names another file). It holds
  mode           auto | observe: the one mode switch, auto by default (ODYS_REMEDIATION_MODE, which `odys run --mode` sets for
                 one run, overrides it). auto: LOW actions execute and HIGH actions wait for an approval bound to their decision
                 hash (approvals.py); observe decides and records and never executes;
  global         max_actions_per_episode (the one-action cap), min_effect_observed_s, decision_ttl_s, clock_skew_s,
                 executor_timeout_s, cooldown_s (any target), dedup_window_s, token_bucket, blast_radius {window_s,
                 max_services, max_pods};
  actions        per action: tier LOW | HIGH, ttl_s, cooldown_s (per target), optional dedup_window_s, token_bucket,
                 blast_radius {max_pods}, required_evidence, and bounds where the action takes parameters.
HIGH actions are auto-approved only by the explicit campaign flag `odys run --approve-high auto` (approve_high_source): the
policy file has no approve_high field (a policy that carries one is refused) and no environment variable turns it on.
Floors (enforced on load, an edit cannot weaken them): rollback, terminate_db_connections and load_shed are HIGH; every limit
is bounded by the ported safety values (GLOBAL_LIMITS, ACTION_LIMITS): the policy may tighten a limit, never loosen it. A cap,
a token budget, a TTL, a timeout, a blast radius or a scale/load-shed bound may only be lowered (max_actions_per_episode stays
exactly 1, the one-action cap); a cooldown, a dedup window, a refill interval, the effect-observed wait and the blast-radius
window may only be raised. Only an ODYS world namespace (arena-*) that carries the ODYS ownership labels is ever acted on.

It also generates the executor's least-privilege RBAC for one world (world_permissions / rbac_manifest / can_i): only the verbs
the policy's actions need in that world's namespace, and for terminate_db_connections exactly the world's PostgreSQL pod.
"""
import copy
import json
import os
import re

from .. import local_env, resources
from . import schemas

SCHEMA = 'odys.remediation-policy.v1'
REPO = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
DEFAULT_PATH = os.path.join(REPO, 'factory', 'policy', 'remediation-policy.json')
POLICY_ENV = 'ODYS_REMEDIATION_POLICY'
TIERS = ('LOW', 'HIGH')
APPROVAL_FLOOR = ('rollback', 'terminate_db_connections', 'load_shed')   # destructive: never automatic without an approval
# The one HIGH approval (request) TTL of every HIGH action (owner decision, round 2): the fixed episode timing gives an approval
# 300 s (fault backstop 600 s = detection 120 + approval 300 + evaluation 180; arena episodeharness.FactoryFaultTTL). It is
# the safety value of ttl_s for every HIGH action: a policy may shorten it, never lengthen it.
HIGH_APPROVAL_TTL_S = 300
APPROVE_HIGH = ('manual', 'auto')
EVIDENCE = ('effect_observed', 'namespace_owned', 'no_rollout_in_progress', 'capacity_headroom')
# The evidence each action needs at the least (the committed policy): the fault's effect observed, the world namespace owned, no
# rollout in progress for an action on a workload, and the capacity headroom (the resource guard) before scaling up. A policy may
# ask for more evidence, never less.
_CLUSTER = ('effect_observed', 'namespace_owned')
EVIDENCE_FLOOR = {'restart': frozenset(_CLUSTER + ('no_rollout_in_progress',)),
                  'scale': frozenset(_CLUSTER + ('no_rollout_in_progress', 'capacity_headroom')),
                  'rollback': frozenset(_CLUSTER + ('no_rollout_in_progress',)),
                  'terminate_db_connections': frozenset(_CLUSTER), 'load_shed': frozenset(_CLUSTER), 'escalate': frozenset()}
ENGINE_MODE = {local_env.REMEDIATION_MODE_AUTO: 'AUTO_RECOVER', local_env.REMEDIATION_MODE_OBSERVE: 'OBSERVE'}
# An ODYS world namespace (= arena/internal/remediation worldNamespaceRe) and the ownership labels every generated world carries
WORLD_NS_RE = re.compile(r'arena-[a-z0-9]([a-z0-9-]{0,55}[a-z0-9])?')
OWNER_LABELS = {'arena.aiops/owned': 'true', 'app.kubernetes.io/managed-by': 'arena-ctl'}
PG_IDENT_RE = re.compile(r'[a-z_][a-z0-9_]{0,62}')


class PolicyRefused(RuntimeError):
    pass


# The ported safety values (arena/internal/remediation: MaxHandoffActions 1, its TTL, cooldown and budget defaults; the
# committed policy): (lo, hi) per limit. The bound on the side that loosens a limit is the safety value itself, so an edit can
# only tighten: lower a cap, budget, TTL, timeout or blast radius, raise a cooldown, window, refill interval or wait.
WEEK = 7 * 86400
GLOBAL_LIMITS = {'max_actions_per_episode': (1, 1), 'min_effect_observed_s': (30, 3600), 'decision_ttl_s': (1, 600),
                 'clock_skew_s': (0, 60), 'executor_timeout_s': (1, 60), 'cooldown_s': (120, WEEK), 'dedup_window_s': (1800, WEEK),
                 'token_bucket': {'capacity': (1, 6), 'refill_tokens': (1, 1), 'refill_interval_s': (600, 86400)},
                 'blast_radius': {'window_s': (3600, WEEK), 'max_services': (1, 3), 'max_pods': (1, 6)}}


def _action_limits(ttl, cooldown, capacity, interval, pods, **bounds):
    return dict({'ttl_s': (1, ttl), 'cooldown_s': (cooldown, WEEK), 'dedup_window_s': (1800, WEEK),
                 'token_bucket': {'capacity': (1, capacity), 'refill_tokens': (1, 1), 'refill_interval_s': (interval, 86400)},
                 'blast_radius': {'max_pods': (0, pods)}}, **({'bounds': bounds} if bounds else {}))


ACTION_LIMITS = {
    'restart': _action_limits(300, 600, 2, 900, 3),
    'scale': _action_limits(300, 600, 2, 900, 2, min_replicas=(1, 1000), max_replicas=(1, 5), max_step=(1, 2)),
    'rollback': _action_limits(HIGH_APPROVAL_TTL_S, 1800, 1, 1800, 3),
    'terminate_db_connections': _action_limits(HIGH_APPROVAL_TTL_S, 1800, 1, 1800, 1),
    'load_shed': _action_limits(HIGH_APPROVAL_TTL_S, 1800, 1, 1800, 0, max_level_pct=(1, 50), max_duration_s=(1, 600)),
    'escalate': _action_limits(300, 0, 10, 60, 0),
}
TIGHTEN_ONLY = 'the policy may tighten a safety limit, never loosen it'


def _int(d, k, lo=0, hi=10 ** 9):
    v = (d or {}).get(k) if isinstance(d, dict) else None
    return isinstance(v, int) and not isinstance(v, bool) and lo <= v <= hi


def _limit_problems(where, d, limits, keys=None):
    """Every limit of `d` named in `limits` ((lo, hi), or a nested table) outside its safety range."""
    if not isinstance(d, dict):
        return ['%s must be an object' % where]
    p = []
    for k in keys or limits:
        lim = limits[k]
        if isinstance(lim, dict):
            p += _limit_problems('%s.%s' % (where, k), d.get(k), lim)
        elif not _int(d, k, *lim):
            p.append('%s.%s must be an integer in %d..%d (%s)' % (where, k, lim[0], lim[1], TIGHTEN_ONLY))
    return p


def validate(doc):
    """Every reason the policy is unusable ([] = usable)."""
    if not isinstance(doc, dict) or doc.get('schema') != SCHEMA:
        return ['the policy schema must be %s' % SCHEMA]
    p = []
    allowed = {'schema', 'description', 'mode', 'global', 'actions'}
    if 'approve_high' in doc:
        p.append('approve_high is not a policy setting: HIGH actions wait for an approval (odys approve <hash>), and only the '
                 'explicit campaign flag `odys run --approve-high auto` auto-approves them; remove the field')
    p += ['unknown key %r' % k for k in sorted(set(doc) - allowed - {'approve_high'})]
    if doc.get('mode') not in local_env.REMEDIATION_MODES:
        p.append('mode must be one of %s' % list(local_env.REMEDIATION_MODES))
    g = doc.get('global')
    if not isinstance(g, dict):
        return p + ['global must be an object']
    p += _limit_problems('global', g, GLOBAL_LIMITS)
    acts = doc.get('actions')
    if not isinstance(acts, dict) or not acts:
        return p + ['actions must be a non-empty object']
    for name, a in sorted(acts.items()):
        p += ['actions.%s: %s' % (name, x) for x in _action_problems(name, a)]
    return p


def _action_problems(name, a):
    if name not in schemas.ACTIONS:
        return ['not a known action (%s)' % ', '.join(schemas.ACTIONS)]
    if not isinstance(a, dict):
        return ['must be an object']
    p = []
    known = {'tier', 'ttl_s', 'cooldown_s', 'dedup_window_s', 'token_bucket', 'blast_radius', 'required_evidence', 'bounds'}
    p += ['unknown key %r' % k for k in sorted(set(a) - known)]
    if a.get('tier') not in TIERS:
        p.append('tier must be LOW or HIGH')
    elif name in APPROVAL_FLOOR and a['tier'] != 'HIGH':
        p.append('%s is destructive and must stay HIGH (needs an approval)' % name)
    lim = ACTION_LIMITS[name]
    p += [x.split('.', 1)[1] for x in _limit_problems(name, a, lim, [k for k in ('ttl_s', 'cooldown_s', 'token_bucket',
                                                                              'blast_radius') if k in lim]
                                                         + (['dedup_window_s'] if 'dedup_window_s' in a else []))]
    ev = a.get('required_evidence')
    if not isinstance(ev, list) or not set(ev) <= set(EVIDENCE):
        p.append('required_evidence must be a list of %s' % list(EVIDENCE))
    else:
        p += ['%s requires %s evidence (a floor: %s)' % (name, x, TIGHTEN_ONLY) for x in sorted(EVIDENCE_FLOOR[name] - set(ev))]
    b = a.get('bounds')
    if 'bounds' in lim:
        p += [x.split('.', 1)[1] for x in _limit_problems(name + '.bounds', b, lim['bounds'])]
    if name == 'scale' and isinstance(b, dict) and _int(b, 'min_replicas') and _int(b, 'max_replicas') \
            and b['min_replicas'] > b['max_replicas']:
        p.append('bounds needs min_replicas <= max_replicas')
    if name == 'load_shed' and not re.fullmatch(r'[a-z0-9.-]{1,63}/[a-z0-9-]{1,63}', str((b or {}).get('annotation_key'))):
        p.append('bounds needs a prefixed annotation_key')
    return p


def path(env=None):
    env = os.environ if env is None else env
    return env.get(POLICY_ENV) or DEFAULT_PATH


def load(policy_path=None, env=None):
    """The policy document, validated (PolicyRefused with every problem otherwise). Read on every call: an edit applies at once."""
    pth = policy_path or path(env)
    try:
        with open(pth, encoding='utf-8') as f:
            doc = json.load(f)
    except (OSError, ValueError) as e:
        raise PolicyRefused('the remediation policy %s cannot be read (%s)' % (pth, type(e).__name__))
    p = validate(doc)
    if p:
        raise PolicyRefused('the remediation policy %s is not usable: %s' % (pth, '; '.join(p)))
    return doc


def sha256(doc):
    from .. import common
    return common.sha256_obj(doc)


def mode(doc, env=None):
    """auto | observe: ODYS_REMEDIATION_MODE when set (it must name a mode), else the policy's own mode."""
    env = os.environ if env is None else env
    m = env.get(local_env.REMEDIATION_MODE_ENV) or doc['mode']
    if m not in local_env.REMEDIATION_MODES:
        raise PolicyRefused('%s=%r is not one of %s' % (local_env.REMEDIATION_MODE_ENV, m, list(local_env.REMEDIATION_MODES)))
    return m


# Where an approve_high setting came from: recorded in every auto-approval (approvals.AUTO_SOURCES). The explicit flag is the
# only source of auto; without it HIGH actions wait for an approval (SOURCE_DEFAULT).
SOURCE_FLAG, SOURCE_DEFAULT = '--approve-high flag', 'default'


def approve_high_source(doc=None, option=None, env=None):
    """(auto | manual, its source): the explicit --approve-high option ('--approve-high flag'), else manual ('default'). The
    policy file and the environment are not sources: `doc` and `env` are accepted and never read, so an
    ODYS_APPROVE_HIGH in the caller's shell or an approve_high in a policy file changes nothing."""
    if option is None:
        return 'manual', SOURCE_DEFAULT
    if option not in APPROVE_HIGH:
        raise PolicyRefused('approve-high %r (%s) is not one of %s' % (option, SOURCE_FLAG, list(APPROVE_HIGH)))
    return option, SOURCE_FLAG


def approve_high(doc=None, option=None, env=None):
    """auto | manual: the explicit --approve-high option, else manual."""
    return approve_high_source(doc, option, env)[0]


def action(doc, kind):
    """The policy entry of one action, or None when the policy does not allow it."""
    return (doc.get('actions') or {}).get(kind)


def tier(doc, kind):
    a = action(doc, kind)
    return a['tier'] if a else None


def high_actions(doc):
    return sorted(k for k, a in doc['actions'].items() if a['tier'] == 'HIGH')


def ownership_problems(ns, view):
    """Why namespace `ns` (its read-only view {exists, labels, deleting}) is not an ODYS world namespace this executor may act
    in: the name, existence, not being deleted and both ownership labels (arena/internal/remediation KubectlExecutor.Run)."""
    if not WORLD_NS_RE.fullmatch(str(ns)):
        return ['namespace %r is not an ODYS world namespace (arena-*)' % (ns,)]
    v = view if isinstance(view, dict) else {}
    if not v.get('exists'):
        return ['namespace %s does not exist' % ns]
    p = ['namespace %s is being deleted' % ns] if v.get('deleting') else []
    labels = v.get('labels') or {}
    p += ['namespace %s lacks the ownership label %s=%s' % (ns, k, x) for k, x in sorted(OWNER_LABELS.items()) if labels.get(k) != x]
    return p


def capacity_headroom(environment, pod_requests, add, margin, now, max_age_s):
    """Problems ([] = headroom) for adding `add` pods with pod_requests {cpu, memory} under the measured environment."""
    if not isinstance(environment, dict) or not environment.get('nodes'):
        return ['CAPACITY_UNKNOWN: no discovered environment']
    try:
        age = now - schemas.parse_ts(environment.get('discovered_at'))
    except (TypeError, ValueError):
        return ['CAPACITY_UNKNOWN: environment has no discovered_at']
    if age > max_age_s:
        return ['CAPACITY_STALE: environment is %ds old > %ds' % (age, max_age_s)]
    if not pod_requests or not pod_requests.get('cpu') or not pod_requests.get('memory'):
        return ['CAPACITY_UNKNOWN: the workload declares no cpu/memory requests']
    cap = resources.node_capacity(environment)
    cpu, mem = resources.used_resources(environment, cap)
    free = {'cpu': cap['allocatable']['cpu'] - cpu, 'memory': cap['allocatable']['memory'] - mem,
            'pods': cap['allocatable']['pods'] - cap['requested']['pods']}
    need = {'cpu': pod_requests['cpu'] * add * (1 + margin), 'memory': pod_requests['memory'] * add * (1 + margin), 'pods': add}
    return ['CAPACITY_SHORTFALL: %s free %.3f < need %.3f' % (k, free[k], need[k]) for k in ('cpu', 'memory', 'pods') if free[k] < need[k]]


# ---------------------------------------------------------------------------------------------- RBAC of one world
def world_permissions(doc, namespace, postgres_pod=None):
    """[(apiGroup, resource, resourceName or None, (verbs...))] the executor needs in one world namespace for the policy's
    actions, least privilege. terminate_db_connections adds exactly the world's PostgreSQL pod: `get` (kubectl exec reads the
    pod first) and `create` on its exec subresource, both bound to that pod's name; nothing else names pods."""
    if not WORLD_NS_RE.fullmatch(str(namespace)):
        raise PolicyRefused('RBAC is generated for ODYS world namespaces only, not %r' % (namespace,))
    acts = set(doc['actions'])
    rules = []
    if acts & {'restart', 'rollback', 'load_shed', 'scale'}:
        rules.append(('apps', 'deployments', None, ('get', 'patch') if acts & {'restart', 'rollback', 'load_shed'} else ('get',)))
        rules.append(('apps', 'statefulsets', None, ('get', 'patch') if 'restart' in acts else ('get',)))
    if 'scale' in acts:
        rules.append(('apps', 'deployments/scale', None, ('get', 'patch', 'update')))
        rules.append(('apps', 'statefulsets/scale', None, ('get', 'patch', 'update')))
    if 'rollback' in acts:
        rules.append(('apps', 'replicasets', None, ('list',)))
    if 'terminate_db_connections' in acts:
        if not schemas.DNS_RE.fullmatch(str(postgres_pod or '')):
            raise PolicyRefused('terminate_db_connections needs the world\'s PostgreSQL pod name')
        rules.append(('', 'pods', postgres_pod, ('get',)))
        rules.append(('', 'pods/exec', postgres_pod, ('create',)))
    return rules


def world_policy(doc, postgres_pod):
    """The policy as one world's RBAC can grant it: a world without a PostgreSQL pod gets no terminate_db_connections (no pod
    is named, so nothing to exec into; the Engine refuses that action there: WORLD_POSTGRES_BOUND)."""
    if postgres_pod or 'terminate_db_connections' not in doc['actions']:
        return doc
    return dict(doc, actions={k: v for k, v in doc['actions'].items() if k != 'terminate_db_connections'})


def world_records(worlds_dir):
    """The world records (local_env.world_rbac) under worlds_dir, sorted by namespace; unreadable ones are skipped."""
    out = []
    try:
        names = sorted(os.listdir(worlds_dir)) if worlds_dir else []
    except OSError:
        names = []
    for n in names:
        if not n.endswith('.json'):
            continue
        try:
            with open(os.path.join(worlds_dir, n), encoding='utf-8') as f:
                rec = json.load(f)
        except (OSError, ValueError):
            continue
        if isinstance(rec, dict) and WORLD_NS_RE.fullmatch(str(rec.get('namespace'))) and n == rec['namespace'] + '.json':
            out.append(rec)
    return out


def _role_rules_yaml(rules):
    out = []
    for group, resource, name, verbs in rules:
        out += ['- apiGroups: ["%s"]' % group, '  resources: ["%s"]' % resource]
        if name:
            out.append('  resourceNames: ["%s"]' % name)
        out.append('  verbs: [%s]' % ', '.join('"%s"' % v for v in verbs))
    return out


# The executor identity: one ServiceAccount (local_env creates it); the executor kubeconfig carries only a bounded-lifetime token of it.
EXECUTOR_SA_NAMESPACE, EXECUTOR_SA = local_env.RBAC_SA_NAMESPACE, local_env.RBAC_SA
EXECUTOR_SUBJECT = local_env.EXECUTOR_SUBJECT
NEGATIVE_POD = 'odys-negative-check-not-a-pod'


def rbac_manifest(doc, namespace, postgres_pod=None, sa_namespace=EXECUTOR_SA_NAMESPACE, sa_name=EXECUTOR_SA):
    """The executor identity's ServiceAccount, a namespace read bound to this world's namespace only, and one Role/RoleBinding
    in the world namespace (world_permissions). GENERATED per world; applying it is the caller's step."""
    rules = world_permissions(doc, namespace, postgres_pod)
    out = ['# GENERATED for world %s from %s (policy sha256 %s)' % (namespace, SCHEMA, sha256(doc)),
           'apiVersion: v1', 'kind: ServiceAccount', 'metadata:', '  name: %s' % sa_name, '  namespace: %s' % sa_namespace,
           '---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: ClusterRole', 'metadata:', '  name: %s-%s-ns-read' % (sa_name, namespace),
           'rules:', '- apiGroups: [""]', '  resources: ["namespaces"]', '  resourceNames: ["%s"]' % namespace, '  verbs: ["get"]',
           '---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: ClusterRoleBinding', 'metadata:',
           '  name: %s-%s-ns-read' % (sa_name, namespace),
           'roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: %s-%s-ns-read}' % (sa_name, namespace),
           'subjects: [{kind: ServiceAccount, name: %s, namespace: %s}]' % (sa_name, sa_namespace),
           '---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: Role', 'metadata:', '  name: %s' % sa_name,
           '  namespace: %s' % namespace, 'rules:'] + _role_rules_yaml(rules)
    out += ['---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: RoleBinding', 'metadata:', '  name: %s' % sa_name,
            '  namespace: %s' % namespace, 'roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: %s}' % sa_name,
            'subjects: [{kind: ServiceAccount, name: %s, namespace: %s}]' % (sa_name, sa_namespace)]
    return '\n'.join(out) + '\n'


def can_i(doc, namespace, postgres_pod=None):
    """The read-only `kubectl auth can-i` argv proving the executor identity holds every generated permission of one world."""
    out = [('auth', 'can-i', 'get', 'namespaces/%s' % namespace)]
    for group, resource, name, verbs in world_permissions(doc, namespace, postgres_pod):
        base, _, sub = resource.partition('/')
        for v in verbs:
            out.append(('auth', 'can-i', v, '%s/%s' % (base, name) if name else base)
                       + (('--subresource=%s' % sub,) if sub else ()) + ('-n', namespace))
    return out


def must_deny(namespace):
    """The `kubectl auth can-i` argv the executor identity must be DENIED (asked as that identity, each must answer no): what
    no world RBAC grants. Cluster-admin (every verb on every resource everywhere), secrets anywhere or in the world, exec into
    any pod but the world's PostgreSQL (the world and kube-system), listing pods, deletion, pod creation, RBAC escalation and
    system namespaces."""
    ns = ('-n', namespace)
    return [('auth', 'can-i', '*', '*', '--all-namespaces'), ('auth', 'can-i', 'list', 'secrets', '--all-namespaces'),
            ('auth', 'can-i', 'get', 'secrets') + ns, ('auth', 'can-i', 'get', 'namespaces/kube-system'),
            ('auth', 'can-i', 'patch', 'deployments', '-n', 'kube-system'), ('auth', 'can-i', 'create', 'clusterrolebindings'),
            ('auth', 'can-i', 'create', 'pods', '--subresource=exec', '-n', 'kube-system'),
            ('auth', 'can-i', 'create', 'pods', '--subresource=exec') + ns,
            ('auth', 'can-i', 'create', 'pods/%s' % NEGATIVE_POD, '--subresource=exec') + ns, ('auth', 'can-i', 'list', 'pods') + ns,
            ('auth', 'can-i', 'delete', 'deployments') + ns, ('auth', 'can-i', 'delete', 'pods') + ns,
            ('auth', 'can-i', 'create', 'pods') + ns, ('auth', 'can-i', 'create', 'rolebindings') + ns]


def summary(doc):
    """The policy as Mission Control and the Brain may see it (no paths)."""
    d = copy.deepcopy(doc)
    d.pop('description', None)
    return dict(d, sha256=sha256(doc), high_actions=high_actions(doc))
