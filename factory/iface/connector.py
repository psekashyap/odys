"""I8 odys.factory.v2.experiment-remediation-grant.v1 (new) + the existing brain-request.v1 / brain-response.v1 (by reference).

The Brain contract stays connector/schemas.py: REQUEST_SCHEMA / RESPONSE_SCHEMA / validate_request are re-exported here, never
redefined. The grant is the separate, least-privilege policy class for ONE experiment's world namespace (plan E1): experiment_id
(schemas.EXP_RE), namespace ^arena-ep- (a DNS label), the exact workloads {kind (schemas.WORKLOAD_KINDS), name}, verbs from the
Brain action allowlist (schemas.ACTIONS), an episode-scoped budget, cooldown_s, ttl_s and expires_at = issued_at + ttl_s, the
lifecycle phases in which a request may act (lifecycle.PHASES, at most OBSERVATION / REMEDIATION; 1.1 removed
RECOVERY_EVALUATION so that no action overlaps the independent evaluation), and
contract_sha256 (= the contract's scientific_sha256). max_mode bounds the connector mode (schemas.MODES); when the episode's own
FACTORY_AUTO_REMEDIATION is true the connector is SHADOW-only (in_episode_auto_remediation true -> max_mode OBSERVE | SHADOW).
"""
import re

from .. import common
from ..connector import schemas
from . import _v

SCHEMA = common.schema('experiment-remediation-grant')
REQUEST_SCHEMA = schemas.REQUEST_SCHEMA
RESPONSE_SCHEMA = schemas.RESPONSE_SCHEMA
validate_request = schemas.validate_request
NAMESPACE_RE = re.compile(r'^arena-ep-[a-z0-9]([a-z0-9-]{0,52}[a-z0-9])?$')
# A subset of lifecycle.PHASES (tested). 1.1 TIGHTENING (REVIEW-CONNECTOR-GEN-E-e8934d7): RECOVERY_EVALUATION removed, so no
# action can overlap the independent evaluation.
GRANT_STATES = ('OBSERVATION', 'REMEDIATION')
MAX_GRANT_TTL_S = 7200   # the 3599 s observation window plus recovery and evaluation; least privilege

REQUIRED = {
    'schema': _v.Const(SCHEMA), 'grant_id': _v.Str(_v.NAME_RE), 'experiment_id': _v.Str(schemas.EXP_RE),
    'namespace': _v.Str(NAMESPACE_RE),
    'workloads': _v.List(_v.Obj({'kind': _v.Enum(*schemas.WORKLOAD_KINDS), 'name': _v.Str(_v.DNS_RE)}), 1, 16),
    'verbs': _v.List(_v.Enum(*schemas.ACTIONS), 1, len(schemas.ACTIONS)),
    'budget': _v.Obj({'max_actions': _v.Int(1, 100), 'per_workload_max': _v.Int(1, 100), 'scope': _v.Const('episode')}),
    'cooldown_s': _v.Int(0, 3600), 'ttl_s': _v.Int(1, MAX_GRANT_TTL_S),
    'allowed_lifecycle_states': _v.List(_v.Enum(*GRANT_STATES), 1, len(GRANT_STATES)),
    'max_mode': _v.Enum(*schemas.MODES), 'in_episode_auto_remediation': _v.Bool(),
    'contract_sha256': _v.Sha(), 'issued_at': _v.Ts(), 'expires_at': _v.Ts(), 'issued_by': _v.Str(), 'content_sha256': _v.Sha()}
OPTIONAL = {'notes': _v.List(_v.Str(), 0, 64)}
SPEC = _v.Obj(REQUIRED, OPTIONAL)


def _rules(g, out):
    _v.stamp_rule(g, out)
    if _v.ts_epoch(g['expires_at']) != _v.ts_epoch(g['issued_at']) + g['ttl_s']:
        out.append('expires_at: must be issued_at + ttl_s')
    w = [(x['kind'], x['name']) for x in g['workloads']]
    if len(set(w)) != len(w):
        out.append('workloads: each workload once')
    for k in ('verbs', 'allowed_lifecycle_states'):
        if len(set(g[k])) != len(g[k]):
            out.append('%s: each entry once' % k)
    if g['budget']['per_workload_max'] > g['budget']['max_actions']:
        out.append('budget.per_workload_max: exceeds max_actions')
    if g['in_episode_auto_remediation'] and g['max_mode'] == 'AUTO_RECOVER':
        out.append('max_mode: the connector is SHADOW-only while the episode runs its own FACTORY_AUTO_REMEDIATION')


def validate(obj):
    return _v.run(SPEC, obj, _rules)


def example():
    from . import contract
    rec = {'schema': SCHEMA, 'grant_id': 'grant-small-sparse-s4711-f04-c1', 'experiment_id': 'small-sparse-s4711.f04.c1',
           'namespace': 'arena-ep-0123456789abcdef0123', 'workloads': [{'kind': 'deployment', 'name': 'svc-orders'}],
           'verbs': ['restart', 'escalate'], 'budget': {'max_actions': 2, 'per_workload_max': 1, 'scope': 'episode'},
           'cooldown_s': 120, 'ttl_s': 3600, 'allowed_lifecycle_states': ['OBSERVATION', 'REMEDIATION'],
           'max_mode': 'SHADOW', 'in_episode_auto_remediation': True,
           'contract_sha256': contract.example_frozen()['scientific_sha256'], 'issued_at': '2026-11-04T10:12:00Z',
           'expires_at': '2026-11-04T11:12:00Z', 'issued_by': 'ops/factory/v2/connector (lead driver)'}
    return common.stamp(rec)


class BrainRequest:
    """Registry entry for the existing brain-request.v1 (connector/schemas.py; not redefined)."""
    SCHEMA = schemas.REQUEST_SCHEMA
    validate = staticmethod(schemas.validate_request)


EXAMPLES = {SCHEMA: example}
SPECS = {SCHEMA: SPEC}
