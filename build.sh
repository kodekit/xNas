#!/bin/sh
# Builds dist/xnas-<version>-linux-<arch>.tar.gz. Works on Linux and macOS.
# Usage: ./build.sh [amd64|arm64]
set -eu
cd "$(dirname "$0")"
arch=${1:-amd64}
version=$(sed -n 's/^var Version = "\(.*\)"$/\1/p' internal/core/core.go)
name=xnas-$version-linux-$arch
rm -rf "dist/$name"
mkdir -p "dist/$name"
CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w" -o "dist/$name/xnas" ./cmd/xnas
cp -R deploy install.sh "dist/$name/"
COPYFILE_DISABLE=1 tar -C dist -czf "dist/$name.tar.gz" "$name"
echo "dist/$name.tar.gz"
