# AI Journal

A private, local-first journal. A single Go server keeps your entries in a local SQLite database and serves a web UI that is built into the binary. It runs in a container and listens on `127.0.0.1` only; there is no setting to change that.

**Status: early development.** Today it has the server, the database, optional encryption (the vault), a Markdown editor with autosave and conflict handling, and mood check-ins. Photos and backups are planned but not built, so there is no backup yet: do not rely on it for real data yet.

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

Data lives in `DATA_DIR`, readable only by you (`0700` folder, `0600` files). Only one server can use a data folder at a time.

## First run, unlock and recovery

The first time you open the page, the journal does not exist yet and the app asks what you want:

- **Encrypted (recommended).** You choose a passphrase (at least 12 characters; spaces count, nothing is trimmed, no other rules). The app then shows a **recovery key** once, as 14 groups of 4 characters. Write it down or save it in a password manager that is not on this computer, then retype the two groups the page asks for. Only then is the journal created.
- **Plain.** The journal is an ordinary SQLite file. Anyone who can read the disk can read it. You can encrypt it later (Security, then "Encrypt this journal"), but encryption cannot be turned off again.

**If you lose both the passphrase and the recovery key, the journal cannot be opened by anyone.** There is no reset. Either one opens it, and the recovery key can also set a new passphrase.

An encrypted journal starts **locked** after every restart and locks itself after 15 minutes without use (clicks, typing and scrolling in the page count; the page checking in the background does not). "Lock now" locks at once. If the machine sleeps, the time asleep counts as idle. Several wrong passphrases in a row make the app wait before the next try (1 s, doubling, at most 30 s); it never locks you out for good.

Encrypting an existing plain journal copies it into a new encrypted file, checks the copy table by table, and only then switches over and deletes the readable files, including the `journal.pre-v*` copies. **Deleting is not erasing:** on an SSD, and in filesystem snapshots (btrfs, for example), pieces of the old readable data can remain until they are overwritten. The only complete fix is to start encrypted. The app checks for free space (about twice the journal's size) before starting, and an interrupted run recovers by itself at the next start.

## Writing and mood

- **Entries** are listed by date, newest first, 30 at a time. Each has a title, a date (your local calendar date; a new entry starts on today), and Markdown text, up to 1 MiB. The editor has a Write and a Preview view. Raw HTML in the text is never rendered, links open only for `http`, `https` and `mailto` (with `noopener noreferrer`), and remote images are never fetched: they show as a link, because loading one would tell that server when you read the entry.
- **Autosave.** What you type is saved as a *draft* in the journal database (so an encrypted journal keeps it encrypted; nothing goes to the browser's storage) about a second after you stop typing, at least every 2 seconds while you keep typing, when you leave the text box, switch tab, navigate inside the app, or close the page. The line under the editor says what is true: "Saved", "Saving…", or "Not saved" with the reason. **Save** (or Ctrl/Cmd+S) turns the draft into the entry, in one step with deleting the draft. "Saved as a draft" means the text is safe but not yet in your entries.
- **If something goes wrong.** If the server is unreachable, the editor stays and keeps your text, and saving resumes by itself. If the journal locks (auto-lock, another tab, a restart), the editor and all text are removed from the page; text the server did not have yet is kept in the page's memory only, saved as soon as you unlock, and dropped once saved. After a crash or reload, the page offers the draft again ("You have unsaved text from..."): continue or discard (discarding asks first). Unsaved drafts also appear at the top of the entry list. Closing the tab warns only if text is really unsaved.
- **Two tabs.** Saving an entry that changed elsewhere is refused, and you see both versions: keep yours, use the other, or save yours as a new entry. The same draft open in two tabs works the same way. Nothing is discarded without your choice.
- **Mood.** One tap for the score (1 to 5); emotions (suggested or your own), energy, hours slept, a note and a linked entry are optional. Check-ins can be edited and deleted. Editing is last write wins.
- Deleting an entry asks first. It also deletes its drafts; moods linked to it stay, unlinked.

### Files in the data folder

| File | What it is |
| --- | --- |
| `journal.db` | The database. Plain SQLite, or SQLCipher when encrypted (the file header tells which). |
| `journal.db-wal`, `journal.db-shm` | SQLite's write-ahead log, while the journal is open. Encrypted when the journal is. |
| `vault.json` | Only when encrypted: the random data key, wrapped once by your passphrase (Argon2id) and once by the recovery key. It holds no readable secret, but **without it the database cannot be opened, so keep it in every backup.** |
| `journal.pre-v<N>.<time>.db` | A copy made before a schema upgrade. Plain copies are deleted when you encrypt. |
| `journal.new.db`, `vault.json.tmp` | Exist only during setup, encryption or a passphrase change. If you see them after a crash, start the app: it finishes or undoes the step. |
| `ai-journal.lock` | Keeps a second server out. |

The app refuses to guess about a folder that does not add up, and tells you what to do on the page. It never creates a new empty journal over something it does not understand, and it never deletes anything in these cases: an encrypted `journal.db` without `vault.json`, a `vault.json` without `journal.db`, a damaged `vault.json`, a plain `journal.db` next to a `vault.json`.

### Key details and limits

- The database key is 256 random bits. Argon2id uses 256 MiB, 3 passes and 4 lanes, which takes about 0.5 s to unlock in the container on the development laptop (a 16-thread machine; expect longer on a slower one). The settings are stored in `vault.json`, checked against sane limits before use, and bound into the encryption so they cannot be quietly weakened.
- Keys are kept in locked memory (`mlock`) while unlocked and wiped on lock. The server refuses to start if it cannot lock memory. Rootless Podman caps locked memory at 8 MiB, which is enough.
- Go cannot wipe everything: passphrases pass through the HTTP and JSON layers, the browser, and Argon2's working memory, and the copy SQLCipher keeps inside the database library is outside Go's control. Locking and exit remove what can be removed. Someone who can read the memory of the running, unlocked server can read your journal; encryption protects the files at rest, not a compromised machine.

The `compose.podman.yaml` file makes files in `DATA_DIR` belong to you under rootless Podman. Docker does not need it.

## Test

Go tests run in a container, because the database layer needs SQLCipher:

```sh
./scripts/test.sh -race -count=1 ./...
```

UI logic (the autosave state machine with a fake clock and failing saves, Markdown safety against hostile input, dates and ids) is checked in a Node container, with nothing installed on the host:

```sh
./scripts/test-web.sh
```

The vault tests include crash tests: a child process is killed with SIGKILL at each step of setup, encryption and passphrase change, and the folder must then open with all data. The script uses Podman if it is installed, otherwise Docker (set `ENGINE` to choose). Go tests never need the UI to be built.

## Develop

- `cmd/ai-journal`: the `serve` command.
- `internal/sqlite`: database driver setup (SQLCipher, sqlite-vec, FTS5).
- `internal/store`: migrations (`internal/store/migrations/NNNN_name.sql`) and queries: entries, drafts (autosave, publishing) and mood.
- `internal/api`: HTTP routes and the security middleware.
- `internal/vault`: keys, lock state, idle lock, and the setup and encrypt steps (see the order of steps in `encrypt.go`).
- `internal/datadir`: data folder permissions and the single-instance lock.
- `web`: the React UI (Vite, TypeScript, Tailwind CSS, TanStack Query, CodeMirror 6, react-markdown). Uses pnpm. `src/editor/autosave.ts` is the autosave state machine, with no React in it; `src/editor/session.ts` keeps the open editor's unsaved text in memory.
- The page's security policy has no `'unsafe-inline'` for styles. CodeMirror normally injects `<style>` elements, so the editor lives in a shadow root, where it uses a constructable stylesheet instead, which the policy does not govern.

To work on the UI with live reload, run the server and then the dev server:

```sh
# terminal 1: the server, from a container run or a build of cmd/ai-journal
# terminal 2:
cd web && pnpm install && pnpm dev     # http://127.0.0.1:5173, proxies /api to the server
pnpm typecheck && pnpm test && pnpm build   # type check, unit tests, production build into web/dist/app
```

`pnpm dev` talks to the server on `AI_JOURNAL_PORT` (default 47421). The server only accepts its own `Host` and `Origin`; the dev proxy rewrites them, so the server needs no development mode.

The container image is built in stages (UI, Go binary, small runtime image). `docker build --target toolchain .` gives the build environment used by the test script.

## Licences

The binary links SQLCipher; its licence is included in the image at `/usr/share/doc/ai-journal/licenses/`.
