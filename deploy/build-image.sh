#!/usr/bin/env bash
# Build the memport-web image locally: deploy/build-image.sh [tag]
# Then ship it without a registry:
#   docker save memport-web:<tag> | gzip | ssh <server> 'gunzip | docker load'
set -euo pipefail
cd "$(dirname "$0")/.."
tag="${1:-$(git rev-parse --short HEAD)}"
ctx="$(mktemp -d)"
trap 'rm -rf "$ctx"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$ctx/memport-web" ./cmd/memport-web
mkdir "$ctx/data"   # copied to /data, /hosted and /backup as empty dirs
cp deploy/Dockerfile "$ctx/Dockerfile"
cp -L /etc/ssl/certs/ca-certificates.crt "$ctx/ca-certificates.crt"
docker build -q -t "memport-web:$tag" "$ctx"
echo "built memport-web:$tag"
