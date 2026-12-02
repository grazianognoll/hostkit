FROM docker:cli AS docker-cli
FROM mysql:8.4 AS mysql-client
FROM restic/restic:0.20.0 AS restic
FROM postgres:16 AS postgres-client
FROM golang:1.26-trixie

COPY --from=docker-cli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=docker-cli /usr/local/libexec/docker/cli-plugins/docker-compose /usr/local/libexec/docker/cli-plugins/docker-compose
COPY --from=mysql-client /usr/bin/mysql /usr/bin/mysqldump /usr/local/bin/
COPY --from=restic /usr/bin/restic /usr/local/bin/restic
COPY --from=postgres-client /usr/lib/postgresql/16/bin/pg_dump /usr/lib/postgresql/16/bin/pg_restore /usr/lib/postgresql/16/bin/psql /usr/local/bin/

RUN apt-get update && apt-get install -y --no-install-recommends libncurses6 libssl3t64 libpq5 libreadline8t64 liblz4-1 libzstd1 && rm -rf /var/lib/apt/lists/*
