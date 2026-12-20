#!/usr/bin/env bash
# Shallow-clones gofilament at the version go.mod's replace line names into
# demo/.gofilament, which pubspec.yaml points at (no pub git dependency).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
gomod="$here/../../go.mod"
dest="$here/../.gofilament"

ver="$(sed -nE 's|^replace github.com/golaravel/gofilament => github.com/hmmdlthf/gofilament (v[^ ]+).*|\1|p' "$gomod" | head -n1)"
if [ -z "$ver" ]; then
  echo "fetch-admin: no gofilament replace line in go.mod" >&2
  exit 1
fi

if [ -d "$dest/.git" ] && [ "$(git -C "$dest" describe --tags --exact-match 2>/dev/null || true)" = "$ver" ]; then
  echo "fetch-admin: gofilament $ver already in demo/.gofilament"
  exit 0
fi

rm -rf "${dest:?}"
git clone --quiet --depth 1 --branch "$ver" https://github.com/hmmdlthf/gofilament "$dest"
echo "fetch-admin: gofilament $ver cloned into demo/.gofilament"
