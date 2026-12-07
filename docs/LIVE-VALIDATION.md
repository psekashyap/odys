# ODYS v1 live validation

One full live cycle of the 14 scenarios on an ODYS-owned local cluster (`./odys up`), driven by `./odys run` with the
live remediation loop (mode auto). Records are written by the tools; this page summarises them and names where each
row's evidence lives. Approvals of HIGH actions come from the owner (remote session) and are run with
`./odys approve|deny <hash>` exactly as instructed.

## Environment

| | |
|---|---|
| Host | GCP e2-standard-16: 16 vCPU, 62 GiB RAM, memory balloon present and not inflated (0 GiB) |
| Build | `./odys setup` of `odys-work` at the commit named in each row (BUILD-MANIFEST verified; executables built from a clean clone so they carry their VCS identity) |
| Cluster | `odys-local` (kind, Factory topology, 3 nodes), caps 12 CPU / 14 GiB / 64 pods, session mode auto |
| Fixed timing | 17 min capture window, onset 180-240 s, fault backstop onset + 600 s, HIGH approval TTL 300 s, evaluation window 180 s |
| Incident reports | template: `~/.odys/llm.env` is absent on this host, so no LLM narrative is attempted |

## Platform fixes made during the cycle

| Commit | Failure (evidence) | Fix |
|---|---|---|
| 0026e82f | Smoke F03 refused at preflight, before any world: `docker_image_provenance: the executable build identity is modified or unavailable` (campaign-20261207T081832Z). The checkout is a git worktree (`.git` is a file), and Go stamps no `vcs.revision`/`vcs.modified` there. | `odys setup` builds the arena executables from a temporary `git clone --shared` of the clean HEAD. |
| 7ad9879f | Smoke F03 INVALID in 3 min (ep-7627c9981fe8cc32feac): `scenario E2 traffic rate 0.455 is not a whole number of requests per second`. The round-1 fixed-timing E2 overlay drives the world's fractional load profile, and the plain factory-run path refused it. | A FactoryFaultVersion scenario deploys the world's load-profile spec. |

## Episodes

| # | Scenario | Seed (refused) | Episode verdict | Detection (delay) | Top hypothesis vs truth | Actions considered / rejected / executed | Tier, approval | Recovery | Evaluator | Conformance | Models scored / abstained | Incident report | Guard events | Failure class |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
