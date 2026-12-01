#!/usr/bin/env bash
# J1 spike: build epochd's Go SDK into a driver and run it against a static Go
# binary and a Rust binary. No root needed: the targets are children of the
# driver, which satisfies ptrace_scope=1. Run inside `devenv shell`.
set -euo pipefail
cd "$(dirname "$0")/.."
out=bin/spike
mkdir -p "$out"

CGO_ENABLED=0 go build -o "$out/epochd-spike" ./spikes/epochd
CGO_ENABLED=0 go build -ldflags '-s -w' -o "$out/gotime" ./spikes/epochd/targets/gotime
(cd spikes/epochd/targets/rstime && cargo build --release --quiet)
cp spikes/epochd/targets/rstime/target/release/rstime "$out/rstime"

echo "ptrace_scope=$(cat /proc/sys/kernel/yama/ptrace_scope), uid=$(id -u)"
file "$out/gotime" "$out/rstime" | sed 's/, BuildID.*//'
for t in gotime rstime; do
  echo
  "$out/epochd-spike" "$out/$t"
done
