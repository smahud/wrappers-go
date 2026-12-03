# ============================================================
# wrappers-go Multi-stage Dockerfile
# ============================================================
# Build stage
# ============================================================
FROM golang:1.19.8-alpine AS builder

# Install build dependencies
RUN apk add --no-cache git make gcc musl-dev sqlite-dev

# Set working directory
WORKDIR /build

# Copy go mod files first for caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Build all binaries with optimizations
RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/nvidia-python ./cmd/nvidia-python

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/nous ./cmd/nous

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/openrouter ./cmd/openrouter

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/dashboard ./cmd/dashboard

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/model-registry ./cmd/model-registry

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/wrapper-scope ./cmd/wrapper-scope

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/alert-history ./cmd/alert-history

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/loki-push ./cmd/loki-push

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/check-service-ready ./cmd/check-service-ready

# ============================================================
# Runtime stage
# ============================================================
FROM alpine:3.18 AS runtime

# Install runtime dependencies
RUN apk add --no-cache \
    ca-certificates \
    tzdata \
    sqlite-libs \
    curl \
    git \
    && rm -rf /var/cache/apk/*

# Create non-root user
RUN addgroup -g 1000 -S wrappers && \
    adduser -u 1000 -S wrappers -G wrappers -h /opt/wrappers-go -s /sbin/nologin

# Set working directory
WORKDIR /opt/wrappers-go

# Copy binaries from builder
COPY --from=builder /build/bin/nvidia-python /opt/wrappers-go/bin/
COPY --from=builder /build/bin/nous /opt/wrappers-go/bin/
COPY --from=builder /build/bin/openrouter /opt/wrappers-go/bin/
COPY --from=builder /build/bin/dashboard /opt/wrappers-go/bin/
COPY --from=builder /build/bin/model-registry /opt/wrappers-go/bin/
COPY --from=builder /build/bin/wrapper-scope /opt/wrappers-go/bin/
COPY --from=builder /build/bin/alert-history /opt/wrappers-go/bin/
COPY --from=builder /build/bin/loki-push /opt/wrappers-go/bin/
COPY --from=builder /build/bin/check-service-ready /opt/wrappers-go/bin/

# Copy configuration template
COPY --from=builder /build/.env.example /opt/wrappers-go/config/.env.example
COPY --from=builder /build/wrappers.json /opt/wrappers-go/wrappers.json

# Create directories
RUN mkdir -p /opt/wrappers-go/data /opt/wrappers-go/logs /opt/wrappers-go/config /opt/wrappers-go/runtime && \
    chown -R wrappers:wrappers /opt/wrappers-go

# Switch to non-root user
USER wrappers

# Environment variables
ENV WRAPPER_ENV_FILE=/opt/wrappers-go/config/.env \
    DATA_DIR=/opt/wrappers-go/data \
    LOG_LEVEL=INFO \
    HOST=0.0.0.0

# Expose ports for all services
EXPOSE 9101 9102 9103 9106 9200

# Health check for the dashboard (primary external interface)
HEALTHCHECK --interval=30s --timeout=10s --start-period=10s --retries=3 \
    CMD curl -f http://localhost:9106/health || exit 1

# Default command runs the dashboard (main entry point for container)
# Individual services should be run via systemd or process manager
ENTRYPOINT ["/opt/wrappers-go/bin/dashboard"]
