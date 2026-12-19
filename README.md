# AI Journal

A private, local-first journal. A single Go server keeps your entries in a local SQLite database and serves a web UI that is built into the binary. It runs in a container and listens on `127.0.0.1` only; there is no setting to change that.

**Status: early development.** Today it has the server, the database and a read-only entry list. Writing entries in the UI, mood logging, photos, encryption and backups are planned but not built. Do not rely on it for real data yet.

## Run

You need Docker or rootless Podman with Compose.

```sh
cp .env.example .env     # then edit it: set JOURNAL_UID, JOURNAL_GID and DATA_DIR
mkdir -p ./data          # the folder DATA_DIR points to
docker compose up -d --build
# Podman instead:
podman compose -f compose.yaml -f compose.podman.yaml up -d --build
```

Open <http://127.0.0.1:47421>. The port is `AI_JOURNAL_PORT` in `.env`.

Data lives in `DATA_DIR`, readable only by you (`0700` folder, `0600` files). Before the database schema is upgraded, the server saves a copy next to it as `journal.pre-v<N>.<time>.db`. Only one server can use a data folder at a time.

The `compose.podman.yaml` file makes files in `DATA_DIR` belong to you under rootless Podman. Docker does not need it.

## Test

Go tests run in a container, because the database layer needs SQLCipher:

```sh
./scripts/test.sh -race -count=1 ./...
```

The script uses Podman if it is installed, otherwise Docker (set `ENGINE` to choose). Go tests never need the UI to be built.

## Develop

- `cmd/ai-journal`: the `serve` command.
- `internal/sqlite`: database driver setup (SQLCipher, sqlite-vec, FTS5).
- `internal/store`: migrations (`internal/store/migrations/NNNN_name.sql`) and queries.
- `internal/api`: HTTP routes and the security middleware.
- `internal/datadir`: data folder permissions and the single-instance lock.
- `web`: the React UI (Vite, TypeScript, Tailwind CSS, TanStack Query). Uses pnpm.

To work on the UI with live reload, run the server and then the dev server:

```sh
# terminal 1: the server, from a container run or a build of cmd/ai-journal
# terminal 2:
cd web && pnpm install && pnpm dev     # http://127.0.0.1:5173, proxies /api to the server
pnpm typecheck && pnpm build           # type check; production build into web/dist/app
```

`pnpm dev` talks to the server on `AI_JOURNAL_PORT` (default 47421). The server only accepts its own `Host` and `Origin`; the dev proxy rewrites them, so the server needs no development mode.

The container image is built in stages (UI, Go binary, small runtime image). `docker build --target toolchain .` gives the build environment used by the test script.

## Licences

The binary links SQLCipher; its licence is included in the image at `/usr/share/doc/ai-journal/licenses/`.
