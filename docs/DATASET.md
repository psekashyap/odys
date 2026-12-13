# Dataset

ODYS deals with two kinds of dataset. The first is the training dataset (released as `odys-dataset-day9-v1`), which the six frozen model
streams were trained on. ODYS does not train on it. It uses the feature table to check that the models score on this host exactly as they
did on the training host (golden parity), and to build inference-compatibility fixtures. The second is what ODYS
builds from its own Factory episodes: a per-episode admission record and, over a store of episodes, a dataset snapshot
with a split. No model has been trained on the second kind.

## The v1 model streams

The six streams are M1-RULES-V2-SC-CORE-N2R, M2-IF-CORE68-N2, M3-AE-BASE13-N1-W1 and M4-XGB-BASE13-W1, plus the two
fitted formulas M5-D01 and M5-D02 from training attempt `3b09a3c9b70afc514d31de978323d480`. All six were trained on
`dataset/DAY9-ML-RICH-FEATURES.csv` (below).

## The release

The data lives in the GitHub release `data-v1` ("ODYS v1 models and dataset"). It is a draft for now. The tag
`data-v1` is created when the release is published. The release has these assets:

| Asset | Size (bytes) | What it is |
|---|---:|---|
| `odys-models-v1.tar.gz` | 60,475,321 | The model bundle |
| `odys-dataset-day9-v1.tar.gz` | 8,855,164 | The training dataset package |
| `SHA256SUMS` | 350 | sha256 of the two archives, `model-artifacts.json` and `REDACTIONS.tsv` |
| `model-artifacts.json` | | The per-file manifest of the model bundle (also committed in this repository) |
| `REDACTIONS.tsv` | | The redaction record of the dataset package (see Redactions) |

The committed values are in three files next to the model code, and no value appears in more than one:

- `apps/odys-models/release-assets.json`: the repository, the tag, the status (`published-pending`), and the name,
  size and sha256 of the models archive and of `SHA256SUMS`. It also lists the six extra files the models archive
  carries, described below.
- `apps/odys-models/dataset-artifacts.json`: the name, size, sha256 and top directory of the dataset archive.
- `apps/odys-models/model-artifacts.json`: the sha256 of each of the 2,484 model files, by path. Setup never edits
  this file.

### Install

`./odys setup --models` downloads both archives and installs them:

| Archive | Installed into |
|---|---|
| `odys-models-v1.tar.gz` | the model root, `~/.odys/models` or `$ODYS_MODEL_ROOT` |
| `odys-dataset-day9-v1.tar.gz` | its own root, `~/.odys/datasets/day9-v1` or `$ODYS_DATASET_ROOT` (a path with a `datasets` component) |

The release URL is the setting `ODYS_RELEASE_URL`. It defaults to
`https://github.com/psekashyap/odys/releases/download/data-v1`. While the release is a draft, only an authenticated
owner can reach it. When `gh` holds a login, setup lists the repository's releases through the GitHub API, finds the
one whose `tag_name` is `data-v1` (drafts included) and fetches each asset by its id:
`gh api -H 'Accept: application/octet-stream' repos/<repo>/releases/assets/<id>`. When `gh` has no login, or that
fetch fails, setup uses plain HTTPS to `<release URL>/<asset>`, with the system CA bundle and the proxy set in the
environment. That route works once the release is public. A download that grows past the committed size is stopped.

Setup fetches `SHA256SUMS` first and checks it against its committed sha256. Then, for each archive, it checks that
`SHA256SUMS` lists the committed sha256, downloads the archive, and checks its size and sha256 before extracting
anything. A file that fails a check is deleted and nothing is installed. Extraction accepts regular files and
directories only, all under the archive's single top directory, which is stripped. Then:

- The models archive must hold every file `model-artifacts.json` lists and exactly six more:
  `apps/odys-models/parity/inputs/DAY9-ML-RICH-FEATURES.csv` (checked against its sha256 `6c359d65...dc9936`), the four
  files of `docs/odys-integration/m5-export/M5-REFERENCE-EXPORT/` (checked against that directory's own
  `SHA256SUMS`), and `docs/odys-integration/m5-export/acceptance/ACCEPTANCE.md` (covered by the archive hash). Any
  other file refuses the install. Each listed file is checked against `model-artifacts.json`.
- The dataset archive must hold a `SHA256SUMS` that lists every other file in it, and every file must match.

Nothing is installed when any file is wrong. Setup checks the destination before it fetches anything. It writes
nothing into a checkout, a Factory store or sealed evidence, and it follows no symbolic link inside the destination.
When the model root is this checkout, setup skips the model bundle and still installs the dataset. If one archive
fails, setup still tries the other. Running setup again over an exact install changes nothing. A release whose status
is not downloadable is reported as not downloaded, which does not count as a failure. The code is
`apps/odys-models/odys_models/release.py`.

A local copy of the models archive goes through the same checks: `./odys setup --models <path>/odys-models-v1.tar.gz`.
A directory laid out like the research tree also works, and each file in it is checked against `model-artifacts.json`.

To verify a manual download, run `shasum -a 256 -c SHA256SUMS` beside the assets. To verify an installed dataset, run
`cd ~/.odys/datasets/day9-v1 && shasum -a 256 -c SHA256SUMS`.

### Packing

Each archive has a single top directory, which carries the asset's name:

```
tar -C <parent> -czf odys-models-v1.tar.gz odys-models-v1
tar -C <parent> -czf odys-dataset-day9-v1.tar.gz DAY9-ML-RICH-V1-v0077-20261107T1950Z
```

A new archive needs new committed values (size and sha256 in `release-assets.json` or `dataset-artifacts.json`, and
a new `SHA256SUMS`). Setup refuses any archive whose values do not match.

## The training dataset

### Contents

The package `DAY9-ML-RICH-V1-v0077-20261107T1950Z` is an ML feature snapshot of the 123 eligible v0077 episodes:
derived features, labels, splits and provenance. The raw Prometheus exports and stage records stayed on the lab VM,
and the package only inventories them. Read the
package's `README.md` before using the data, in particular its training cautions. `DATASET-NOTES.md` describes how
this package differs from the custody snapshot.

| Path | What it is |
|---|---|
| `dataset/DAY9-ML-RICH-FEATURES.csv` | 68,128 rows: 3 join columns (`episode_key`, `window_index`, `service`), then 131 numerical features. sha256 `6c359d6546db828569da66825d51bcfcd14368e3470361d16980c5443cdc9936`. The six streams were trained on this file. |
| `dataset/DAY9-ML-RICH-300S-FAULT-ARM-ONLY.csv` | 22,269 fault-arm rows (w >= 19) with 36 300-second features |
| `dataset/*-SCHEMA.json` | The formula, source and screen result of each column |
| `dataset/FROZEN-P95-FUTURE-BLANKED-CELLS.csv` | Diagnostic only, never a model input |
| `dataset/ANALYSIS-EPISODE-INDEX.csv` | Split, arm, family and pair status of each episode. Evaluator truth. |
| `original/dataset-v0077/` | The frozen v0077 features, labels (`DAY9-ML-LABELS.csv`), splits (`DAY9-WORLD-GROUPED-SPLITS.json`), provenance, contract and validation |
| `original/EPISODES.json`, `original/DAY9-LOCAL-RESEARCH-ELIGIBILITY.json` | The episode list and the eligibility record |
| `original/MAC-EXPORT-V1-v0077.tar.gz.sha256` | The hash record of an archive that was left out (see Redactions) |
| `reports/` | Scientific validation, data quality, missingness, proxy screen, validation log, frozen-record check |
| `inventory/` | The inventory of the raw evidence used, with hashes and the source of each feature |
| `code/` | The extraction scripts, the pinned exporter and finaliser, `REVISION.json` |
| `ENVIRONMENT.json`, `SHA256SUMS`, `README.md`, `DATASET-NOTES.md` | Build environment, hashes, usage notes, package notes |

ODYS reads only the feature table, and it reads its copy from the model root. The models archive carries the same
file (same sha256) at `apps/odys-models/parity/inputs/DAY9-ML-RICH-FEATURES.csv`. Golden parity reads only the join
keys and the feature columns the six streams use (`apps/odys-models/odys_models/parity.py`). Cells are written as
`%.6g` strings. Some cells are empty, and the fitted pipelines handle empty cells. The README stresses that empty
does not mean zero.

### Labels and splits are evaluator truth

The package includes the labels and splits on purpose:

- `original/dataset-v0077/DAY9-ML-LABELS.csv`: one row per feature row, with the arm, the phase, `anomaly_label`
  and `target_service_flag`;
- `original/dataset-v0077/DAY9-WORLD-GROUPED-SPLITS.json`: the train, validation or test partition of each episode;
- `dataset/ANALYSIS-EPISODE-INDEX.csv`: each episode's split, arm and fault family.

They never reach the Brain or the scorers. The dataset is installed under its own root and never inside the model
root. Both installs, models and dataset, check this before anything is fetched or written: setup refuses a dataset
root inside the model root, or a model root inside the dataset root. The check compares real paths, ignores case on
macOS and Windows, and compares directory identity, so another name for the same directory counts as an overlap. The
Brain's input guard refuses any path under a `dataset`, `datasets` or `day9` directory, and it never names the
dataset root. So the dataset root must have a path component named `datasets` in its real path, as the default
`~/.odys/datasets/day9-v1` does. Setup refuses an `ODYS_DATASET_ROOT` without one. No module on the Brain path or
the scoring path names the dataset root or its manifest. The scorers' input scan
(`apps/odys-models/odys_models/brainview.py`) refuses any input that carries label, split, arm, phase, family, fault
or target columns or keys, at any depth of a view, with `LEAKAGE_CHECK_FAILED`. The one exception is the Kubernetes
pod phase that the view schema itself carries. `apps/odys-models/tests/test_truth_isolation.py` tests each of these
rules.

### The test split is no longer sealed

`DAY9-WORLD-GROUPED-SPLITS.json` defines a group split of about 60/20/20 into train, validation and test. Rows are
not independent: there are at most 70 independent groups. Until now the test partition was sealed. Once the release
is published, the training dataset's test split is public. It can then no longer serve as held-out evidence for any model,
ODYS v1 included, because anyone, or any model trained on public data, may have seen it. Results on that test
split after publication are development results only. Future evaluation uses fresh worlds that the Factory
generates and that no published data contains.

### Development-validation numbers

These numbers come from each candidate's `validation-metrics.json` in the model bundle
(`research/ml5/ML4/candidates/<stream>/`). They were computed on the training dataset's validation partition: 13,191 rows from 14
provenance groups, with 88 positive rows from 10 fault episodes. The validation partition was visible during
development, so these are development results and say nothing about accuracy on new worlds. The intervals are 95%
cluster-bootstrap intervals over the validation groups (B = 2000).

| Stream | Pooled window ROC AUC | Window PR AUC |
|---|---|---|
| M1-RULES-V2-SC-CORE-N2R | 0.869 (0.721 to 0.972) | 0.685 (0.311 to 0.934) |
| M2-IF-CORE68-N2 | 0.855 (0.679 to 0.971) | 0.243 (0.079 to 0.493) |
| M3-AE-BASE13-N1-W1 | 0.905 (0.770 to 0.990) | 0.446 (0.151 to 0.762) |
| M4-XGB-BASE13-W1 | 0.999 (0.996 to 1.000) | 0.947 (0.853 to 0.992) |

With 10 fault episodes, the intervals are wide. The README warns that a good supervised score may only mean that the
model recognised the service type, because ordinary pre-fault values already separate the fault's target service.
M1 to M4 alert at thresholds set at a 1% false-positive rate on out-of-fold training scores. The M5 formulas have no
threshold, and this repository records no development-validation numbers for them.

### Provenance

The package was built on 2026-11-07 (19:50Z) on the Factory V1 lab VM, with stdlib-only Python 3.12.3, from the 123
eligible v0077 episodes. The build validation verdict was PASS (`reports/SCIENTIFIC-VALIDATION-REPORT.md`). Two
independent builds were byte-identical (`reports/FROZEN-RECORDS-AND-REPRODUCIBILITY.json`). The package was copied
from the custody backup of that snapshot. Except for the files named under Redactions, every file is byte-identical
to the custody snapshot.

Windows are 15 seconds long and built from 5-second Prometheus scrapes. Window `w` covers
`[start + 15w, start + 15(w+1)]` and reads samples at or before its end. The feature builder ships in the package
(`code/01_build_features.py`, `code/pinned/d9_local_dataset.py`) and in the model bundle under
`research/datasets/day9-rich-v0077/code/`. `apps/odys-models/odys_models/features.py` pins the exporter's sha256.
ODYS computes live features by calling that same code and does not retype any formula.

The scores in each candidate's `validation-scores.npz` were recorded on the training host, a Mac. Golden parity
compares them with scores computed on this host, within fixed tolerances: absolute 1e-9 for M1 and M2, absolute or
relative 1e-9 for M3, absolute 1e-6 for M4, and absolute 1e-12 for the two formula streams. Parity reads only the
`score`, `status`, `episode`, `window_index` and `service` members of each `.npz`. A parity pass counts only for the
artifact bytes and the runtime it was recorded with. On a host with the models installed, `apps/odys-models/parity.py`
and `apps/odys-models/formula_parity.py reference` read the features CSV and the M5 reference export from the model
root by default.

### Redactions

Personal metadata in both archives was replaced with neutral placeholders. The model files are unchanged: every weight,
fitted parameter, scaler, recorded score and every file of code that scores is byte for byte the file it was before.

One mapping was used everywhere: Mac and VM home directories became `/home/user/`, the owner's name became `the owner`,
the owner's user names became `owner`, the Mac host name became `dev-mac` and the lab VM host name became `lab-vm`.
Only text was replaced. No file was removed, and the features table and the labels did not change. A first pass had
already replaced an e-mail-style VM user name in five files of the dataset package.

The replaced text sat in metadata: logs, reports, review and approval records, manifests, inventories and checksum
lists. 617 files of the models archive and 10 files of the dataset package were edited. Where a file records the sha256
(and size) of an edited file, that record was updated too, along every chain of such records. That includes the custody
manifest, the six-stream inventory, `model-artifacts.json` and the dataset package's `SHA256SUMS`. The release asset
`REDACTIONS.tsv` lists every edited file with its original and its new sha256. The edited files no longer match the
hashes the original research custody snapshot records for them, and `REDACTIONS.tsv` links the two.

Some occurrences were left as they are, because editing them would change a model file or break a check:

- Model files that carry metadata beside their parameters: the owner's name in the provenance fields of the two
  fitted M5 models, and Mac paths inside pickled detectors and other model objects.
- Files whose sha256 a check outside this release pins: the M5 normalization provenance records and the M5 reference
  export, which the M5 parity evidence and `apps/odys-models/odys_models/parity.py` pin, and the pinned feature exporter
  (`code/pinned/d9_local_dataset.py`), whose sha256 the feature builder checks when it runs, and
  `research/ml5/ML1/ML1-FEATURE-CONTRACT.json`, whose sha256 a model file the M5 adapter reads records.
- Records whose own sha256 is their name (the content-addressed training requests of the M5 campaigns).

Some of those unchanged files also record the sha256 of files that were edited. Those records still name the original
hash, and `REDACTIONS.tsv` gives the new one.

One archive, `original/MAC-EXPORT-V1-v0077.tar.gz`, contained the name many times and is pinned as its own custody
asset, so it was left out of the package. Its `.sha256` sidecar stays as a record. The package `README.md` still lists
that archive, because the README was not edited.

### Caveats

- The fixtures built from this dataset use the models' own training episodes. A scored record on them shows that
  inference works the same way. It says nothing about detection accuracy.
- Training window 0 starts at the episode's baseline start. Factory window 0 starts at the start of observation.
  The repository does not establish that the two are equivalent for the models, and records this as
  `TRAINING_WINDOW_ALIGNMENT_UNVERIFIED`.
- The fixture tool does not read the training grid's origin. It fits one origin per episode from two feature
  columns, and every other cell then checks that fit (`apps/odys-models/training_source_fixtures.py`).
- The training-time outputs of the formula streams (M5) are lost, so their golden parity is unverified. They can
  score in SHADOW only, under a separate computational-agreement class with a synthetic reference, and those scores
  are never used as decision evidence.

## Datasets that ODYS builds from Factory episodes

### Per-episode admission

`arena/internal/dataset` decides for each episode whether it is `TRAINABLE` or `NOT_TRAINABLE`, and records why
using a closed list of reasons such as `EFFECT_NOT_OBSERVED`, `HIDDEN_TRUTH_LEAK`, `CLEANUP_FAILED` and
`INTERVENED`. Archiving an episode does not make it training data. A Factory episode whose actuator was admitted
without qualification is `NOT_TRAINABLE` (`FACTORY_NOT_QUALIFIED`). A rejected episode is kept as forensic evidence
and never deleted.

The per-episode manifest (`arena.dataset.manifest.v1`) belongs to the label side. It names the catalogue scenario and
references the evaluator truth, so the Brain never sees it. Features and labels join only through the opaque episode
ID.

### Snapshot and split

`factory/tools/dataset_provider.py` reads a Factory store without writing to it. It checks every episode's
evidence and admits or rejects it with reasons. Failed episodes stay in the record. It then splits the
admitted episodes by world: the group key is `world_bundle_sha256`, so every episode of one world lands in the same
split. The default shares are calibration 20%, train 40%, validation 20% and test 20%. The calibration part is taken
from the 60% train share, so calibration worlds never overlap validation worlds. While there are few worlds, a split
can come out empty. That is reported, and worlds are not moved to fill it. The snapshot is write-once:
`MANIFEST.json`, `records/`, `admission/`, `SPLIT.json`, `AUDIT.tsv` and `SHA256SUMS`.

### Caveats

The qualification protocol is proposed but not adopted, and no qualification contract is frozen. So every episode
today is refused as a scientific sample, none is eligible for training, and no model has been trained on Factory
episodes (`docs/EVALUATION.md`).
