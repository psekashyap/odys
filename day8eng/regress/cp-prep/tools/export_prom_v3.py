"""C12 versioned exporter (v3): export_prom_v2.py (D9-034) plus SCRAPE-TIMESTAMPS.json, the real scrape instant behind every
exported sample: timestamp(up{namespace}) over the same range and step, one series per scrape target (its job / instance / pod
labels; every series of a target is written by the same scrape). Q01 contract v2 bounds the recovery window's edge with these
instants instead of assuming each 5 s step holds a fresh scrape (Prometheus' lookback can hold an older one). The file is not
a metric family: SUMMARY.json, DERIVED.json and every <family>.json are byte-for-byte v2's, so DQ v4 reads the same export.
Usage: export_prom_v3.py NAMESPACE START_ISO END_ISO OUT_DIR KUBE_CONTEXT KUBE_SYSTEM_UID
Before anything is written, the kube-system namespace UID of KUBE_CONTEXT must equal KUBE_SYSTEM_UID (the bound
scientific environment); otherwise it exits 3 and creates nothing. It forwards on an ephemeral loopback port and exits 4,
creating nothing, unless its own port-forward is alive and ready. Export format is byte-for-byte that of export_prom.py:
Opens a temporary port-forward (127.0.0.1:19093), exports every series of the namespace over
[start-60s, end+60s] at 5 s, plus derived rates: front door, internal requests, first attempts,
retries, suppressed retries, errors by service, p95, queue depth, targets up."""
import datetime, json, os, re, signal, subprocess, sys, time, urllib.parse, urllib.request

if len(sys.argv) != 7:
    sys.exit('usage: export_prom_v3.py NAMESPACE START_ISO END_ISO OUT_DIR KUBE_CONTEXT KUBE_SYSTEM_UID')
NS, START, END, OUT, CTX, UID = sys.argv[1:7]
if not re.fullmatch(r'[A-Za-z0-9][A-Za-z0-9._@:-]{0,252}', CTX) or not re.fullmatch(r'[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}', UID):
    sys.exit('export_prom_v3: malformed kube context or kube-system UID')
_seen = subprocess.run(['kubectl', '--context', CTX, 'get', 'namespace', 'kube-system', '-o', 'jsonpath={.metadata.uid}'],
                       stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=60)
if _seen.returncode != 0 or _seen.stdout.strip() != UID:
    sys.stderr.write('export_prom_v3: REFUSED: context %s kube-system UID %r is not the bound environment %s\n' % (CTX, _seen.stdout.strip(), UID))
    sys.exit(3)
ts = lambda s: datetime.datetime.fromisoformat(s.replace('Z', '+00:00')).timestamp()
t0, t1 = ts(START) - 60, ts(END) + 60
def _free_port():
    import socket
    with socket.socket() as so:
        so.bind(('127.0.0.1', 0))
        return so.getsockname()[1]


PORT = _free_port()  # v2: an ephemeral loopback port, never a fixed one another forward could already hold
PROM = 'http://127.0.0.1:%d' % PORT


def get(path, **q):
    with urllib.request.urlopen(PROM + path + '?' + urllib.parse.urlencode(q, doseq=True), timeout=60) as h:
        return json.loads(h.read())


pf = subprocess.Popen(['kubectl', '--context', CTX, '-n', 'arena-observability', 'port-forward', 'svc/arena-prometheus', '%d:9090' % PORT],
                      stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, start_new_session=True)
try:
    ready = False
    for _ in range(30):
        try:
            if urllib.request.urlopen(PROM + '/-/ready', timeout=3).status == 200:
                ready = True
                break
        except Exception:
            time.sleep(1)
    if not ready or pf.poll() is not None:
        sys.stderr.write('export_prom_v3: REFUSED: own port-forward to %s Prometheus not ready (rc %r)\n' % (CTX, pf.poll()))
        sys.exit(4)
    os.makedirs(OUT)
    sel = '{namespace="%s"}' % NS
    names = sorted(get('/api/v1/label/__name__/values', **{'match[]': sel, 'start': t0, 'end': t1})['data'])
    summary = {'namespace': NS, 'start': t0, 'end': t1, 'step_s': 5, 'metrics': {}}
    for n in names:
        r = get('/api/v1/query_range', query='%s{namespace="%s"}' % (n, NS), start=t0, end=t1, step=5)
        json.dump(r, open(os.path.join(OUT, n + '.json'), 'w'))
        summary['metrics'][n] = {'series': len(r['data']['result']), 'samples': sum(len(s['values']) for s in r['data']['result'])}
    q = {
        'front_door_rps': 'sum(rate(http_requests_total{ns,service="svc-000"}[30s]))',
        'internal_http_rps': 'sum(rate(http_requests_total{ns}[30s]))',
        'http_rps_by_service_status': 'sum by (service,status) (rate(http_requests_total{ns}[30s]))',
        'first_attempt_rps': 'sum(rate(downstream_attempts_total{ns,attempt="first"}[30s]))',
        'retry_rps': 'sum(rate(downstream_attempts_total{ns,attempt="retry"}[30s]))',
        'retry_by_service': 'sum by (service,call_slot) (rate(downstream_attempts_total{ns,attempt="retry"}[30s]))',
        'retry_suppressed_rps': 'sum(rate(downstream_retry_suppressed_total{ns}[30s]))',
        'error_ratio_by_service': 'sum by (service) (rate(http_requests_total{ns,status!~"2.."}[30s])) / sum by (service) (rate(http_requests_total{ns}[30s]))',
        'http_p95_s': 'histogram_quantile(0.95, sum by (le) (rate(http_request_duration_seconds_bucket{ns}[60s])))',
        'queue_depth_max': 'max(queue_depth{ns})',
        'targets_up': 'sum(up{ns})',
    }
    derived = {k: get('/api/v1/query_range', query=v.replace('{ns,', '{namespace="%s",' % NS).replace('{ns}', '{namespace="%s"}' % NS), start=t0, end=t1, step=5)['data']['result']
               for k, v in q.items()}
    json.dump(derived, open(os.path.join(OUT, 'DERIVED.json'), 'w'))
    # v3: the scrape instant behind each exported sample (written before SUMMARY.json, the completion marker).
    st = get('/api/v1/query_range', query='timestamp(up{namespace="%s"})' % NS, start=t0, end=t1, step=5)
    if st.get('status') != 'success':
        sys.stderr.write('export_prom_v3: scrape timestamps query failed: %r\n' % st.get('error'))
        sys.exit(5)
    json.dump(st, open(os.path.join(OUT, 'SCRAPE-TIMESTAMPS.json'), 'w'))
    json.dump(summary, open(os.path.join(OUT, 'SUMMARY.json'), 'w'), indent=1)
    print(json.dumps({'metric_names': len(names), 'series': sum(m['series'] for m in summary['metrics'].values()),
                      'samples': sum(m['samples'] for m in summary['metrics'].values())}))
finally:
    os.killpg(pf.pid, signal.SIGTERM)
