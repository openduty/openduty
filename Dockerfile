# One Dockerfile, three artifacts:  docker build --build-arg CMD=openduty-agent .
FROM golang:1.27 AS build
ARG CMD=openduty
ARG VERSION=0.0.0-dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X github.com/openduty/openduty/internal/version.Version=${VERSION}" \
    -o /out/app ./cmd/${CMD}

# Distroless, non-root, no capabilities required.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/app /app
USER nonroot:nonroot
ENTRYPOINT ["/app"]
