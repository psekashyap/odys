"""I9 odys.factory.v2.evidence-identity.v1: the identity chain of one experiment's evidence, written by the lead driver.

Field names follow the seed ledger (seeds.py SeedLedger._append / claim: seed, case_id, domain_sha256, grant_id, partition, the
event's own sha256): it links the seed claim and consumption events to the plan, the frozen contract (contract_sha256 = its
scientific_sha256), the executor config, the episode, every stage seal (stage -> sha256 of its SHA256SUMS) and the I6 result.
It records a ledger reference only; it never writes the seed ledger.
"""
from .. import common
from . import _v

SCHEMA = common.schema('evidence-identity')
LEDGER_SCHEMA = common.schema('seed-ledger')   # = seeds.LEDGER_SCHEMA (tested)

REQUIRED = {
    'schema': _v.Const(SCHEMA), 'identity_id': _v.Str(_v.NAME_RE), 'seed': _v.Int(0), 'case_id': _v.Str(_v.NAME_RE),
    'domain_sha256': _v.Sha(), 'plan_sha256': _v.Sha(), 'contract_sha256': _v.Sha(), 'executor_config_sha256': _v.Sha(),
    'episode_id': _v.Str(_v.NAME_RE), 'stage_seals': _v.Map(_v.Sha(), _v.NAME_RE, 1, 64),
    'evaluation_result_sha256': _v.Nullable(_v.Sha()),
    'seed_ledger': _v.Obj({'schema': _v.Const(LEDGER_SCHEMA), 'grant_id': _v.Str(_v.NAME_RE), 'partition': _v.Int(0),
                           'claim_event_sha256': _v.Sha(), 'consume_event_sha256': _v.Nullable(_v.Sha())}),
    'recorded_at': _v.Ts(), 'content_sha256': _v.Sha()}
OPTIONAL = {'notes': _v.List(_v.Str(), 0, 64)}
SPEC = _v.Obj(REQUIRED, OPTIONAL)


def _rules(r, out):
    _v.stamp_rule(r, out)
    if r['evaluation_result_sha256'] is not None and r['seed_ledger']['consume_event_sha256'] is None:
        out.append('seed_ledger.consume_event_sha256: an evaluated episode references its CONSUME event')


def validate(obj):
    return _v.run(SPEC, obj, _rules)


def example():
    from . import contract, evaluation
    c = contract.example_frozen()
    rec = {'schema': SCHEMA, 'identity_id': 'small-sparse-s4711.F04.c1.identity', 'seed': 4711, 'case_id': 'v2-f04-case-0001',
           'domain_sha256': '0' * 63 + '1', 'plan_sha256': 'f' * 64, 'contract_sha256': c['scientific_sha256'],
           'executor_config_sha256': c['executor']['sha256'], 'episode_id': 'ep-0123456789abcdef0123',
           'stage_seals': {'gate-a': 'c' * 64, 'episode': 'd' * 64}, 'evaluation_result_sha256': evaluation.example()['content_sha256'],
           'seed_ledger': {'schema': LEDGER_SCHEMA, 'grant_id': 'v2-fo-f04-1', 'partition': 3, 'claim_event_sha256': '3' * 64,
                           'consume_event_sha256': '4' * 64},
           'recorded_at': '2026-11-04T11:30:00Z'}
    return common.stamp(rec)


EXAMPLES = {SCHEMA: example}
SPECS = {SCHEMA: SPEC}
