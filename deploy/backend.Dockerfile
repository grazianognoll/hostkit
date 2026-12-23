FROM golang:1.26 AS build
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN mkdir /out && CGO_ENABLED=0 go build -trimpath -o /out/hostkit-api ./cmd/api && \
    CGO_ENABLED=0 go build -trimpath -o /out/hostkit-migrate ./cmd/migrate && \
    CGO_ENABLED=0 go build -trimpath -o /out/hostkit-seed ./cmd/seed && \
    CGO_ENABLED=0 go build -trimpath -o /out/hostkit-doctor ./cmd/doctor && \
    CGO_ENABLED=0 go build -trimpath -o /out/hostkit-backup-key ./cmd/backup-key && \
    CGO_ENABLED=0 go build -trimpath -o /out/hostkit-import-cpanel ./cmd/import-cpanel

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl openssh-client && rm -rf /var/lib/apt/lists/* && \
    groupadd --gid 65532 hostkit && useradd --no-log-init -K UID_MAX=65532 --uid 65532 --gid 65532 --home-dir /srv/hostkit --shell /usr/sbin/nologin hostkit
WORKDIR /srv/hostkit
# Private deployment spool for archive uploads (HOSTKIT_DEPLOY_SPOOL); copied into a fresh named volume.
RUN mkdir -p /var/lib/hostkit/deploy-spool /var/lib/hostkit-runtime && chown 65532:65532 /var/lib/hostkit/deploy-spool /var/lib/hostkit-runtime && chmod 0700 /var/lib/hostkit/deploy-spool /var/lib/hostkit-runtime
COPY --from=build /out/ /usr/local/bin/
COPY --from=build /src/backend/migrations-pg ./migrations-pg
COPY deploy/compose-backend.sh /usr/local/bin/hostkit-compose-backend
USER 65532:65532
CMD ["hostkit-api"]
