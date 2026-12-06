"""The sealed materialized world's service configurations, read independently (stdlib only).

run/world-artifacts/worlds/<one>.json carries WorldFiles {name: base64}; configs/<svc>.yaml are yaml.v3 block documents (mappings,
'- ' sequences, plain / quoted scalars, empty flow '[]' / '{}'). parse_yaml() reads exactly that subset and refuses anything else
(anchors, multi-line scalars, flow collections with content, tabs), so an unexpected document is MISSING, never misread.

Slot ground truth (the runtime's assignment, restated): call slots c0, c1, ... number every call of every endpoint in endpoint /
call order (call.target); routing slots r0, r1, ... number the endpoints with a routing policy (routing.targets).
  edges_into(target)  (caller service, call slot) for call slots naming target, and routing slots all of whose targets are target
                      (a route shared with another service mixes its calls in, so it is not an edge);
  front_door()        the one service whose service.role is front_door.
"""
import base64
import json
import os
import re


class WorldError(ValueError):
    pass


def _scalar(s):
    s = s.strip()
    if s in ('[]',):
        return []
    if s in ('{}',):
        return {}
    if s in ('', '~', 'null'):
        return None
    if s[0] in '"\'':
        q = s[0]
        if len(s) < 2 or s[-1] != q:
            raise WorldError('unterminated quoted scalar %r' % s)
        body = s[1:-1]
        return json.loads('"%s"' % body) if q == '"' else body.replace("''", "'")
    if s[0] in '[{&*!|>':
        raise WorldError('unsupported YAML construct %r' % s)
    if s in ('true', 'false'):
        return s == 'true'
    if re.fullmatch(r'-?[0-9]+', s):
        return int(s)
    if re.fullmatch(r'-?[0-9]*\.[0-9]+([eE][-+]?[0-9]+)?|-?[0-9]+[eE][-+]?[0-9]+', s):
        return float(s)
    return s


def parse_yaml(text):
    lines = []
    for raw in text.split('\n'):
        if '\t' in raw:
            raise WorldError('tab in YAML')
        if raw.strip() == '' or raw.lstrip().startswith('#'):
            continue
        lines.append((len(raw) - len(raw.lstrip(' ')), raw.strip()))
    pos = [0]

    def block(indent):
        if pos[0] >= len(lines):
            return None
        ind, s = lines[pos[0]]
        if ind < indent:
            return None
        if s.startswith('- ') or s == '-':
            return seq(ind)
        return mapping(ind)

    def mapping(indent, first=None):
        out = {}
        while pos[0] < len(lines) or first is not None:
            if first is not None:
                s, first = first, None
            else:
                ind, s = lines[pos[0]]
                if ind != indent or s.startswith('- '):
                    if ind > indent:
                        raise WorldError('bad indentation at %r' % s)
                    break
                pos[0] += 1
            m = re.match(r'^([^:]+?):(?:\s(.*))?$|^([^:]+?):$', s)
            if not m:
                raise WorldError('not a mapping entry: %r' % s)
            key = (m.group(1) or m.group(3)).strip()
            val = m.group(2)
            if key in out:
                raise WorldError('duplicate key %r' % key)
            if val is None or val.strip() == '':
                nxt = lines[pos[0]] if pos[0] < len(lines) else None
                if nxt is not None and (nxt[0] > indent or (nxt[0] == indent and nxt[1].startswith('- '))):
                    out[key] = block(nxt[0])
                else:
                    out[key] = None
            else:
                out[key] = _scalar(val)
        return out

    def seq(indent):
        out = []
        while pos[0] < len(lines):
            ind, s = lines[pos[0]]
            if ind != indent or not (s.startswith('- ') or s == '-'):
                if ind > indent:
                    raise WorldError('bad indentation at %r' % s)
                break
            pos[0] += 1
            rest = s[2:] if s.startswith('- ') else ''
            if rest == '':
                out.append(block(indent + 1))
            elif re.match(r'^[^:"\']+:(\s|$)', rest):
                out.append(mapping(indent + 2, first=rest))
            else:
                out.append(_scalar(rest))
        return out

    doc = block(0)
    if pos[0] != len(lines):
        raise WorldError('trailing YAML content at %r' % (lines[pos[0]][1],))
    return doc


def configs(stage_dir, episode_id, read):
    """[config dict] of the sealed materialized world bound to episode_id (sorted by file name)."""
    d = os.path.join(stage_dir, 'run', 'world-artifacts', 'worlds')
    try:
        names = sorted(n for n in os.listdir(d) if n.endswith('.json'))
    except OSError:
        names = []
    if len(names) != 1:
        raise WorldError('%d sealed materialized worlds (need exactly one)' % len(names))
    try:
        w = json.loads(read(os.path.join(d, names[0])))
    except (OSError, ValueError) as e:
        raise WorldError('sealed materialized world: %s' % e)
    if not isinstance(w, dict) or w.get('EpisodeID') != episode_id:
        raise WorldError('the sealed materialized world is of episode %r' % (w.get('EpisodeID') if isinstance(w, dict) else None))
    files = w.get('WorldFiles') or {}
    out = []
    for k in sorted(files):
        if k.startswith('configs/') and k.endswith('.yaml'):
            try:
                cfg = parse_yaml(base64.b64decode(files[k], validate=True).decode('utf-8'))
            except (ValueError, UnicodeDecodeError) as e:
                raise WorldError('sealed world %s: %s' % (k, e))
            if not isinstance(cfg, dict) or not isinstance(cfg.get('service'), dict):
                raise WorldError('sealed world %s: no service section' % k)
            out.append(cfg)
    if not out:
        raise WorldError('the sealed world has no service config')
    return out


def _endpoints(cfg):
    eps = cfg.get('endpoints') or []
    return [e for e in eps if isinstance(e, dict)]


def edges_into(cfgs, target):
    out = []
    for cfg in cfgs:
        svc = cfg['service'].get('name')
        n = 0
        for ep in _endpoints(cfg):
            for call in ep.get('calls') or []:
                if isinstance(call, dict) and call.get('target') == target:
                    out.append((svc, 'c%d' % n))
                n += 1
        r = 0
        for ep in _endpoints(cfg):
            rt = ep.get('routing') or {}
            if not isinstance(rt, dict) or not rt.get('policy'):
                continue
            tos = rt.get('targets') or []
            if tos and all(t == target for t in tos):
                out.append((svc, 'r%d' % r))
            r += 1
    if not out:
        raise WorldError('no call edge goes only to the target in the sealed world (a shared route cannot attribute its calls)')
    return sorted(out, key=lambda e: e[0] + e[1])


def front_door(cfgs):
    fd = [c['service'].get('name') for c in cfgs if c['service'].get('role') == 'front_door']
    if len(fd) != 1:
        raise WorldError('%d front_door services in the sealed world (need exactly one)' % len(fd))
    return fd[0]
