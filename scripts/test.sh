#!/usr/bin/env bash
# Runs the Go tests inside the toolchain image. Extra arguments go to `go test`.
# Only Go sources are mounted, and the web UI is the committed placeholder, so a
# UI build on the host never changes the result.
# Uses podman if present, otherwise docker; set ENGINE to choose.
set -euo pipefail
cd "$(dirname "$0")/.."

engine=${ENGINE:-$(command -v podman || command -v docker)}
"$engine" build -q --target toolchain -t ai-journal-toolchain . >/dev/null

# Docker needs the host uid to keep files owned by you; rootless podman maps it already.
user=()
[[ $(basename "$engine") == docker ]] && user=(--user "$(id -u):$(id -g)" -e HOME=/tmp)

[[ $# -gt 0 ]] || set -- ./...
exec "$engine" run --rm "${user[@]}" \
  --security-opt label=disable \
  -v "$PWD/go.mod:/src/go.mod:ro" \
  -v "$PWD/go.sum:/src/go.sum:ro" \
  -v "$PWD/internal:/src/internal:ro" \
  -v "$PWD/cmd:/src/cmd:ro" \
  -v "$PWD/web/embed.go:/src/web/embed.go:ro" \
  -v "$PWD/web/dist/placeholder:/src/web/dist/placeholder:ro" \
  -v ai-journal-gocache:/cache \
  -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod \
  ai-journal-toolchain go test "$@"
