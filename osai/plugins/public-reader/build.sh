#!/bin/sh
# Builds the Linux amd64 server-only plugin. Set OSAI_READER_LOCAL_GO=1 to use Go 1.26.10 on PATH.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
id=org.osaidefense.public-reader
version=$(sed -n 's/.*"version": *"\([^"]*\)".*/\1/p' "$here/plugin.json")
mkdir -p "$here/dist"
stage=$(mktemp -d "$here/dist/stage.XXXXXXXX")
trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/$id/server/dist"
build='go test ./... && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$1" .'
if [ "${OSAI_READER_LOCAL_GO:-0}" = 1 ]; then
  (cd "$here/server" && sh -c "$build" -- "$stage/$id/server/dist/plugin-linux-amd64")
else
  engine=$(command -v podman || command -v docker)
  "$engine" run --rm -v "$here/server:/src:ro,Z" -v "$stage:/out:Z" -w /src \
    docker.io/library/golang:1.26.10-bookworm \
    sh -c "$build" -- "/out/$id/server/dist/plugin-linux-amd64"
fi
cp "$here/plugin.json" "$stage/$id/"
tar -C "$stage" --owner=0 --group=0 --sort=name -czf "$here/dist/$id-$version.tar.gz" "$id"
echo "$here/dist/$id-$version.tar.gz"
