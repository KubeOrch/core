# syntax=docker/dockerfile:1.7

# Multi-stage Dockerfile for KubeOrch Core

# Stage 1: Builder
FROM --platform=${BUILDPLATFORM} golang:1.25-alpine AS builder

ARG TARGETOS
ARG TARGETARCH

# Install git and ca-certificates for fetching dependencies
RUN apk add --no-cache git ca-certificates

# Set working directory
WORKDIR /app

# Copy go mod files
COPY go.mod go.sum ./

# Download dependencies
RUN go mod download

# Copy source code
COPY . .

# Build the application for the requested target while the compiler runs on the
# native build platform.
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build \
    -trimpath \
    -ldflags="-w -s" \
    -o kubeorch-core \
    .

# Stage 2: Final image
FROM alpine:3.19

# Install ca-certificates for HTTPS and wget for healthcheck
RUN apk --no-cache add ca-certificates wget

# Create non-root user
RUN adduser -D -g '' appuser

# Set working directory
WORKDIR /app

# Copy binary from builder
COPY --from=builder /app/kubeorch-core .

# Managed application export and the template registry need these runtime assets.
COPY --from=builder /app/templates ./templates

# Configuration is provided via environment variables or a mounted config.yaml.
# See config.yaml.example for all available options.

# Change ownership to non-root user
RUN chown -R appuser:appuser /app

# Switch to non-root user
USER appuser

# Expose port
EXPOSE 3000

# Health check
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget --no-verbose --tries=1 --spider http://localhost:3000/v1/ || exit 1

# Run the application
ENTRYPOINT ["./kubeorch-core"]
