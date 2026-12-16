# syntax=docker/dockerfile:1.7
# One Dockerfile for every Go service: docker build --build-arg SERVICE=ingest -f build/go.Dockerfile .
FROM golang:1.26 AS build
ARG SERVICE
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
# Behind a TLS-inspecting proxy, pass its CA: --secret id=extra_ca,src=/path/to/ca.pem
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=secret,id=extra_ca,required=false \
    if [ -s /run/secrets/extra_ca ]; then export SSL_CERT_FILE=/run/secrets/extra_ca; fi; \
    go mod download
COPY pkg ./pkg
COPY services ./services
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/app ./services/${SERVICE}

# Distroless static: no shell, no package manager, runs as an unprivileged user.
FROM gcr.io/distroless/static-debian12:nonroot
ARG SERVICE
LABEL org.opencontainers.image.title="durable-ai-${SERVICE}"
COPY --from=build /out/app /app
USER 65532:65532
ENTRYPOINT ["/app"]
