"""Experiment remediation GRANTS: I8 odys.factory.v2.experiment-remediation-grant.v1 (iface/connector.py) and their adoption.

A policy class SEPARATE from the remediation policy (policy.py), which never admits an arena-* namespace. The grant record
itself is exactly the frozen I8 record (validated by iface.connector.validate, never redefined here), stamped with
content_sha256. It admits ONE experiment-world namespace arena-ep-* (= 'arena-' + the I9 episode_id), never a system namespace.
It is bound to:
  - experiment_id;
  - allowed_lifecycle_states;
  - issued_at .. expires_at (= issued_at + ttl_s);
  - contract_sha256, the frozen contract's scientific_sha256 (iface.contract.scientific_sha256);
  - exact workloads and verbs;
  - an episode-scoped budget and cooldown_s;
  - max_mode and in_episode_auto_remediation.

ADOPTION RECORD (odys.factory.v2.experiment-remediation-grant-adoption.v1, the file the connector reads) =
{schema, status, grant: <I8 record verbatim>, policy: <connector floor below>, delegation, decision, review, draft_sha256,
adopted_at, content_sha256}. draft() -> adopt() (operator delegation re-hash, decision quote, and an independent review whose
first line is `VERDICT: NO BLOCKER` naming the draft content_sha256) -> GRANT-<grant sha16>.json, written once, 0444. load()
re-verifies everything on every read; a record that does not verify binds nothing.

The connector floor (`policy`, reviewed and adopted with the grant) adds:
  - principals;
  - the catalogue-v2 pin. Verbs are limited to GRANT_VERBS, derived from remediation.catalogue(v2), which mirrors
    arena/internal/remediation catalogue v2: rollback = rollout_undo (executable, plain undo, deployments); restart =
    restart_workload (observe_only: assessed and recorded, never executed); escalate (an escalation record, no cluster call).
  - blast_radius, max_request_ttl_s, executor_timeout_s;
  - the optional human approval classes;
  - an optional contract_path, from which scientific_sha256 is recomputed;
  - workload_cover, the target-hiding flag. 'episode_superset' (the default of build_grant) requires the granted set to be the
    target plus non-target services of the episode: at least min_cover_workloads (>= 2) workloads, in sorted order, all with
    the same verbs and per-workload budget. Neither the set nor its order nor the verbs reveal which one is the fault target.
    'exact' is allowed only when the operator states it, and is recorded.
Brain-facing text never names the lifecycle phase, the seed, the contract path or the granted workloads; those go to the
operator audit only. rbac_manifest() is GENERATED ONLY and never applied here.

Trust root (review M1/m1): every file read here goes through trust.py (O_NOFOLLOW|O_NONBLOCK, fstat regular, size bound,
owner = connector uid, no group/world write). The delegation and review a grant names are re-hashed from those trusted bytes.
A grant binds only when its I8 content_sha256 is in the operator-pinned config allowlist grant_sha256s (engine).
Lifecycle: the grantable states are I8 rev 1.1 iface.connector.GRANT_STATES (RECOVERY_EVALUATION removed by the interface),
so connector actions never overlap the independent evaluation window.
"""
import hashlib
import json
import os
import re

from .. import common, grants, lifecycle, remediation
from ..iface import _v, connector as i8, contract as i4, identity as i9
from . import policy as pol, schemas, trust

SCHEMA = i8.SCHEMA                                                     # odys.factory.v2.experiment-remediation-grant.v1
ADOPTION_SCHEMA = common.schema('experiment-remediation-grant-adoption')
EVIDENCE_IDENTITY_SCHEMA = i9.SCHEMA
EPISODE_NS_RE = re.compile(i8.NAMESPACE_RE.pattern.lstrip('^').rstrip('$'))  # fullmatch form of the I8 namespace rule
SHA_RE = re.compile(r'[0-9a-f]{64}')
GRANTABLE_STATES = i8.GRANT_STATES   # I8 rev 1.1: OBSERVATION / REMEDIATION (RECOVERY_EVALUATION removed by the interface)
MAX_GRANT_BYTES = 1 << 20
MAX_EVIDENCE_BYTES = 8 << 20
MAX_GRANT_TTL_S = i8.MAX_GRANT_TTL_S
MAX_GRANTS_SCANNED = 1000
CATALOGUE_VERSION = remediation.CATALOGUE_VERSION_V2
CONNECTOR_TO_CATALOGUE = {'rollback': 'rollout_undo', 'restart': 'restart_workload'}   # connector action -> catalogue action
OP_TO_ACTION = {'rollout_undo': 'rollback', 'rollout_restart': 'restart', 'escalate': 'escalate'}
VERB_KINDS = {'rollback': ('deployment',), 'restart': ('deployment',), 'escalate': schemas.WORKLOAD_KINDS}  # Go: deployment/<t>
COVERS = ('episode_superset', 'exact')
assert set(GRANTABLE_STATES) <= set(lifecycle.PHASES)


def catalogue_v2():
    return remediation.catalogue(CATALOGUE_VERSION)


def grant_verbs(cat=None):
    """{verb: {catalogue_action, executes, cluster}} derived from catalogue v2. An application action executes unless v2 makes
    every family that uses it observe_only; a non-application action is not grantable. escalate writes a record only."""
    cat = cat or catalogue_v2()
    obs = set(cat.get('observe_only') or ())
    out = {'escalate': {'catalogue_action': None, 'executes': True, 'cluster': False}}
    for verb, action in sorted(CONNECTOR_TO_CATALOGUE.items()):
        if cat['actions'].get(action, {}).get('kind') != 'application':
            continue
        fams = [f for f, a in cat['families'].items() if a == action]
        out[verb] = {'catalogue_action': action, 'executes': not (fams and set(fams) <= obs), 'cluster': True}
    return out


GRANT_VERBS = grant_verbs()


class GrantRefused(RuntimeError):
    pass


def episode_id(grant):
    return grant['namespace'][len('arena-'):]


def _workload_key(w):
    return (w['kind'], w['name'])


def validate_grant(g):
    """I8 problems (iface.connector.validate) + the connector floor on the grant itself ([] = usable)."""
    p = i8.validate(g)
    if p:
        return p
    if not set(g['verbs']) <= set(GRANT_VERBS):
        p.append('verbs: the connector grants only %s (catalogue v2 mirror; scale/load_shed are not catalogued)' % sorted(GRANT_VERBS))
    if not schemas.TS_RE.fullmatch(g['issued_at']) or not schemas.TS_RE.fullmatch(g['expires_at']):
        p.append('issued_at/expires_at: whole-second UTC timestamps (YYYY-MM-DDTHH:MM:SSZ)')
    return p


def validate_policy(c, g=None):
    """The connector floor adopted with a grant ([] = usable)."""
    if not isinstance(c, dict):
        return ['policy must be an object']
    known = ('principals', 'catalogue', 'blast_radius', 'max_request_ttl_s', 'executor_timeout_s', 'approval_required',
             'approvers', 'approvals_dir', 'contract_path', 'workload_cover', 'min_cover_workloads')
    p = ['policy.%s is not a known field' % k for k in sorted(c) if k not in known]
    pr = c.get('principals')
    if not isinstance(pr, list) or not pr or any(not schemas.REF_ID_RE.fullmatch(str(x)) for x in pr):
        p.append('policy.principals must be a non-empty list of ids')
        pr = []
    cat, cv2 = c.get('catalogue'), catalogue_v2()
    if not isinstance(cat, dict) or cat.get('version') != CATALOGUE_VERSION or cat.get('sha256') != cv2['sha256']:
        p.append('policy.catalogue must pin %s sha256 %s (the arena catalogue v2 mirror)' % (CATALOGUE_VERSION, cv2['sha256'][:12]))
    if not pol._int(c.get('blast_radius'), 'max_pods_affected', 1, 1000) or set(c.get('blast_radius') or {}) != {'max_pods_affected'}:
        p.append('policy.blast_radius is {max_pods_affected 1..1000}')
    if not pol._int(c, 'max_request_ttl_s', 1, schemas.MAX_TTL_S) or not pol._int(c, 'executor_timeout_s', 1, 300):
        p.append('policy.max_request_ttl_s (1..%d) and executor_timeout_s (1..300) are required' % schemas.MAX_TTL_S)
    ar = c.get('approval_required')
    if not isinstance(ar, list) or len(set(ar)) != len(ar) or not set(ar) <= set(GRANT_VERBS):
        p.append('policy.approval_required must be a distinct subset of %s (may be empty)' % sorted(GRANT_VERBS))
    elif ar:
        ap = c.get('approvers')
        if not isinstance(ap, list) or not ap or any(not schemas.REF_ID_RE.fullmatch(str(x)) for x in ap):
            p.append('policy.approval_required needs a non-empty approvers list of ids')
        elif set(ap) & set(pr):
            p.append('policy.approvers must be disjoint from request principals (a Brain cannot approve itself)')
        if not os.path.isabs(str(c.get('approvals_dir'))):
            p.append('policy.approval_required needs an absolute approvals_dir')
    if 'contract_path' in c and not os.path.isabs(str(c['contract_path'])):
        p.append('policy.contract_path must be absolute')
    cover = c.get('workload_cover')
    if cover not in COVERS:
        p.append('policy.workload_cover must be one of %s' % list(COVERS))
    elif cover == 'episode_superset':
        if not pol._int(c, 'min_cover_workloads', 2, 16):
            p.append('policy.min_cover_workloads (2..16) is required with episode_superset')
        elif g is not None and isinstance(g.get('workloads'), list):
            ws = g['workloads']
            if len(ws) < c['min_cover_workloads']:
                p.append('workloads: episode_superset needs the target plus non-target services (>= %d workloads, got %d)'
                         % (c['min_cover_workloads'], len(ws)))
            if [_workload_key(w) for w in ws] != sorted(_workload_key(w) for w in ws):
                p.append('workloads: episode_superset lists workloads in sorted order (the order must not reveal the target)')
    elif 'min_cover_workloads' in c:
        p.append('policy.min_cover_workloads applies to episode_superset only')
    return p


def build_grant(grant_id, experiment_id, episode, target, episode_workloads, verbs, contract_sha256, issued_at, ttl_s,
                allowed_lifecycle_states=('OBSERVATION', 'REMEDIATION'), budget=None, cooldown_s=300, max_mode='AUTO_RECOVER',
                in_episode_auto_remediation=False, issued_by='ops/factory/v2/connector', cover='episode_superset', notes=None):
    """A stamped I8 grant. With cover='episode_superset' the workloads are the target plus every non-target episode service,
    de-duplicated and sorted, so the granted set does not single out the target; with 'exact' only the target."""
    tw = {'kind': target['kind'], 'name': target['name']}
    ws = [tw] + [{'kind': w['kind'], 'name': w['name']} for w in episode_workloads] if cover == 'episode_superset' else [tw]
    ws = sorted({_workload_key(w): w for w in ws}.values(), key=_workload_key)
    rec = {'schema': SCHEMA, 'grant_id': grant_id, 'experiment_id': experiment_id, 'namespace': 'arena-' + episode,
           'workloads': ws, 'verbs': list(verbs),
           'budget': dict(budget or {'max_actions': 2, 'per_workload_max': 1}, scope='episode'), 'cooldown_s': cooldown_s,
           'ttl_s': ttl_s, 'allowed_lifecycle_states': list(allowed_lifecycle_states), 'max_mode': max_mode,
           'in_episode_auto_remediation': bool(in_episode_auto_remediation), 'contract_sha256': contract_sha256,
           'issued_at': schemas.iso(issued_at), 'expires_at': schemas.iso(issued_at + ttl_s), 'issued_by': issued_by}
    if notes:
        rec['notes'] = list(notes)
    return common.stamp(rec)


def problems(g, c):
    return validate_grant(g) + validate_policy(c, g)


def draft(delegation_path, decision, grant, policy):
    if not (isinstance(decision, dict) and decision.get('ref') and str(decision.get('text', '')).strip()):
        raise GrantRefused('the operator decision must be quoted verbatim with a ref')
    why = problems(grant, policy)
    if why:
        raise GrantRefused('; '.join(why))
    return common.stamp({'schema': ADOPTION_SCHEMA, 'status': 'DRAFT', 'delegation': grants._ref(delegation_path),
                         'decision': {'ref': decision['ref'], 'text': decision['text']}, 'grant': grant, 'policy': policy})


def adopt(draft_rec, review_path, out_dir):
    if draft_rec.get('schema') != ADOPTION_SCHEMA or draft_rec.get('status') != 'DRAFT' or not common.verify_stamp(draft_rec):
        raise GrantRefused('not an intact DRAFT %s record' % ADOPTION_SCHEMA)
    why = ref_problems(draft_rec['delegation'], 'delegation') + problems(draft_rec['grant'], draft_rec['policy'])
    if not review_path or not os.path.isfile(review_path):
        why.append('an independent review file is required')
    else:
        if os.path.abspath(review_path) == draft_rec['delegation']['path']:
            why.append('the review cannot be the delegation message')
        why += ref_problems(grants._ref(review_path), 'review', draft_rec['content_sha256'])
    if why:
        raise GrantRefused('adopt refused: ' + '; '.join(why))
    rec = {k: v for k, v in draft_rec.items() if k != 'content_sha256'}
    rec.update(status='ADOPTED', draft_sha256=draft_rec['content_sha256'], review=grants._ref(review_path), adopted_at=common.utcnow())
    rec = common.stamp(rec)
    os.makedirs(out_dir, mode=0o700, exist_ok=True)
    dp = trust.dir_problems(os.path.abspath(out_dir), 'grants dir')
    if dp:
        raise GrantRefused('adopt refused: ' + '; '.join(dp))
    path = os.path.join(out_dir, 'GRANT-%s.json' % rec['grant']['content_sha256'][:16])
    try:
        common.write_once(path, rec)
    except FileExistsError:
        raise GrantRefused('%s already exists (write once)' % path)
    return path


def load(path):
    """(adoption record, problems). problems == [] means the grant binds (time, contract and lifecycle are checked per request)."""
    try:
        data, st = trust.read_bytes(path, MAX_GRANT_BYTES, 'grant file')
        rec = json.loads(data.decode('utf-8'))
    except (trust.Untrusted, ValueError, UnicodeDecodeError) as e:
        return None, ['grant unreadable or untrusted: %s' % e]
    if not isinstance(rec, dict) or rec.get('schema') != ADOPTION_SCHEMA or rec.get('status') != 'ADOPTED':
        return rec, ['not an ADOPTED %s record' % ADOPTION_SCHEMA]
    p = [] if common.verify_stamp(rec) else ['content_sha256 does not verify (edited)']
    if st.st_mode & 0o777 != 0o444:
        p.append('grant file is not a regular 0444 file')
    p += ref_problems(rec.get('delegation'), 'delegation')
    p += ref_problems(rec.get('review'), 'review', rec.get('draft_sha256', ''))
    p += problems(rec.get('grant'), rec.get('policy'))
    return rec, p


def ref_problems(ref, what, draft_sha=None):
    """The delegation / review a grant names, re-hashed from trusted bytes (owner, mode, regular, bounded). A review must
    also start with the exact first line and name the draft sha256."""
    if not isinstance(ref, dict) or not isinstance(ref.get('path'), str):
        return ['%s reference missing' % what]
    try:
        data, _ = trust.read_bytes(ref['path'], MAX_EVIDENCE_BYTES, what)
    except trust.Untrusted as e:
        return [str(e)]
    if hashlib.sha256(data).hexdigest() != ref.get('sha256'):
        return ['%s does not re-hash to %s' % (what, str(ref.get('sha256'))[:12])]
    if draft_sha is None:
        return []
    text = data.decode('utf-8', errors='replace')
    p = []
    if text.split('\n', 1)[0].rstrip('\r') != grants.REVIEW_FIRST_LINE:
        p.append('review first line is not %r' % grants.REVIEW_FIRST_LINE)
    if not draft_sha or draft_sha not in text:
        p.append('review does not name the draft sha256')
    return p


def find(grants_dir, namespace):
    """[(path, record, problems)] for every GRANT-*.json in grants_dir whose grant names this namespace (bounded, sorted)."""
    if not grants_dir or not os.path.isdir(grants_dir) or os.path.islink(grants_dir):
        return []
    out = []
    for n in sorted(os.listdir(grants_dir))[:MAX_GRANTS_SCANNED]:
        if not (n.startswith('GRANT-') and n.endswith('.json')):
            continue
        path = os.path.join(grants_dir, n)
        rec, p = load(path)
        if isinstance(rec, dict) and isinstance(rec.get('grant'), dict) and rec['grant'].get('namespace') == namespace:
            out.append((path, rec, p))
    return out


def ref(rec):
    """Brain-visible identity only (no workloads, states, contract path, approvers)."""
    return {'grant_id': rec['grant']['grant_id'], 'grant_sha256': rec['grant']['content_sha256'],
            'adoption_sha256': rec['content_sha256']}


def granted(g, kind, name, verb):
    return verb in g['verbs'] and kind in VERB_KINDS.get(verb, ()) and any(
        w['kind'] == kind and w['name'] == name for w in g['workloads'])


def op_problems(rec, op, now=None, lifecycle_state=None):
    """Executor-side defense in depth: an op in an experiment namespace needs a verifying ADOPTED grant that names this namespace,
    this exact workload and this verb, the verb must execute under catalogue v2 (restart is observe_only: never), the grant must
    be inside issued_at..expires_at at `now`, and the experiment's current lifecycle_state (re-read by the engine just before
    execution) must be a granted state."""
    if not isinstance(rec, dict) or rec.get('schema') != ADOPTION_SCHEMA or rec.get('status') != 'ADOPTED' \
            or not common.verify_stamp(rec) or problems(rec.get('grant'), rec.get('policy')):
        return ['no intact ADOPTED grant']
    g = rec['grant']
    verb = OP_TO_ACTION.get(op.get('op'))
    p = []
    if verb is None or not GRANT_VERBS.get(verb, {}).get('executes') or not GRANT_VERBS[verb]['cluster']:
        p.append('op %r is not executable under %s' % (op.get('op'), CATALOGUE_VERSION))
    if op.get('namespace') != g['namespace']:
        p.append('namespace is not the granted experiment namespace')
    if not granted(g, op.get('kind', 'deployment'), op.get('name'), verb):
        p.append('workload/verb not granted')
    if not isinstance(now, (int, float)) or isinstance(now, bool):
        p.append('no clock reading')
    else:
        p += time_problems(g, now)
    if lifecycle_state not in g['allowed_lifecycle_states'] or lifecycle_state not in GRANTABLE_STATES:
        p.append('the experiment lifecycle state is not granted')
    return p


# ------------------------------------------------------------------------------------------------- experiment state (read only)
def validate_evidence_identity(ei):
    """The I9 fields the connector binds to ([] = usable): seed, case_id, contract_sha256, episode_id."""
    if not isinstance(ei, dict):
        return ['evidence identity must be an object']
    p = []
    if not isinstance(ei.get('seed'), int) or isinstance(ei.get('seed'), bool):
        p.append('evidence_identity.seed must be an integer')
    for k in ('case_id', 'episode_id'):
        if not isinstance(ei.get(k), str) or not _v.NAME_RE.match(ei[k]):
            p.append('evidence_identity.%s must be an id' % k)
    if not SHA_RE.fullmatch(str(ei.get('contract_sha256'))):
        p.append('evidence_identity.contract_sha256 must be a sha256')
    return p


class ExperimentView:
    """state(experiment_id) -> {lifecycle_state, factory_auto_remediation (True/False/None = unknown), evidence_identity}.
    Raises on any read failure (the engine fails closed)."""

    def state(self, experiment_id):
        raise NotImplementedError


class FakeExperimentView(ExperimentView):
    def __init__(self, states=None):
        self.states = states or {}

    def state(self, experiment_id):
        s = self.states.get(experiment_id)
        if s is None:
            raise LookupError('no such experiment')
        return dict(s)


class RunDirExperimentView(ExperimentView):
    """<root>/<experiment_id>/ holds, all read through trust.py (owner, mode, regular, bounded, no symlinks; directories too):
      EVENTS.jsonl          lifecycle.v1 hash-chained event log, read ONCE and verified from those bytes (a trailing partial line
                            from the live writer is ignored); the last PHASE_ENTER is the state, RUN_END the terminal outcome;
      EVIDENCE-IDENTITY.json I9 evidence-identity.v1 (iface.identity.validate);
      WORLD-PROFILE.json     I1 world-profile.v2 (iface.world.validate_profile): services [{kind, name}] = the episode's actual
                            services, which an episode_superset cover must be a subset of.
    No writer, no cluster access."""

    def __init__(self, root):
        self.root = root

    def _dir(self, xid):
        if not common.ID_RE.fullmatch(str(xid)):
            raise LookupError('bad experiment id')
        for d, what in ((self.root, 'experiment_runs_dir'), (os.path.join(self.root, xid), 'experiment run dir')):
            dp = trust.dir_problems(d, what)
            if dp:
                raise trust.Untrusted('; '.join(dp))
        return os.path.join(self.root, xid)

    def state(self, experiment_id):
        from ..iface import world as i1
        d = self._dir(experiment_id)
        data, _ = trust.read_bytes(os.path.join(d, 'EVENTS.jsonl'), MAX_EVIDENCE_BYTES, 'EVENTS.jsonl')
        lines = data.decode('utf-8', errors='replace').split('\n')[:-1]   # drop the trailing (possibly partial) segment
        prev, seq, state, mode = '0' * 64, 0, 'CREATED', None
        for line in lines:
            try:
                e = json.loads(line)
            except ValueError:
                raise LookupError('lifecycle event log is not JSON lines')
            if e.get('prev') != prev or e.get('seq') != seq + 1 or \
                    common.sha256_obj({k: v for k, v in e.items() if k != 'sha256'}) != e.get('sha256'):
                raise LookupError('lifecycle event log does not verify')
            prev, seq = e['sha256'], e['seq']
            if e.get('kind') == 'RUN_START':
                mode = e.get('factory_auto_remediation') if isinstance(e.get('factory_auto_remediation'), bool) else None
            elif e.get('kind') == 'PHASE_ENTER':
                state = e.get('phase')
            elif e.get('kind') == 'RUN_END':
                state = e.get('outcome') if e.get('outcome') in lifecycle.TERMINAL else 'FAILED'
        ei = trust.read_json(os.path.join(d, 'EVIDENCE-IDENTITY.json'), MAX_EVIDENCE_BYTES, 'EVIDENCE-IDENTITY.json')
        vp = i9.validate(ei)
        if vp:
            raise LookupError('EVIDENCE-IDENTITY.json is not a valid %s (%s)' % (EVIDENCE_IDENTITY_SCHEMA, vp[0]))
        wp = trust.read_json(os.path.join(d, 'WORLD-PROFILE.json'), MAX_EVIDENCE_BYTES, 'WORLD-PROFILE.json')
        vp = i1.validate_profile(wp)
        if vp:
            raise LookupError('WORLD-PROFILE.json is not a valid %s (%s)' % (i1.PROFILE_SCHEMA, vp[0]))
        return {'lifecycle_state': state, 'factory_auto_remediation': mode, 'evidence_identity': ei,
                'services': [{'kind': x['kind'], 'name': x['name']} for x in wp['services']]}


def cover_problems(g, services):
    """m3: every granted workload must be one of the episode's actual services (the experiment view's services list)."""
    if not isinstance(services, list) or not services:
        return ['the episode service list is unavailable']
    have = {(x.get('kind'), x.get('name')) for x in services if isinstance(x, dict)}
    extra = [w for w in g['workloads'] if (w['kind'], w['name']) not in have]
    return ['%d granted workload(s) are not services of the episode' % len(extra)] if extra else []


# ------------------------------------------------------------------------------------------------- per-request assessment
def contract_problems(rec, evidence_identity):
    """The grant's contract_sha256 (= scientific_sha256) must be the running experiment's I9 contract_sha256 and, with
    policy.contract_path, the scientific_sha256 recomputed from the frozen contract file."""
    g, c, p = rec['grant'], rec['policy'], []
    if (evidence_identity or {}).get('contract_sha256') != g['contract_sha256']:
        p.append('the running experiment contract_sha256 is not the grant-pinned %s' % g['contract_sha256'][:12])
    if 'contract_path' in c:
        try:
            doc = trust.read_json(c['contract_path'], MAX_EVIDENCE_BYTES, 'contract file')
            if not isinstance(doc, dict) or doc.get('scientific_sha256') != g['contract_sha256'] \
                    or i4.scientific_sha256(doc) != g['contract_sha256']:
                p.append('the contract file scientific_sha256 is not the grant-pinned contract_sha256')
        except trust.Untrusted as e:
            p.append('the contract file is unreadable or untrusted (%s)' % e)
    return p


def time_problems(g, now, deadline=None):
    ia, xa = schemas.parse_ts(g['issued_at']), schemas.parse_ts(g['expires_at'])
    if now < ia:
        return ['the grant is not valid before %s' % g['issued_at']]
    if now >= xa:
        return ['the grant expired at %s' % g['expires_at']]
    if deadline is not None and deadline > xa:
        return ['the request outlives the grant (expires %s)' % g['expires_at']]
    return []


# ------------------------------------------------------------------------------------------------- RBAC (generated, never applied)
def rbac_manifest(rec, sa_namespace='odys-connector', sa_name='odys-remediation-connector'):
    """Namespace- and workload-scoped ServiceAccount/Role/RoleBinding YAML for exactly this grant. GENERATED ONLY: never applied
    by the connector. rollback (rollout undo) gets get+patch on each named deployment plus list on replicasets (list cannot be
    name-scoped); observe_only and record-only verbs get read only. RBAC has no TTL: whoever applies it must remove it at
    expires_at (stated in the header)."""
    g = rec['grant']
    ns = g['namespace']
    name = ('%s-%s' % (sa_name, g['content_sha256'][:12]))[:63]
    patch = 'rollback' in g['verbs'] and GRANT_VERBS['rollback']['executes']
    out = ['# GENERATED from %s %s (grant sha256 %s, adoption sha256 %s) for experiment %s.'
           % (SCHEMA, g['grant_id'], g['content_sha256'], rec['content_sha256'], g['experiment_id']),
           '# Valid %s .. %s only; contract scientific_sha256 %s. Review and apply out of band, and DELETE at expires_at;'
           % (g['issued_at'], g['expires_at'], g['contract_sha256']),
           '# the connector never applies it.',
           'apiVersion: v1', 'kind: ServiceAccount', 'metadata:', '  name: %s' % sa_name, '  namespace: %s' % sa_namespace,
           '---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: Role', 'metadata:', '  name: %s' % name,
           '  namespace: %s' % ns, '  annotations:', '    odys.factory.v2/grant-sha256: "%s"' % g['content_sha256'],
           '    odys.factory.v2/expires-at: "%s"' % g['expires_at'], 'rules:']
    for w in sorted(g['workloads'], key=_workload_key):
        verbs = ['get'] + (['patch'] if patch and w['kind'] == 'deployment' else [])
        out += ['- apiGroups: ["apps"]', '  resources: ["%ss"]' % w['kind'], '  resourceNames: ["%s"]' % w['name'],
                '  verbs: [%s]' % ', '.join('"%s"' % v for v in verbs)]
    if patch and any(w['kind'] == 'deployment' for w in g['workloads']):
        out += ['- apiGroups: ["apps"]', '  resources: ["replicasets"]', '  verbs: ["list"]']
    out += ['---', 'apiVersion: rbac.authorization.k8s.io/v1', 'kind: RoleBinding', 'metadata:', '  name: %s' % name,
            '  namespace: %s' % ns, 'roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: %s}' % name,
            'subjects: [{kind: ServiceAccount, name: %s, namespace: %s}]' % (sa_name, sa_namespace)]
    return '\n'.join(out) + '\n'
