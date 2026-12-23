# Build from the repository root: docker build -f lab/sim/Dockerfile .
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY pkg ./pkg
COPY lab/sim ./lab/sim
RUN CGO_ENABLED=0 go build -trimpath -o /sim ./lab/sim

FROM gcr.io/distroless/static:nonroot
COPY --from=build /sim /sim
ENTRYPOINT ["/sim"]
