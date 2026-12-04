"""Adopted remediation POLICY (odys.factory.v2.remediation-policy.v1): the only authority the external-action path has.

Lifecycle mirrors grants.py: `draft()` builds a DRAFT (stamped); `adopt()` is the only way to ADOPTED and requires the operator
delegation message to re-hash, the operator decision quoted with a ref, and an independent review whose first line is exactly
`VERDICT: NO BLOCKER` and which names the draft content_sha256; it writes POLICY-<id>-v<version>.json exactly once, mode 0444.
`load()` re-verifies on every read (stamp, 0444, delegation + review re-hash, body rules); a policy that does not verify binds
nothing. The policy is distinct from the Factory's in-episode remediation (FACTORY_AUTO_REMEDIATION, remediation.py): it never
admits an arena experiment namespace and it is never consulted by the experiment executor.

Floors enforced at draft AND load (a policy cannot weaken them): rollback and load_shed are approval-required; rollout and
experiment-namespace suppression are on; scale-up requires measured capacity headroom; selectors name exact workloads; dependency
targets may only escalate; approvers are disjoint from request principals; kube-* and arena-* namespaces are refused.
Experiment worlds (arena-ep-*) are governed ONLY by the separate experiment-remediation-grant.v1 class (grant.py); this policy
class never admits them, whatever a grant says.
"""
import os
import re

from .. import common, grants, resources
from . import schemas

SCHEMA = common.schema('remediation-policy')
APPROVAL_SCHEMA = common.schema('remediation-approval')
APPROVAL_FLOOR = ('rollback', 'load_shed')
WORLD_NS_RE = re.compile(r'arena-[a-z0-9]([a-z0-9-]{0,55}[a-z0-9])?')  # = arena/internal/remediation worldNamespaceRe
RESERVED_NS_RE = re.compile(r'kube-.*|default|local-path-storage|arena-.*')
POLICY_ID_RE = re.compile(r'[A-Za-z0-9][A-Za-z0-9._-]{0,62}')


class PolicyRefused(RuntimeError):
    pass


def _int(d, k, lo=0, hi=10 ** 9):
    v = (d or {}).get(k)
    return isinstance(v, int) and not isinstance(v, bool) and lo <= v <= hi


def validate_body(b):
    """Every reason the policy body is unusable ([] = usable)."""
    if not isinstance(b, dict):
        return ['policy body must be an object']
    p = []
    if not POLICY_ID_RE.fullmatch(str(b.get('policy_id'))) or not _int(b, 'version', 1):
        p.append('policy_id and version (>= 1) are required')
    for k in ('principals', 'namespaces_allowed', 'rules', 'approvers'):
        if not isinstance(b.get(k), list) or not b[k]:
            p.append('%s must be a non-empty list' % k)
    if p:
        return p
    if any(not schemas.REF_ID_RE.fullmatch(str(x)) for x in b['principals'] + b['approvers']):
        p.append('principals/approvers must be ids')
    if set(b['principals']) & set(b['approvers']):
        p.append('approvers must be disjoint from request principals (a Brain cannot approve itself)')
    for ns in b['namespaces_allowed']:
        if not schemas.DNS_RE.fullmatch(str(ns)) or RESERVED_NS_RE.fullmatch(str(ns)):
            p.append('namespace %r is not allowed (kube-*, default, arena experiment namespaces are refused)' % (ns,))
    if not os.path.isabs(str(b.get('approvals_dir'))):
        p.append('approvals_dir must be an absolute path')
    appr = b.get('approval_required')
    if not isinstance(appr, list) or not set(APPROVAL_FLOOR) <= set(appr) or not set(appr) <= set(schemas.ACTIONS):
        p.append('approval_required must include %s and only name known actions' % list(APPROVAL_FLOOR))
    bud = b.get('budgets') or {}
    for k in ('global', 'per_service'):
        if not (_int(bud.get(k), 'max', 1, 1000) and _int(bud.get(k), 'window_s', 60, 7 * 86400)):
            p.append('budgets.%s needs max 1..1000 and window_s 60..604800' % k)
    if not (_int(b.get('cooldowns'), 'per_target_s', 0) and _int(b.get('cooldowns'), 'global_s', 0)):
        p.append('cooldowns.per_target_s and global_s are required')
    br = b.get('blast_radius') or {}
    f = br.get('max_capacity_reduction_fraction')
    if not _int(br, 'max_pods_affected', 1, 1000) or not isinstance(f, (int, float)) or isinstance(f, bool) or not 0 <= f <= 1:
        p.append('blast_radius.max_pods_affected 1..1000 and max_capacity_reduction_fraction 0..1 are required')
    cap = b.get('capacity') or {}
    if cap.get('scale_up_requires_headroom') is not True or not _int(cap, 'max_environment_age_s', 1, 86400) \
            or not isinstance(cap.get('safety_margin'), (int, float)) or not 0 <= cap['safety_margin'] <= 2:
        p.append('capacity.scale_up_requires_headroom must be true, with max_environment_age_s and safety_margin 0..2')
    rs = b.get('rollout_suppression') or {}
    if rs.get('refuse_while_rollout_in_progress') is not True or rs.get('refuse_experiment_namespaces') is not True:
        p.append('rollout_suppression flags must both be true')
    if not _int(b, 'max_ttl_s', 1, schemas.MAX_TTL_S) or not _int(b, 'executor_timeout_s', 1, 300):
        p.append('max_ttl_s (1..%d) and executor_timeout_s (1..300) are required' % schemas.MAX_TTL_S)
    ids = set()
    for r in b['rules']:
        p += ['rule %s: %s' % ((r or {}).get('rule_id'), x) for x in _rule_problems(r, b['namespaces_allowed'])]
        if isinstance(r, dict):
            if r.get('rule_id') in ids:
                p.append('rule ids are not distinct')
            ids.add(r.get('rule_id'))
    return p


def _rule_problems(r, namespaces):
    if not isinstance(r, dict) or not schemas.REF_ID_RE.fullmatch(str(r.get('rule_id'))):
        return ['rule must be an object with a rule_id']
    s, acts, p = r.get('selector') or {}, r.get('actions'), []
    if s.get('namespace') not in namespaces:
        p.append('selector.namespace must be in namespaces_allowed')
    if not isinstance(acts, list) or not acts or not set(acts) <= set(schemas.ACTIONS):
        return p + ['actions must be a non-empty subset of %s' % list(schemas.ACTIONS)]
    if 'dependency' in s:
        if set(s) != {'namespace', 'dependency'} or not schemas.DNS_RE.fullmatch(str(s['dependency'])):
            p.append('dependency selector is {namespace, dependency}')
        if acts != ['escalate']:
            p.append('a dependency target may only escalate')
        return p
    if set(s) != {'namespace', 'kind', 'name'} or s.get('kind') not in schemas.WORKLOAD_KINDS \
            or not schemas.DNS_RE.fullmatch(str(s.get('name'))):
        p.append('workload selector is {namespace, kind, name} with an exact name (least privilege)')
    if 'scale' in acts and not (_int(r.get('scale'), 'min_replicas', 0, 1000) and _int(r.get('scale'), 'max_replicas', 1, 1000)
                                and _int(r.get('scale'), 'max_step', 1, 1000)
                                and r['scale']['min_replicas'] <= r['scale']['max_replicas']):
        p.append('scale needs min_replicas <= max_replicas and max_step')
    if 'load_shed' in acts:
        ls = r.get('load_shed') or {}
        if not (_int(ls, 'max_level_pct', 1, 100) and _int(ls, 'max_duration_s', 1, 86400)):
            p.append('load_shed needs max_level_pct and max_duration_s')
        if ls.get('mechanism') == 'annotate':
            if not re.fullmatch(r'[a-z0-9.-]{1,63}/[a-z0-9-]{1,63}', str(ls.get('annotation_key'))):
                p.append('load_shed.annotation_key must be a prefixed annotation key')
        elif ls.get('mechanism') == 'gate_scale':
            if not schemas.DNS_RE.fullmatch(str(ls.get('gate'))) or not _int(ls, 'shed_replicas', 0, 1000):
                p.append('load_shed gate_scale needs a gate deployment name and shed_replicas')
        else:
            p.append('load_shed.mechanism must be annotate or gate_scale')
    if 'rollback' in acts and s.get('kind') != 'deployment':
        p.append('rollback is allowed for deployments only')
    return p


def draft(delegation_path, decision, body):
    if not (decision.get('ref') and str(decision.get('text', '')).strip()):
        raise PolicyRefused('the operator decision must be quoted verbatim with a ref')
    why = validate_body(body)
    if why:
        raise PolicyRefused('; '.join(why))
    return common.stamp({'schema': SCHEMA, 'status': 'DRAFT', 'delegation': grants._ref(delegation_path),
                         'decision': {'ref': decision['ref'], 'text': decision['text']}, 'body': body})


def adopt(draft_rec, review_path, out_dir):
    if draft_rec.get('schema') != SCHEMA or draft_rec.get('status') != 'DRAFT' or not common.verify_stamp(draft_rec):
        raise PolicyRefused('not an intact DRAFT %s record' % SCHEMA)
    why = grants._delegation_problems(draft_rec['delegation']) + validate_body(draft_rec['body'])
    if not review_path or not os.path.isfile(review_path):
        why.append('an independent review file is required')
    else:
        if os.path.abspath(review_path) == draft_rec['delegation']['path']:
            why.append('the review cannot be the delegation message')
        why += grants._review_problems(grants._ref(review_path), draft_rec['content_sha256'])
    if why:
        raise PolicyRefused('adopt refused: ' + '; '.join(why))
    rec = {k: v for k, v in draft_rec.items() if k != 'content_sha256'}
    rec.update(status='ADOPTED', draft_sha256=draft_rec['content_sha256'], review=grants._ref(review_path), adopted_at=common.utcnow())
    rec = common.stamp(rec)
    os.makedirs(out_dir, exist_ok=True)
    path = os.path.join(out_dir, 'POLICY-%s-v%d.json' % (rec['body']['policy_id'], rec['body']['version']))
    try:
        common.write_once(path, rec)
    except FileExistsError:
        raise PolicyRefused('%s already exists (write once)' % path)
    return path


def load(path, expect_sha256=None):
    """(record, problems). problems == [] means the policy binds. expect_sha256 pins the operator-configured content sha."""
    try:
        st = os.lstat(path)
        rec = common.read_json(path)
    except (OSError, ValueError) as e:
        return None, ['policy unreadable: %s' % type(e).__name__]
    if not isinstance(rec, dict) or rec.get('schema') != SCHEMA or rec.get('status') != 'ADOPTED':
        return rec, ['not an ADOPTED %s record' % SCHEMA]
    p = [] if common.verify_stamp(rec) else ['content_sha256 does not verify (edited)']
    if not os.path.isfile(path) or os.path.islink(path) or st.st_mode & 0o777 != 0o444:
        p.append('policy file is not a regular 0444 file')
    if expect_sha256 and rec.get('content_sha256') != expect_sha256:
        p.append('policy content_sha256 is not the operator-pinned %s' % expect_sha256[:12])
    p += grants._delegation_problems(rec.get('delegation') or {'path': '', 'sha256': ''})
    p += grants._review_problems(rec.get('review') or {'path': '', 'sha256': ''}, rec.get('draft_sha256', ''))
    p += validate_body(rec.get('body'))
    return rec, p


def match_rule(body, target):
    """The first rule whose selector equals the target (exact match; deterministic order), else None."""
    for r in body['rules']:
        s = r['selector']
        if s['namespace'] != target['namespace']:
            continue
        w = target.get('workload')
        if w and s.get('kind') == w['kind'] and s.get('name') == w['name']:
            return r
        if not w and s.get('dependency') == target.get('dependency'):
            return r
    return None


def sanitized(rec, problems):
    """Brain-visible projection: no paths, no approver identities, no delegation/review text."""
    if not rec or problems:
        return {'adopted': False, 'problems': len(problems or [1])}
    b = rec['body']
    return {'adopted': True, 'policy_id': b['policy_id'], 'version': b['version'], 'content_sha256': rec['content_sha256'],
            'namespaces_allowed': b['namespaces_allowed'], 'approval_required': b['approval_required'],
            'budgets': b['budgets'], 'cooldowns': b['cooldowns'], 'blast_radius': b['blast_radius'], 'max_ttl_s': b['max_ttl_s'],
            'rules': [{'rule_id': r['rule_id'], 'selector': r['selector'], 'actions': r['actions'],
                       **{k: r[k] for k in ('scale',) if k in r},
                       **({'load_shed': {k: r['load_shed'][k] for k in ('mechanism', 'max_level_pct', 'max_duration_s')}}
                          if 'load_shed' in r else {})} for r in b['rules']]}


def verify_approval(body, approval_ref, req, now, used_shas):
    """(problems, evidence_ref). The approval is a human record in approvals_dir binding this decision, action and target."""
    path = os.path.join(body['approvals_dir'], approval_ref + '.json')
    try:
        st = os.lstat(path)
        rec = common.read_json(path)
    except (OSError, ValueError):
        return ['approval record %s is missing or unreadable' % approval_ref], None
    p = []
    if not os.path.isfile(path) or os.path.islink(path) or st.st_mode & 0o022:
        p.append('approval record must be a regular file not group/world writable')
    if not isinstance(rec, dict) or rec.get('schema') != APPROVAL_SCHEMA:
        return p + ['approval record is not %s' % APPROVAL_SCHEMA], None
    if rec.get('approval_ref') != approval_ref:
        p.append('approval_ref mismatch')
    if rec.get('approver') not in body['approvers'] or rec.get('approver') == req['authorization_context']['principal']:
        p.append('approver is not a listed human approver distinct from the requesting principal')
    if rec.get('decision_id') != req['decision_id'] or rec.get('action_type') != req['action']['type'] \
            or rec.get('target') != req['target']:
        p.append('approval does not bind this decision_id, action type and target')
    try:
        if schemas.parse_ts(rec.get('expires_at')) <= now:
            p.append('approval expired')
    except (TypeError, ValueError):
        p.append('approval expires_at is not a timestamp')
    sha = common.sha256_file(path)
    if sha in used_shas:
        p.append('approval already used by an executed decision (one approval, one execution)')
    return p, {'kind': 'approval', 'ref': approval_ref, 'sha256': sha}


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


def executor_permissions(rec):
    """{namespace: {(resource, name or None): {verb}}}: exactly what the executor needs for the adopted rules (one source for the
    generated manifest and the read-only `auth can-i` checks)."""
    b = rec['body']
    per_ns = {}
    for r in b['rules']:
        s = r['selector']
        if 'dependency' in s:
            continue  # escalate needs no cluster permission
        res = per_ns.setdefault(s['namespace'], {})
        kind = s['kind'] + 's'

        def grant(resource, verbs, name):
            res.setdefault((resource, name), set()).update(verbs)
        grant(kind, ('get',), s['name'])  # state read (replicas, rollout status, requests)
        if 'restart' in r['actions'] or 'rollback' in r['actions'] or \
                ('load_shed' in r['actions'] and r['load_shed']['mechanism'] == 'annotate'):
            grant(kind, ('patch',), s['name'])
        if 'scale' in r['actions']:
            grant(kind + '/scale', ('get', 'patch', 'update'), s['name'])
        if 'load_shed' in r['actions'] and r['load_shed']['mechanism'] == 'gate_scale':
            grant('deployments/scale', ('get', 'patch', 'update'), r['load_shed']['gate'])
        if 'rollback' in r['actions']:
            grant('replicasets', ('list',), None)
    return per_ns


def executor_can_i(rec):
    """The read-only `kubectl auth can-i` argv (common.Kubectl READ_VERBS) that verify the executor identity holds every generated
    permission. They prove presence only, not the absence of extra privileges (that needs a review of the identity's bindings).
    Offline here: running them against a cluster (the executor's own context) is the operator's step."""
    per_ns, out = executor_permissions(rec), []
    for ns in sorted(per_ns):
        out.append(('auth', 'can-i', 'get', 'namespaces/%s' % ns))
        for (resource, name), verbs in sorted(per_ns[ns].items(), key=lambda x: (x[0][0], x[0][1] or '')):
            base, _, sub = resource.partition('/')
            for v in sorted(verbs):
                out.append(('auth', 'can-i', v, '%s/%s' % (base, name) if name else base)
                           + (('--subresource=%s' % sub,) if sub else ()) + ('-n', ns))
    return out


def rbac_manifest(rec, sa_namespace='odys-connector', sa_name='odys-remediation-connector'):
    """Least-privilege ServiceAccount/Role/RoleBinding YAML for exactly the adopted rules. GENERATED ONLY: never applied here."""
    b, per_ns = rec['body'], executor_permissions(rec)
    out = ['# GENERATED from %s %s v%d (content_sha256 %s). Review and apply out of band; the connector never applies it.'
           % (SCHEMA, b['policy_id'], b['version'], rec['content_sha256']),
           'apiVersion: v1', 'kind: ServiceAccount', 'metadata:', '  name: %s' % sa_name, '  namespace: %s' % sa_namespace]
    nss = sorted(per_ns)
    out += ['---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: ClusterRole', 'metadata:', '  name: %s-ns-read' % sa_name,
            'rules:', '- apiGroups: [""]', '  resources: ["namespaces"]', '  resourceNames: [%s]' % ', '.join('"%s"' % n for n in nss),
            '  verbs: ["get"]', '---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: ClusterRoleBinding', 'metadata:',
            '  name: %s-ns-read' % sa_name, 'roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: %s-ns-read}' % sa_name,
            'subjects: [{kind: ServiceAccount, name: %s, namespace: %s}]' % (sa_name, sa_namespace)]
    for ns in nss:
        out += ['---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: Role', 'metadata:', '  name: %s' % sa_name,
                '  namespace: %s' % ns, 'rules:']
        for (resource, name), verbs in sorted(per_ns[ns].items(), key=lambda x: (x[0][0], x[0][1] or '')):
            out += ['- apiGroups: ["apps"]', '  resources: ["%s"]' % resource]
            if name:
                out.append('  resourceNames: ["%s"]' % name)
            out.append('  verbs: [%s]' % ', '.join('"%s"' % v for v in sorted(verbs)))
        out += ['---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: RoleBinding', 'metadata:', '  name: %s' % sa_name,
                '  namespace: %s' % ns, 'roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: %s}' % sa_name,
                'subjects: [{kind: ServiceAccount, name: %s, namespace: %s}]' % (sa_name, sa_namespace)]
    return '\n'.join(out) + '\n'
