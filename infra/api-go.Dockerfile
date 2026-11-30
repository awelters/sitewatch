# Go API and worker image. One image holds both binaries; Compose selects `api` or `worker`.
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
WORKDIR /src
COPY services/api-go/go.mod services/api-go/go.sum ./
RUN go mod download
COPY services/api-go/ ./
RUN CGO_ENABLED=0 go build -trimpath -o /out/api ./cmd/api \
    && CGO_ENABLED=0 go build -trimpath -o /out/worker ./cmd/worker

FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
ENV SITEWATCH_FIXTURES_DIR=/app/fixtures/planet
# Created before the volume mount so a fresh named volume inherits this ownership.
RUN adduser -S -u 10001 -H sitewatch \
    && mkdir -p /data/artifacts && chown 10001 /data/artifacts
COPY --from=build /out/api /out/worker /usr/local/bin/
# Synthetic fixtures for fake mode; the provider verifies them against manifest.json at start-up.
COPY fixtures/planet /app/fixtures/planet
USER 10001
CMD ["api"]
