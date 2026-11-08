#!/bin/sh
# Fork the bench world N times mid-run and report each fork's pause and the total time (PRD 005 NFR-1,
# PRD 006 NFR-2). Usage: testdata/bench-world/bench.sh [forks]
# Needs only spwn, git and a container runtime on the host (design §0).
set -eu

# Internal mode: run the fork loop in an already-up world (timed by the outer call).
if [ "${1:-}" = "--fork-loop" ]; then
  work=$2 forks=$3
  cd "$work/world"
  for i in $(seq 1 "$forks"); do
    # fork stays attached as the child's owner, so wait for its JSON summary in a file rather than for EOF.
    spwn fork --json --name "bench-$i" >"$work/fork$i.json" 2>"$work/fork$i.err" &
    until grep -q '^}' "$work/fork$i.json" 2>/dev/null; do
      kill -0 $! 2>/dev/null || { cat "$work/fork$i.err" >&2; exit 1; }
      sleep 0.05
    done
  done
  exit 0
fi

forks=${1:-4}
here=$(cd "$(dirname "$0")" && pwd)
self="$here/$(basename "$0")"
work=$(mktemp -d)
cleanup() {
  (cd "$work/world" && spwn down --remove-worktree >/dev/null 2>&1) || true
  rm -rf "${work:?}"
}
trap cleanup EXIT

mkdir "$work/world" && cp "$here/spwn.toml" "$work/world/"
cd "$work/world" && git init -q && git add spwn.toml && git -c user.name=bench -c user.email=bench@localhost commit -q -m world

echo "bringing the world up (the first run builds the golden snapshot)..." >&2
spwn up >"$work/up.out" 2>"$work/up.err" &
until grep -q ' running' "$work/up.out" 2>/dev/null; do
  kill -0 $! 2>/dev/null || { cat "$work/up.err" >&2; exit 1; }
  sleep 1
done
sleep 3 # let the load generator get going

/usr/bin/time -p "$self" --fork-loop "$work" "$forks" 2>"$work/time"
for i in $(seq 1 "$forks"); do
  slug=$(sed -n 's/.*"slug": "\([^"]*\)".*/\1/p' "$work/fork$i.json")
  pause=$(sed -n 's/.*"pause_ms": \([0-9]*\).*/\1/p' "$work/fork$i.json")
  echo "fork $i  $slug  pause_ms $pause"
done
echo "forks: $forks  total: $(awk '/^real/ {print $2}' "$work/time") s, including each child's start"
