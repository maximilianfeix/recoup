#!/usr/bin/env bash
# Builds the release archives into dist/. Usage: scripts/build.sh v0.1.0
set -euo pipefail
cd "$(dirname "$0")/.."
version=${1:?usage: scripts/build.sh <version>}
mkdir -p dist
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  os=${target%/*} arch=${target#*/}
  name="recoup_${version#v}_${os}_${arch}"
  work=$(mktemp -d)
  bin=recoup
  [ "$os" = windows ] && bin=recoup.exe
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
    -ldflags "-s -w -X github.com/maximilianfeix/recoup/internal/cli.version=$version" -o "$work/$bin" .
  cp LICENSE README.md THIRD_PARTY_LICENSES "$work/"
  if [ "$os" = windows ]; then
    (cd "$work" && python3 -m zipfile -c out.zip "$bin" LICENSE README.md THIRD_PARTY_LICENSES)
    mv "$work/out.zip" "dist/$name.zip"
  else
    tar -C "$work" -czf "dist/$name.tar.gz" "$bin" LICENSE README.md THIRD_PARTY_LICENSES
  fi
done
(cd dist && sha256sum recoup_* > checksums.txt)
