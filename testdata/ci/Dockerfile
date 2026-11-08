# Test runner for the integration suites that need real databases or btrfs (design §0, §12; PRD 006 FR-19).
# Built only from official images, so nothing is installed on the developer's host: Postgres from postgres:18,
# Go from golang:1.27, Redis and btrfs tools from the base image's package manager.
FROM golang:1.27 AS go

FROM postgres:18
COPY --from=go /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH CGO_ENABLED=1
RUN apt-get update \
 && apt-get install -y --no-install-recommends git redis-server btrfs-progs ca-certificates gcc libc6-dev \
 && rm -rf /var/lib/apt/lists/*
COPY in-container.sh /usr/local/bin/spwn-in-container
ENTRYPOINT ["/usr/local/bin/spwn-in-container"]
