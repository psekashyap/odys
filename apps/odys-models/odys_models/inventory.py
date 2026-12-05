"""The six SHADOW streams as declared by research/manifests/SIX-STREAM-INVENTORY.json (read-only, nothing hard-coded
that the inventory states: artifact paths, hashes, feature order, thresholds, direction, minimum window)."""
import re

from . import common

STREAM_IDS = ('M1', 'M2', 'M3', 'M4', 'M5-D01', 'M5-D02')
KIND = {'M1': 'RULES', 'M2': 'ISOLATION_FOREST', 'M3': 'AUTOENCODER', 'M4': 'GRADIENT_BOOSTED_TREES',
        'M5-D01': 'FITTED_FORMULA', 'M5-D02': 'FITTED_FORMULA'}
# The file each stream's adapter reads as its primary scoring artifact (native, non-pickle formats preferred).
SCORING_FILE = {'M1': 'detector.joblib', 'M2': 'detector.joblib', 'M3': 'autoencoder.json', 'M4': 'xgboost-model.json',
                'M5-D01': 'M5-D01-FITTED-MODEL.json', 'M5-D02': 'M5-D02-FITTED-MODEL.json'}
# Further files the adapter reads (each verified against the inventory's all_files hash before use).
SUPPORT_FILES = {'M1': ('pipeline.json', 'thresholds.json'), 'M2': ('pipeline.json', 'thresholds.json'),
                 'M3': ('pipeline.json', 'thresholds.json'), 'M4': ('pipeline.json', 'thresholds.json'),
                 'M5-D01': ('M5-D01-NORMALIZATION-STATE.json', 'M5-D01-FIXED-BASELINE.json', 'M5-D01-NORMALIZATION-PROVENANCE.json'),
                 'M5-D02': ('M5-D02-NORMALIZATION-STATE.json', 'M5-D02-FIXED-BASELINE.json', 'M5-D02-NORMALIZATION-PROVENANCE.json')}
OPERATING_FPR = '0.01'      # the inventory's 1 % train-OOF operating point; no threshold is re-fitted here
REQUIRED_INTERVAL_S = 5     # every stream was fitted on 15 s windows built from 5 s Prometheus scrapes
NAME_RE = re.compile(r'[^A-Za-z0-9._:/#+-]')


class StreamSpec:
    def __init__(self, raw):
        self.raw = raw
        self.stream_id = raw['stream']
        self.candidate_id = raw['frozen_candidate_id']
        # contract `name` pattern forbids '|' (M5 version labels); mapped to ':' (contract change request)
        self.candidate_name = NAME_RE.sub(':', self.candidate_id)[:128]
        self.kind = KIND[self.stream_id]
        self.direction = raw.get('direction', 'HIGHER_IS_MORE_ANOMALOUS')
        self.features = list(raw['features_ordered'])
        if len(self.features) != raw['n_features']:
            raise common.TrustError('FEATURE_CONTRACT_MISMATCH', '%s: n_features != len(features_ordered)' % self.stream_id)
        mw = raw.get('min_window_index')
        self.min_window_index = mw if isinstance(mw, int) else int(re.search(r'w=(\d+)', str(mw)).group(1))
        self.files = {k: v for k, v in raw['all_files'].items()}
        self.primary = {a['repo_path']: a['sha256'] for a in raw['primary_artifacts']}
        thr = raw.get('thresholds')
        if isinstance(thr, dict) and OPERATING_FPR in thr:
            self.threshold = {'defined': True, 'value': float(thr[OPERATING_FPR]['value']),
                              'source': '%s; 1%% train-OOF operating point (%s, realised FPR %.4f)' % (
                                  raw.get('threshold_source', 'inventory'), thr[OPERATING_FPR]['procedure'],
                                  thr[OPERATING_FPR]['realised_oof_fpr'])}
        else:
            self.threshold = {'defined': False, 'value': None, 'source': 'none fitted (M5 streams have no threshold): %s' % thr}
        self.contract_id = '%s.features' % (self.candidate_name if self.stream_id[:2] != 'M5' else '%s-%s' % (self.stream_id, raw.get('frozen_candidate_id', '').split('|')[1]))
        self.needs_numpy = self.stream_id in ('M1', 'M2', 'M3', 'M4')

    def file_path(self, name):
        return common.MODEL_ROOT + '/' + self.files[name]['repo_path']

    def file_entry(self, name):
        return self.files[name]

    @property
    def scoring_file(self):
        return SCORING_FILE[self.stream_id]


_SPECS = None


def load(path=None):
    """{stream_id: StreamSpec} in canonical order."""
    global _SPECS
    if path is None and _SPECS is not None:
        return _SPECS
    raw = common.read_json(path or common.INVENTORY)
    by = {s['stream']: StreamSpec(s) for s in raw['streams']}
    if tuple(by) != STREAM_IDS:
        raise common.TrustError('BUNDLE_TRUST_FAILED', 'inventory streams %r != %r' % (tuple(by), STREAM_IDS))
    if path is None:
        _SPECS = by
    return by
