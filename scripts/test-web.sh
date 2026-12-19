#!/usr/bin/env bash
# Runs the UI checks (type check and unit tests) in a Node container, so nothing
# is installed on the host. node_modules lives in a named volume, not in web/.
# Uses podman if present, otherwise docker; set ENGINE to choose.
set -euo pipefail
cd "$(dirname "$0")/.."

engine=${ENGINE:-$(command -v podman || command -v docker)}
user=()
[[ $(basename "$engine") == docker ]] && user=(--user "$(id -u):$(id -g)" -e HOME=/tmp)

exec "$engine" run --rm "${user[@]}" --security-opt label=disable \
  -e COREPACK_ENABLE_DOWNLOAD_PROMPT=0 -e CI=true -e npm_config_store_dir=/root/.local/share/pnpm/store \
  -v "$PWD/web:/web" -v ai-journal-web-nm:/web/node_modules -v ai-journal-pnpm-store:/root/.local/share/pnpm \
  -w /web docker.io/library/node:22-bookworm-slim \
  sh -c 'corepack enable && pnpm install --frozen-lockfile && pnpm typecheck && pnpm test'
