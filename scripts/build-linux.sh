#!/bin/sh
set -eu

cd "$(dirname "$0")/.."

arches=${*:-"amd64 arm64"}
for arch in $arches; do
    case "$arch" in
        amd64 | arm64) ;;
        *)
            printf 'Usage: scripts/build-linux.sh [amd64] [arm64]\n' >&2
            exit 2
            ;;
    esac
done

mkdir -p dist
version=${CC_GATEWAY_VERSION:-}
if [ -z "$version" ] && command -v git >/dev/null 2>&1; then
    version=$(git describe --tags --abbrev=0 2>/dev/null || true)
fi
version=${version#v}
ldflags='-s -w'
if [ -n "$version" ]; then
    ldflags="$ldflags -X cc-gateway/internal/mcp.Version=$version"
fi
outputs=
for arch in $arches; do
    out="dist/cc-gateway-linux-$arch"
    CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags="$ldflags" -o "$out" ./cmd/cc-gateway
    outputs="$outputs cc-gateway-linux-$arch"
    printf '%s (%s bytes)\n' "$out" "$(wc -c < "$out" | tr -d '[:space:]')"
done

(
    cd dist
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum $outputs > SHA256SUMS
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 $outputs > SHA256SUMS
    else
        printf 'warning: sha256sum not found; skipped dist/SHA256SUMS\n' >&2
        exit 0
    fi
    printf 'dist/SHA256SUMS\n'
)
