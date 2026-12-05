"""Mock external ODYS Brain (connector testing only; NOT a Brain: no model, no RCA, a fixed rule).

It reads the read-only API (experiments -> telemetry symptoms), and for each experiment with a symptom submits one structured
brain-request.v1 to the connector with a target the operator supplied (the read-only API never reveals targets), then reads the
response back by decision_id.

  python3 -I -B ops/factory/v2/connector/mock_brain.py --api http://127.0.0.1:18780 --api-token-file F \
      --connector http://127.0.0.1:18781 --connector-token-file G --principal odys-brain --target ns/deployment/name \
      [--action restart] [--mode OBSERVE|SHADOW|AUTO_RECOVER]
"""
import json
import os
import sys
import time
import urllib.error
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2.connector import schemas  # noqa: E402


def call(base, token, path, body=None, timeout=10):
    data = json.dumps(body).encode() if body is not None else None
    r = urllib.request.Request(base + path, data=data, method='POST' if data else 'GET')
    r.add_header('Authorization', 'Bearer ' + token)
    if data:
        r.add_header('Content-Type', 'application/json')
    try:
        with urllib.request.urlopen(r, timeout=timeout) as resp:
            return resp.status, json.loads(resp.read())
    except urllib.error.HTTPError as e:
        return e.code, json.loads(e.read())


class MockBrain:
    def __init__(self, api, api_token, connector, connector_token, principal):
        self.api, self.api_token, self.connector, self.connector_token, self.principal = api, api_token, connector, connector_token, principal

    def symptoms(self):
        out = []
        st, page = call(self.api, self.api_token, '/api/v1/factory/experiments?limit=100')
        for x in page.get('items', []) if st == 200 else []:
            st, tel = call(self.api, self.api_token, '/api/v1/factory/experiments/%s/telemetry' % x['id'])
            if st == 200 and tel.get('symptoms'):
                out.append((x['id'], tel['symptoms']))
        return out

    def request(self, experiment_id, signal, target, action='restart', params=None, mode='AUTO_RECOVER', approval_ref=None, ttl_s=300,
                n=0, first_seen=None):
        ns, kind, name = target.split('/')
        did = 'mock-%s-%s-%d' % (experiment_id, signal, n)
        az = {'principal': self.principal}
        if approval_ref:
            az['approval_ref'] = approval_ref
        return {'schema': schemas.REQUEST_SCHEMA, 'decision_id': did, 'issued_at': schemas.iso(time.time()),
                'correlation': {'experiment_id': experiment_id, 'incident_id': 'inc-%s' % signal.replace('_', '-')},
                'requested_mode': mode, 'action': {'type': action, 'params': params or {}},
                'target': {'namespace': ns, 'workload': {'kind': kind, 'name': name}},
                'evidence_ref': 'odys-api:/api/v1/factory/experiments/%s/telemetry#%s' % (experiment_id, signal),
                'authorization_context': az, 'ttl_s': ttl_s, 'idempotency_key': 'idem-' + did,
                **({'effect_observed_at': first_seen} if first_seen else {})}

    def run(self, target, action='restart', params=None, mode='AUTO_RECOVER', n=0):
        results = []
        for xid, syms in self.symptoms():
            req = self.request(xid, syms[0]['signal'], target, action, params, mode, n=n, first_seen=syms[0].get('first_seen'))
            st, resp = call(self.connector, self.connector_token, '/api/v1/connector/requests', req)
            st2, back = call(self.connector, self.connector_token, '/api/v1/connector/requests/%s' % req['decision_id'])
            results.append({'request': req, 'http': st, 'response': resp, 'readback': back if st2 == 200 else None})
        return results


def main(argv=None):
    import argparse
    ap = argparse.ArgumentParser()
    for k in ('--api', '--api-token-file', '--connector', '--connector-token-file', '--principal', '--target'):
        ap.add_argument(k, required=True)
    ap.add_argument('--action', default='restart', choices=schemas.ACTIONS)
    ap.add_argument('--mode', default='AUTO_RECOVER', choices=schemas.MODES)
    a = ap.parse_args(argv)
    rd = lambda p: open(p).read().strip()  # noqa: E731
    b = MockBrain(a.api, rd(a.api_token_file), a.connector, rd(a.connector_token_file), a.principal)
    for r in b.run(a.target, a.action, mode=a.mode):
        print(json.dumps({'decision_id': r['request']['decision_id'], 'status': r['response'].get('status'),
                          'reasons': [x['code'] for x in r['response'].get('reasons', [])]}, sort_keys=True))


if __name__ == '__main__':
    main()
