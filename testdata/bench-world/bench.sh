#!/bin/sh
# Fork the bench world N times mid-run and report each fork's pause and the total time (PRD 005 NFR-1).
# Usage: testdata/bench-world/bench.sh [forks]   (needs spwn, postgres, redis-server, pgbench, python3, jq)
set -eu
forks=${1:-4}
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'cd "$work/world" && spwn down --remove-worktree >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

mkdir "$work/world" && cp "$here/spwn.toml" "$work/world/"
cd "$work/world" && git init -q && git add spwn.toml && git -c user.name=bench -c user.email=bench@localhost commit -q -m world

spwn up >"$work/up.out" 2>"$work/up.err" &
until grep -q ' running' "$work/up.out" 2>/dev/null; do
  kill -0 $! 2>/dev/null || { cat "$work/up.err"; exit 1; }
  sleep 0.5
done
sleep 2 # let the load generator get going

start=$(python3 -c 'import time; print(time.time())')
for i in $(seq 1 "$forks"); do
  # fork stays attached as the child's owner, so wait for its JSON summary in a file rather than for EOF.
  spwn fork --json --name "bench-$i" >"$work/fork$i.json" 2>"$work/fork$i.err" &
  until jq -e . "$work/fork$i.json" >/dev/null 2>&1; do
    kill -0 $! 2>/dev/null || { cat "$work/fork$i.err"; exit 1; }
    sleep 0.05
  done
  jq -c '{slug, pause_ms}' "$work/fork$i.json"
done
end=$(python3 -c 'import time; print(time.time())')
python3 -c "print('forks: $forks  total: %.0f ms' % (($end - $start) * 1000))"
