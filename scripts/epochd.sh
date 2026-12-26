#!/usr/bin/env bash
# Prepare third_party/epochd: a checkout of the slopkit/epochd fork at the
# commit pinned in nix/epochd.json. go.mod's `replace` points there, so nothing
# builds until this has run. Idempotent: it does nothing when the directory is
# already at the pinned commit.
#
#   scripts/epochd.sh          prepare (devenv's enterShell does this)
#   scripts/epochd.sh --force  delete third_party/epochd and clone it again
#
# The directory is a real git checkout (detached at the pin), so a change to
# the fork can be made and committed there and pushed to its `slopkit` branch.
# A checkout with uncommitted changes, or one that is ahead of the pin, is left
# alone with a warning. The Nix build reads the same pin (nix/epochd.json).
#
# The fork is an internal GitLab project: git needs credentials for it (for
# example `glab auth login` with git operations enabled). EPOCHD_URL overrides
# the repository URL. Do not put a token in it: arguments show in `ps`.
# Needs git and jq.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
dest=$repo/third_party/epochd
pin=$repo/nix/epochd.json
url=${EPOCHD_URL:-$(jq -r .url "$pin")}
tag=$(jq -r .tag "$pin")
rev=$(jq -r .rev "$pin")

if [ "${1:-}" = "--force" ]; then
  chmod -R u+w "$dest" 2>/dev/null || true
  rm -rf "$dest"
fi

# Not a git checkout: the old patched copy, or nothing. Start over.
if [ -e "$dest" ] && [ ! -e "$dest/.git" ]; then
  chmod -R u+w "$dest" 2>/dev/null || true
  rm -rf "$dest"
fi

if [ -e "$dest/.git" ]; then
  head=$(git -C "$dest" rev-parse HEAD)
  [ "$head" = "$rev" ] && exit 0
  if [ -n "$(git -C "$dest" status --porcelain)" ]; then
    echo "epochd.sh: $dest has uncommitted changes and is at ${head:0:7}, not the pin ${rev:0:7} ($tag); leaving it alone" >&2
    exit 0
  fi
  git -C "$dest" cat-file -e "$rev^{commit}" 2>/dev/null ||
    git -C "$dest" fetch -q "$url" "refs/tags/$tag:refs/tags/$tag" ||
    { echo "epochd.sh: cannot fetch $tag from $url" >&2; exit 1; }
  if git -C "$dest" merge-base --is-ancestor "$rev" "$head" 2>/dev/null; then
    echo "epochd.sh: $dest is ahead of the pin ${rev:0:7} ($tag); leaving it alone" >&2
    exit 0
  fi
  echo "epochd: $dest -> $tag (${rev:0:7})" >&2
  git -C "$dest" -c advice.detachedHead=false checkout -q "$rev"
  exit 0
fi

echo "epochd: $url $tag (${rev:0:7}) -> third_party/epochd" >&2
mkdir -p "$repo/third_party"
rm -rf "$dest.tmp"
git clone -q --no-checkout --branch "$tag" "$url" "$dest.tmp" || { echo "epochd.sh: cannot clone $url at $tag (is git authenticated for it?)" >&2; rm -rf "$dest.tmp"; exit 1; }
if [ "$(git -C "$dest.tmp" rev-parse HEAD)" != "$rev" ]; then
  echo "epochd.sh: tag $tag is at $(git -C "$dest.tmp" rev-parse HEAD), nix/epochd.json pins $rev" >&2
  rm -rf "$dest.tmp"
  exit 1
fi
git -C "$dest.tmp" -c advice.detachedHead=false checkout -q "$rev"
mv "$dest.tmp" "$dest"
