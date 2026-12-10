# ODYS Guard release image (DESIGN.md section 14, "Release"), built by .github/workflows/release.yml from the
# release binaries themselves, so the image runs the exact bytes listed in SHA256SUMS.
#
#   docker buildx build --platform linux/amd64,linux/arm64 -f deploy/release/Dockerfile <context>
#
# The build context holds guard-linux-amd64 and guard-linux-arm64 (static musl binaries). There is no RUN
# step, so a multi-architecture build needs no emulation. The runtime base, labels, user, entrypoint and
# command are those of the final stage of the main Dockerfile (crates/guard/tests/release_files.rs checks it).
# No `# syntax=` line: the Dockerfile frontend built into the digest-pinned BuildKit (BUILDKIT_IMAGE in
# release.yml) is used, not a floating docker/dockerfile image pulled at build time.

ARG RUNTIME_IMAGE=gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

FROM ${RUNTIME_IMAGE}
ARG TARGETARCH
LABEL org.opencontainers.image.title="odys-guard" \
      org.opencontainers.image.description="ODYS Guard: typed, approved, audited Kubernetes actions for AI agents" \
      org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://github.com/psekashyap/odys-guard"
COPY --chmod=0555 guard-linux-${TARGETARCH} /usr/local/bin/guard
# distroless "nonroot": uid and gid 65532.
USER 65532:65532
ENTRYPOINT ["/usr/local/bin/guard"]
CMD ["--help"]
