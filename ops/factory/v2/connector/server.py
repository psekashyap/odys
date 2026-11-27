"""ODYS Factory V2 Brain CONNECTOR service (odys.factory.v2.connector-api.v1). SEPARATE from the read-only api/server.py.

  python3 -I -B ops/factory/v2/connector/server.py --state <DIR> --config <0600 operator config> --token-file <0600 file>
      [--readonly-token-file <api token, must differ>] [--bind 127.0.0.1] [--port 18781] [--allow-private]

  POST /api/v1/connector/requests            submit a brain-request.v1, returns the brain-response.v1 (HTTP 200 for every
                                             engine disposition; the body status is the contract)
  GET  /api/v1/connector/requests/{id}       latest response for a decision_id
  GET  /api/v1/connector/mode                configured mode (operator file), default OBSERVE, executor enabled, audit head
  GET  /api/v1/connector/policy              sanitized adopted policy (no paths, no approver identities)
  GET  /healthz                              unauthenticated
Bind: api.server.check_bind (loopback; RFC1918/ULA only with --allow-private). Auth: its own bearer token (connector principal,
named in the operator config), 0600 file, constant-time compare; refused if equal to the read-only API token. Body: JSON object,
Content-Type application/json, <= 16 KiB; path <= 512; 10 s socket timeout; at most 8 concurrent requests; JSON errors only.
"""
import hmac
import ipaddress
import json
import os
import re
import sys
import threading
import urllib.parse
from http.server import BaseHTTPRequestHandler

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(os.path.dirname(HERE)))
from v2.api.server import ApiError, Server as _BaseServer, check_bind, load_token  # noqa: E402
from v2.connector import engine as eng, schemas  # noqa: E402

API_VERSION = 'odys.factory.v2.connector-api.v1'
MAX_CONN = 8


class Handler(BaseHTTPRequestHandler):
    server_version = 'odys-factory-connector'
    sys_version = ''
    timeout = 10

    def log_message(self, fmt, *args):
        self.server.log('%s %s' % (self.address_string(), fmt % args))

    def _send(self, status, body, extra=None):
        data = (json.dumps(dict(body, api_version=API_VERSION), sort_keys=True, allow_nan=False) + '\n').encode()
        self.send_response(status)
        for k, v in dict({'Content-Type': 'application/json', 'Content-Length': str(len(data)), 'Cache-Control': 'no-store',
                          'X-Content-Type-Options': 'nosniff'}, **(extra or {})).items():
            self.send_header(k, v)
        self.end_headers()
        self.wfile.write(data)

    def _err(self, e, extra=None):
        self._send(e.status, {'error': {'code': e.code, 'message': e.message}}, extra)

    def send_error(self, code, message=None, explain=None):
        try:
            self._err(ApiError(405 if code == 501 else code, 'METHOD_NOT_ALLOWED' if code == 501 else 'BAD_REQUEST', 'bad request'),
                      {'Allow': 'GET, POST'})
        except Exception:  # noqa: BLE001
            pass

    def _refuse(self):
        self._err(ApiError(405, 'METHOD_NOT_ALLOWED', 'GET or POST only'), {'Allow': 'GET, POST'})

    do_PUT = do_PATCH = do_DELETE = do_OPTIONS = do_TRACE = do_CONNECT = do_HEAD = _refuse

    def do_GET(self):
        self._serve('GET')

    def do_POST(self):
        self._serve('POST')

    def _serve(self, method):
        if not self.server.slots.acquire(blocking=False):
            return self._err(ApiError(503, 'BUSY', 'too many concurrent requests'))
        try:
            try:
                cl = int(self.headers.get('Content-Length') or 0)
            except ValueError:
                raise ApiError(400, 'BAD_REQUEST', 'invalid Content-Length')
            if cl < 0 or cl > schemas.MAX_BODY or len(self.path) > 512:
                raise ApiError(413, 'TOO_LARGE', 'request exceeds %d bytes' % schemas.MAX_BODY)
            path = urllib.parse.urlsplit(self.path).path.rstrip('/') or '/'
            if path == '/healthz' and method == 'GET':
                return self._send(200, {'status': 'ok'})
            h = self.headers.get('Authorization', '')
            scheme, _, tok = h.partition(' ')
            if scheme.lower() != 'bearer' or not hmac.compare_digest(tok.strip().encode(), self.server.token.encode()):
                return self._err(ApiError(401, 'UNAUTHORIZED', 'a valid connector bearer token is required'), {'WWW-Authenticate': 'Bearer'})
            principal = self.server.principal() or '-'  # '-' never matches a request principal: unconfigured -> REJECTED
            self.server.log('principal=%s %s %s' % (principal, method, path))
            e = self.server.engine
            if method == 'POST' and path == '/api/v1/connector/requests':
                if (self.headers.get('Content-Type') or '').split(';')[0].strip().lower() != 'application/json':
                    raise ApiError(415, 'UNSUPPORTED_MEDIA_TYPE', 'Content-Type must be application/json')
                try:
                    req = json.loads(self.rfile.read(cl).decode('utf-8'))
                except (ValueError, UnicodeDecodeError):
                    raise ApiError(400, 'BAD_JSON', 'body is not a JSON object')
                if not isinstance(req, dict):
                    raise ApiError(400, 'BAD_JSON', 'body is not a JSON object')
                return self._send(200, e.handle(req, principal))
            if method != 'GET':
                raise ApiError(405, 'METHOD_NOT_ALLOWED', 'GET only on this path')
            if path == '/api/v1/connector/mode':
                return self._send(200, e.mode())
            if path == '/api/v1/connector/policy':
                from v2.connector import policy as pol
                return self._send(200, pol.sanitized(*e.policy()))
            m = re.fullmatch(r'/api/v1/connector/requests/([^/]+)', path)
            if m:
                if not schemas.ID_RE.fullmatch(m.group(1)):
                    raise ApiError(400, 'BAD_ID', 'decision_id must match %s' % schemas.ID_RE.pattern)
                r = e.get(m.group(1))
                if r is None:
                    raise ApiError(404, 'NOT_FOUND', 'no such decision')
                return self._send(200, r)
            raise ApiError(404, 'NOT_FOUND', 'unknown path')
        except ApiError as x:
            self._err(x)
        except Exception as x:  # noqa: BLE001
            self.server.log('INTERNAL %s %s' % (self.path[:100], type(x).__name__))
            self._err(ApiError(500, 'INTERNAL', 'internal error'))
        finally:
            self.server.slots.release()


class Server(_BaseServer):
    def principal(self):
        cfg, _ = eng.load_config(self.engine.config_path)
        return cfg['principal'] if cfg else None


def make_server(engine, bind, port, token, allow_private=False, readonly_token=None, access_log=None):
    if readonly_token is not None and hmac.compare_digest(token.encode(), readonly_token.encode()):
        raise ValueError('refused: the connector token must differ from the read-only API token (distinct principal)')
    if len(token) < 32:
        raise ValueError('refused: token must be >= 32 characters')
    b = check_bind(bind, allow_private)
    srv = Server((b, port), Handler, ipv6=ipaddress.ip_address(b).version == 6)
    srv.engine, srv.token, srv.slots = engine, token, threading.BoundedSemaphore(MAX_CONN)
    srv._log_lock, srv.access_log_path = threading.Lock(), access_log
    return srv


def main(argv=None):
    import argparse
    ap = argparse.ArgumentParser()
    ap.add_argument('--state', required=True)
    ap.add_argument('--config', required=True)
    ap.add_argument('--token-file', required=True)
    ap.add_argument('--readonly-token-file')
    ap.add_argument('--bind', default='127.0.0.1')
    ap.add_argument('--port', type=int, default=18781)
    ap.add_argument('--allow-private', action='store_true')
    a = ap.parse_args(argv)
    cfg, _ = eng.load_config(a.config)
    cluster = None
    if cfg and (cfg.get('executor') or {}).get('context'):
        from v2 import common
        from v2.connector import executor as ex
        cluster = ex.KubectlClusterView(common.Kubectl(cfg['executor']['context'], kubeconfig=cfg['executor'].get('kubeconfig')))
    e = eng.Engine(a.state, a.config, cluster=cluster)
    srv = make_server(e, a.bind, a.port, load_token(a.token_file), a.allow_private,
                      load_token(a.readonly_token_file) if a.readonly_token_file else None, os.path.join(a.state, 'access.log'))
    print('odys factory v2 connector on %s:%d (mode %s)' % (a.bind, a.port, e.mode()['configured']), flush=True)
    srv.serve_forever()


if __name__ == '__main__':
    main()
