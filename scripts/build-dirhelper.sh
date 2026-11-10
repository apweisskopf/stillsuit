#!/bin/sh
# Cross-compile the dir mount helper for Linux amd64 and arm64 into
# internal/dirmount/helpers/. The macOS binary embeds both.
set -eu
cd "$(dirname "$0")/.."
for arch in amd64 arm64; do
	CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags "-s -w" \
		-o "internal/dirmount/helpers/dirhelper_linux_$arch" ./cmd/dirhelper
done
