# One Dockerfile, four release images:  docker build --build-arg CMD=openduty-agent .
# The web UI is a static export embedded into the core binary only.
FROM node:24-slim AS ui
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM golang:1.27 AS build
ARG CMD=openduty
ARG VERSION=0.0.0-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=ui /web/out/ internal/ui/dist/
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/openduty/openduty/internal/version.Version=${VERSION}" \
    -o /out/app ./cmd/${CMD} \
 && mkdir -p /out/data

# Distroless, non-root, no capabilities required.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
# Writable state directory for the agent (identity, assignments, result buffer).
COPY --from=build --chown=65532:65532 /out/data /data
USER nonroot:nonroot
ENTRYPOINT ["/app"]
