"""The cluster capacity worlds are generated and judged for, discovered from the cluster itself.

discover() is the ONE place the capacity comes from: the summed allocatable CPU, memory and pods of the cluster's Ready,
schedulable nodes without a NoSchedule/NoExecute taint, read with a read-only kubectl. judge_authority() writes the world
judge authority factory-target and the planner read: the in-repo judge template (its contracts, families and ladders) with its
deployment block replaced by the discovered capacity. The template's own deployment (a historical 16-vCPU pilot host) is
never used for a world.

The capacity only sizes worlds. It authorizes nothing: the physical-host gate (host_capacity), the guard ceilings, the
resource guard and every other safety check apply unchanged.
"""
import hashlib
import json
import os

from . import common

TEMPLATE = os.path.join(os.path.dirname(os.path.abspath(__file__)), '..', '..', '..', 'arena', 'cmd', 'factory-target',
                        'testdata', 'bad-deploy-authority.json')
PROFILE_NAME = 'kind-local'
_BLOCKING_EFFECTS = ('NoSchedule', 'NoExecute')


class CapacityRefused(RuntimeError):
    pass


def from_nodes(nodes_doc):
    """{'cluster_cpu_milli', 'cluster_memory_mib', 'cluster_pods', 'nodes'} from a `kubectl get nodes -o json` document."""
    cpu = mem = pods = 0.0
    used = []
    for n in (nodes_doc or {}).get('items') or []:
        st, sp = n.get('status') or {}, n.get('spec') or {}
        ready = any(c.get('type') == 'Ready' and c.get('status') == 'True' for c in st.get('conditions') or [])
        blocked = sp.get('unschedulable') or any(t.get('effect') in _BLOCKING_EFFECTS for t in sp.get('taints') or [])
        if not ready or blocked:
            continue
        a = st.get('allocatable') or {}
        c, m, p = common.parse_quantity(a.get('cpu')), common.parse_quantity(a.get('memory')), common.parse_quantity(a.get('pods'))
        if not (c and m and p):
            continue
        cpu, mem, pods = cpu + c, mem + m, pods + p
        used.append(n['metadata']['name'])
    if not used:
        raise CapacityRefused('no Ready, schedulable, untainted node with allocatable cpu, memory and pods')
    return {'cluster_cpu_milli': int(cpu * 1000), 'cluster_memory_mib': int(mem // (1 << 20)), 'cluster_pods': int(pods),
            'nodes': sorted(used)}


def discover(kubectl):
    """The capacity of the cluster `kubectl` (common.Kubectl, read-only) points at. Raises CapacityRefused."""
    try:
        return from_nodes(kubectl.json('get', 'nodes', '-o', 'json'))
    except (common.KubectlError, ValueError) as e:
        raise CapacityRefused('cannot read the cluster nodes: %s' % e)


def deployment(capacity):
    return {'cluster_cpu_milli': capacity['cluster_cpu_milli'], 'cluster_memory_mib': capacity['cluster_memory_mib'],
            'cluster_pods': capacity['cluster_pods'], 'profile_name': PROFILE_NAME}


def judge_authority(capacity, out_dir, template=TEMPLATE):
    """Write <out_dir>/judge-authority-<sha12>.json (the template with the discovered deployment; write-once, content
    addressed) and return its path."""
    doc = common.read_json(template)
    doc['deployment'] = deployment(capacity)
    raw = json.dumps(doc, indent=1, sort_keys=True).encode() + b'\n'
    path = os.path.join(out_dir, 'judge-authority-%s.json' % hashlib.sha256(raw).hexdigest()[:12])
    if not os.path.isfile(path):
        os.makedirs(out_dir, exist_ok=True)
        tmp = path + '.tmp-%d' % os.getpid()
        with open(tmp, 'wb') as f:
            f.write(raw)
        os.replace(tmp, path)
    return path
