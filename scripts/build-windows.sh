#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
if [ "${1:-}" = "--refresh-icon" ]; then
    go run github.com/akavel/rsrc@v0.10.2 -arch amd64 -ico internal/tray/icon.ico -o cmd/cc-gateway/icon_windows_amd64.syso
    shift
fi
if [ "$#" -ne 0 ]; then
    printf '%s\n' 'Usage: scripts/build-windows.sh [--refresh-icon]' >&2
    exit 2
fi

mkdir -p dist
version=${CC_GATEWAY_VERSION:-}
if [ -z "$version" ] && command -v git >/dev/null 2>&1; then
    version=$(git describe --tags --abbrev=0 2>/dev/null || true)
fi
version=${version#v}
ldflags="-H=windowsgui -s -w"
if [ -n "$version" ]; then
    ldflags="$ldflags -X cc-gateway/internal/mcp.Version=$version"
fi
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="$ldflags" -o dist/cc-gateway.exe ./cmd/cc-gateway
printf 'dist/cc-gateway.exe (%s bytes)\n' "$(wc -c < dist/cc-gateway.exe | tr -d '[:space:]')"
