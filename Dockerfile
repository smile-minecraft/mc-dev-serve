# syntax=docker/dockerfile:1

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS builder
WORKDIR /src
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags="-s -w" -o /out/mc-dev-serve ./cmd/mc-dev-serve

FROM eclipse-temurin:21-jre-noble AS runtime
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates \
    && rm -rf /var/lib/apt/lists/* \
    && mkdir -p /cache /work
COPY --from=builder /out/mc-dev-serve /usr/local/bin/mc-dev-serve
RUN chmod 0755 /usr/local/bin/mc-dev-serve

VOLUME ["/cache"]
EXPOSE 7777 25565-25585
HEALTHCHECK --interval=10s --timeout=5s --start-period=5s --retries=3 \
    CMD ["/usr/local/bin/mc-dev-serve", "health", "--daemon-url", "http://127.0.0.1:7777"]
ENTRYPOINT ["/usr/local/bin/mc-dev-serve"]
CMD ["daemon", "--addr", ":7777", "--cache-dir", "/cache", "--work-dir", "/work"]
