# ============================================================
# wrappers-go Multi-stage Dockerfile
# ============================================================
# Build stage
# ============================================================
FROM golang:1.23-alpine AS builder

# Install build dependencies
RUN apk add --no-cache git make gcc musl-dev

# Set working directory
WORKDIR /build

# Copy go mod files first for caching
COPY go.mod go.sum ./
RUN go mod download

# Copy source code
COPY . .

# Build binaries with optimizations
RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/wrappers-go ./cmd/wrappers

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/wrappers-dashboard ./cmd/dashboard

RUN CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build \
    -ldflags="-s -w -X main.version=1.0.0 -X main.commit=$(git rev-parse --short HEAD 2>/dev/null || echo 'unknown') -X main.buildTime=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
    -o /build/bin/wrappers-model-registry ./cmd/model-registry

# ============================================================
# Runtime stage
# ============================================================
FROM alpine:3.20 AS runtime

# Install runtime dependencies
RUN apk add --no-cache \
    ca-certificates \
    tzdata \
    sqlite-libs \
    curl \
    && rm -rf /var/cache/apk/*

# Create non-root user
RUN addgroup -g 1000 -S wrappers && \
    adduser -u 1000 -S wrappers -G wrappers -h /opt/wrappers-go -s /sbin/nologin

# Set working directory
WORKDIR /opt/wrappers-go

# Copy binaries from builder
COPY --from=builder /build/bin/wrappers-go /opt/wrappers-go/bin/
COPY --from=builder /build/bin/wrappers-dashboard /opt/wrappers-go/bin/
COPY --from=builder /build/bin/wrappers-model-registry /opt/wrappers-go/bin/

# Copy configuration template
COPY --from=builder /build/.env.example /opt/wrappers-go/config/.env.example

# Create directories
RUN mkdir -p /opt/wrappers-go/data /opt/wrappers-go/logs /opt/wrappers-go/config && \
    chown -R wrappers:wrappers /opt/wrappers-go

# Switch to non-root user
USER wrappers

# Environment variables
ENV WRAPPER_ENV_FILE=/opt/wrappers-go/config/.env \
    DATA_DIR=/opt/wrappers-go/data \
    LOG_LEVEL=INFO \
    HOST=0.0.0.0 \
    PORT=9900

# Expose ports
EXPOSE 9900 9106 9200

# Health check
HEALTHCHECK --interval=30s --timeout=10s --start-period=10s --retries=3 \
    CMD curl -f http://localhost:9900/health || exit 1

# Default command runs the main gateway
ENTRYPOINT ["/opt/wrappers-go/bin/wrappers-go", "--config", "/opt/wrappers-go/config/.env"]