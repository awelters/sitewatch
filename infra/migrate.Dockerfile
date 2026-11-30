# The single migration job; Goose is the only migration owner. Compose mounts contracts/db/migrations.
FROM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS build
RUN CGO_ENABLED=0 GOBIN=/out go install github.com/pressly/goose/v3/cmd/goose@v3.30.1

FROM alpine:3.23@sha256:469c9ea410b9215eaee7976ba6c0639039b444be8e5d638f7abbada189971eb2
RUN adduser -S -u 10001 -H sitewatch
COPY --from=build /out/goose /usr/local/bin/goose
COPY infra/migrate-entrypoint.sh /usr/local/bin/migrate-entrypoint.sh
USER 10001
ENTRYPOINT ["/bin/sh", "/usr/local/bin/migrate-entrypoint.sh"]
