#!/bin/sh
# Runs spwn's integration suites that need Postgres, Redis or btrfs inside a container (PRD 006 FR-19).
# Needs only a container runtime on the host. Builds the runner image, mounts this repository read-only, and
# keeps the Go caches in a named volume so later runs are fast.
#
#   testdata/ci/run.sh                         # every package, with integration_pg and integration_btrfs
#   testdata/ci/run.sh ./internal/engine -run TestPostgresForkConsistency -v
#
# The container is privileged so it can mount a loopback btrfs filesystem; it runs no network services.
set -eu
repo=$(cd "$(dirname "$0")/../.." && pwd)
image=spwn-test-runner
docker build --quiet --tag "$image" "$repo/testdata/ci" >/dev/null
exec docker run --rm --privileged \
  --volume "$repo:/src:ro" --workdir /src \
  --volume spwn-test-cache:/cache \
  "$image" "$@"
