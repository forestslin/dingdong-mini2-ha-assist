#!/usr/bin/env bash
set -euo pipefail
ROOT="$(cd "$(dirname "$0")" && pwd)"
mkdir -p "$ROOT/bin"
cd "$ROOT/src"
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags="-s -w" -o "$ROOT/bin/ha-assist" .
ls -lh "$ROOT/bin/ha-assist"
echo "Build OK -> bin/ha-assist"
