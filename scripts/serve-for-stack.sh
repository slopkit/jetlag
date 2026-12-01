#!/usr/bin/env bash
# Build jetlag and serve its API. This is what the stack profile's
# processes.jetlag runs. Extra arguments go to `jetlag serve`.
#
#   JETLAG_BIN_DIR  where to put the binary (default $DEVENV_STATE/jetlag).
#                   Use a writable path outside the Nix store: file
#                   capabilities cannot be set on store paths.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
bin_dir=${JETLAG_BIN_DIR:-${DEVENV_STATE:-$repo/.devenv/state}/jetlag}
bin=$bin_dir/jetlag
mkdir -p "$bin_dir"

# Rebuild only when the sources changed: a rebuild replaces the file and
# drops any capability set on it with setcap.
if [ ! -x "$bin" ] || [ -n "$(find "$repo/cmd" "$repo/internal" "$repo/go.mod" "$repo/go.sum" -type f -newer "$bin" -print -quit)" ]; then
  echo "jetlag: building $bin" >&2
  (cd "$repo" && go build -o "$bin" ./cmd/jetlag)
fi

privileged=no
if [ "$(id -u)" = 0 ]; then
  privileged=yes
elif command -v getcap >/dev/null 2>&1 && getcap "$bin" 2>/dev/null | grep -q cap_sys_ptrace; then
  privileged=yes
elif [ "$(cat /proc/sys/kernel/yama/ptrace_scope 2>/dev/null || echo 0)" = 0 ]; then
  privileged=yes
fi
if [ "$privileged" = no ]; then
  echo "jetlag: warning: no CAP_SYS_PTRACE, so Jetlag can shift only processes it starts itself (jetlag run)." >&2
  echo "jetlag: to shift the stack's processes, run once:  sudo setcap cap_sys_ptrace+ep $bin" >&2
fi

exec "$bin" serve "$@"
