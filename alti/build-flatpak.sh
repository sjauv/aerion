#!/usr/bin/env bash
# build-flatpak.sh - build a Flatpak bundle from a tagged fork release.
#
#   alti/build-flatpak.sh                 build the tag at HEAD
#   alti/build-flatpak.sh v0.3.6-alti.1   build a specific tag
#
# Output: alti/dist/aerion-<version>.flatpak (+ .sha256). Install with
#   sudo flatpak install --system --reinstall alti/dist/aerion-<version>.flatpak
# (system-wide so the binary stays root-owned; see secure-aerion README).
#
# The SDK and Go/Node SDK extensions are pulled into the *user* Flatpak
# installation on first run (~1.5 GB). Builds need network (Go modules,
# npm); Go module checksums are verified against sum.golang.org.
set -euo pipefail

APP=io.github.hkdb.Aerion
ALTI="$(cd "$(dirname "$(readlink -f "$0")")" && pwd)"
REPO="$(git -C "$ALTI" rev-parse --show-toplevel)"
OUT="$ALTI/.out"
DIST="$ALTI/dist"

die() { echo "build-flatpak: $*" >&2; exit 1; }

command -v flatpak-builder >/dev/null || die "flatpak-builder missing: sudo pacman -S flatpak-builder"

TAG="${1:-$(git -C "$REPO" describe --tags --exact-match HEAD 2>/dev/null || true)}"
[[ -n "$TAG" ]] || die "HEAD is not tagged; tag a release first (see alti/MAINTAINING.md) or pass a tag"
[[ "$TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+-alti\.[0-9]+$ ]] || die "not a fork release tag: $TAG (want vX.Y.Z-alti.N)"
git -C "$REPO" rev-parse -q --verify "refs/tags/$TAG" >/dev/null || die "tag $TAG not found"
VERSION="${TAG#v}"

mkdir -p "$OUT" "$DIST"
MANIFEST="$OUT/$APP.yml"
sed -e "s|@REPO@|$REPO|g" -e "s|@TAG@|$TAG|g" -e "s|@VERSION@|$VERSION|g" \
    "$ALTI/$APP.yml.in" > "$MANIFEST"

flatpak remote-add --user --if-not-exists flathub https://dl.flathub.org/repo/flathub.flatpakrepo

echo "==> Building $TAG ($(git -C "$REPO" rev-parse --short "$TAG^{commit}"))"
flatpak-builder --user --install-deps-from=flathub --force-clean \
    --state-dir="$OUT/state" --repo="$OUT/repo" \
    "$OUT/build" "$MANIFEST"

BUNDLE="$DIST/aerion-$VERSION.flatpak"
flatpak build-bundle --runtime-repo=https://dl.flathub.org/repo/flathub.flatpakrepo \
    "$OUT/repo" "$BUNDLE" "$APP"
(cd "$DIST" && sha256sum "$(basename "$BUNDLE")" > "$(basename "$BUNDLE").sha256")

echo "==> $BUNDLE"
cat "$BUNDLE.sha256"
echo "Install: sudo flatpak install --system --reinstall $BUNDLE"
