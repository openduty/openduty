FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
ENV CGO_ENABLED=0
RUN --network=none go test -mod=readonly .
RUN --network=none go build -mod=readonly -trimpath -ldflags="-s -w" -o /app .

FROM scratch
COPY --from=build /app /app
USER 65532:65532
ENV LISTEN_ADDR=:8080
ENTRYPOINT ["/app"]
