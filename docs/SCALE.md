# Scale: worlds up to 200 services on one 32-vCPU host

ODYS generates worlds in four regimes and runs each on a kind cluster it created and owns. This page states what a world
requests, what admission asks for, and the caps of a 32-vCPU host.

No guard is relaxed. These all keep their rules and values:

- the materializer's capacity check (85% CPU and memory, 90% pods);
- `resources.assess`: fault amplification, the 25% safety margin and the tighten-only `prior` floors;
- the local cap validation;
- the kubelet pod cap.

What changed: arena-node requests are lower, there are limits, and the caps and maxPods are larger. On a 32-vCPU host the
guard admits small-sparse, small-dense and medium-mixed. It refuses large-dense on CPU.

## Arena-node requests and limits

Every world service is one arena-node pod. Its sizing is in `arena/internal/liveworld/deploy_cli.go`
(`arenaNodeRequest*`, `arenaNodeLimit*`).

Measured on the arena-node binary built from this tree, serving a generated large_dense leaf service (4 ms CPU work and
16 KiB allocation per request, OTLP export on), 20 s per rate:

| load | resident set | CPU |
|---|---|---|
| idle | 22.7 MiB | - |
| 10 rps | 27.1 MiB | 0.041 cores |
| 50 rps | 28.0 MiB | 0.215 cores |
| 200 rps | 31.4 MiB (high-water 31.8 MiB) | 0.674 cores |

| | CPU | memory | why |
|---|---|---|---|
| request | 50m | 64Mi | a world service sees a few rps: the 10 rps CPU with headroom, and twice the 200 rps memory peak |
| limit | 1000m | 256Mi | stops one runaway service from starving the world: one core, eight times the measured memory peak |

The previous request was 100m / 128Mi, with no limit. The materializer renders the limits block into every service
deployment (`materialize.ExecutionResourceProfile.ArenaNodeLimit`). The trace sink keeps its own memory limit from the
world's retention contract. With limits declared, the episode evidence's `memory_pressure` and `cpu_pressure` (limit
saturation) are now measured instead of NOT_APPLICABLE.

Why CPU stays small at any size: the trace sink bounds every world's span rate at about 1,672 spans/s, so a world's
modelled arena-node CPU at its safe peak (span rate times each execution's generated work plus 0.5 ms) is 2.5 cores for
small_sparse and 2.7 cores for large_dense (max over seeds 1-96). The model agrees with the live small_sparse evidence
(2.96 cores p95 for the whole namespace, datastores included).

## What a world requests

`arena/internal/liveworld/scale_test.go` (`TestEveryGeneratedWorldMaterializesOnA32VCPUHost`) generates seeds 1-96 of every regime,
materializes each world with the default deployment profile and the 32-vCPU capacity below, and checks each world
profile's request envelope covers it. `SCALE_ENVELOPES_OUT=<file>` writes the statistics the envelopes are derived from.
The largest large_dense world has 201 services (the front door counts as one).

| regime | worlds | services | requests at the largest world (cores / GiB / pods), 100m / 128Mi before | after (50m / 64Mi) |
|---|---|---|---|---|
| small_sparse | 96 | 16-26 | 4.55 / 9.1 / 38 | 3.20 / 7.5 / 38 |
| small_dense | 65 (31 infeasible seeds) | 26-46 | 8.35 / 13.4 / 66 | 6.00 / 10.6 / 66 |
| medium_mixed | 76 (20 infeasible seeds) | 46-81 | 13.00 / 18.8 / 111 | 9.20 / 14.0 / 111 |
| large_dense | 96 | 121-201 | 33.60 / 45.2 / 283 | 23.50 / 32.6 / 283 |

Requests include the traffic generator, datastores, brokers, the OTel collector and the trace sink (about 4 GiB in the
larger worlds). The datastores and brokers keep their requests.

## Admission per profile (the resource guard)

`resources.assess` asks for `need = max(requests x pods amplification, usage x fault amplification) x 1.25` when the
profile carries measured usage, else `requests x fault amplification x 1.25`. It never asks for less than the profile's
tighten-only `prior` floor (`prior x its amplification x 1.25`).

The guard is unchanged:

- **small-sparse:** unchanged. Its envelope is measured live, and its old requests still cover every world under the new
  sizing.
- **small-dense, medium-mixed, large-dense:** no live evidence.
  - Their request envelopes (`cpu_cores`, `memory_bytes`, `pods`) are now the largest generated world's requests under
    the new arena-node sizing (`DERIVED_OFFLINE`).
  - Everything else is exactly as before: no usage (NO_EVIDENCE), fault amplification 1.5, safety margin 0.25, and the
    v1 `prior` floor (0.12 cores and 96 MiB per service at services_max, plus 1 core / 1 GiB, amplification 1.5).
  - Lower requests therefore lower a need only down to that floor.

Needs (cores / GiB / pods) on the 32-vCPU caps below:

| profile | services | need before | 32-vCPU before | need now | fits 32 vCPU now |
|---|---|---|---|---|---|
| small-sparse | 15-25 | 7.50 / 10.9 / 51 | yes | 7.50 / 10.9 / 51 | yes |
| small-dense | 25-45 | 14.23 / 22.9 / 83 | yes | 12.00 / 19.8 / 83 | yes |
| medium-mixed | 45-80 | 22.84 / 33.1 / 139 | yes | 19.88 / 26.2 / 139 | yes |
| large-dense | 120-200 | 59.84 / 80.5 / 347 | no (cpu, memory) | 46.88 / 61.2 / 354 | no (cpu) |

large-dense's CPU need is its prior floor: 25 x 1.5 x 1.25 = 46.875 cores, which a 32-vCPU host cannot give.

- The 32-vCPU caps leave a world 30.94 CPUs.
- The guard admits large-dense from about 48 host CPUs: 46.88 plus the 1.05-CPU control plane. `LIMIT_RANGE` does not
  allow that today.
- Memory now fits: 61.2 of 61.9 GiB.
- Every large_dense world does pass the materializer's own capacity check on the 32-vCPU caps (requests only, see above).
  The admission guard is the stricter check, and it holds.

## Proposal for the owner: modelled usage admission (not enabled)

The guard amplifies requests by the 1.5 fault estimate and floors them with a v1 per-service estimate. Both stand in for
missing evidence of how a fault grows usage. The measurements on this page suggest that a model could stand in for that
evidence until a live world of each regime has run.

**What the model would claim:**

- Requests do not grow with a fault; only a surge pod adds requests, and the 25% margin covers it. So requests would be
  amplified by 1.0, and the `prior` would become that request model.
- Usage would be modelled from the live small-sparse evidence: 2.96 cores and 1.91 GB at 39 pods.
  - CPU is scaled by the modelled arena-node CPU ratio (2.67 / 2.55 for large_dense). The model rests on the trace sink
    bounding every world near 1,672 spans/s.
  - CPU adds 25m for each pod beyond 39, for the idle datastores.
  - Memory is scaled by pods.
- The 1.5 fault amplification would then apply to that modelled usage.

**What it would give** (cores / GiB / pods):

| profile | modelled usage (cores / GB) | need | fits 32 vCPU |
|---|---|---|---|
| small-dense | 4.27 / 3.2 | 8.01 / 13.2 / 83 | yes |
| medium-mixed | 4.89 / 5.4 | 11.50 / 17.5 / 139 | yes |
| large-dense | 9.20 / 13.8 | 29.38 / 40.8 / 354 | yes (95% of the CPU) |

**Why it is not enabled:** `resources.py` lets V1-derived numbers only raise a need, and a model is not a measurement.
Adopting it would lower large-dense's CPU need from 46.9 to 29.4 cores with no live large_dense evidence behind it.

**The evidence-based route:** run a large_dense world on a host the current guard admits (48+ CPUs), measure its usage
and fault amplification, and let `tools/derive_envelopes.py` record them as MEASURED. Measured usage then drives the
usage branch as the guard intends.

## The 32-vCPU caps

`ops/factory/v2/local_env.py`:

```
LARGE_WORLD_LIMITS = {'cpus': 32, 'memory_gib': 64, 'max_pods': 250, 'min_free_disk_gib': 20}
LIMIT_RANGE = {'cpus': (2, 32), 'memory_gib': (4, 128), 'max_pods': (20, 250), 'min_free_disk_gib': (5, 200)}
```

`odys local up --topology factory --cpus 32 --memory-gib 64 --max-pods 250 ...` gives the following caps:

- `node_caps` leaves the control plane the cluster overhead (1.05 CPUs, 2.05 GiB). No world pod runs there.
- Each of the two workers gets 15.47 CPUs and 31,718 MiB, and its kubelet admits 250 pods.
- A world gets 30.94 CPUs, 61.9 GiB and 500 pods in total.

The materializer's check of the largest (201-service) world on these caps: 23.5 of 26.3 cores, 32.6 of 52.7 GiB and 283
of 450 pods, all within its safe limits.

maxPods stays within the 254 pod addresses of kind's default /24 node pod CIDR. The defaults of `odys local up` (4 CPUs,
8 GiB, 60 pods) do not change.

## Telemetry bounds at 200 services

- The episode archive contract (`arena/internal/episodestore/archive.go`) was already sized for 200 services.
- The Prometheus range reader (`arena/internal/liveworld/prometheus_range_chunked.go`) splits a window into chunks of
  8 MiB or less. It holds at most 4,000,000 samples, about 9 times a 200-service window.
- The Brain 5 s reads (`episode_dual_cadence.go`) were bounded for a 150-service world. They now allow 60 s per read and
  75 s for the whole plane. That is about twice the estimated 200-service read: 1.33 M samples, about 100 MB on the wire.
- BrainView has no fixed count bound.

## Not covered here

- The Factory planner's world block still names regime small_sparse. It takes its cluster capacity from the judge
  authority's deployment (12,000m, 48,128 MiB, 165 pods), and at 90% pods that refuses any world above 148 pods.
- `host_capacity.max_services` probes 1 to 199 services.
- Mission Control lays out graphs above 60 nodes by clustering, and pages series at 400.
- Admission of large-dense on 32 vCPUs waits for measured large_dense usage, or for the owner's decision on the proposal
  above.
