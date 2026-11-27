"""Remediation policy (FACTORY_AUTO_REMEDIATION) for the V2 lifecycle.

Two distinct things, never conflated:
  - EXPERIMENT-SAFETY RESTORATION (fault removal at TTL, bad-deploy rollback to the pinned digest, namespace destroy, STOP): always on,
    in both modes; owned by the backend's cleanup.
  - APPLICATION REMEDIATION (what an SRE/Brain would do to fix the application): only when FACTORY_AUTO_REMEDIATION=true, only after
    the fault effect has been observed for the scientific minimum, only with the catalogued action for the family, only inside the
    experiment's own world namespace.
Mode false = Brain-validation mode: the Factory never remediates; a separately authorized executor (not this module) may act.
The catalogue mirrors the Go arena/internal/remediation catalogue (same action names; version pinned below).
"""
from . import common, families

CATALOGUE_VERSION = 'odys.factory.v2.remediation-catalogue.v1'
# v2 mirrors Go arena.remediation-catalogue.v2 (REVIEW-RESTART-WORKLOAD-REMEDIATION-M3-r1 option 1): every family whose
# catalogued action is restart_workload is observe_only -- the decision is recorded and nothing is executed, because a rollout
# restart replaces the replicas-1 pod that holds the fault (DB5-010 TARGET_REPLACED -> INVALID). v1 stays the default.
CATALOGUE_VERSION_V2 = 'odys.factory.v2.remediation-catalogue.v2'
ARENA_CATALOGUE = {CATALOGUE_VERSION: 'arena.remediation-catalogue.v1', CATALOGUE_VERSION_V2: 'arena.remediation-catalogue.v2'}
OBSERVE_ONLY_REASON = 'OBSERVE_ONLY_EVIDENCE_PRESERVING'
ACTIONS = {
    'rollout_undo': {'kubectl': ['rollout', 'undo', 'deployment/{target}'], 'kind': 'application'},
    'restart_workload': {'kubectl': ['rollout', 'restart', 'deployment/{target}'], 'kind': 'application'},
    'platform_self_heal': {'kubectl': None, 'kind': 'observe_only'},
    'none': {'kubectl': None, 'kind': 'not_supported'},
}


def catalogue(version=CATALOGUE_VERSION):
    cat = {f: v['remediation'] for f, v in families.FAMILIES.items()}
    if version == CATALOGUE_VERSION:  # v1: unchanged object and sha256
        return {'version': CATALOGUE_VERSION, 'families': cat, 'actions': ACTIONS, 'sha256': common.sha256_obj([cat, ACTIONS])}
    if version != CATALOGUE_VERSION_V2:
        raise ValueError('unknown remediation catalogue version %r' % (version,))
    observe = sorted(f for f, a in cat.items() if a == 'restart_workload')
    return {'version': version, 'arena_catalogue': ARENA_CATALOGUE[version], 'families': cat, 'actions': ACTIONS,
            'observe_only': observe, 'sha256': common.sha256_obj([cat, ACTIONS, {'observe_only': observe}])}


class Policy:
    def __init__(self, min_effect_s=60, require_effect=True, catalogue_version=CATALOGUE_VERSION):
        self.min_effect_s, self.require_effect = min_effect_s, require_effect
        self.cat = catalogue(catalogue_version)
        self.observe_only = frozenset(self.cat.get('observe_only', ()))

    def decide(self, spec, observation, mode):
        base = {'catalogue': self.cat['version'], 'catalogue_sha256': self.cat['sha256'], 'mode': mode}
        if not mode:
            return dict(base, action=None, reason='MODE_DISABLED_BRAIN_VALIDATION')
        eff = (observation or {}).get('effect') or {}
        if self.require_effect and not eff.get('observed'):
            return dict(base, action=None, reason='NO_OBSERVED_EFFECT: nothing to remediate (fault did not manifest)')
        if (eff.get('observed_for_s') or 0) < self.min_effect_s:
            return dict(base, action=None, reason='EFFECT_WINDOW_INCOMPLETE: effect observed %.0f s < %d s scientific minimum' %
                        (eff.get('observed_for_s') or 0, self.min_effect_s))
        actions, targets, unsupported = [], [], []
        for s in spec['steps']:
            a = self.cat['families'].get(s['family'], 'none')
            if s['family'] in self.observe_only:
                unsupported.append({'step': s['step_id'], 'family': s['family'], 'action': a, 'execute': False,
                                    'reason': OBSERVE_ONLY_REASON})
            elif ACTIONS[a]['kind'] == 'application':
                actions.append(a)
                targets.append({'step': s['step_id'], 'action': a, 'target': s['target']})
            else:
                unsupported.append({'step': s['step_id'], 'family': s['family'], 'action': a})
        if not actions:
            if unsupported and all(u.get('reason') == OBSERVE_ONLY_REASON for u in unsupported):
                return dict(base, action=None, reason=OBSERVE_ONLY_REASON, observe_only=unsupported)
            return dict(base, action=None, reason='NOT_SUPPORTED: no catalogued application remediation for %s' %
                        [u['family'] for u in unsupported], observe_only=unsupported)
        return dict(base, action='+'.join(sorted(set(actions))), targets=targets, observe_only=unsupported,
                    reason='EFFECT_OBSERVED')
