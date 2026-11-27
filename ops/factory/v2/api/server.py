"""ODYS Factory V2 Brain-ready read-only API (odys.factory.v2.api.v1, server revision 2). stdlib only.

  python3 -I -B ops/factory/v2/api/server.py --store <V2-STORE> --token-file <0600 file> --mode true|false
      [--bind 127.0.0.1] [--port 18780] [--allow-private] [--environment ENV.json] [--calibration CAL.json] [--access-log FILE]

Security posture (enforced):
  - GET/HEAD only; every other method (incl. TRACE/CONNECT/unknown) is a JSON 405 with an Allow header. Nothing is written except the
    bounded access log; the server holds no Kubernetes credential and imports no writer.
  - Bind allowlist: loopback (127/8, ::1) by default; RFC1918 / ULA (10/8, 172.16/12, 192.168/16, fc00::/7) only with
    --allow-private (operator must front it with a private tunnel/TLS: the bearer token is cleartext HTTP). IPv4-mapped addresses are
    normalized first; wildcard, public, link-local, reserved and documentation ranges are refused. IPv6 binds use AF_INET6.
  - Bearer token (read-only principal) from a regular 0600/0400 file owned by this user, >= 32 chars, constant-time compare.
  - Bounded: limit 1..100, cursor pagination, every telemetry series capped at MAX_POINTS points (with truncated flag), every list
    capped, path <= 2048, Content-Length <= 64 KiB, 10 s socket timeout, at most MAX_CONN concurrent requests.
  - Served data are ALLOWLIST PROJECTIONS of the public files only (experiments/<opaque id>/PUBLIC.json, PUBLIC-EVENTS.jsonl,
    telemetry/OBSERVABLE.json, telemetry/brainview.json); private/ is never read. Event detail is limited to {signal, reason, workload_slot}
    with reason from a fixed enum; event seq is the public dense ordinal. Times are inside the FIXED public window (no phase anchor).
    brainview is served only when its sha256 equals the sealed manifest's brainview_sha256 recorded in PUBLIC.json.
    A recursive deny scan of keys (token-boundary match) AND string values runs on every response as a backstop; a hit is a generic
    500 (the path is logged server-side only).
"""
import hashlib
import hmac
import ipaddress
import json
import math
import os
import re
import socket
import stat
import sys
import threading
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2 import common, families, profile  # noqa: E402

API_VERSION = 'odys.factory.v2.api.v1'
SERVER_REVISION = 2
ID_RE = re.compile(r'[a-z0-9][a-z0-9._-]{0,94}')
MAX_LIMIT, DEFAULT_LIMIT, MAX_POINTS, MAX_LIST, MAX_CONN = 100, 20, 2000, 500, 16
PUBLIC_WINDOW_S = 1020  # must equal v1_import.PUBLIC_WINDOW_S
TS_RE = re.compile(r'\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z')
DENY_TOKENS = ('fault', 'faults', 'target', 'targets', 'seed', 'seeds', 'verdict', 'truth', 'injection', 'injected', 'inject',
               'actuator', 'spec', 'params', 'step', 'steps', 'evaluator', 'plan', 'arm', 'schedule', 'removal', 'removed',
               'phase', 'phases', 'remediation_action', 'family', 'families')
VALUE_DENY = re.compile(r'(?i)\b(fault|inject\w*|actuator|seed=|verdict|evaluator|ground[_ ]truth|f0[1-9]\b|F-[A-Z-]+)')
PUBLIC_EVENT_KINDS = ('WINDOW_OPEN', 'WINDOW_CLOSE', 'SYMPTOM', 'RECOVERY_OBSERVED', 'K8S_EVENT')
K8S_REASONS = ('Killing', 'Started', 'Created', 'Pulled', 'BackOff', 'Unhealthy', 'ScalingReplicaSet', 'SuccessfulCreate',
               'SuccessfulDelete', 'FailedScheduling', 'OOMKilled', 'Evicted')
ALLOWED_V4 = [ipaddress.ip_network(n) for n in ('127.0.0.0/8',)]
PRIVATE_V4 = [ipaddress.ip_network(n) for n in ('10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16')]
ALLOWED_V6 = [ipaddress.ip_network('::1/128')]
PRIVATE_V6 = [ipaddress.ip_network('fc00::/7')]


class ApiError(Exception):
    def __init__(self, status, code, message):
        super().__init__(message)
        self.status, self.code, self.message = status, code, message


def check_bind(addr, allow_private=False):
    ip = ipaddress.ip_address(addr)
    if ip.version == 6 and ip.ipv4_mapped is not None:
        ip = ip.ipv4_mapped
    nets = (ALLOWED_V4 + (PRIVATE_V4 if allow_private else [])) if ip.version == 4 else \
        (ALLOWED_V6 + (PRIVATE_V6 if allow_private else []))
    if not any(ip in n for n in nets):
        raise ValueError('refused: %s is not loopback%s' % (addr, ' or an allowed private range' if allow_private else
                                                            ' (private ranges need --allow-private)'))
    return str(ip)


def load_token(path):
    st = os.stat(path, follow_symlinks=False)
    if not stat.S_ISREG(st.st_mode) or st.st_mode & 0o077 or st.st_uid != os.getuid():
        raise ValueError('refused: token file must be a regular 0600/0400 file owned by this user')
    with open(path, encoding='utf-8') as f:
        tok = f.read().strip()
    if len(tok) < 32:
        raise ValueError('refused: token must be >= 32 characters')
    return tok


def _tokens(key):
    return [t for t in re.split(r'[^a-z0-9]+', key.lower()) if t]


def deny_scan(obj, path='', values=True):
    """Backstop: refuse a response whose keys contain a denied token or whose string values match VALUE_DENY."""
    if isinstance(obj, dict):
        for k, v in obj.items():
            toks = _tokens(k)
            if any(t in DENY_TOKENS for t in toks) or any('_'.join(toks[i:i + 2]) in DENY_TOKENS for i in range(len(toks))):
                raise ApiError(500, 'SANITIZER_BLOCKED', '%s/%s' % (path, k))
            deny_scan(v, path + '/' + k, values)
    elif isinstance(obj, list):
        for i, v in enumerate(obj):
            deny_scan(v, '%s[%d]' % (path, i), values)
    elif values and isinstance(obj, str) and VALUE_DENY.search(obj):
        raise ApiError(500, 'SANITIZER_BLOCKED', path)


def _clean_num(x):
    return None if isinstance(x, float) and (math.isnan(x) or math.isinf(x)) else x


class Store:
    def __init__(self, root):
        self.root = os.path.realpath(root)
        self.exp = os.path.join(self.root, 'experiments')

    def _dir(self, xid):
        if not isinstance(xid, str) or not ID_RE.fullmatch(xid):
            raise ApiError(400, 'BAD_ID', 'experiment id must match %s' % ID_RE.pattern)
        d = os.path.join(self.exp, xid)
        try:
            st = os.lstat(d)
        except OSError:
            raise ApiError(404, 'NOT_FOUND', 'no such experiment')
        if not stat.S_ISDIR(st.st_mode):
            raise ApiError(404, 'NOT_FOUND', 'no such experiment')
        return d

    def _read(self, d, rel, limit=8 << 20):
        """Read a regular file below d, opening EVERY path component with O_NOFOLLOW (directories with O_DIRECTORY) relative to
        the previous one, so no symlink anywhere in the path is followed (review r2 m2); None if absent/unusable."""
        parts = [x for x in rel.split('/') if x]
        if not parts or any(x in ('.', '..') for x in parts):
            return None
        fds = []
        try:
            fds.append(os.open(d, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW))
            for comp in parts[:-1]:
                fds.append(os.open(comp, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW, dir_fd=fds[-1]))
            fd = os.open(parts[-1], os.O_RDONLY | os.O_NOFOLLOW | getattr(os, 'O_NONBLOCK', 0), dir_fd=fds[-1])
        except OSError:
            for x in fds:
                os.close(x)
            return None
        try:
            st = os.fstat(fd)
            if not stat.S_ISREG(st.st_mode) or st.st_size > limit:
                return None
            data = b''
            while True:
                b = os.read(fd, 1 << 20)
                if not b:
                    break
                data += b
            return data.decode('utf-8')
        except (OSError, UnicodeDecodeError):
            return None
        finally:
            os.close(fd)
            for x in fds:
                os.close(x)

    def _json(self, d, rel):
        txt = self._read(d, rel)
        if txt is None:
            return None
        try:
            return json.loads(txt)
        except ValueError:
            return None

    def ids(self):
        try:
            names = os.listdir(self.exp)
        except OSError:
            return []
        return sorted(n for n in names if ID_RE.fullmatch(n) and stat.S_ISDIR(os.lstat(os.path.join(self.exp, n)).st_mode))

    def summary(self, xid):
        d = self._dir(xid)
        pub = self._json(d, 'PUBLIC.json')
        if not isinstance(pub, dict):
            return {'id': xid, 'store_error': 'PUBLIC.json missing or malformed'}
        w = pub.get('window') if isinstance(pub.get('window'), dict) else {}
        if not (TS_RE.fullmatch(str(w.get('start'))) and TS_RE.fullmatch(str(w.get('end'))) and w.get('length_s') == PUBLIC_WINDOW_S):
            return {'id': xid, 'store_error': 'window is not the fixed public window'}
        wp = pub.get('world_profile') if isinstance(pub.get('world_profile'), dict) else {}
        env = pub.get('environment') if isinstance(pub.get('environment'), dict) else {}
        mode = pub.get('factory_auto_remediation')
        return {'id': xid,
                'lifecycle_state': pub.get('lifecycle_state') if pub.get('lifecycle_state') in ('PENDING', 'RUNNING', 'FINISHED') else 'UNKNOWN',
                'window': {'start': w.get('start'), 'end': w.get('end'), 'length_s': w.get('length_s')},
                'world_profile': {'profile_id': wp.get('profile_id'), 'version': wp.get('version')},
                'environment': {'context': env.get('context')},
                'factory_auto_remediation': mode if mode in (True, False, None) else None,
                'links': {k: '/api/v1/factory/experiments/%s/%s' % (xid, k) for k in ('telemetry', 'events', 'recovery')}}

    def events(self, xid):
        d = self._dir(xid)
        txt = self._read(d, 'PUBLIC-EVENTS.jsonl') or ''
        out = []
        for line in txt.splitlines()[:100000]:
            try:
                e = json.loads(line)
            except ValueError:
                continue
            if not isinstance(e, dict) or e.get('kind') not in PUBLIC_EVENT_KINDS or not isinstance(e.get('seq'), int):
                continue
            det = e.get('detail') if isinstance(e.get('detail'), dict) else {}
            pd = {}
            if isinstance(det.get('signal'), str) and re.fullmatch(r'[a-z_]{1,40}', det['signal']):
                pd['signal'] = det['signal']
            if det.get('reason') in K8S_REASONS:
                pd['reason'] = det['reason']
            if isinstance(det.get('workload_slot'), str) and re.fullmatch(r'svc-[0-9]{3}', det['workload_slot']):
                pd['workload_slot'] = det['workload_slot']
            at = e.get('at')
            if not (isinstance(at, str) and TS_RE.fullmatch(at)):
                continue
            out.append({'seq': e['seq'], 'at': at, 'kind': e['kind'], 'detail': pd})
        out.sort(key=lambda x: x['seq'])
        return out

    def _obs(self, xid):
        obs = self._json(self._dir(xid), 'telemetry/OBSERVABLE.json')
        return obs if isinstance(obs, dict) else {}

    def telemetry(self, xid, pub_summary):
        obs = self._obs(xid)
        series = []
        for s in (obs.get('series') if isinstance(obs.get('series'), list) else [])[:16]:
            if not isinstance(s, dict) or not isinstance(s.get('points'), list):
                continue
            pts = [[p[0], _clean_num(p[1]) if isinstance(p[1], (int, float)) or p[1] is None else None]
                   + ([p[2] if isinstance(p[2], int) else None] if len(p) > 2 else [])
                   for p in s['points'][:MAX_POINTS] if isinstance(p, list) and len(p) >= 2 and isinstance(p[0], str) and TS_RE.fullmatch(p[0])]
            series.append({'name': str(s.get('name'))[:40], 'unit': str(s.get('unit'))[:20], 'points': pts,
                           'truncated': len(s['points']) > MAX_POINTS})
        health = [{'service_slot': h.get('service_slot'), 'error_ratio_window': _clean_num(h.get('error_ratio_window')),
                   'requests': h.get('requests')} for h in (obs.get('dependency_health') if isinstance(obs.get('dependency_health'), list) else [])[:MAX_LIST] if isinstance(h, dict)]
        sym = [{'signal': s.get('signal'), 'first_seen': s.get('first_seen'), 'last_seen': s.get('last_seen')}
               for s in (obs.get('symptoms') if isinstance(obs.get('symptoms'), list) else [])[:MAX_LIST]
               if isinstance(s, dict) and TS_RE.fullmatch(str(s.get('first_seen'))) and TS_RE.fullmatch(str(s.get('last_seen')))]
        return {'id': xid, 'window': pub_summary.get('window'), 'interval_s': obs.get('step_s'), 'series': series,
                'dependency_health': health, 'symptoms': sym,
                'references': {'brainview': ('/api/v1/factory/experiments/%s/telemetry?plane=brainview' % xid)
                               if self._read(self._dir(xid), 'telemetry/brainview.json', limit=32 << 20) is not None else None}}

    def brainview(self, xid):
        d = self._dir(xid)
        pub = self._json(d, 'PUBLIC.json') or {}
        txt = self._read(d, 'telemetry/brainview.json', limit=32 << 20)
        want = pub.get('brainview_sha256') if isinstance(pub, dict) else None
        if txt is None or not want or hashlib.sha256(txt.encode()).hexdigest() != want:
            raise ApiError(404, 'NOT_FOUND', 'no sealed brainview plane for this experiment')
        try:
            return json.loads(txt)
        except ValueError:
            raise ApiError(404, 'NOT_FOUND', 'no sealed brainview plane for this experiment')

    def recovery(self, xid):
        obs = self._obs(xid)
        return {'id': xid, 'observations': [{'signal': r.get('signal'), 'returned_to_baseline_at': r.get('returned_to_baseline_at')}
                                            for r in (obs.get('recovery_observations') if isinstance(obs.get('recovery_observations'), list) else [])[:MAX_LIST]
                                            if isinstance(r, dict)],
                'note': 'observable symptom resolution only'}


class Handler(BaseHTTPRequestHandler):
    server_version = 'odys-factory'
    sys_version = ''
    timeout = 10

    def log_message(self, fmt, *args):
        self.server.log('%s %s' % (self.address_string(), fmt % args))

    def _send(self, status, body, extra=None):
        data = (json.dumps(body, sort_keys=True, allow_nan=False) + '\n').encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(data)))
        self.send_header('Cache-Control', 'no-store')
        self.send_header('X-Content-Type-Options', 'nosniff')
        for k, v in (extra or {}).items():
            self.send_header(k, v)
        self.end_headers()
        if self.command != 'HEAD':
            self.wfile.write(data)

    def _err(self, e, extra=None):
        self._send(e.status, {'api_version': API_VERSION, 'error': {'code': e.code, 'message': e.message}}, extra)

    def send_error(self, code, message=None, explain=None):  # JSON for every framework-level error (review m9)
        try:
            self._err(ApiError(code if code != 501 else 405, 'METHOD_NOT_ALLOWED' if code == 501 else 'BAD_REQUEST',
                               'read-only API (GET/HEAD)' if code == 501 else 'bad request'), {'Allow': 'GET, HEAD'})
        except Exception:  # noqa: BLE001
            pass

    def _auth(self):
        h = self.headers.get('Authorization', '')
        scheme, _, tok = h.partition(' ')
        if scheme.lower() != 'bearer' or not hmac.compare_digest(tok.strip().encode(), self.server.token.encode()):
            raise ApiError(401, 'UNAUTHORIZED', 'a valid read-only bearer token is required')

    def do_HEAD(self):
        self.do_GET()

    def _refuse(self):
        self._err(ApiError(405, 'METHOD_NOT_ALLOWED', 'this API is read-only (GET/HEAD)'), {'Allow': 'GET, HEAD'})

    do_POST = do_PUT = do_PATCH = do_DELETE = do_OPTIONS = do_TRACE = do_CONNECT = _refuse

    def do_GET(self):
        if not self.server.slots.acquire(blocking=False):
            return self._err(ApiError(503, 'BUSY', 'too many concurrent requests'))
        try:
            try:
                cl = int(self.headers.get('Content-Length') or 0)
            except ValueError:
                raise ApiError(400, 'BAD_REQUEST', 'invalid Content-Length')
            if cl > 65536 or len(self.path) > 2048:
                raise ApiError(413, 'TOO_LARGE', 'request too large')
            u = urllib.parse.urlsplit(self.path)
            q = urllib.parse.parse_qs(u.query)
            path = u.path.rstrip('/') or '/'
            if path == '/healthz':
                return self._send(200, {'status': 'ok', 'api_version': API_VERSION})
            if path == '/readyz':
                ok = os.path.isdir(self.server.store.root)
                return self._send(200 if ok else 503, {'ready': ok, 'api_version': API_VERSION})
            try:
                self._auth()
            except ApiError as e:
                return self._err(e, {'WWW-Authenticate': 'Bearer'})
            body = self.route(path, q)
            deny_scan(body, values=not body.pop('_skip_value_scan', False))
            body['api_version'] = API_VERSION
            self._send(200, body)
        except ApiError as e:
            if e.code == 'SANITIZER_BLOCKED':
                self.server.log('SANITIZER_BLOCKED %s at %s' % (self.path, e.message))
                e = ApiError(500, 'SANITIZER_BLOCKED', 'response withheld by the sanitizer')
            self._err(e)
        except Exception as e:  # noqa: BLE001
            self.server.log('INTERNAL %s %s' % (self.path, type(e).__name__))
            self._err(ApiError(500, 'INTERNAL', 'internal error'))
        finally:
            self.server.slots.release()

    def _page(self, q, numeric=False):
        try:
            limit = int((q.get('limit') or [DEFAULT_LIMIT])[0])
        except ValueError:
            raise ApiError(400, 'BAD_LIMIT', 'limit must be an integer')
        if not 1 <= limit <= MAX_LIMIT:
            raise ApiError(400, 'BAD_LIMIT', 'limit must be in 1..%d' % MAX_LIMIT)
        cur = (q.get('cursor') or [''])[0]
        if cur and not (cur.isdigit() if numeric else ID_RE.fullmatch(cur)):
            raise ApiError(400, 'BAD_CURSOR', 'invalid cursor')
        return limit, cur

    def route(self, path, q):
        st = self.server.store
        if path == '/api/v1/factory/status':
            ids = st.ids()
            return {'experiments': len(ids), 'factory_auto_remediation_configured': self.server.mode,
                    'brain_connected': False, 'brain_writers': 0, 'server_revision': SERVER_REVISION, 'server_time': common.utcnow()}
        if path == '/api/v1/factory/capabilities':
            from v2 import lifecycle
            return {'environment': self.server.environment_view, 'lifecycle': list(lifecycle.PHASES),
                    'remediation_modes': ['true', 'false'], '_skip_value_scan': True}  # public vocabulary, keys still scanned
        if path == '/api/v1/factory/worlds':
            return {'world_profiles': [{'profile_id': p['profile_id'], 'version': p['version'],
                                        'topology_class': p['topology']['class'],
                                        'services': [p['topology']['services_min'], p['topology']['services_max']],
                                        'sha256': profile.profile_sha256(p)} for p in profile.builtin_profiles().values()]}
        if path == '/api/v1/factory/fault-families':
            return {'catalogue': [{'code': x['family'], 'name': x['name'], 'observable_signals': x['observable_signals']}
                                  for x in families.public_view()], '_skip_value_scan': True}
        if path == '/api/v1/factory/calibration':
            cal = [{'contract_id': c.get('contract_id'), 'version': c.get('version'), 'status': c.get('status'),
                    'sha256': c.get('sha256')} for c in self.server.calibration_view if isinstance(c, dict)
                   and re.fullmatch(r'C[0-9]{3}', str(c.get('contract_id'))) and c.get('status') in ('PROPOSED', 'ADOPTED', 'REJECTED')
                   and re.fullmatch(r'[0-9a-f]{64}', str(c.get('sha256')))]
            return {'calibration': cal}
        if path == '/api/v1/factory/experiments':
            limit, cur = self._page(q)
            ids = [i for i in st.ids() if not cur or i > cur]
            page = ids[:limit]
            return {'items': [st.summary(i) for i in page], 'next_cursor': page[-1] if len(ids) > limit else None}
        m = re.fullmatch(r'/api/v1/factory/experiments/([^/]+)(?:/(telemetry|events|recovery))?', path)
        if m:
            xid, sub = m.group(1), m.group(2)
            summ = st.summary(xid)
            if sub is None:
                return summ
            if sub == 'events':
                limit, cur = self._page(q, numeric=True)
                after = int(cur) if cur else 0
                ev = [e for e in st.events(xid) if e['seq'] > after]
                return {'id': xid, 'items': ev[:limit], 'next_cursor': str(ev[limit - 1]['seq']) if len(ev) > limit else None}
            if sub == 'telemetry':
                plane = (q.get('plane') or [''])[0]
                if plane == 'brainview':
                    return {'id': xid, 'brainview': st.brainview(xid)}
                if plane:
                    raise ApiError(400, 'BAD_PLANE', 'plane must be brainview or absent')
                return st.telemetry(xid, summ)
            return st.recovery(xid)
        raise ApiError(404, 'NOT_FOUND', 'unknown path')


class Server(ThreadingHTTPServer):
    daemon_threads = True

    def __init__(self, addr, handler, ipv6=False):
        self.address_family = socket.AF_INET6 if ipv6 else socket.AF_INET
        super().__init__(addr, handler)

    def log(self, line):
        if self.access_log_path:
            with self._log_lock:
                try:
                    if os.path.exists(self.access_log_path) and os.path.getsize(self.access_log_path) > (16 << 20):
                        os.replace(self.access_log_path, self.access_log_path + '.1')
                    with open(self.access_log_path, 'a', encoding='utf-8') as f:
                        f.write('%s %s\n' % (common.utcnow(), line))
                except OSError:
                    pass


def make_server(store_root, bind, port, token, environment_view=None, calibration_view=None, mode=True, allow_private=False,
                access_log=None):
    if mode not in (True, False):
        raise ValueError('mode must be true or false')
    b = check_bind(bind, allow_private)
    srv = Server((b, port), Handler, ipv6=ipaddress.ip_address(b).version == 6)
    srv.store, srv.token = Store(store_root), token
    srv.environment_view = environment_view or {}
    srv.calibration_view = calibration_view or []
    srv.mode = mode
    srv.slots = threading.BoundedSemaphore(MAX_CONN)
    srv._log_lock = threading.Lock()
    srv.access_log_path = access_log
    return srv


def main(argv=None):
    import argparse
    from v2 import spec as specmod
    ap = argparse.ArgumentParser()
    ap.add_argument('--store', required=True)
    ap.add_argument('--bind', default='127.0.0.1')
    ap.add_argument('--port', type=int, default=18780)
    ap.add_argument('--token-file', required=True)
    ap.add_argument('--mode', required=True, help='the configured FACTORY_AUTO_REMEDIATION (true|false), shown read-only')
    ap.add_argument('--allow-private', action='store_true')
    ap.add_argument('--environment')
    ap.add_argument('--calibration', help='JSON list of calibration contract versions/proposals (status, id, sha256)')
    ap.add_argument('--access-log')
    a = ap.parse_args(argv)
    env = json.load(open(a.environment)) if a.environment else {}
    view = {'kubernetes_version': (env.get('cluster') or {}).get('kubernetes_version'),
            'nodes': (env.get('cluster') or {}).get('node_count'), 'technologies': env.get('technologies'),
            'observability': {'prometheus_ready': (env.get('observability') or {}).get('ready')}} if env else {}
    cal = json.load(open(a.calibration)) if a.calibration else []
    srv = make_server(a.store, a.bind, a.port, load_token(a.token_file), view, cal, specmod.remediation_flag(a.mode),
                      a.allow_private, a.access_log)
    print('odys factory v2 api r%d on %s:%d (read-only)' % (SERVER_REVISION, a.bind, a.port), flush=True)
    srv.serve_forever()


if __name__ == '__main__':
    main()
