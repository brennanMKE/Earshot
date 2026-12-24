#!/bin/bash
# Build the program that other apps can carry: scripts/build-release.sh [FOLDER]
# It is not signed with a Developer ID. An app that carries it signs it.
set -euo pipefail
# -B gobuildid: the newest macOS does not run a program without a UUID, which Go before 1.24 leaves out.
cd "$(dirname "$0")/.."
out=${1:-build/release}
mkdir -p "$out"
CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -trimpath -ldflags='-s -w -B gobuildid' -o "$out/earshot-macos-arm64" ./cmd/earshot
cd "$out"
shasum -a 256 earshot-macos-arm64 | tee earshot-macos-arm64.sha256
