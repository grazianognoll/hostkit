FROM golang:1.25 AS build
WORKDIR /src/backend
COPY backend/go.mod backend/go.sum ./
RUN go mod download
COPY backend/ ./
RUN CGO_ENABLED=0 go build -trimpath -o /bin/hostkit-api ./cmd/api && \
    CGO_ENABLED=0 go build -trimpath -o /bin/hostkit-migrate ./cmd/migrate && \
    CGO_ENABLED=0 go build -trimpath -o /bin/hostkit-seed ./cmd/seed && \
    CGO_ENABLED=0 go build -trimpath -o /bin/hostkit-doctor ./cmd/doctor && \
    CGO_ENABLED=0 go build -trimpath -o /bin/hostkit-backup-key ./cmd/backup-key

FROM debian:trixie-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl && rm -rf /var/lib/apt/lists/*
WORKDIR /srv/hostkit
COPY --from=build /bin/hostkit-* /usr/local/bin/
COPY --from=build /src/backend/migrations-pg ./migrations-pg
COPY deploy/compose-backend.sh /usr/local/bin/hostkit-compose-backend
USER 65532:65532
CMD ["hostkit-api"]
