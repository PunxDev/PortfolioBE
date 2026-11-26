# syntax=docker/dockerfile:1

# ---- Build stage ----
# Runs on the build machine's native platform and cross-compiles for the
# target, so `docker buildx build --platform linux/amd64,linux/arm64` is fast.
FROM --platform=$BUILDPLATFORM golang:1.27.1 AS build
WORKDIR /src

# Download modules in their own layer so code changes don't refetch them.
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY cmd ./cmd
COPY internal ./internal

ARG TARGETOS
ARG TARGETARCH
# The SQL migrations are embedded with go:embed, so the binary is the only
# file the runtime image needs.
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags='-s -w' -o /out/server ./cmd/server

# ---- Runtime stage ----
# Distroless static: no shell or package manager, includes CA certificates
# (needed for TLS to Neon PostgreSQL, Neon Object Storage, Spotify and
# Hardcover) and runs as an unprivileged user (UID 65532).
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/server /server

ENV PORT=8080
EXPOSE 8080

USER nonroot:nonroot
ENTRYPOINT ["/server"]
