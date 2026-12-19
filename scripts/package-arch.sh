#!/bin/bash
# Build release artifacts from the checked-out commit: an Arch package (fazai-<ver>-1-<arch>.pkg.tar.zst)
# and a binary tarball (fazai-<ver>-linux-<arch>.tar.gz), with SHA256SUMS, into dist/.
# The version comes from the nearest tag (v0.1.0 → 0.1.0; untagged commits get 0.0.0.r<n>.g<sha>).
# Needs an Arch host (or scripts/ci.sh) with base-devel, go, gtk4 and gtk4-layer-shell; makepkg
# refuses to run as root.
#   scripts/package-arch.sh
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD

desc=$(git describe --tags --long --match 'v[0-9]*' 2>/dev/null || true)
if [[ -n "$desc" ]]; then
  tag=${desc%-*-g*}
  ahead=$(echo "$desc" | sed -E 's/.*-([0-9]+)-g[0-9a-f]+$/\1/')
  pkgver=${tag#v}
  pkgver=${pkgver//-/_}
  [[ "$ahead" != 0 ]] && pkgver="$pkgver.r$ahead.g$(git rev-parse --short HEAD)"
else
  pkgver="0.0.0.r$(git rev-list --count HEAD).g$(git rev-parse --short HEAD)"
fi
version=$(git describe --tags --always --dirty 2>/dev/null || echo dev)
carch=$(uname -m)
case "$carch" in x86_64) goarch=amd64 ;; aarch64) goarch=arm64 ;; *) goarch=$carch ;; esac

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
git archive --format=tar.gz --prefix="fazai-$pkgver/" -o "$work/fazai-$pkgver.tar.gz" HEAD
cp LICENSE "$work/"

sed -e "s/@PKGVER@/$pkgver/" -e "s/@VERSION@/$version/" packaging/arch/PKGBUILD.in >"$work/PKGBUILD"
(cd "$work" && PKGDEST="$work/out" SRCDEST="$work" BUILDDIR="$work/build" makepkg -f --noconfirm --nocheck --nodeps)

mkdir -p dist
cp "$work"/out/*.pkg.tar.zst dist/

# The tarball carries the same binary and files as the package, for other distros.
tb="fazai-$version-linux-$goarch"
mkdir -p "$work/$tb"
bsdtar -xf "$work"/out/fazai-"$pkgver"-*.pkg.tar.zst -C "$work/$tb" usr
cp README.md LICENSE "$work/$tb/"
tar -C "$work" -czf "dist/$tb.tar.gz" "$tb"

(cd dist && sha256sum ./*.pkg.tar.zst ./*.tar.gz | sed 's# \./# #' >SHA256SUMS)
echo "built into $root/dist:"
ls -1 dist
