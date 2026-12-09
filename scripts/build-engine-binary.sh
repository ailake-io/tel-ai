#!/usr/bin/env sh
set -eu

if [ "$#" -ne 2 ]; then
  echo "usage: $0 <goos> <goarch>" >&2
  exit 2
fi

target_os=$1
target_arch=$2
go_bin=${TEL_GO:-go}
export GOCACHE=${GOCACHE:-${TMPDIR:-/tmp}/tel-ai-go-build}
if [ -z "${TEL_GO:-}" ] && ! "$go_bin" version >/dev/null 2>&1; then
  for candidate in /snap/go/current/bin/go /usr/local/go/bin/go; do
    if [ -x "$candidate" ] && "$candidate" version >/dev/null 2>&1; then
      go_bin=$candidate
      break
    fi
  done
fi
suffix=""
if [ "$target_os" = "windows" ]; then
  suffix=".exe"
fi

out_name="tel-${target_os}-${target_arch}${suffix}"
tmp_path="${TMPDIR:-/tmp}/${out_name}"
GOOS="$target_os" GOARCH="$target_arch" CGO_ENABLED=0 "$go_bin" build -buildvcs=false -trimpath -ldflags="-s -w${TEL_VERSION:+ -X main.version=$TEL_VERSION}" -o "$tmp_path" ./core/cmd/tel
mkdir -p sdks/python/src/tel/bin sdks/typescript/bin
cp "$tmp_path" "sdks/python/src/tel/bin/$out_name"
cp "$tmp_path" "sdks/typescript/bin/$out_name"
chmod 755 "sdks/python/src/tel/bin/$out_name" "sdks/typescript/bin/$out_name"
rm -f "$tmp_path"
echo "built $out_name for Python and TypeScript SDK packages"
