# Scale: worlds up to 200 services on one 32-vCPU host

ODYS generates worlds in four regimes and runs each on a kind cluster it created and owns. This page states what a world
requests, what admission asks for, and the caps of a 32-vCPU host. None of these profiles has run on the current tree
yet: the live run on a real VM is still to do ([QUICKSTART.md](QUICKSTART.md#verification-still-to-do)).

`./odys run --profile` takes `small-sparse` (the default), `medium` (the medium-mixed envelope), `large-sparse` (judged
on the large-dense envelope; it has none of its own) and `large-dense` (`factory/planner.py` `RUN_PROFILES`). The
profiles are in `factory/profiles/`: `small-sparse`, `small-dense`, `medium-mixed` and `large-dense`.

These keep their rules and values:

- the materializer's capacity check (85% CPU and memory, 90% pods);
- `resources.assess`: the fault amplification of usage, the 25% safety margin and the tighten-only `prior` floor;
- the local cap validation, the host capacity gate and the kubelet pod cap;
- the resource guard that watches every running episode (its ceilings and abort).

What changed: arena-node requests are lower, there are limits, the caps and maxPods are larger, and the three profiles
without live evidence are admitted on modelled usage (owner decision 1). On a 32-vCPU host admission accepts every
profile; large-dense needs 29.4 of the 30.94 CPUs a world gets there.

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

## Admission per profile: modelled usage

`resources.assess` asks for `need = max(requests x pods amplification, usage x fault amplification) x 1.25` when the
profile carries usage, else `requests x fault amplification x 1.25`. It never asks for less than the profile's
tighten-only `prior` floor (`prior x its amplification x 1.25`).

Every built-in profile now carries usage:

- **small-sparse:** measured live (2.96 cores and 1.91 GB p95 at 39 pods), with its measured fault amplification. It
  keeps its `prior` floor (4 cores, amplification 1.5).
- **small-dense, medium-mixed, large-dense:** no live world has run, so usage is **modelled** from the small-sparse
  measurement (`envelope_evidence.usage.status` MODELED, the method is in each profile):
  - CPU: 2.9618 cores x the regime's modelled arena-node CPU over small-sparse's (3.093, 2.655 and 2.666 over 2.547),
    plus 25m for each pod beyond 39, for the idle datastores. The arena-node model rests on the trace sink bounding every
    world near 1,672 spans/s.
  - Memory: 1.91 GB x pods / 39.
  - The fault amplification 1.5 (an estimate, NO_EVIDENCE) applies to that usage.
  - Requests do not grow with a fault; only a surge pod adds requests, and the 25% margin covers it. Requests are
    amplified by 1.0, and the `prior` floor is that request model.

Needs (cores / GiB / pods) on the 32-vCPU caps below (`factory/tests/test_core.py` TestScale):

| profile | services | usage (cores / GB) | need | share of the world's 30.94 CPUs | fits 32 vCPU |
|---|---|---|---|---|---|
| small-sparse | 15-25 | 2.96 / 1.9 measured | 7.50 / 10.9 / 51 | 24% | yes |
| small-dense | 25-45 | 4.27 / 3.2 modelled | 8.01 / 13.2 / 83 | 26% | yes |
| medium-mixed | 45-80 | 4.89 / 5.4 modelled | 11.50 / 17.5 / 139 | 37% | yes |
| large-dense | 120-200 | 9.20 / 13.8 modelled | 29.38 / 40.8 / 354 | 95% | yes |

Before this change the three unmeasured profiles amplified their requests by 1.5 and kept the old per-service floor:
large-dense then needed 46.88 cores (25 x 1.5 x 1.25) and was refused on 32 vCPUs.

**The safety net:** a model is not a measurement, so nothing else moves. The caps, the host capacity gate
(`host_capacity`, MemAvailable and the balloon), the startup barrier and the resource guard's ceilings and abort during
every episode are unchanged; a world that uses more than modelled is stopped by the guard and cleaned up, and its
measurement is kept.

**Replacing the model with evidence:** run a world of the regime, let `factory/tools/derive_envelopes.py` record its usage and
fault amplification as MEASURED; measured usage then replaces the modelled numbers in the usage branch.

## The 32-vCPU caps

`factory/local_env.py`:

```
LARGE_WORLD_LIMITS = {'cpus': 32, 'memory_gib': 64, 'max_pods': 250, 'min_free_disk_gib': 20}
LIMIT_RANGE = {'cpus': (2, 32), 'memory_gib': (4, 128), 'max_pods': (20, 250), 'min_free_disk_gib': (5, 200)}
```

`./odys up --cpus 32 --memory-gib 64 --max-pods 250` gives the following caps:

- `node_caps` leaves the control plane the cluster overhead (1.05 CPUs, 2.05 GiB). No world pod runs there.
- Each of the two workers gets 15.47 CPUs and 31,718 MiB, and its kubelet admits 250 pods.
- A world gets 30.94 CPUs, 61.9 GiB and 500 pods in total.

The materializer's check of the largest (201-service) world on these caps: 23.5 of 26.3 cores, 32.6 of 52.7 GiB and 283
of 450 pods, all within its safe limits.

maxPods stays within the 254 pod addresses of kind's default /24 node pod CIDR. Without options, `./odys up` uses
`EXECUTION_LIMITS`: 9 CPUs, 14 GiB, 64 pods and a 20 GiB free-disk floor, enough for small-sparse. One host takes up to
8 clusters (`odys up --clusters N`); cluster i has its own home and the Prometheus port 19092 + i. A cluster session
expires after 12 hours by default (`--ttl-hours`, at most 24).

## Scrape cadence

Every profile scrapes at 5 s (`scrape_interval_s` in each profile), and the 5 s Brain plane is on by default
(`factory/family_inputs.py` `brain_plane_5s_for`). Its estimated cost (estimates until a live run measures them): no
change to the scrape itself, extra reads of about 12, 22, 40 and 100 MB per episode for small-sparse, small-dense,
medium-mixed and large-dense, and admission unchanged at 7.50, 8.01, 11.50 and 29.38 cores and 10.9, 13.2, 17.5 and
40.8 GiB.

## Telemetry bounds at 200 services

- The episode archive contract (`arena/internal/episodestore/archive.go`) was already sized for 200 services.
- The Prometheus range reader (`arena/internal/liveworld/prometheus_range_chunked.go`) splits a window into chunks of
  8 MiB or less. It holds at most 4,000,000 samples, about 9 times a 200-service window.
- The Brain 5 s reads (`arena/internal/liveworld/episode_dual_cadence.go`) were bounded for a 150-service world. They now allow 60 s per read and
  75 s for the whole plane. That is about twice the estimated 200-service read: 1.33 M samples, about 100 MB on the wire.
- BrainView has no fixed count bound.

## Not covered here

- The world judge (`arena/cmd/world-judge`) keeps its pilot deployment contract (12,000m, 48,128 MiB, 165 pods).
  Whether that limits planning of the larger profiles has not been checked on a run.
- `host_capacity.max_services` probes 1 to 512 services (`MAX_SERVICES_SEARCH`).
- Mission Control lays out graphs above 60 nodes by clustering, and its record navigator pages at 400.
- The modelled usage of small-dense, medium-mixed and large-dense waits for live evidence of those regimes.
