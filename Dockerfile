# The ArcFlow server with its web app; see docs/architecture/server.md.
# Build: docker buildx build --platform linux/amd64,linux/arm64 -t arcflow .
FROM --platform=$BUILDPLATFORM node:24-alpine AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY internal ./internal
COPY cmd/arcflow ./cmd/arcflow
COPY web/embed.go ./web/
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X main.version=$VERSION" -o /arcflow ./cmd/arcflow

FROM gcr.io/distroless/static:nonroot
COPY --from=build /arcflow /arcflow
EXPOSE 8080
HEALTHCHECK CMD ["/arcflow", "healthcheck"]
ENTRYPOINT ["/arcflow"]
