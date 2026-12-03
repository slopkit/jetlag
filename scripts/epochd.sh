#!/usr/bin/env bash
# Prepare third_party/epochd: the pinned epochd module from go.mod with the
# patches in patches/epochd/ applied. go.mod's `replace` points there, so
# nothing builds until this has run. Idempotent: it does nothing when the
# directory already matches the pinned version and the patches.
#
#   scripts/epochd.sh          prepare (devenv's enterShell does this)
#   scripts/epochd.sh --force  rebuild the directory from scratch
# Needs go, git and coreutils.
set -euo pipefail

repo=$(cd "$(dirname "$0")/.." && pwd)
dest=$repo/third_party/epochd
module=github.com/bkaznowski/epochd

cd "$repo"
version=$(go list -m -f '{{.Version}}' "$module")
[ -n "$version" ] || { echo "epochd.sh: $module is not required in go.mod" >&2; exit 1; }
stamp=$( (echo "$version"; cat patches/epochd/*.patch) | sha256sum | cut -d' ' -f1)

if [ "${1:-}" != "--force" ] && [ -f "$dest/.jetlag-stamp" ] && [ "$(cat "$dest/.jetlag-stamp")" = "$stamp" ]; then
  exit 0
fi

# Ask for the module outside this one: inside, go would resolve it to the
# replacement that does not exist yet. `go mod download` fetches it into a
# cold module cache; `go list -m` would only report what is already there.
src=$(cd "$(mktemp -d)" && go mod download -json "$module@$version" | sed -n 's/^[[:space:]]*"Dir": "\(.*\)",\{0,1\}$/\1/p')
[ -d "$src" ] || { echo "epochd.sh: cannot download $module@$version" >&2; exit 1; }

echo "epochd: $module@$version + $(ls patches/epochd/*.patch | wc -l) patches -> third_party/epochd" >&2
# The module cache is read-only; the copy must not be.
rm -rf "$dest.tmp"
mkdir -p "$dest.tmp"
cp -r "$src/." "$dest.tmp/"
chmod -R u+w "$dest.tmp"
# git apply only does what we mean outside a repository or at the top of one:
# inside the enclosing checkout it would skip paths it considers ignored.
git -C "$dest.tmp" init -q
for p in patches/epochd/*.patch; do
  git -C "$dest.tmp" apply --whitespace=nowarn "$repo/$p" || { echo "epochd.sh: $p does not apply to $version" >&2; exit 1; }
done
rm -rf "$dest.tmp/.git"
echo "$stamp" > "$dest.tmp/.jetlag-stamp"
chmod -R u+w "$dest" 2>/dev/null || true
rm -rf "$dest"
mv "$dest.tmp" "$dest"
