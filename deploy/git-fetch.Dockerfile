FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY agent/ .
RUN CGO_ENABLED=0 go build -trimpath -o /git-fetch ./cmd/git-fetch

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates git openssh-client && rm -rf /var/lib/apt/lists/*
COPY --from=build /git-fetch /usr/local/bin/hostkit-git-fetch
RUN ln -s hostkit-git-fetch /usr/local/bin/hostkit-git-ssh
ENTRYPOINT ["/usr/local/bin/hostkit-git-fetch"]
