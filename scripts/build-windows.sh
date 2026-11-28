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
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -trimpath -ldflags="-H=windowsgui -s -w" -o dist/cc-gateway.exe ./cmd/cc-gateway
printf 'dist/cc-gateway.exe (%s bytes)\n' "$(wc -c < dist/cc-gateway.exe | tr -d '[:space:]')"
