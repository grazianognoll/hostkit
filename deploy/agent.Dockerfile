FROM docker:cli AS docker-cli
FROM mysql:8.4 AS mysql-client
FROM golang:1.25-trixie

COPY --from=docker-cli /usr/local/bin/docker /usr/local/bin/docker
COPY --from=docker-cli /usr/local/libexec/docker/cli-plugins/docker-compose /usr/local/libexec/docker/cli-plugins/docker-compose
COPY --from=mysql-client /usr/bin/mysql /usr/local/bin/mysql

RUN apt-get update && apt-get install -y --no-install-recommends libncurses6 libssl3t64 && rm -rf /var/lib/apt/lists/*
