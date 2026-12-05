# ============================================================
# wrappers-go multi-stage Dockerfile
# Single service on port 9900: gateway + 3 providers + dashboard.
# Go 1.19.x is frozen by archlint R1; go-sqlite3 needs CGO/gcc.
# ============================================================

# ---------- Build stage ----------
FROM golang:1.19.8-alpine AS builder

# git: version stamping in make build; make/gcc/musl-dev/sqlite-dev: CGO sqlite3.
RUN apk add --no-cache git make gcc musl-dev sqlite-dev

WORKDIR /build

# Download modules first so this layer is cached across source changes.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Build every binary in bin/ with the project's own build target.
# The unified service is ./cmd/wrappers-go -> bin/wrappers-go.
RUN CGO_ENABLED=1 GOOS=linux make build

# ---------- Runtime stage ----------
FROM alpine:3.18 AS runtime

RUN apk add --no-cache \
    ca-certificates \
    tzdata \
    sqlite-libs \
    curl \
    git \
    && rm -rf /var/cache/apk/*

# Non-root user with a fixed home so a mounted .env can be reached predictably.
RUN addgroup -g 1000 -S wrappers && \
    adduser -u 1000 -S wrappers -G wrappers -h /opt/wrappers-go -s /sbin/nologin

WORKDIR /opt/wrappers-go

# All binaries (unified service first, plus operator tools).
COPY --from=builder /build/bin/ /opt/wrappers-go/bin/

# Configuration template and service routing table; .env can be mounted at
# /opt/wrappers-go/config/.env (see WRAPPER_ENV_FILE below).
COPY --from=builder /build/.env.example /opt/wrappers-go/config/.env.example
COPY --from=builder /build/wrappers.json /opt/wrappers-go/wrappers.json

RUN mkdir -p /opt/wrappers-go/data /opt/wrappers-go/logs /opt/wrappers-go/config /opt/wrappers-go/runtime && \
    chown -R wrappers:wrappers /opt/wrappers-go

USER wrappers

ENV WRAPPER_ENV_FILE=/opt/wrappers-go/config/.env \
    DATA_DIR=/opt/wrappers-go/data \
    LOG_LEVEL=INFO \
    HOST=0.0.0.0

# The unified service owns the single external port.
EXPOSE 9900

HEALTHCHECK --interval=30s --timeout=10s --start-period=10s --retries=3 \
    CMD curl -f http://localhost:9900/health || exit 1

ENTRYPOINT ["/opt/wrappers-go/bin/wrappers-go"]
