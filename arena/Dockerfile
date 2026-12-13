FROM golang:1.22.12-bookworm@sha256:3d699e4d15d0f8f13c9195c0632a16702b8cbdece2955af1c23b37ae5d55a253 AS build

WORKDIR /src

ENV GOTOOLCHAIN=local

ARG ARENA_REVISION

RUN printf '%s\n' "$ARENA_REVISION" | \
    grep -Eq '^[0-9a-f]{40}$'

COPY go.mod go.sum ./
RUN go mod download

COPY cmd ./cmd
COPY internal ./internal

RUN CGO_ENABLED=0 \
    go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /out/arena-node \
    ./cmd/arena-node

RUN CGO_ENABLED=0 \
    go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /out/arena-traffic \
    ./cmd/arena-traffic

RUN CGO_ENABLED=0 \
    go build \
    -trimpath \
    -ldflags="-s -w" \
    -o /out/arena-trace-sink \
    ./cmd/arena-trace-sink

FROM scratch

ARG ARENA_REVISION

LABEL org.opencontainers.image.revision="${ARENA_REVISION}"
LABEL org.opencontainers.image.source="https://github.com/psekashyap/odys"

COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/arena-node /arena-node
COPY --from=build /out/arena-traffic /arena-traffic
COPY --from=build /out/arena-trace-sink /arena-trace-sink

USER 65532:65532

ENTRYPOINT ["/arena-node"]
