# Scale: worlds up to 200 services on one 32-vCPU host

ODYS generates worlds in four regimes and runs each on a kind cluster it created and owns. This page states what a world
requests, what admission asks for, and the caps of a 32-vCPU host. small-dense (38 services), medium (55
services) and a large_sparse fault episode (84 services) have run live on a 24-vCPU host; large-dense was refused there ([Measured](#measured-2026-12-09-one-24-vcpu--96-gib-host)).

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
| small_dense | 52 (44 infeasible seeds) | 26-46 | 8.35 / 13.4 / 66 | 6.00 / 11.2 / 66 |
| medium_mixed | 74 (22 infeasible seeds) | 46-81 | 13.00 / 18.8 / 111 | 9.20 / 14.6 / 111 |
| large_dense | 96 | 121-201 | 33.60 / 45.2 / 283 | 23.50 / 32.6 / 283 |

Requests include the traffic generator, datastores, brokers, the OTel collector and the trace sink (about 4 GiB in the
larger worlds). The datastores and brokers keep their requests.

Since the trace sink retains the whole 17 min capture window (77f75d30) the small_dense and medium_mixed rows were
derived again (2026-12-10): the larger sink raised their largest memory request above the old envelopes (small_dense
seeds 1 and 57, medium_mixed seeds 61 and 74), and the trace-retention bound makes more seeds infeasible. Their profiles'
`resource_envelope.memory_bytes` and its `prior` floor (the request model, amplification 1.0) are the new maximum
(12,012,486,656 and 15,636,365,312 bytes); CPU and pods are unchanged. Admission needs do not move: for both profiles the
calibrated usage times the fault amplification, not the requests or the floor, sets the memory need.
Envelope re-derived after the larger trace sink; the 6 stored references to the old profiles are sealed 2026-12-09 scale runs, unaffected (only admission and launch check the profile sha256), so nothing needed re-planning.

## Admission per profile: modelled usage

`resources.assess` asks for `need = max(requests x pods amplification, usage x fault amplification) x 1.25` when the
profile carries usage, else `requests x fault amplification x 1.25`. It never asks for less than the profile's
tighten-only `prior` floor (`prior x its amplification x 1.25`).

Every built-in profile now carries usage:

- **small-sparse:** measured live (2.96 cores and 1.91 GB p95 at 39 pods), with its measured fault amplification. It
  keeps its `prior` floor (4 cores, amplification 1.5).
- **small-dense, medium-mixed, large-dense:** usage is **calibrated** on the live 38- and 55-service worlds of
  2026-12-09 (`envelope_evidence.usage.status` CALIBRATED_LIVE, large-dense CALIBRATED_EXTRAPOLATED; the method is in
  each profile): `usage = services_max x per-service usage x 1.5 headroom`, with the largest per-service figures of the
  sweep, 0.0739 cores (worker-node p95, 2.81 cores at 38 services; 0.0645 at 55) and 0.1587 GiB (host MemAvailable drop
  at the world peak, 6.03 GiB at 38 services; 0.0944 at 55). Node totals include the datastores, brokers, collector,
  trace sink, kubelet and containerd, so the figure over-counts a service.
  - The fault amplification 1.5 (an estimate, NO_EVIDENCE) still applies to that usage. The 84-service fault episode
    below used 0.090 cores per service at its p95, inside the calibrated 0.111.
  - Requests do not grow with a fault; only a surge pod adds requests, and the 25% margin covers it. Requests are
    amplified by 1.0, and the `prior` floor is that request model. Requests and the floor are unchanged.

Needs (cores / GiB / pods) on the 32-vCPU caps below (`factory/tests/test_core.py` TestScale):

| profile | services | usage (cores / GB) | need | share of the world's 30.94 CPUs | fits 32 vCPU |
|---|---|---|---|---|---|
| small-sparse | 15-25 | 2.96 / 1.9 measured | 7.50 / 10.9 / 51 | 24% | yes |
| small-dense | 25-45 | 5.10 / 11.8 calibrated | 9.57 / 20.5 / 83 | 31% | yes |
| medium-mixed | 45-80 | 8.98 / 20.7 calibrated | 16.85 / 36.2 / 139 | 54% | yes |
| large-dense | 120-200 | 22.30 / 51.4 calibrated | 41.80 / 89.7 / 354 | 135% | **no** (CPU and memory) |

`resources.calibrated_max_services` scales a profile per service under the same rule (0.208 cores and 0.446 GiB per
service with the fault amplification and margin): 91 services on the sweep's caps (`odys up --cpus 20 --memory-gib 72`,
18.94 CPUs, CPU binds) and 138 on the 32-vCPU caps (memory binds). Before the calibration the modelled usage admitted
large-dense on the 32-vCPU caps at 29.4 cores.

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

## Measured: 2026-12-09, one 24-vCPU / 96 GiB host

A capacity sweep on a 24-vCPU, 96 GiB E2 VM (memory balloon empty throughout), build `dacea2350bba`, cluster
`./odys up --cpus 20 --memory-gib 72 --max-pods 250` (two workers of 9.47 CPUs and 34.97 GiB each). No ceiling was
raised and no host floor lowered. Deploy-only worlds (`./odys run healthy --profile P`):

| Profile | World | Admitted | Time to ready | Worker CPU (median / p95) | Worker memory (max) | Pods (max) | Brain tick (median / max) | Telemetry |
|---|---|---|---|---|---|---|---|---|
| small-dense | hc-1.6, 38 services | yes (5 keys skipped first) | 122 s | 2.6 / 2.8 cores | 3.0 GiB | 40 | 25 s / 142 s | view 19.4 MiB, live lane 917 MiB, archive 29 MiB |
| medium | hc-1.62, 55 services | yes (5 keys skipped first) | 417 s | 3.2 / 3.6 cores | 3.0 GiB | 57 | 30 s / 236 s | view 26.2 MiB, live lane 1,241 MiB, archive 23 MiB |
| large-dense | none | **no** | - | - | - | - | - | - |

Both admitted worlds ran VALID_EPISODE with cleanup CLEAN and no guard tick in breach (minimum host memory available
85 GiB; peak internal traffic 44 and 64 rps against the guard ceiling of 300). large-dense was refused
`STREAM_NO_ELIGIBLE_IN_BATCHES`: 1,022 keys judged, 0 eligible, all release-deterministic (972 traffic projection
ceiling: projected internal HTTP peaks of 168 to 181 rps exceed 50% of the ceiling of 300; 50 queue progress). The host
gate itself would have admitted up to 68 services at that moment. On this host the binding limit is the guard's
traffic ceiling, not CPU, memory or pods.

Notes:

- The read-only ladder (`factory/cli.py ... scale`, 16 keys per regime) found only small_sparse worlds that fit
  (largest 21 services); the run planner judges up to 1,024 keys and found the 38- and 55-service worlds.
- Brain tick time is the wall time of one live investigation over the 5 s view (`OBSERVATION.json`); worker CPU and
  memory are `docker stats` of the two worker node containers, summed, every 30 s within the episode window.
- Mission Control: at first it could not open these campaigns. `odysrec` refused a records directory above 20,000 files,
  and they stage 31,009 (38 services), 39,985 (55) and 66,119 (84) run records. The cap was a UI ingest limit.
  - The bound is now 250,000. A directory is listed first, and one over the bound is refused before any file is read.
  - Files are verified in parallel batches and admitted in file order, with every per-file check unchanged.
  - Features and scores no longer keep their bytes. A cited one is re-read and must match its verified sha256
    (SOURCE_INTEGRITY_FAILED otherwise).
  - Duplicate IDs are found with a map. The old scan was quadratic.
  - Measured with the loader alone on 39,985 records: load 95 s to 16 s, Go heap 380 to 204 MiB, RSS 811 to 562 MB.
    That projects to about 1.4 GB RSS per server at 100k records.
  - With `./odys ui up`, after the topology rendered (Brain / eval server RSS, records loaded in):

    | campaign | records | Brain RSS | eval RSS | load |
    |---|---|---|---|---|
    | 38 services | 31,009 | 478 MB | 436 MB | 18 s |
    | 55 services | 39,985 | 613 MB | 574 MB | 19 s |
    | 84 services | 66,119 | 977 MB | 896 MB | 36 s |

  - Topology screenshots: `~/odys-v1-out/scale/shots/topology-{38,55,84}svc.png` (outside the repository).
  - Not changed: the signed factory export's own 32,768-source bound (`internal/approval/factory.go`).

One fault episode on the largest regime that admitted one: `./odys run service-errors --profile medium` was refused
`STREAM_NO_ELIGIBLE_IN_BATCHES` (1,024 medium_mixed F03 keys judged, 0 eligible: 467 traffic projection ceiling, 236
not generated because the trace sink cannot retain the amplified requests, 204 load profile, 116 queue progress, 1 front
door ceiling). `--profile small-dense` admitted f03.297, 33 services (296 keys refused first), episode
`ep-ba7d66ecf2a323ebccc3`: VALID_EPISODE, cleanup CLEAN, ready in 401 s, guard 114 ticks with none in breach, worker CPU
3.9 / 5.4 cores, Brain tick 24.5 s median / 68 s max. Detection in 93 s, root cause svc-000 correct, the LOW
`rollout_restart` of svc-000 executed under governed authority and SUCCEEDED. Recovery was not credited: the live
evaluation is INCONCLUSIVE because only 7 of the 12 buckets of the 180 s window after the action were measured on the
sealed plane (the Factory scorecard records RECOVERY_VERIFIED for the replacement).

### Pushing further (same host, 2026-12-09 05:00-06:10Z)

**Traffic.** The guard's internal ceiling (300 rps), its cumulative (120,000) and trace (320,000) ceilings and the
planner's shares were not changed. Two findings:

- A bare single fault is driven at its world's own load-profile plan: arena-gate runs E2 v0 as the backstop overlay
  (since 2026-12-07). The planner still judged it at the steady plan of at least 1 rps. f03.297 recorded
  `EffectiveMilliRPS 306` and a guard front door of at most 0.36 rps. Commit `b6b50034` judges it at the load-profile
  plan's peak (F02, which runs E2/v1, and the bare E4 keep the steady rule).
- A world's rate cannot be lowered further. Large-dense worlds already run at 0.267 rps, the floor of the load evidence
  rule (20 requests per 75 s analysis window), with about 400 internal requests per front-door request. A lower rate
  would make the load profile INSUFFICIENT_EVIDENCE. So large worlds are bounded by the cumulative and trace ceilings
  over a 1,400 s episode, not by the rate.

Eligible worlds per regime, 64 sampled keys each, before and after `b6b50034` (`judge_control` / `judge_candidate`):

| regime | services | healthy control HC-1 | service-errors F03 before | F03 after | binding rejection after |
|---|---|---|---|---|---|
| small_dense | 26-46 | 8 (largest 37) | 0 | 19 (largest 46) | generate 15, cumulative 8, trace 7 |
| medium_mixed | 46-81 | 2 (largest 47) | 0 | 9 (largest 81) | cumulative 15, generate 14, trace 10 |
| large_sparse | 83-151 | 0 | 0 | 1 (135) | generate 32, cumulative 13, queue 8 |
| large_dense | 121-201 | 0 | 0 | 0 | cumulative 59 of 64 |

Healthy controls were already judged at the load-profile plan, so they are unchanged. They keep the 50% share, and the
55-service run is a reason to keep it: its measured internal peak (63.5 rps) was 1.35 times the projection (47.2 rps),
so the 1.6 peak factor under-predicts at low rates.

**The largest fault episode.** `./odys run service-errors --profile large-sparse` admitted f03.6, **84 services** (5
keys refused first; the planner takes the first eligible key, not the largest), episode `ep-a7f5c2980a3ff47ae16d`:

- VALID_EPISODE, cleanup CLEAN, ready in 436 s.
- Guard: 127 ticks, none in breach. Peak internal traffic 46 rps, front door 0.48 rps, 60,860 HTTP requests, 177,534
  spans.
- Workers: 5.2 cores median, 7.5 cores p95, 3.6 GiB. 86 containers.
- Brain: 49 s median and 318 s maximum per investigation. The 5 s view is 33 MiB, the live lane 1,565 MiB.
- Detection in 27 s. Root cause svc-000: correct at first, in the top k at the end.
- The LOW restart of svc-000 executed and SUCCEEDED. Recovery took 30 s and was **credited**.

**Missing recovery buckets (7 of 12 for f03.297).** Recording and reading are correct: the replacement pod's series is
joined, there are no scrape gaps, and the plane covers the window. The cause is the measurement definition. A 15 s
bucket's error rate needs at least 5 requests (`baseline_observer.MIN_REQ`). svc-000 carried 0.30 rps, 4.5 requests per
bucket, so the buckets alternated 5 and 4 and three measured buckets never fell in a row.

This is not a platform defect. The owner chose a planner floor that lifts, and the bucket size and credit rules are
unchanged. `planner.MIN_TARGET_RPS = 0.34` (at least `MIN_REQ / BUCKET_S`, 5 requests per 15 s bucket). A fault target
that carries less at the executed rate gets its world regenerated at the next load-profile tier (`floor_lift`: LOW, then
NORMAL, then HIGH), which is judged again under every ceiling and host admission. It is refused only when no tier lifts
it within them. f03.297 would now run at HEALTHY_NORMAL, with its target at 0.61 rps.

When the floor only refused (before the lift), the same 64 keys per regime, judged on the sweep's host, gave: F01 and F03
unchanged (19 / 9 / 1 / 0); F04 lost its only world in small_dense (1 to 0) and in medium_mixed (1 to 0); F09 dropped
from 8 to 7 in small_dense. The validated worlds under the lift are in
[LIVE-VALIDATION.md](LIVE-VALIDATION.md#demo-worlds-under-the-034-rps-target-floor-dry-run-2026-12-09-no-live-run).

The 84-service world's target carried more traffic, and its recovery was measured and credited.

The largest world operated live on this host: 55 services healthy (medium-mixed), 84 services with a fault, an executed
restart and a credited recovery (large_sparse).

## Not covered here

- The world judge (`arena/cmd/world-judge`) keeps its pilot deployment contract (12,000m, 48,128 MiB, 165 pods).
  Whether that limits planning of the larger profiles has not been checked on a run.
- `host_capacity.max_services` probes 1 to 512 services (`MAX_SERVICES_SEARCH`).
- Mission Control lays out graphs above 60 nodes by clustering, and its record navigator pages at 400. A factory export
  of an episode with more than 32,768 records is still refused (`internal/approval/factory.go` `maxFactoryConsumed`).
- The large-dense usage is extrapolated from the 38- and 55-service calibration; no large_dense world has run.
