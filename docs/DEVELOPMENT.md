# Development

This page covers the repository layout, the test runner and its public profile, and the rules for changing code.
Installation is in [QUICKSTART.md](QUICKSTART.md).

## Repository layout

```text
odys                     the entry point (bash): routing, option allowlist, protected output paths
odys.env.example         every setting and its default
apps/
  odys-brain/            the Brain: detection, hypotheses, investigation, sealed decisions (Python)
  odys-models/           the six model streams: features, trust, parity gates, SHADOW scoring (Python; no artifacts)
  odys-demo/             launch path, live observer, post-seal pipeline, replay, reports, setup and status tools (Python)
  odys-mission-control/  the two servers (Go) and the web interface (React, TypeScript)
contracts/               JSON Schemas, seal rules and examples for the shared records
ops/factory/v2/          the Factory control plane, governance and connector, evaluators, episode science
ops/factory/             older Factory tooling the control plane and its tests still use (admission, preflight, release, ...)
arena/                   the arena executor (Go module): worlds, traffic, faults, telemetry, guard bridge, cleanup
day8eng/                 the resource guard and earlier lab tooling it depends on
tools/check/             the test runner, its manifests and the public pin ledger verifier
tools/integration/       pin and frozen-path tools
tools/odys-hold/         the host hold protocol
tools/package/           the reproducible package builder
docs/                    these documents; docs/PUBLIC-IDENTITIES.json lists files that differ from the private source
```

The Go module paths are `github.com/psekashyap/odys/arena` and
`github.com/psekashyap/odys/apps/odys-mission-control`.

Not in this repository: the trained model artifacts and their research records, sealed lab evidence, the operator's
approval scripts, the private lab release build, and the original application platform the project started from.

## The test runner

`./odys check` runs the items of a manifest (`tools/check/manifest.json`) and reports each as `PASS`, `FAIL`,
`TIMEOUT`, `NOT RUN` or `UNAVAILABLE`. Only `PASS` is green.

Before the first run, fetch every Go module the tests need (`./odys setup` fetches only what the demo builds; the
check itself runs with the module proxy off), and optionally create the pinned model runtime. The profile also needs
`ssh-keygen` (package `openssh-client`) for its signature tests:

```bash
for m in arena apps/odys-mission-control; do (cd "$m" && go mod download && go list -deps -test ./... > /dev/null); done
./odys setup --models                        # optional: the pinned model runtime (Python 3.12.3; about 655 MB)
```

```bash
./odys check --list                          # the items and what each establishes
./odys check --profile export                # the public profile: every item that can run from this repository
./odys check --profile export --only brain-evaluation,governed-remediation
./odys check --profile export --out DIR      # keep the logs and ODYS-CHECK.json; DIR must lie outside the checkout
```

Rules the runner enforces:

- **Isolation.** Stand-ins that refuse are first on `PATH` for `kubectl`, `docker`, `kind`, `helm`, `sg`, `sudo`,
  `crictl` and `ctr`; `KUBECONFIG` points nowhere; the Go module proxy is off; the umask is 022. A test can never reach
  a cluster.
- **Skips are counted.** A suite must run at least one test, and a skipped test fails its item unless the manifest
  declares the exact number of skips and why. The declared counts are printed on every run.
- **NOT RUN is not a pass.** An item whose requirement is missing (for example the model runtime) is `NOT RUN`, and
  the run is not green.
- **The lab store is untouched.** If a Factory store exists, its paths, sizes, modes and times are compared before and
  after; any change makes the run not green.
- **Exit status.** 0 green within the time budget; 1 not green; 2 the runner refused to start; 3 every item passed but
  the run exceeded the budget.

### The public profile and its UNAVAILABLE declarations

The `export` profile is the one to use in this repository. It runs the product items plus every Go package of the
arena module (item `arena-go`), within a 2,400-second budget. Tests that cannot run here are declared in
`tools/check/manifest.json` under `profiles.export.unavailable`, each by exact id and with its reason. They are
removed before the run and reported separately; they are never counted as passed, and a declaration that no longer
matches a test fails the run.

| Declared unavailable | Count | Why |
|---|---|---|
| whole items | 5 | `models-prefix-invariance`, `m5-shadow`, `m5-shadow-host`, `m5-implementation-agreement`, `day9-training-source-fixtures`: they read the model research records, private training data or the exact model runtime of the development host |
| commands inside items | 4 | the pin-drift comparison needs Git history (this repository has one commit; its pins are verified against `docs/PUBLIC-IDENTITIES.json` instead); two model tests read the golden parity record, which is withheld |
| tests inside items | 73 | `models-contract` 29, `m5-gate` 21, `arena-go` 15, `brain-evaluation` 4, `mission-control-api` 2, `operator-commands` 1, `scientific-replay` 1: each reads private lab evidence, recorded fixtures bound to private seeds, or withheld research records |
| ids declared for items that do not run here | 61 | tests of the whole items above |

`models-contract` is `NOT RUN` unless a Python 3.12.3 environment with exactly the packages of
`apps/odys-models/runtime-requirements.txt` exists (`./odys setup --models`, or `ODYS_MODELS_PYTHON`). Even then the
model streams abstain, because the artifacts are not published.

### Measured result

Measured on 2026-11-27 in a fresh clone of this repository with an empty home directory, after `./odys setup` and the
Go module step above, the Go module proxy off during the check, on an 8-CPU Linux host with no other heavy jobs. The
profile ran four times: once without the model runtime, then three times in a row after `./odys setup --models`.

| Item | Without the model runtime | With the model runtime (3 runs) | Tests |
|---|---|---|---|
| imports | PASS | PASS | - |
| pins | PASS (2 commands unavailable) | PASS | - |
| factory-contracts | PASS | PASS | 286 |
| governed-remediation | PASS | PASS | 156 |
| d1-d2-regressions | PASS | PASS | 80 |
| scientific-replay | PASS (1 test unavailable) | PASS | 194 |
| models-contract | NOT RUN: no model runtime | PASS (29 tests unavailable) | 11 |
| m5-gate | PASS (21 tests unavailable) | PASS | 26 |
| brain-evaluation | PASS (4 tests unavailable) | PASS | 335 |
| mission-control-api | PASS (2 tests unavailable, 29 declared skips) | PASS | 395 |
| operator-commands | PASS (1 test unavailable) | PASS | 117 |
| integration-tools | PASS | PASS | 84 |
| arena-go | PASS (15 tests unavailable, 90 declared skips) | PASS | 5,736 |

Without the model runtime the run reports 12 PASS and 1 NOT RUN (7,409 tests), which by the rules above is not green.
With the model runtime each of the three runs was GREEN: 13 PASS, 7,420 tests, about 17 minutes each.
The Mission Control web unit tests (78), typecheck, lint, API-type check and production build also passed in the same
clone (`cd apps/odys-mission-control/web && npm test && npm run typecheck && npm run lint && npm run check:api &&
npm run build`).

**Episode-harness timing.** `TestHandoffKeepsTheCompoundScheduleAndOverlap` (`arena/internal/episodeharness`)
compares the schedules of two simulated runs. It used to run them on a scaled wall clock with a 2-second tolerance and
failed intermittently. It now runs both on a stepped clock that advances only when the harness is idle, and it requires
the schedules to be exactly equal. It passed 75 consecutive runs at 1, 2 and 8 CPUs, 15 under the race detector and 40
with eight CPU-bound processes competing. Other episode-harness tests still use the scaled clock. Under the race
detector one of them (`TestE4V11CauseSuppressedCallerKeepsAnHonestEffect/partial`) failed once in a full-package run
and passed when rerun alone. The public profile and CI do not use the race detector.

## Working on one component

```bash
python3 -I -B apps/odys-brain/tests/test_brain.py                     # any Python suite runs by itself
python3 -I -B ops/factory/v2/tests/test_v2_governance.py
python3 -I -B contracts/test_contracts_rev2.py                       # two tests in test_contracts.py need the private model inventory
python3 -I contracts/odys_contracts.py check <record.json>            # VALID, or the list of problems
(cd arena && GOPROXY=off go test -p 2 ./internal/brainview/...)
(cd apps/odys-mission-control && umask 022 && go test ./internal/odysrec/...)
(cd apps/odys-mission-control/web && npx vitest run)
```

- Mission Control's Go tests need a umask of 022 or stricter: under 002 the private-directory tests correctly refuse
  the group-writable temporary directory.
- One Mission Control test creates a Unix socket in `TMPDIR`; a very long `TMPDIR` path exceeds the socket path limit.
- Browser tests need Chromium for Playwright (`npx playwright install chromium` in `apps/odys-mission-control/web`).
- 26 Mission Control tests need root (root-owned trust directories) and are declared skips outside a root-run gate.

## Rules for changes

- **Frozen paths.** `tools/integration/frozen-paths.txt` lists paths by Git object id: the arena module, the
  resource guard, the scenario catalogs, the release pins, the evaluator pin list and the live evaluator. The `pins`
  item fails when one of them changes. A change there is a release change and needs its own review.
- **Evaluator modules** are additionally pinned by SHA-256 in `apps/odys-demo/seq2_2_pins.sha256`.
- **Public identities.** `docs/PUBLIC-IDENTITIES.json` lists every file whose bytes differ from the private source,
  with its public SHA-256; `python3 -I -B tools/check/public_identities.py verify` checks them.
- **Never weaken a check to make it pass.** Do not add an `UNAVAILABLE` declaration, a declared skip or an allowlist
  entry for a test that fails for another reason. A test that needs private evidence is declared with its reason; any
  other failure is a defect.
- **Records are sealed.** Producers seal with `contracts/odys_contracts.py`; consumers verify before reading. A new
  record field is optional first, with its rule in `odys_contracts.py`, so existing records stay valid.
- **No new path to execution.** The Brain stays in OBSERVE or SHADOW mode, governance submits through `NoExecutor`,
  and Factory runs refuse the recovery handoff ([SAFETY.md](SAFETY.md)).

## Contributing

Issues that report a defect should include the command, its full output and `./odys doctor --offline`. A change
should come with the focused tests that show it, and `./odys check --profile export` should be no worse after it than
before. Changes to frozen paths, safety floors, governance defaults or evaluator rules are reviewed separately and are
not accepted as part of an unrelated change. See [LICENSE](../LICENSE) for the terms.
