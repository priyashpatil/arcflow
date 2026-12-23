# Build from the repository root: docker build -f cmd/arcflow-exporter/Dockerfile .
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY internal ./internal
COPY cmd/arcflow-exporter ./cmd/arcflow-exporter
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X main.version=$VERSION" -o /arcflow-exporter ./cmd/arcflow-exporter

# Runs as root: reading other processes' sockets and namespaces needs it.
FROM gcr.io/distroless/static
COPY --from=build /arcflow-exporter /arcflow-exporter
EXPOSE 9810
ENTRYPOINT ["/arcflow-exporter"]
