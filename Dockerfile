# syntax=docker/dockerfile:1

# Build a static binary. modernc.org/sqlite is pure Go, so cgo stays off.
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/mognetgo ./cmd/mognetgo
# An empty data directory, owned by the runtime user; a new named volume
# mounted at /data starts with this ownership.
RUN mkdir -p /out/data

# Minimal runtime: no shell or package manager, runs as uid 65532.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/mognetgo /usr/local/bin/mognetgo
COPY --from=build --chown=65532:65532 /out/data /data
USER 65532:65532
WORKDIR /data
VOLUME ["/data"]
EXPOSE 54927
ENTRYPOINT ["/usr/local/bin/mognetgo"]
CMD ["-db", "/data/mognet.db", \
     "-cert", "/run/secrets/mognet_cert", \
     "-key", "/run/secrets/mognet_key", \
     "-log-format", "json"]
