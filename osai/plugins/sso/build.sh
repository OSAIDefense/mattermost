#!/bin/sh
# Builds dist/org.osaidefense.sso-<version>.tar.gz in a pinned Go container (podman or docker).
set -eu
here=$(cd "$(dirname "$0")" && pwd)
engine=$(command -v podman || command -v docker)
version=$(sed -n 's/.*"version": *"\([^"]*\)".*/\1/p' "$here/plugin.json")
image=docker.io/library/golang:1.26.12-bookworm
rm -rf "$here/dist" && mkdir -p "$here/dist/stage/org.osaidefense.sso/server/dist" "$here/dist/stage/org.osaidefense.sso/webapp"
"$engine" run --rm -v "$here/server:/src:Z" -v "$here/dist:/out:Z" -w /src \
  -e CGO_ENABLED=0 -e GOOS=linux -e GOARCH=amd64 -e GOFLAGS=-trimpath "$image" \
  sh -c 'go mod download && go vet ./... && go test ./... && go build -ldflags="-s -w" -o /out/stage/org.osaidefense.sso/server/dist/plugin-linux-amd64 .'
cp "$here/plugin.json" "$here/dist/stage/org.osaidefense.sso/"
cp "$here/webapp/main.js" "$here/dist/stage/org.osaidefense.sso/webapp/"
tar -C "$here/dist/stage" --owner=0 --group=0 --sort=name -czf "$here/dist/org.osaidefense.sso-$version.tar.gz" org.osaidefense.sso
rm -rf "$here/dist/stage"
echo "$here/dist/org.osaidefense.sso-$version.tar.gz"
