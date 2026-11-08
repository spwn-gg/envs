#!/bin/sh
# Runs inside the test runner (see Dockerfile). Prepares btrfs when the kernel has it, then runs the tagged suites
# as the postgres user, because Postgres refuses to run as root.
set -eu

if grep -qw btrfs /proc/filesystems 2>/dev/null || modprobe btrfs 2>/dev/null; then
  truncate -s 1G /tmp/btrfs.img
  mkfs.btrfs -q /tmp/btrfs.img
  mkdir -p /mnt/btrfs
  mount -o loop /tmp/btrfs.img /mnt/btrfs
  chown postgres /mnt/btrfs
  export SPWN_TEST_BTRFS_DIR=/mnt/btrfs
else
  echo "spwn-test: this kernel has no btrfs; the btrfs and reflink suites will skip" >&2
fi

mkdir -p /cache
chown -R postgres /cache
export GOCACHE=/cache/build GOMODCACHE=/cache/mod GOFLAGS=-buildvcs=false HOME=/tmp CGO_ENABLED=1

if [ $# -eq 0 ]; then
  set -- ./...
fi
exec gosu postgres go test -race -tags integration_pg,integration_btrfs "$@"
