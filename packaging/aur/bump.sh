#!/bin/sh
# Update packaging/aur/PKGBUILD and .SRCINFO for a release tag.
#
#   sh packaging/aur/bump.sh v2.0.0
#
# Run after the GitHub release for the tag exists. It reads the release's
# SHA256SUMS, then rewrites pkgver and the binary checksums. The bundled
# LICENSE, NOTICE, and cc-gateway.service are local files, so their hashes
# stay valid. Commit the result to the AUR git repository
# (ssh://aur@aur.archlinux.org/cc-gateway-bin.git).
set -eu

cd "$(dirname "$0")"

tag=${1:-}
case "$tag" in
    v[0-9]*) ;;
    *)
        printf 'Usage: bump.sh v<version>\n' >&2
        exit 2
        ;;
esac
version=${tag#v}
base="https://github.com/Xiaobai123977/cc-gateway/releases/download/$tag"

tmpdir=$(mktemp -d)
trap 'rm -rf "$tmpdir"' EXIT

fetch() {
    url=$1
    output=$2
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL --retry 3 --connect-timeout 15 -o "$output" "$url"
    else
        wget -q -T 15 -O "$output" "$url"
    fi
}

printf 'Fetching %s SHA256SUMS\n' "$tag"
fetch "$base/SHA256SUMS" "$tmpdir/SHA256SUMS"

amd64=$(awk '$2 == "cc-gateway-linux-amd64" { print $1; exit }' "$tmpdir/SHA256SUMS")
arm64=$(awk '$2 == "cc-gateway-linux-arm64" { print $1; exit }' "$tmpdir/SHA256SUMS")
if [ -z "$amd64" ] || [ -z "$arm64" ]; then
    printf '%s/SHA256SUMS is missing the Linux binaries\n' "$tag" >&2
    exit 1
fi

PKGBUILD_PATH=PKGBUILD python3 - "$version" "$amd64" "$arm64" <<'PY'
import os, re, sys

version, amd64, arm64 = sys.argv[1:]
path = os.environ["PKGBUILD_PATH"]
text = open(path, encoding="utf-8").read()

def replace(name, body):
    global text
    pattern = re.compile(r"^" + name + r"=\(.*?\)$", re.S | re.M)
    text, count = pattern.subn(body, text)
    if count != 1:
        raise SystemExit("expected one %s block" % name)

def checksums(name, binary, indent):
    old = re.search(r"^" + name + r"=\('([0-9a-f]{64})'\n\s+'SKIP'\n\s+'([0-9a-f]{64})'\n\s+'([0-9a-f]{64})'\)$",
                    text, re.S | re.M)
    if not old:
        raise SystemExit("cannot parse " + name)
    license_hash, notice_hash = old.group(2), old.group(3)
    body = "%s=('%s'\n%s'SKIP'\n%s'%s'\n%s'%s')" % (
        name, binary, " " * indent, " " * indent, license_hash, " " * indent, notice_hash)
    return body

replace("sha256sums_x86_64", checksums("sha256sums_x86_64", amd64, 19))
replace("sha256sums_aarch64", checksums("sha256sums_aarch64", arm64, 20))
text = re.sub(r"^pkgver=.*$", "pkgver=" + version, text, flags=re.M)
text = re.sub(r"^pkgrel=.*$", "pkgrel=1", text, flags=re.M)
open(path, "w", encoding="utf-8").write(text)
PY

makepkg --printsrcinfo > .SRCINFO

printf 'Updated PKGBUILD and .SRCINFO to %s\n' "$version"
printf '  amd64  %s\n  arm64  %s\n' "$amd64" "$arm64"
