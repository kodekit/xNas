#!/bin/sh
# Runs inside the test virtual machine: the "build on the server" commands from the README.
set -e
export DEBIAN_FRONTEND=noninteractive HOME=/root
apt-get update -q >/dev/null
apt-get install -y -q --no-install-recommends git ca-certificates golang-go >/dev/null
echo "Debian's $(go version)"
cd /var/tmp
git clone -q --depth 1 -b "$BRANCH" https://github.com/kodekit/xNas.git
cd xNas
start=$(date +%s)
GOTOOLCHAIN=go1.27.5 GOTMPDIR=/var/tmp ./build.sh
echo "built from source in $(($(date +%s) - start)) s: xnas $(dist/xnas-*-linux-amd64/xnas version), $(du -sm /root/go /root/.cache/go-build | awk '{s+=$1} END {print s}') MB of build files"
cd /; rm -rf /var/tmp/xNas /root/.cache/go-build; chmod -R u+w /root/go; rm -rf /root/go
