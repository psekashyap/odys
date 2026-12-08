# syntax=docker/dockerfile:1
#
# ODYS Guard image (DESIGN.md section 14): one static musl binary on distroless static, non-root, no shell.
#
#   docker build -t odys-guard:dev odys-guard/
#
# The build runs natively for the target architecture (TARGETARCH amd64 or arm64; arm64 is built on an arm64
# runner and is best effort in v0.1). `ring` needs a C compiler for the musl target, hence musl-tools.
# Both base images are pinned by the digest of their multi-architecture index. The builder image is the
# Docker Hub `rust` image; BUILDER_IMAGE can point at a mirror of the same digest.

ARG BUILDER_IMAGE=docker.io/library/rust:1.97.0-trixie@sha256:b92b8c8574f8f3b207fcb0912fb3e2de4041580b5934d90312d53938c9a038a9
ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

FROM ${BUILDER_IMAGE} AS build
ARG TARGETARCH
# musl-tools, unless the builder image already provides musl-gcc.
RUN command -v musl-gcc >/dev/null || { \
      apt-get update \
      && apt-get install -y --no-install-recommends musl-tools \
      && rm -rf /var/lib/apt/lists/*; \
    }
WORKDIR /src
COPY . .
# rust-toolchain.toml selects the toolchain; the target triple follows the image architecture. A static
# binary has no program interpreter: the build fails if the result asks for one.
RUN --mount=type=cache,target=/usr/local/cargo/registry \
    --mount=type=cache,target=/src/target \
    set -eu; \
    case "${TARGETARCH:-amd64}" in \
      amd64) triple=x86_64-unknown-linux-musl ;; \
      arm64) triple=aarch64-unknown-linux-musl ;; \
      *) echo "unsupported architecture: ${TARGETARCH}" >&2; exit 1 ;; \
    esac; \
    rustup target add "$triple"; \
    RUSTFLAGS="-C target-feature=+crt-static" \
      cargo build --locked --release --target "$triple" -p guard --bin guard; \
    install -D -m 0555 "target/$triple/release/guard" /out/guard; \
    if readelf -l /out/guard | grep -q 'Requesting program interpreter'; then \
      echo "guard is not statically linked" >&2; exit 1; \
    fi

FROM ${RUNTIME_IMAGE}
LABEL org.opencontainers.image.title="odys-guard" \
      org.opencontainers.image.description="ODYS Guard: typed, approved, audited Kubernetes actions for AI agents" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://github.com/odys-dev/odys-guard"
COPY --from=build /out/guard /usr/local/bin/guard
# distroless "nonroot": uid and gid 65532.
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/guard"]
CMD ["--help"]
