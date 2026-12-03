#!/usr/bin/env bash
# Builds zatvor-macos-cli-<ver>.tar.gz on a macOS runner: universal
# (arm64 + amd64, lipo) zatvord, zatvor and xray, the bundled geo files,
# NOTICE and LICENSE. The build default is live (ADR 0004); off Windows that
# resolves to safe, so on a Mac only Xray's local ports are used and the
# system proxy is never touched. Nothing is installed.
#
# usage: installer/build-macos-cli.sh <version> <out dir>
#   expects third_party/xray/bin/darwin-{arm64,amd64}/xray (tools/xrayfetch)
#   and third_party/geo/files (tools/geofetch).
set -euo pipefail
ver="${1:?version}"
out="${2:?out dir}"
ver="${ver#v}"
root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
name="zatvor-macos-cli-$ver"
stage="$out/$name"
rm -rf "$stage" "$out/$name.tar.gz"
mkdir -p "$stage/geo" "$out/thin"

ld="-s -w -X github.com/ArtikGenius/zatvor/internal/safemode.buildDefault=live -X main.version=$ver"
for arch in arm64 amd64; do
  GOOS=darwin GOARCH=$arch CGO_ENABLED=0 go build -trimpath -ldflags "$ld" -o "$out/thin/zatvord-$arch" ./cmd/zatvord
  GOOS=darwin GOARCH=$arch CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "$out/thin/zatvor-$arch" ./cmd/zatvor
done
lipo -create -output "$stage/zatvord" "$out/thin/zatvord-arm64" "$out/thin/zatvord-amd64"
lipo -create -output "$stage/zatvor" "$out/thin/zatvor-arm64" "$out/thin/zatvor-amd64"
# Xray: the pin covers both macOS assets; one universal binary next to zatvord.
lipo -create -output "$stage/xray" third_party/xray/bin/darwin-arm64/xray third_party/xray/bin/darwin-amd64/xray
# arm64 macOS runs only signed code: ad-hoc sign the universal files.
for f in zatvord zatvor xray; do
  chmod 755 "$stage/$f"
  codesign --force --sign - "$stage/$f"
done
cp third_party/xray/pin.json "$stage/xray-pin.json"
for g in roscomvpn-geoip.dat roscomvpn-geosite.dat v2fly-geoip.dat v2fly-geosite.dat sources.json; do
  cp "third_party/geo/files/$g" "$stage/geo/$g"
done
cp NOTICE LICENSE "$stage/"
rm -rf "$out/thin"
tar -C "$out" -czf "$out/$name.tar.gz" "$name"
(cd "$out" && shasum -a 256 "$name.tar.gz" > SHA256SUMS && cat SHA256SUMS)
