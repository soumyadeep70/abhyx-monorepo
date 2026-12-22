# syntax=docker/dockerfile:1.7
ARG GO_VERSION=1.27

# --- build static binaries ---
FROM golang:${GO_VERSION}-bookworm AS build
WORKDIR /src
COPY go.mod go.sum* ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download || true
COPY . .
# `go mod tidy` is a no-op once go.sum is committed; it creates it on the first build.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    go mod tidy \
    && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/api ./cmd/migrate ./cmd/create-admin \
    && mkdir -p /out/uploads/resumes

# --- runtime: no shell, no package manager, non-root ---
FROM gcr.io/distroless/static-debian12:nonroot AS runtime
ENV APP_ENV=production PORT=8080 UPLOAD_DIR=/app/uploads
WORKDIR /app
COPY --from=build /out/api /out/migrate /out/create-admin /app/
COPY --from=build --chown=nonroot:nonroot /out/uploads /app/uploads
USER nonroot
EXPOSE 8080
HEALTHCHECK --interval=10s --timeout=5s --start-period=15s --retries=6 CMD ["/app/api", "healthcheck"]
ENTRYPOINT ["/app/api"]
# One-off tasks:  docker run --rm <image> ... but override the entrypoint:
#   --entrypoint /app/migrate <image> up|seed|status
#   --entrypoint /app/create-admin <image> admin@x.com 'password' 'Name'
