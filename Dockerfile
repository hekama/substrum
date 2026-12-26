# syntax=docker/dockerfile:1

# =============================================================================
# Stage 1: Build Go binary & generate templ views
# =============================================================================
FROM golang:1.23-alpine AS builder

WORKDIR /src

# Cache Go module downloads first
COPY app/go.mod app/go.sum ./
RUN go mod download

# Install templ matching go.mod version
RUN go install github.com/a-h/templ/cmd/templ@v0.3.833

# Copy application source and generate templ Go files
COPY app/ ./
RUN templ generate

# Compile stripped, static Linux binary
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/substrum ./cmd/server

# =============================================================================
# Stage 2: Minimal non-root runtime image (Cloud Run & standalone Docker ready)
# =============================================================================
FROM alpine:3.21

# CA certificates (Google OAuth HTTPS) and timezone data (Europe/Stockholm)
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S -g 10001 substrum \
    && adduser -S -u 10001 -G substrum substrum \
    && mkdir -p /app /data/storage/documents /data/storage/ai-inbox \
    && chown -R substrum:substrum /app /data/storage

WORKDIR /app

COPY --from=builder --chown=substrum:substrum /out/substrum /app/substrum
COPY --from=builder --chown=substrum:substrum /src/static /app/static
COPY --from=builder --chown=substrum:substrum /src/templates /app/templates

USER substrum

ENV PORT=8080 \
    STORAGE_DIR=/data/storage \
    TZ=Europe/Stockholm

EXPOSE 8080

ENTRYPOINT ["/app/substrum"]
