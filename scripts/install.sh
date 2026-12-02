#!/bin/sh
set -eu

repo="Xiaobai123977/cc-gateway"
version="${CC_GATEWAY_VERSION:-latest}"
dir="${CC_GATEWAY_INSTALL_DIR:-${XDG_BIN_HOME:-$HOME/.local/bin}}"
base="${CC_GATEWAY_BASE_URL:-https://github.com/$repo}"

usage() {
    cat <<'EOF'
Usage: install.sh [--version <tag>] [--dir <directory>]

Download the cc-gateway release binary for this Linux machine and install it
as <directory>/cc-gateway (default: ~/.local/bin).

Environment:
  CC_GATEWAY_VERSION      release tag (default: latest)
  CC_GATEWAY_INSTALL_DIR  install directory
  CC_GATEWAY_BASE_URL     release base URL, for a mirror or local test server
EOF
}

while [ "$#" -gt 0 ]; do
    case "$1" in
        --version)
            [ "$#" -ge 2 ] || { usage >&2; exit 2; }
            version=$2
            shift 2
            ;;
        --dir)
            [ "$#" -ge 2 ] || { usage >&2; exit 2; }
            dir=$2
            shift 2
            ;;
        -h | --help)
            usage
            exit 0
            ;;
        *)
            usage >&2
            exit 2
            ;;
    esac
done

system=$(uname -s)
if [ "$system" != Linux ]; then
    printf 'install.sh supports Linux only; build from source on %s.\n' "$system" >&2
    exit 1
fi

machine=$(uname -m)
case "$machine" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *)
        printf 'unsupported architecture: %s\n' "$machine" >&2
        exit 1
        ;;
esac

case "$version" in
    latest) release_path="releases/latest/download" ;;
    v*) release_path="releases/download/$version" ;;
    *) release_path="releases/download/v$version" ;;
esac

asset="cc-gateway-linux-$arch"
release_url="$base/$release_path"
tmpdir=$(mktemp -d)
staged=
trap 'rm -rf "$tmpdir"; [ -z "$staged" ] || rm -f "$staged"' EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

download() {
    url=$1
    output=$2
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL --retry 3 --connect-timeout 15 -o "$output" "$url"
    elif command -v wget >/dev/null 2>&1; then
        wget -q -T 15 -O "$output" "$url"
    else
        printf 'curl or wget is required.\n' >&2
        exit 1
    fi
}

printf 'Downloading %s (%s)\n' "$asset" "$version"
download "$release_url/$asset" "$tmpdir/$asset"

if download "$release_url/SHA256SUMS" "$tmpdir/SHA256SUMS" 2>/dev/null; then
    expected=$(awk -v name="$asset" '$2 == name || $2 == "./" name { print $1; exit }' "$tmpdir/SHA256SUMS")
    if [ -n "$expected" ]; then
        if command -v sha256sum >/dev/null 2>&1; then
            actual=$(sha256sum "$tmpdir/$asset" | awk '{ print $1 }')
        elif command -v shasum >/dev/null 2>&1; then
            actual=$(shasum -a 256 "$tmpdir/$asset" | awk '{ print $1 }')
        else
            actual=
            printf 'warning: no SHA-256 tool found; checksum not verified.\n' >&2
        fi
        if [ -n "$actual" ] && [ "$actual" != "$expected" ]; then
            printf 'checksum mismatch for %s\n' "$asset" >&2
            exit 1
        fi
    else
        printf 'warning: %s is not listed in SHA256SUMS; checksum not verified.\n' "$asset" >&2
    fi
else
    printf 'warning: SHA256SUMS is unavailable; checksum not verified.\n' >&2
fi

mkdir -p "$dir"
staged=$(mktemp "$dir/.cc-gateway.XXXXXX")
cp "$tmpdir/$asset" "$staged"
chmod 0755 "$staged"
mv -f "$staged" "$dir/cc-gateway"
staged=

printf 'Installed %s\n' "$dir/cc-gateway"
case ":$PATH:" in
    *":$dir:"*) ;;
    *) printf 'Add %s to PATH to run cc-gateway by name.\n' "$dir" ;;
esac
printf '\nNext:\n  %s/cc-gateway --open\n  codex mcp add cc-gateway --url http://127.0.0.1:8765/mcp\n' "$dir"
