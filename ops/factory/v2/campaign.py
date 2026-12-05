"""Episode helpers shared by the Factory's single-episode path (odys.factory.v2.campaign).

`odys run S|--all` is the one multi-episode path: local_env.execute starts one factory_cli child per scenario, and each
child plans and runs its episode through factory_episode. This module keeps what that path uses:
- entry_seed(campaign id, key): the outcome-blind seed of a candidate key (planner, local_seeds);
- episode_id(campaign id, key, attempt): a fresh episode id, so every attempt gets a new world namespace (factory_cli);
- gate_kwargs(inputs): the staged pre-injection gate of F02 / DC-1 v2 as prepare() keyword arguments (factory_cli);
- guard_safety_abort(record): a guard abort on a safety limit, terminal for the invocation (factory_cli).
The approved-campaign runner that used to live here (its plan, approval record, scope checks, supervisor and its own
result classification) is removed: nothing is approved to run an episode, and factory_cli.family_status credits results.
"""
import hashlib


def episode_id(campaign_id, key, attempt):
    """Fresh, opaque, deterministic per (campaign, episode key, attempt): a new world namespace for every attempt."""
    return 'ep-' + hashlib.sha256(('%s|%s|%d' % (campaign_id, key, attempt)).encode()).hexdigest()[:20]


def gate_kwargs(item):
    """The run-level pre-injection gate of a plan item (Path A / DC-1 v2, rules/f02_path_a.py) as prepare() keyword arguments;
    {} for every other item, so every other prepare call is unchanged."""
    if not (item.get('pre_injection_gate') or item.get('pre_injection_gate_sha256')):
        return {}
    return {'pre_injection_gate': item.get('pre_injection_gate'), 'pre_injection_gate_sha256': item.get('pre_injection_gate_sha256')}


def guard_safety_abort(rec):
    """The guard's own abort reason when it aborted the episode on a safety limit (a ceiling breach, memory or disk floor,
    wall clock), else None. Such an abort is terminal for the whole invocation, whatever the cleanup: retrying would start
    another bounded fault experiment automatically right after a safety stop (ep-5e00006a5e5e5e5e5e5e). An operator STOP
    is reported separately (outcome STOPPED) and is terminal as well."""
    v = (rec or {}).get('verdict') or {}
    if v.get('guard_outcome') == 'ABORTED':
        return 'the guard aborted the episode on a safety limit (%s)' % ', '.join(v.get('failures') or ['guard ABORTED'])
    return None


SEED_VERSION = 'odys.factory.v2.campaign-seed.v1'


def entry_seed(campaign_id, key):
    """Deterministic, outcome-blind seed per (campaign, entry): fixed before any world exists; the planner runs factory-plan with it."""
    return int.from_bytes(hashlib.sha256(('%s|%s|%s' % (SEED_VERSION, campaign_id, key)).encode()).digest()[:8], 'big') >> 1
