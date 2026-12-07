"""ODYS telemetry is kept apart from the world's: the Brain can never observe ODYS in its input view (stdlib + PyYAML;
synthetic views, no network, no cluster).

(a) the selectors of the Brain's input cannot match an odys_* series or the odys-self job: the world's scrape job keeps
    only arena-* namespaces (arena-observability dropped) and arena-owned pods, the episode telemetry query selects one
    arena namespace and exactly the BrainView metric families, and none of those families is an ODYS family;
(b) a world view that carries ODYS series and ODYS spans: the Brain's decisions are unchanged by the odys_* series, and
    no span of ODYS's trace store can become a BrainView span (its service name is refused by the projector rule);
(c) ODYS's scrape job and trace store are disjoint from the world's: another job, another Prometheus, a loopback target,
    and a trace directory under ODYS's own run output, never the arena trace sink or the evidence pack the Brain reads.

    python3 -I -B factory/tests/test_self_observability_separation.py
"""
import copy
import glob
import json
import os
import re
import sys
import tempfile
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
REPO = os.path.dirname(os.path.dirname(HERE))
for p in (REPO, os.path.join(REPO, 'apps', 'odys-brain'), os.path.join(REPO, 'apps', 'odys-brain', 'tests'),
          os.path.join(REPO, 'contracts')):
    if p not in sys.path:
        sys.path.insert(0, p)

import yaml  # noqa: E402

from factory import self_metrics as sm, self_observability as so, self_traces as st  # noqa: E402
import synth  # noqa: E402
from odys_brain.decide import decide  # noqa: E402
from odys_brain.view import View, leakage_problems  # noqa: E402

BRAINVIEW = os.path.join(REPO, 'arena', 'internal', 'brainview')
WORLD_SCRAPE = os.path.join(REPO, 'infra', 'arena-observability', 'configmap.yaml')
SELF_SCRAPE = os.path.join(REPO, 'infra', 'odys-observability', 'prometheus-odys-self.yaml')
EPISODE_QUERY = os.path.join(REPO, 'arena', 'internal', 'liveworld', 'episode_finalize_cli.go')


def read(p):
    with open(p) as fh:
        return fh.read()


def brainview_metric_families():
    """The metric families the BrainView projector keeps (arena/internal/brainview/metrics.go metricFamilies)."""
    src = read(os.path.join(BRAINVIEW, 'metrics.go'))
    block = src[src.index('var metricFamilies = map[string]metricFamily{'):]
    block = block[:block.index('\n}\n')]
    return set(re.findall(r'^\s*"([a-z_]+)":\s*\{', block, re.M))


def brainview_service_pattern():
    """The projector's service-name rule (vocab.go serviceNamePattern), as a Python regex (the same RE2 subset)."""
    m = re.search(r'serviceNamePattern\s*=\s*regexp\.MustCompile\(`([^`]+)`\)', read(os.path.join(BRAINVIEW, 'vocab.go')))
    return re.compile(m.group(1))


def world_job():
    doc = yaml.safe_load(read(WORLD_SCRAPE))
    prom = yaml.safe_load(doc['data']['prometheus.yml'])
    return prom['scrape_configs']


class Selectors(unittest.TestCase):
    """(a) the Brain's input selectors cannot match an ODYS series or the odys-self job."""

    def test_no_brainview_family_is_an_odys_family(self):
        fams = brainview_metric_families()
        self.assertGreaterEqual(len(fams), 10)
        self.assertFalse({f for f in fams if f.startswith('odys_')})
        for name in sm.FAMILIES:
            for series in (name, name + '_bucket', name + '_sum', name + '_count'):
                self.assertNotIn(series, fams)
                self.assertFalse(any(series == f + s for f in fams for s in ('', '_bucket', '_sum', '_count')))
        for keep in ('odys_anomaly_score', 'odys_model_abstain', 'odys_model_window_end_seconds'):
            self.assertNotIn(keep, fams)

    def test_the_world_scrape_job_keeps_only_arena_namespaces_and_arena_owned_pods(self):
        jobs = world_job()
        self.assertEqual([j['job_name'] for j in jobs], ['arena-node'])
        rules = jobs[0]['relabel_configs']
        keep_ns = [r for r in rules if r.get('action') == 'keep' and r['source_labels'] == ['__meta_kubernetes_namespace']]
        drop_ns = [r for r in rules if r.get('action') == 'drop' and r['source_labels'] == ['__meta_kubernetes_namespace']]
        owned = [r for r in rules if r.get('action') == 'keep' and
                 r['source_labels'] == ['__meta_kubernetes_pod_label_arena_aiops_owned']]
        self.assertEqual([r['regex'] for r in keep_ns], ['arena-.+'])
        self.assertEqual([r['regex'] for r in drop_ns], ['arena-observability'])
        self.assertEqual([r['regex'] for r in owned], ['true'])
        self.assertNotIn('static_configs', jobs[0])

    def test_the_episode_query_selects_one_arena_namespace_and_the_brainview_families(self):
        src = read(EPISODE_QUERY)
        fn = src[src.index('func boundedEpisodeTelemetryQuery('):]
        fn = fn[:fn.index('\n}\n')]
        self.assertIn('brainview.MetricSeriesNames()', fn)
        self.assertIn('{namespace="%s",__name__=~"%s"}', fn)
        self.assertNotIn('odys', fn.lower().replace('odys_contracts', ''))


class BrainInput(unittest.TestCase):
    """(b) a world view carrying ODYS series and ODYS spans."""

    def polluted(self, raw):
        dirty = copy.deepcopy(raw)
        smp = [{'at': synth.iso(synth.T0 + 15 * i), 'value': 100.0 + i} for i in range(synth.N)]
        for name in sm.FAMILIES:                      # every ODYS family, even under a world service's label
            for svc in ('svc-001', 'svc-002', 'odys'):
                dirty['metrics'].append({'name': name, 'service': svc, 'samples': smp})
        dirty['metrics'].append({'name': 'odys_anomaly_score', 'service': 'svc-001', 'samples': smp})
        return dirty

    def test_odys_series_in_a_world_view_change_no_brain_decision(self):
        for scen in ('db', 'deploy', 'crash', 'healthy'):
            raw = json.loads(synth.dumps(synth.build(scen)))
            sha = 'a' * 64           # the same view identity: only the content differs
            clean = decide(View(raw, sha), {}, data_state='SYNTHETIC', episode_ref='ep-syn')[:2]
            dirty = decide(View(self.polluted(raw), sha), {}, data_state='SYNTHETIC', episode_ref='ep-syn')[:2]
            self.assertEqual(json.dumps(clean, sort_keys=True), json.dumps(dirty, sort_keys=True), scen)

    def test_a_view_carrying_odys_series_is_refused_before_any_decision(self):
        """Not naming alone: the Brain's pre-decision check refuses a view with any odys_* series (the projector keeps only
        the world's scrape job, so such a view was not built by it)."""
        for scen in ('db', 'healthy'):
            raw = json.loads(synth.dumps(synth.build(scen)))
            self.assertEqual([x for x in leakage_problems(raw) if 'ODYS self-telemetry' in x], [], scen)
            bad = [x for x in leakage_problems(self.polluted(raw)) if 'ODYS self-telemetry' in x]
            self.assertEqual(len(bad), 1, scen)
            self.assertIn('odys_anomaly_score', bad[0])

    def test_no_span_of_the_odys_trace_store_can_become_a_brainview_span(self):
        """The projector keeps a span only when resource service.name matches its service rule; ODYS's resource name
        never does, so even an ODYS span that reached the world's trace backend would be dropped from the BrainView."""
        pat = brainview_service_pattern()
        self.assertIsNone(pat.fullmatch(st.SERVICE_NAME))
        for world in ('svc-001', 'ds-000', 'mq-000'):
            self.assertIsNotNone(pat.fullmatch(world))
        tr = st.Trace('inc-separation-test')
        tr.add('a', 'odys.stage.decision', 1.0, 2.0, {'decision_id': 'd'})
        with tempfile.TemporaryDirectory() as d:
            spans = st.read(st.write(d, tr))
            doc = json.loads(read(glob.glob(os.path.join(d, '*.json'))[0]))
        services = [a['value']['stringValue'] for rs in doc['resourceSpans'] for a in rs['resource']['attributes']
                    if a['key'] == 'service.name']
        self.assertEqual(services, [st.SERVICE_NAME])
        self.assertTrue(spans)
        kept = [s for s in spans if pat.fullmatch(services[0])]
        self.assertEqual(kept, [])


class Stores(unittest.TestCase):
    """(c) ODYS's scrape job and trace store are disjoint from the world's."""

    def test_the_odys_self_job_is_another_job_on_a_loopback_target(self):
        doc = yaml.safe_load(read(SELF_SCRAPE))
        jobs = doc['scrape_configs']
        self.assertEqual([j['job_name'] for j in jobs], ['odys-self'])
        self.assertNotIn('kubernetes_sd_configs', jobs[0])
        targets = [t for sc in jobs[0]['static_configs'] for t in sc['targets']]
        self.assertTrue(targets and all(t.startswith('127.0.0.1:') for t in targets), targets)
        self.assertNotIn('odys-self', [j['job_name'] for j in world_job()])
        world = yaml.safe_load(read(WORLD_SCRAPE))
        self.assertEqual(world['metadata']['namespace'], 'arena-observability')
        self.assertNotIn('arena', json.dumps(doc).replace('arena-observability', '').replace('arena-node', '').replace(
            'arena_aiops_owned', '').replace('arena-*', '').replace('arena/internal', ''))

    def test_the_trace_store_is_under_odys_run_output_never_the_world_or_the_brain_input(self):
        run = os.path.join(tempfile.gettempdir(), 'post', 'run')
        store = os.path.join(run, so.TELEMETRY_DIR, so.TRACES_DIR)
        self.assertTrue(store.startswith(run + os.sep))
        evidence = os.path.join(os.path.dirname(run), 'evidence', 'brain')
        self.assertFalse(os.path.commonpath([store, evidence]) == evidence)
        # the arena trace sink writes OTLP of the world's pods; nothing of ODYS names it
        for p in ('self_observability.py', 'self_traces.py', 'self_metrics.py'):
            src = read(os.path.join(REPO, 'factory', p))
            self.assertNotIn('arena-trace-sink', src)
            self.assertNotIn('tracesink', src)

    def test_conformance_reading_skips_odys_own_output(self):
        with tempfile.TemporaryDirectory() as d:
            os.makedirs(os.path.join(d, 'run', so.TELEMETRY_DIR))
            with open(os.path.join(d, 'run', so.TELEMETRY_DIR, 'CONFORMANCE.json'), 'w') as fh:
                json.dump({'schema': 'odys.conformance.v1', 'violations': [{}]}, fh)
            self.assertEqual(so.conformance_files(d), [])


if __name__ == '__main__':
    unittest.main()
