# Third-party notices

This file lists the third-party software that ODYS uses, with the version and the licence of each package. It was generated on 2026-11-27 from the dependency manifests of this repository (`arena/go.mod`, `arena/go.sum`, `apps/odys-mission-control/go.mod`, `apps/odys-mission-control/go.sum`, `apps/odys-mission-control/web/package-lock.json` and `apps/odys-models/runtime-requirements.txt`). Each licence was identified from the licence file or the package metadata of the exact version, read offline from a local Go module cache, an `npm ci` install of the same lock file and an install of the pinned Python packages. It is an engineering inventory, not legal advice.

## What this repository contains

- **No vendored third-party code, fonts or binary assets.** A search of every tracked file found no `vendor/` or `third_party/` tree, no font, image or minified library from another project, and no third-party licence or copyright header. The only image, `apps/odys-mission-control/web/public/odys.svg`, is a small icon of four basic shapes with no third-party attribution.
- **Dependencies are fetched, not shipped.** `go` downloads the Go modules, `npm ci` installs the web packages and `pip` installs the optional model runtime. Each package arrives with its own licence text.
- **If you distribute a build**, such as a Go binary, a container image or the built web bundle (`apps/odys-mission-control/web/dist`), that build contains third-party code. Ship the licence texts of the packages it contains, and the NOTICE files reproduced at the end of this file.

## Summary

| Ecosystem | Scope | Packages | Licences |
|---|---|---|---|
| Go | `arena` (linked into the binaries and tests) | 49 | Apache-2.0 19, BSD-3-Clause 13, MIT 12, BSD-2-Clause 2, Apache-2.0 AND BSD-3-Clause 1, Apache-2.0 AND BSD-3-Clause AND MIT 1, Apache-2.0 AND MIT 1 |
| Go | `apps/odys-mission-control` (linked) | 4 | Apache-2.0 1, Apache-2.0 AND BSD-3-Clause AND MIT 1, Apache-2.0 AND MIT 1, BSD-3-Clause 1 |
| Go | toolchain and standard library | 2 | BSD-3-Clause 2 |
| npm | Mission Control web, runtime dependencies | 12 | MIT 10, OFL-1.1 2 |
| npm | Mission Control web, build, test and lint tools | 333 | MIT 276, Apache-2.0 23, ISC 16, BSD-2-Clause 8, BSD-3-Clause 3, MPL-2.0 2, (MIT OR CC0-1.0) 1, BlueOak-1.0.0 1, CC-BY-4.0 1, MIT-0 1, Python-2.0 1 |
| Python | optional model runtime (`apps/odys-models/runtime-requirements.txt`) | 13 | BSD-3-Clause 6, Apache-2.0 2, MIT 2, Apache-2.0 OR BSD-3-Clause 1, BSD-3-Clause AND 0BSD AND MIT AND Zlib AND CC0-1.0 1, LicenseRef-NVIDIA-Proprietary 1 |
| Java | TLA+ tools `tla2tools.jar` v1.7.4, fetched and sha256-checked by `tools/formal/tlc.py fetch`; used only to model-check `formal/`, never shipped | 1 | MIT (the jar also carries the EPL-2.0 text for components it bundles) |

The rest of the Python code uses the standard library only.

## Licences that need attention

None of the linked Go modules or web runtime dependencies is under a copyleft licence. These packages have terms beyond keeping a permissive notice:

| Package | Licence | Where it is used | What it means |
|---|---|---|---|
| `@fontsource-variable/inter` 5.3.0, `@fontsource-variable/jetbrains-mono` 5.3.0 | OFL-1.1 | web runtime: the font files are bundled into the built web app | ship the OFL text with any built web bundle; do not sell the fonts on their own; keep the reserved font names |
| `axe-core` 4.10.3, `@axe-core/playwright` 4.10.2 | MPL-2.0 (file-level copyleft) | dev only: accessibility checks in the end-to-end tests; not bundled | modified MPL files must stay under MPL-2.0 |
| `caniuse-lite` (see the npm table) | CC-BY-4.0 | dev only: browser data for the build tool | attribution licence on data |
| `argparse` 2.0.1 | Python-2.0 | dev only (a dependency of `js-yaml`) | permissive PSF licence |
| `nvidia-nccl-cu13` 2.32.6 | NVIDIA proprietary licence | optional model runtime: installed by `pip` as an xgboost dependency on linux-x86_64 | not open source; ODYS does not redistribute it. Do not vendor it or publish an image that contains it without reviewing the NVIDIA terms |
| `numpy`, `scipy`, `scikit-learn` wheels | BSD-3-Clause, with bundled runtime libraries | optional model runtime | the wheels bundle OpenBLAS and LAPACK (BSD) and the GCC runtime under GPL-3.0-or-later WITH GCC-exception-3.1; the exception keeps them usable under the packages' own licences |
| Apache-2.0 modules with a NOTICE file | Apache-2.0 §4(d) | Go: see the NOTICE section | reproduce the NOTICE content in a binary or image distribution |

Evidence gaps, stated so that nothing is presented as verified when it was not:

- 13 npm packages declare a licence in their `package.json` but ship no licence file; their licence is taken from that declaration.
- 49 npm packages are optional platform binaries for other operating systems or CPUs (esbuild, rollup and similar). They are not installed on linux-x86_64, so their licence is the one `package-lock.json` declares.
- 16 Go modules appear only in `go.mod` or as checksum entries in `go.sum` and are not linked into any package or test of this repository (listed below). They were not in the local module cache, so their licences were not read.
- Container images that a world pulls into your own cluster (PostgreSQL, Redis, RabbitMQ, MinIO, Kafka) are separate services under their own licences, some of them copyleft or source-available. ODYS does not redistribute them, and this inventory does not cover them.

## Go modules: `arena`

Linked packages, from `go list -deps -test ./...` in the module directory.

| Module | Version | Licence | Licence file (in the module) | NOTICE |
|---|---|---|---|---|
| `github.com/beorn7/perks` | v1.0.1 | MIT | LICENSE |  |
| `github.com/cenkalti/backoff/v4` | v4.3.0 | MIT | LICENSE |  |
| `github.com/cespare/xxhash/v2` | v2.3.0 | MIT | LICENSE.txt |  |
| `github.com/dgryski/go-rendezvous` | v0.0.0-20200823014737-9f7001d12a5f | MIT | LICENSE |  |
| `github.com/dustin/go-humanize` | v1.0.1 | MIT | LICENSE |  |
| `github.com/go-ini/ini` | v1.67.0 | Apache-2.0 | LICENSE |  |
| `github.com/go-logr/logr` | v1.4.2 | Apache-2.0 | LICENSE |  |
| `github.com/go-logr/stdr` | v1.2.2 | Apache-2.0 | LICENSE |  |
| `github.com/goccy/go-json` | v0.10.5 | MIT | LICENSE |  |
| `github.com/google/uuid` | v1.6.0 | BSD-3-Clause | LICENSE |  |
| `github.com/grpc-ecosystem/grpc-gateway/v2` | v2.22.0 | BSD-3-Clause | LICENSE |  |
| `github.com/jackc/pgpassfile` | v1.0.0 | MIT | LICENSE |  |
| `github.com/jackc/pgservicefile` | v0.0.0-20240606120523-5a60cdf6a761 | MIT | LICENSE |  |
| `github.com/jackc/pgx/v5` | v5.7.2 | MIT | LICENSE |  |
| `github.com/jackc/puddle/v2` | v2.2.2 | MIT | LICENSE |  |
| `github.com/klauspost/compress` | v1.17.11 | Apache-2.0 AND BSD-3-Clause AND MIT | LICENSE |  |
| `github.com/klauspost/cpuid/v2` | v2.2.9 | MIT | LICENSE |  |
| `github.com/minio/crc64nvme` | v1.0.1 | Apache-2.0 | LICENSE |  |
| `github.com/minio/md5-simd` | v1.1.2 | Apache-2.0 AND BSD-3-Clause | LICENSE |  |
| `github.com/minio/minio-go/v7` | v7.0.88 | Apache-2.0 | LICENSE | yes |
| `github.com/munnerz/goautoneg` | v0.0.0-20191010083416-a7dc8b61c822 | BSD-3-Clause | LICENSE |  |
| `github.com/pierrec/lz4/v4` | v4.1.22 | BSD-3-Clause | LICENSE |  |
| `github.com/prometheus/client_golang` | v1.20.5 | Apache-2.0 | LICENSE | yes |
| `github.com/prometheus/client_model` | v0.6.1 | Apache-2.0 | LICENSE | yes |
| `github.com/prometheus/common` | v0.55.0 | Apache-2.0 | LICENSE | yes |
| `github.com/prometheus/procfs` | v0.15.1 | Apache-2.0 | LICENSE | yes |
| `github.com/rabbitmq/amqp091-go` | v1.13.0 | BSD-2-Clause | LICENSE |  |
| `github.com/redis/go-redis/v9` | v9.7.0 | BSD-2-Clause | LICENSE |  |
| `github.com/rs/xid` | v1.6.0 | MIT | LICENSE |  |
| `github.com/twmb/franz-go` | v1.18.1 | BSD-3-Clause | LICENSE |  |
| `github.com/twmb/franz-go/pkg/kadm` | v1.15.0 | BSD-3-Clause | LICENSE |  |
| `github.com/twmb/franz-go/pkg/kmsg` | v1.9.0 | BSD-3-Clause | LICENSE |  |
| `go.opentelemetry.io/otel` | v1.29.0 | Apache-2.0 | LICENSE |  |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace` | v1.29.0 | Apache-2.0 | LICENSE |  |
| `go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc` | v1.29.0 | Apache-2.0 | LICENSE |  |
| `go.opentelemetry.io/otel/metric` | v1.29.0 | Apache-2.0 | LICENSE |  |
| `go.opentelemetry.io/otel/sdk` | v1.29.0 | Apache-2.0 | LICENSE |  |
| `go.opentelemetry.io/otel/trace` | v1.29.0 | Apache-2.0 | LICENSE |  |
| `go.opentelemetry.io/proto/otlp` | v1.3.1 | Apache-2.0 | LICENSE |  |
| `golang.org/x/crypto` | v0.33.0 | BSD-3-Clause | LICENSE |  |
| `golang.org/x/net` | v0.35.0 | BSD-3-Clause | LICENSE |  |
| `golang.org/x/sync` | v0.11.0 | BSD-3-Clause | LICENSE |  |
| `golang.org/x/sys` | v0.30.0 | BSD-3-Clause | LICENSE |  |
| `golang.org/x/text` | v0.22.0 | BSD-3-Clause | LICENSE |  |
| `google.golang.org/genproto/googleapis/api` | v0.0.0-20240822170219-fc7c04adadcd | Apache-2.0 | LICENSE |  |
| `google.golang.org/genproto/googleapis/rpc` | v0.0.0-20240822170219-fc7c04adadcd | Apache-2.0 | LICENSE |  |
| `google.golang.org/grpc` | v1.65.0 | Apache-2.0 | LICENSE | yes |
| `google.golang.org/protobuf` | v1.34.2 | BSD-3-Clause | LICENSE |  |
| `gopkg.in/yaml.v3` | v3.0.1 | Apache-2.0 AND MIT | LICENSE | yes |

## Go modules: `apps/odys-mission-control`

Linked packages, from `go list -deps -test ./...` in the module directory.

| Module | Version | Licence | Licence file (in the module) | NOTICE |
|---|---|---|---|---|
| `github.com/klauspost/compress` | v1.17.11 | Apache-2.0 AND BSD-3-Clause AND MIT | LICENSE |  |
| `github.com/santhosh-tekuri/jsonschema/v6` | v6.0.1 | Apache-2.0 | LICENSE |  |
| `golang.org/x/text` | v0.14.0 | BSD-3-Clause | LICENSE |  |
| `gopkg.in/yaml.v3` | v3.0.1 | Apache-2.0 AND MIT | LICENSE | yes |

## Go toolchain

The Go standard library and runtime are linked into every Go binary. Licence: BSD-3-Clause (`LICENSE` of the Go distribution). The arena module asks for Go 1.22 or newer; the Mission Control module names go 1.24.

## Go modules not linked

| Module | Version | Where it appears |
|---|---|---|
| `github.com/bsm/ginkgo/v2` | v2.12.0 | `arena` |
| `github.com/bsm/gomega` | v1.27.10 | `arena` |
| `github.com/davecgh/go-spew` | v1.1.1 | `arena` |
| `github.com/felixge/httpsnoop` | v1.0.4 | `arena` |
| `github.com/google/go-cmp` | v0.6.0 | `arena` |
| `github.com/kr/pretty` | v0.3.1 | `arena` |
| `github.com/kr/text` | v0.2.0 | `arena` |
| `github.com/kylelemons/godebug` | v1.1.0 | `arena` |
| `github.com/pmezard/go-difflib` | v1.0.0 | `arena` |
| `github.com/rogpeppe/go-internal` | v1.13.1 | `arena` |
| `github.com/stretchr/testify` | v1.9.0 | `arena` |
| `go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp` | v0.54.0 | `arena` |
| `go.uber.org/goleak` | v1.3.0 | `arena` |
| `gopkg.in/check.v1` | v1.0.0-20201130134442-10cb98267c6c | `arena` |
| `github.com/dlclark/regexp2` | v1.11.0 | `apps/odys-mission-control` |
| `gopkg.in/check.v1` | v0.0.0-20161208181325-20d25e280405 | `apps/odys-mission-control` |

## npm: Mission Control web runtime dependencies

From `apps/odys-mission-control/web/package-lock.json` (lockfile v3): every package the lock does not mark `dev`.

| Package | Version | Licence | Evidence |
|---|---|---|---|
| `@dagrejs/dagre` | 1.1.8 | MIT | licence file and package.json |
| `@dagrejs/graphlib` | 2.2.4 | MIT | licence file and package.json |
| `@fontsource-variable/inter` | 5.3.0 | OFL-1.1 | licence file and package.json |
| `@fontsource-variable/jetbrains-mono` | 5.3.0 | OFL-1.1 | licence file and package.json |
| `@tanstack/query-core` | 5.104.2 | MIT | licence file and package.json |
| `@tanstack/react-query` | 5.104.2 | MIT | licence file and package.json |
| `@tanstack/react-virtual` | 3.14.17 | MIT | licence file and package.json |
| `@tanstack/virtual-core` | 3.19.2 | MIT | licence file and package.json |
| `react` | 19.2.3 | MIT | licence file and package.json |
| `react-dom` | 19.2.3 | MIT | licence file and package.json |
| `scheduler` | 0.27.0 | MIT | licence file and package.json |
| `uplot` | 1.6.32 | MIT | licence file and package.json |

## npm: Mission Control web build, test and lint tools

From `apps/odys-mission-control/web/package-lock.json` (lockfile v3): every package the lock marks `dev`.

| Package | Version | Licence | Evidence |
|---|---|---|---|
| `@asamuzakjp/css-color` | 3.2.0 | MIT | licence file and package.json |
| `@axe-core/playwright` | 4.10.2 | MPL-2.0 | licence file and package.json |
| `@babel/code-frame` | 7.29.7 | MIT | licence file and package.json |
| `@babel/compat-data` | 7.29.7 | MIT | licence file and package.json |
| `@babel/core` | 7.29.7 | MIT | licence file and package.json |
| `@babel/generator` | 7.29.8 | MIT | licence file and package.json |
| `@babel/helper-compilation-targets` | 7.29.7 | MIT | licence file and package.json |
| `@babel/helper-globals` | 7.29.7 | MIT | licence file and package.json |
| `@babel/helper-module-imports` | 7.29.7 | MIT | licence file and package.json |
| `@babel/helper-module-transforms` | 7.29.7 | MIT | licence file and package.json |
| `@babel/helper-plugin-utils` | 7.29.7 | MIT | licence file and package.json |
| `@babel/helper-string-parser` | 7.29.11 | MIT | licence file and package.json |
| `@babel/helper-validator-identifier` | 7.29.7 | MIT | licence file and package.json |
| `@babel/helper-validator-option` | 7.29.7 | MIT | licence file and package.json |
| `@babel/helpers` | 7.29.10 | MIT | licence file and package.json |
| `@babel/parser` | 7.29.11 | MIT | licence file and package.json |
| `@babel/plugin-transform-react-jsx-self` | 7.29.7 | MIT | licence file and package.json |
| `@babel/plugin-transform-react-jsx-source` | 7.29.7 | MIT | licence file and package.json |
| `@babel/runtime` | 7.29.10 | MIT | licence file and package.json |
| `@babel/template` | 7.29.7 | MIT | licence file and package.json |
| `@babel/traverse` | 7.29.10 | MIT | licence file and package.json |
| `@babel/types` | 7.29.11 | MIT | licence file and package.json |
| `@csstools/color-helpers` | 5.1.0 | MIT-0 | licence file and package.json |
| `@csstools/css-calc` | 2.1.4 | MIT | licence file and package.json |
| `@csstools/css-color-parser` | 3.1.0 | MIT | licence file and package.json |
| `@csstools/css-parser-algorithms` | 3.0.5 | MIT | licence file and package.json |
| `@csstools/css-tokenizer` | 3.0.4 | MIT | licence file and package.json |
| `@esbuild/aix-ppc64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/android-arm` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/android-arm64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/android-x64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/darwin-arm64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/darwin-x64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/freebsd-arm64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/freebsd-x64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-arm` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-arm64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-ia32` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-loong64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-mips64el` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-ppc64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-riscv64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-s390x` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/linux-x64` | 0.28.2 | MIT | package.json only (no licence file) |
| `@esbuild/netbsd-arm64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/netbsd-x64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/openbsd-arm64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/openbsd-x64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/openharmony-arm64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/sunos-x64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/win32-arm64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/win32-ia32` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@esbuild/win32-x64` | 0.28.2 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@eslint-community/eslint-utils` | 4.10.1 | MIT | licence file and package.json |
| `@eslint-community/regexpp` | 4.12.2 | MIT | licence file and package.json |
| `@eslint/config-array` | 0.21.2 | Apache-2.0 | licence file and package.json |
| `@eslint/config-helpers` | 0.4.2 | Apache-2.0 | licence file and package.json |
| `@eslint/core` | 0.17.0 | Apache-2.0 | licence file and package.json |
| `@eslint/eslintrc` | 3.3.7 | MIT | licence file and package.json |
| `@eslint/js` | 9.39.5 | MIT | licence file and package.json |
| `@eslint/object-schema` | 2.1.7 | Apache-2.0 | licence file and package.json |
| `@eslint/plugin-kit` | 0.4.1 | Apache-2.0 | licence file and package.json |
| `@humanfs/core` | 0.19.2 | Apache-2.0 | licence file and package.json |
| `@humanfs/node` | 0.16.8 | Apache-2.0 | licence file and package.json |
| `@humanfs/types` | 0.15.0 | Apache-2.0 | package.json only (no licence file) |
| `@humanwhocodes/module-importer` | 1.0.1 | Apache-2.0 | licence file and package.json |
| `@humanwhocodes/retry` | 0.4.3 | Apache-2.0 | licence file and package.json |
| `@jridgewell/gen-mapping` | 0.3.13 | MIT | licence file and package.json |
| `@jridgewell/remapping` | 2.3.5 | MIT | licence file and package.json |
| `@jridgewell/resolve-uri` | 3.1.2 | MIT | licence file and package.json |
| `@jridgewell/sourcemap-codec` | 1.6.0 | MIT | licence file and package.json |
| `@jridgewell/trace-mapping` | 0.3.31 | MIT | licence file and package.json |
| `@napi-rs/lzma-linux-x64-gnu` | 1.5.1 | MIT | package.json only (no licence file) |
| `@playwright/test` | 1.63.0 | Apache-2.0 | licence file and package.json |
| `@redocly/ajv` | 8.11.2 | MIT | licence file and package.json |
| `@redocly/config` | 0.22.0 | MIT | licence file and package.json |
| `@redocly/openapi-core` | 1.34.22 | MIT | package.json only (no licence file) |
| `@rolldown/pluginutils` | 1.0.0-rc.3 | MIT | licence file and package.json |
| `@rollup/rollup-android-arm-eabi` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-android-arm64` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-darwin-arm64` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-darwin-x64` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-freebsd-arm64` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-freebsd-x64` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-arm-gnueabihf` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-arm-musleabihf` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-arm64-gnu` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-arm64-musl` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-loong64-gnu` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-loong64-musl` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-ppc64-gnu` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-ppc64-musl` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-riscv64-gnu` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-riscv64-musl` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-s390x-gnu` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-linux-x64-gnu` | 4.65.1 | MIT | package.json only (no licence file) |
| `@rollup/rollup-linux-x64-musl` | 4.65.1 | MIT | package.json only (no licence file) |
| `@rollup/rollup-openbsd-x64` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-openharmony-arm64` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-win32-arm64-msvc` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-win32-ia32-msvc` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-win32-x64-gnu` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@rollup/rollup-win32-x64-msvc` | 4.65.1 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `@testing-library/dom` | 10.4.2 | MIT | licence file and package.json |
| `@testing-library/react` | 16.3.3 | MIT | licence file and package.json |
| `@types/aria-query` | 5.0.4 | MIT | licence file and package.json |
| `@types/babel__core` | 7.20.5 | MIT | licence file and package.json |
| `@types/babel__generator` | 7.27.0 | MIT | licence file and package.json |
| `@types/babel__template` | 7.4.4 | MIT | licence file and package.json |
| `@types/babel__traverse` | 7.28.0 | MIT | licence file and package.json |
| `@types/chai` | 5.2.3 | MIT | licence file and package.json |
| `@types/deep-eql` | 4.0.2 | MIT | licence file and package.json |
| `@types/estree` | 1.0.9 | MIT | licence file and package.json |
| `@types/json-schema` | 7.0.15 | MIT | licence file and package.json |
| `@types/node` | 22.20.5 | MIT | licence file and package.json |
| `@types/react` | 19.2.7 | MIT | licence file and package.json |
| `@types/react-dom` | 19.2.3 | MIT | licence file and package.json |
| `@typescript-eslint/eslint-plugin` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/parser` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/project-service` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/scope-manager` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/tsconfig-utils` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/type-utils` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/types` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/typescript-estree` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/utils` | 8.71.2 | MIT | licence file and package.json |
| `@typescript-eslint/visitor-keys` | 8.71.2 | MIT | licence file and package.json |
| `@vitejs/plugin-react` | 5.2.0 | MIT | licence file and package.json |
| `@vitest/expect` | 3.2.7 | MIT | licence file and package.json |
| `@vitest/mocker` | 3.2.7 | MIT | licence file and package.json |
| `@vitest/pretty-format` | 3.2.7 | MIT | licence file and package.json |
| `@vitest/runner` | 3.2.7 | MIT | licence file and package.json |
| `@vitest/snapshot` | 3.2.7 | MIT | licence file and package.json |
| `@vitest/spy` | 3.2.7 | MIT | licence file and package.json |
| `@vitest/utils` | 3.2.7 | MIT | licence file and package.json |
| `acorn` | 8.19.0 | MIT | licence file and package.json |
| `acorn-jsx` | 5.3.2 | MIT | licence file and package.json |
| `agent-base` | 7.1.4 | MIT | licence file and package.json |
| `ajv` | 6.15.0 | MIT | licence file and package.json |
| `ansi-colors` | 4.1.3 | MIT | licence file and package.json |
| `ansi-regex` | 5.0.1 | MIT | licence file and package.json |
| `ansi-styles` | 4.3.0 | MIT | licence file and package.json |
| `ansi-styles` | 5.2.0 | MIT | licence file and package.json |
| `argparse` | 2.0.1 | Python-2.0 | licence file and package.json |
| `aria-query` | 5.3.0 | Apache-2.0 | licence file and package.json |
| `assertion-error` | 2.0.1 | MIT | licence file and package.json |
| `axe-core` | 4.10.3 | MPL-2.0 | licence file and package.json |
| `balanced-match` | 1.0.2 | MIT | licence file and package.json |
| `balanced-match` | 4.0.4 | MIT | licence file and package.json |
| `baseline-browser-mapping` | 2.11.33 | Apache-2.0 | licence file and package.json |
| `brace-expansion` | 1.1.21 | MIT | licence file and package.json |
| `brace-expansion` | 2.1.7 | MIT | licence file and package.json |
| `brace-expansion` | 5.0.12 | MIT | licence file and package.json |
| `browserslist` | 4.29.5 | MIT | licence file and package.json |
| `cac` | 6.7.14 | MIT | licence file and package.json |
| `callsites` | 3.1.0 | MIT | licence file and package.json |
| `caniuse-lite` | 1.0.30001819 | CC-BY-4.0 | licence file and package.json |
| `chai` | 5.3.3 | MIT | licence file and package.json |
| `chalk` | 4.1.2 | MIT | licence file and package.json |
| `change-case` | 5.4.4 | MIT | package.json only (no licence file) |
| `check-error` | 2.1.3 | MIT | licence file and package.json |
| `color-convert` | 2.0.1 | MIT | licence file and package.json |
| `color-name` | 1.1.4 | MIT | licence file and package.json |
| `colorette` | 1.4.0 | MIT | licence file and package.json |
| `concat-map` | 0.0.1 | MIT | licence file and package.json |
| `convert-source-map` | 2.0.0 | MIT | licence file and package.json |
| `cross-spawn` | 7.0.6 | MIT | licence file and package.json |
| `cssstyle` | 4.6.0 | MIT | licence file and package.json |
| `csstype` | 3.2.3 | MIT | licence file and package.json |
| `data-urls` | 5.0.0 | MIT | licence file and package.json |
| `debug` | 4.4.3 | MIT | licence file and package.json |
| `decimal.js` | 10.6.0 | MIT | licence file and package.json |
| `deep-eql` | 5.0.2 | MIT | licence file and package.json |
| `deep-is` | 0.1.4 | MIT | licence file and package.json |
| `dequal` | 2.0.3 | MIT | licence file and package.json |
| `dom-accessibility-api` | 0.5.16 | MIT | licence file and package.json |
| `electron-to-chromium` | 1.5.465 | ISC | licence file and package.json |
| `entities` | 6.0.1 | BSD-2-Clause | licence file and package.json |
| `es-module-lexer` | 1.7.0 | MIT | licence file and package.json |
| `esbuild` | 0.28.2 | MIT | licence file and package.json |
| `escalade` | 3.2.0 | MIT | licence file and package.json |
| `escape-string-regexp` | 4.0.0 | MIT | licence file and package.json |
| `eslint` | 9.39.5 | MIT | licence file and package.json |
| `eslint-plugin-react-hooks` | 7.1.1 | MIT | licence file and package.json |
| `eslint-scope` | 8.4.0 | BSD-2-Clause | licence file and package.json |
| `eslint-visitor-keys` | 3.4.3 | Apache-2.0 | licence file and package.json |
| `eslint-visitor-keys` | 4.2.1 | Apache-2.0 | licence file and package.json |
| `eslint-visitor-keys` | 5.0.1 | Apache-2.0 | licence file and package.json |
| `espree` | 10.4.0 | BSD-2-Clause | licence file and package.json |
| `esquery` | 1.7.0 | BSD-3-Clause | licence file and package.json |
| `esrecurse` | 4.3.0 | BSD-2-Clause | package.json only (no licence file) |
| `estraverse` | 5.3.0 | BSD-2-Clause | licence file and package.json |
| `estree-walker` | 3.0.3 | MIT | licence file and package.json |
| `esutils` | 2.0.3 | BSD-2-Clause | licence file and package.json |
| `expect-type` | 1.4.0 | Apache-2.0 | licence file and package.json |
| `fast-deep-equal` | 3.1.3 | MIT | licence file and package.json |
| `fast-json-stable-stringify` | 2.1.0 | MIT | licence file and package.json |
| `fast-levenshtein` | 2.0.6 | MIT | licence file and package.json |
| `fdir` | 6.5.0 | MIT | licence file and package.json |
| `file-entry-cache` | 8.0.0 | MIT | licence file and package.json |
| `find-up` | 5.0.0 | MIT | licence file and package.json |
| `flat-cache` | 4.0.1 | MIT | licence file and package.json |
| `flatted` | 3.4.4 | ISC | licence file and package.json |
| `fsevents` | 2.3.3 | MIT | declared in package-lock.json (optional, not installed on linux-x86_64) |
| `gensync` | 1.0.0-beta.2 | MIT | licence file and package.json |
| `glob-parent` | 6.0.2 | ISC | licence file and package.json |
| `globals` | 14.0.0 | MIT | licence file and package.json |
| `globals` | 16.5.0 | MIT | licence file and package.json |
| `has-flag` | 4.0.0 | MIT | licence file and package.json |
| `hermes-estree` | 0.25.1 | MIT | licence file and package.json |
| `hermes-parser` | 0.25.1 | MIT | licence file and package.json |
| `html-encoding-sniffer` | 4.0.0 | MIT | licence file and package.json |
| `http-proxy-agent` | 7.0.2 | MIT | licence file and package.json |
| `https-proxy-agent` | 7.0.6 | MIT | licence file and package.json |
| `iconv-lite` | 0.6.3 | MIT | licence file and package.json |
| `ignore` | 5.3.2 | MIT | licence file and package.json |
| `ignore` | 7.0.14 | MIT | licence file and package.json |
| `import-fresh` | 3.3.1 | MIT | licence file and package.json |
| `imurmurhash` | 0.1.4 | MIT | package.json only (no licence file) |
| `index-to-position` | 1.2.0 | MIT | licence file and package.json |
| `is-extglob` | 2.1.1 | MIT | licence file and package.json |
| `is-glob` | 4.0.3 | MIT | licence file and package.json |
| `is-potential-custom-element-name` | 1.0.1 | MIT | licence file and package.json |
| `isexe` | 2.0.0 | ISC | licence file and package.json |
| `js-levenshtein` | 1.1.6 | MIT | licence file and package.json |
| `js-tokens` | 4.0.0 | MIT | licence file and package.json |
| `js-tokens` | 9.0.1 | MIT | licence file and package.json |
| `js-yaml` | 4.3.2 | MIT | licence file and package.json |
| `jsdom` | 26.1.0 | MIT | licence file and package.json |
| `jsesc` | 3.1.0 | MIT | licence file and package.json |
| `json-buffer` | 3.0.1 | MIT | licence file and package.json |
| `json-schema-traverse` | 0.4.1 | MIT | licence file and package.json |
| `json-schema-traverse` | 1.0.0 | MIT | licence file and package.json |
| `json-stable-stringify-without-jsonify` | 1.0.1 | MIT | licence file and package.json |
| `json5` | 2.2.3 | MIT | licence file and package.json |
| `keyv` | 4.5.4 | MIT | package.json only (no licence file) |
| `levn` | 0.4.1 | MIT | licence file and package.json |
| `locate-path` | 6.0.0 | MIT | licence file and package.json |
| `lodash.merge` | 4.6.2 | MIT | licence file and package.json |
| `loupe` | 3.2.1 | MIT | licence file and package.json |
| `lru-cache` | 10.4.3 | ISC | licence file and package.json |
| `lru-cache` | 5.1.1 | ISC | licence file and package.json |
| `lz-string` | 1.5.0 | MIT | licence file and package.json |
| `magic-string` | 0.30.21 | MIT | licence file and package.json |
| `minimatch` | 10.2.6 | BlueOak-1.0.0 | licence file and package.json |
| `minimatch` | 3.1.5 | ISC | licence file and package.json |
| `minimatch` | 5.1.9 | ISC | licence file and package.json |
| `ms` | 2.1.3 | MIT | licence file and package.json |
| `nanoid` | 3.3.20 | MIT | licence file and package.json |
| `natural-compare` | 1.4.0 | MIT | package.json only (no licence file) |
| `node-releases` | 2.0.60 | MIT | licence file and package.json |
| `nwsapi` | 2.2.28 | MIT | licence file and package.json |
| `openapi-typescript` | 7.13.0 | MIT | licence file and package.json |
| `optionator` | 0.9.4 | MIT | licence file and package.json |
| `p-limit` | 3.1.0 | MIT | licence file and package.json |
| `p-locate` | 5.0.0 | MIT | licence file and package.json |
| `parent-module` | 1.0.1 | MIT | licence file and package.json |
| `parse-json` | 8.3.0 | MIT | licence file and package.json |
| `parse5` | 7.3.0 | MIT | licence file and package.json |
| `path-exists` | 4.0.0 | MIT | licence file and package.json |
| `path-key` | 3.1.1 | MIT | licence file and package.json |
| `pathe` | 2.0.3 | MIT | licence file and package.json |
| `pathval` | 2.0.1 | MIT | licence file and package.json |
| `picocolors` | 1.1.1 | ISC | licence file and package.json |
| `picomatch` | 4.0.7 | MIT | licence file and package.json |
| `playwright` | 1.63.0 | Apache-2.0 | licence file and package.json |
| `playwright-core` | 1.63.0 | Apache-2.0 | licence file and package.json |
| `playwright-core` | 1.64.1 | Apache-2.0 | licence file and package.json |
| `pluralize` | 8.0.0 | MIT | licence file and package.json |
| `postcss` | 8.5.32 | MIT | licence file and package.json |
| `prelude-ls` | 1.2.1 | MIT | licence file and package.json |
| `pretty-format` | 27.5.1 | MIT | licence file and package.json |
| `punycode` | 2.3.1 | MIT | licence file and package.json |
| `react-is` | 17.0.2 | MIT | licence file and package.json |
| `react-refresh` | 0.18.0 | MIT | licence file and package.json |
| `require-from-string` | 2.0.2 | MIT | licence file and package.json |
| `resolve-from` | 4.0.0 | MIT | licence file and package.json |
| `rollup` | 4.65.1 | MIT | licence file and package.json |
| `rrweb-cssom` | 0.8.0 | MIT | licence file and package.json |
| `safer-buffer` | 2.1.2 | MIT | licence file and package.json |
| `saxes` | 6.0.0 | ISC | package.json only (no licence file) |
| `semver` | 6.3.1 | ISC | licence file and package.json |
| `semver` | 7.8.5 | ISC | licence file and package.json |
| `shebang-command` | 2.0.0 | MIT | licence file and package.json |
| `shebang-regex` | 3.0.0 | MIT | licence file and package.json |
| `siginfo` | 2.0.0 | ISC | licence file and package.json |
| `source-map-js` | 1.2.2 | BSD-3-Clause | licence file and package.json |
| `stackback` | 0.0.2 | MIT | package.json only (no licence file) |
| `std-env` | 3.10.0 | MIT | licence file and package.json |
| `strip-json-comments` | 3.1.1 | MIT | licence file and package.json |
| `strip-literal` | 3.1.0 | MIT | licence file and package.json |
| `supports-color` | 10.2.2 | MIT | licence file and package.json |
| `supports-color` | 7.2.0 | MIT | licence file and package.json |
| `symbol-tree` | 3.2.4 | MIT | licence file and package.json |
| `tinybench` | 2.9.0 | MIT | licence file and package.json |
| `tinyexec` | 0.3.2 | MIT | licence file and package.json |
| `tinyglobby` | 0.2.17 | MIT | licence file and package.json |
| `tinypool` | 1.1.1 | MIT | licence file and package.json |
| `tinyrainbow` | 2.0.0 | MIT | licence file and package.json |
| `tinyspy` | 4.0.6 | MIT | licence file and package.json |
| `tldts` | 6.1.86 | MIT | licence file and package.json |
| `tldts-core` | 6.1.86 | MIT | licence file and package.json |
| `tough-cookie` | 5.1.2 | BSD-3-Clause | licence file and package.json |
| `tr46` | 5.1.1 | MIT | licence file and package.json |
| `ts-api-utils` | 2.5.0 | MIT | licence file and package.json |
| `type-check` | 0.4.0 | MIT | licence file and package.json |
| `type-fest` | 4.41.0 | (MIT OR CC0-1.0) | licence file and package.json |
| `typescript` | 5.9.3 | Apache-2.0 | licence file and package.json |
| `typescript-eslint` | 8.71.2 | MIT | licence file and package.json |
| `undici-types` | 6.21.0 | MIT | licence file and package.json |
| `update-browserslist-db` | 1.3.4 | MIT | licence file and package.json |
| `uri-js` | 4.4.1 | BSD-2-Clause | licence file and package.json |
| `uri-js-replace` | 1.0.2 | MIT | licence file and package.json |
| `vite` | 7.3.7 | MIT | licence file and package.json |
| `vite-node` | 3.2.4 | MIT | licence file and package.json |
| `vitest` | 3.2.7 | MIT | licence file and package.json |
| `w3c-xmlserializer` | 5.0.0 | MIT | licence file and package.json |
| `webidl-conversions` | 7.0.0 | BSD-2-Clause | licence file and package.json |
| `whatwg-encoding` | 3.1.1 | MIT | licence file and package.json |
| `whatwg-mimetype` | 4.0.0 | MIT | licence file and package.json |
| `whatwg-url` | 14.2.0 | MIT | licence file and package.json |
| `which` | 2.0.2 | ISC | licence file and package.json |
| `why-is-node-running` | 2.3.0 | MIT | licence file and package.json |
| `word-wrap` | 1.2.5 | MIT | licence file and package.json |
| `ws` | 8.22.0 | MIT | licence file and package.json |
| `xml-name-validator` | 5.0.0 | Apache-2.0 | licence file and package.json |
| `xmlchars` | 2.2.0 | MIT | licence file and package.json |
| `yallist` | 3.1.1 | ISC | licence file and package.json |
| `yaml-ast-parser` | 0.0.43 | Apache-2.0 | licence file and package.json |
| `yargs-parser` | 21.1.1 | ISC | licence file and package.json |
| `yocto-queue` | 0.1.0 | MIT | licence file and package.json |
| `zod` | 4.6.7 | MIT | licence file and package.json |
| `zod-validation-error` | 4.0.2 | MIT | licence file and package.json |

## Python: optional model runtime

Exact pins of `apps/odys-models/runtime-requirements.txt`. The licence comes from each wheel's `.dist-info` metadata and licence files.

| Package | Version | Licence |
|---|---|---|
| `cloudpickle` | 3.1.2 | BSD-3-Clause |
| `joblib` | 1.6.0 | BSD-3-Clause |
| `narwhals` | 2.28.0 | MIT |
| `numpy` | 2.5.4 | BSD-3-Clause AND 0BSD AND MIT AND Zlib AND CC0-1.0 |
| `nvidia-nccl-cu13` | 2.32.6 | NVIDIA proprietary licence |
| `pandas` | 3.1.0 | BSD-3-Clause |
| `python-dateutil` | 3.0.0 | Apache-2.0 OR BSD-3-Clause |
| `scikit-learn` | 1.9.1 | BSD-3-Clause |
| `scipy` | 1.18.1 | BSD-3-Clause |
| `six` | 1.17.0 | MIT |
| `threadpoolctl` | 3.7.0 | BSD-3-Clause |
| `tzdata` | 2026.5 | Apache-2.0 |
| `xgboost` | 3.4.1 | Apache-2.0 |

## NOTICE files of linked Go modules (reproduced verbatim)

### `github.com/minio/minio-go/v7` v7.0.88, `NOTICE`

```text
MinIO Cloud Storage, (C) 2014-2020 MinIO, Inc.

This product includes software developed at MinIO, Inc.
(https://min.io/).

The MinIO project contains unmodified/modified subcomponents too with
separate copyright notices and license terms. Your use of the source
code for these subcomponents is subject to the terms and conditions
of Apache License Version 2.0
```

### `github.com/prometheus/client_golang` v1.20.5, `NOTICE`

```text
Prometheus instrumentation library for Go applications
Copyright 2012-2015 The Prometheus Authors

This product includes software developed at
SoundCloud Ltd. (http://soundcloud.com/).


The following components are included in this product:

perks - a fork of https://github.com/bmizerany/perks
https://github.com/beorn7/perks
Copyright 2013-2015 Blake Mizerany, Björn Rabenstein
See https://github.com/beorn7/perks/blob/master/README.md for license details.

Go support for Protocol Buffers - Google's data interchange format
http://github.com/golang/protobuf/
Copyright 2010 The Go Authors
See source code for license details.
```

### `github.com/prometheus/client_model` v0.6.1, `NOTICE`

```text
Data model artifacts for Prometheus.
Copyright 2012-2015 The Prometheus Authors

This product includes software developed at
SoundCloud Ltd. (http://soundcloud.com/).
```

### `github.com/prometheus/common` v0.55.0, `NOTICE`

```text
Common libraries shared by Prometheus Go components.
Copyright 2015 The Prometheus Authors

This product includes software developed at
SoundCloud Ltd. (http://soundcloud.com/).
```

### `github.com/prometheus/procfs` v0.15.1, `NOTICE`

```text
procfs provides functions to retrieve system, kernel and process
metrics from the pseudo-filesystem proc.

Copyright 2014-2015 The Prometheus Authors

This product includes software developed at
SoundCloud Ltd. (http://soundcloud.com/).
```

### `google.golang.org/grpc` v1.65.0, `NOTICE.txt`

```text
Copyright 2014 gRPC authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
```

### `gopkg.in/yaml.v3` v3.0.1, `NOTICE`

```text
Copyright 2011-2016 Canonical Ltd.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
```

The npm packages `playwright`, `playwright-core` and `@playwright/test` (dev only) also ship NOTICE files; they are test tools and are not part of a built web bundle.
