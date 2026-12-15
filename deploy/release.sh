#!/usr/bin/env bash
# Build release archives of the three binaries for every platform into
# dist/<version>/, with SHA256SUMS. Publishing them is a separate step:
#   gh release create <version> dist/<version>/* --notes-file ...
set -euo pipefail
version="${1:?usage: deploy/release.sh vX.Y.Z}"
cd "$(dirname "$0")/.."
out="dist/$version"
rm -rf "$out" && mkdir -p "$out"
targets="linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64"
for t in $targets; do
  os="${t%/*}" arch="${t#*/}"
  name="memport_${version#v}_${os}_${arch}"
  stage="$(mktemp -d)/$name"
  mkdir -p "$stage"
  ext=""; [ "$os" = windows ] && ext=".exe"
  for cmd in memport memport-mcp memport-web; do
    CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags="-s -w -X github.com/Bots/memport/internal/version.Version=$version" -o "$stage/$cmd$ext" "./cmd/$cmd"
  done
  cp LICENSE README.md "$stage/"
  if [ "$os" = windows ]; then
    (cd "$(dirname "$stage")" && zip -qr "$OLDPWD/$out/$name.zip" "$name")
  else
    tar -C "$(dirname "$stage")" -czf "$out/$name.tar.gz" "$name"
  fi
  rm -rf "$(dirname "$stage")"
  echo "built $name"
done
(cd "$out" && sha256sum memport_* > SHA256SUMS)
ls -la "$out"
