# AI Journal

A private, local-first journal. A single Go server keeps your entries in a local SQLite database and serves a web UI that is built into the binary. It runs in a container and listens on `127.0.0.1` only; there is no setting to change that.

**Status: early development.** Today it has the server, the database, optional encryption (the vault), a Markdown editor with autosave and conflict handling, mood check-ins, and photos. Backups are planned but not built, so there is no backup yet: do not rely on it for real data yet.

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

Encrypting an existing plain journal copies it into a new encrypted file, checks the copy table by table, and only then switches over and deletes the readable files, including the `journal.pre-v*` copies. **Deleting is not erasing:** on an SSD, and in filesystem snapshots (btrfs, for example), pieces of the old readable data can remain until they are overwritten. The only complete fix is to start encrypted. The app checks for free space (about twice the journal's size, plus the size of the photos) before starting, and an interrupted run recovers by itself at the next start.

## Writing and mood

- **Entries** are listed by date, newest first, 30 at a time. Each has a title, a date (your local calendar date; a new entry starts on today), and Markdown text, up to 1 MiB. The editor has a Write and a Preview view. Raw HTML in the text is never rendered, links open only for `http`, `https` and `mailto` (with `noopener noreferrer`), and remote images are never fetched: they show as a link, because loading one would tell that server when you read the entry.
- **Autosave.** What you type is saved as a *draft* in the journal database (so an encrypted journal keeps it encrypted; nothing goes to the browser's storage) about a second after you stop typing, at least every 2 seconds while you keep typing, when you leave the text box, switch tab, navigate inside the app, or close the page. The line under the editor says what is true: "Saved", "Saving…", or "Not saved" with the reason. **Save** (or Ctrl/Cmd+S) turns the draft into the entry, in one step with deleting the draft. "Saved as a draft" means the text is safe but not yet in your entries.
- **If something goes wrong.** If the server is unreachable, the editor stays and keeps your text, and saving resumes by itself. If the journal locks (auto-lock, another tab, a restart), the editor and all text are removed from the page; text the server did not have yet is kept in the page's memory only, saved as soon as you unlock, and dropped once saved. After a crash or reload, the page offers the draft again ("You have unsaved text from..."): continue or discard (discarding asks first). Unsaved drafts also appear at the top of the entry list. Closing the tab warns only if text is really unsaved.
- **Two tabs.** Saving an entry that changed elsewhere is refused, and you see both versions: keep yours, use the other, or save yours as a new entry. The same draft open in two tabs works the same way. Nothing is discarded without your choice.
- **Mood.** One tap for the score (1 to 5); emotions (suggested or your own), energy, hours slept, a note and a linked entry are optional. Check-ins can be edited and deleted. Editing is last write wins.
- Deleting an entry asks first. It also deletes its drafts and its photos; moods linked to it stay, unlinked.

## Photos

Add photos to an entry in the editor or in the read view: pick them (**Add photos**), drop them anywhere on the page, or paste them. Each photo is shown as a thumbnail, opens larger (Escape closes, the arrow keys move on, focus returns to the thumbnail), and can be removed (asking first). The date the camera wrote in the photo is shown; there are no captions. If the photo has a location, the page says only that one is stored and offers to remove it. There is no map and nothing is requested from outside.

**Formats.** Only JPEG, PNG and WebP. The picker offers only those. Anything else that is picked, dropped or pasted is refused in the page before it is sent, naming the file and the allowed formats, while the valid files of the same batch still go through. The server decides again from the file's content, never from its name or the type the browser claims, so a HEIC file renamed `.jpg`, AVIF, TIFF or DNG, GIF, SVG and video are all refused, and nothing of a refused file stays on disk. **Animated** PNG and WebP are refused too, to keep one still picture per photo. Phones that save HEIC by default (iPhones, and Samsung phones with "High efficiency pictures" switched on) must be set to JPEG or export first; RAW (DNG) files are refused.

**Limits.** A file may be up to 64 MiB and 64 million pixels (at most 20,000 pixels on a side); a 40 megapixel phone photo (7296 x 5472, 20 to 30 MB) is accepted. The size is read from the file header and an absurd one is refused before anything is decoded. Truncated files, files that claim a size they do not have, and decompression bombs are refused. Decoding runs one photo at a time, under a time limit, with panics contained. Photo requests may hold at most 320 MiB of files in memory, and decoding at most 576 MiB (measured peak use of the server in the hardened container: about 130 MB for one 40 MP upload, 350 MB for four at once).

**What is removed.** Location and camera details are removed from every photo **without re-encoding**: the picture data is copied byte for byte, so the pixels are exactly the original's. A small parser of our own walks the file, keeps only what is needed to draw it (the image data, colour profile, and for JPEG the tables and the Adobe colour marker), and refuses what it does not understand. Removed: EXIF (including GPS, serial numbers, maker notes and the embedded thumbnail), XMP, IPTC, comments, PNG text and time chunks, and everything after the end of the image, which includes the video of a Samsung "motion photo" and the extra pictures of MPF files. Kept: the colour profile and the orientation, as a tiny EXIF block that holds nothing else, so a photo that was taken sideways is still shown upright by every viewer. The date taken (with its offset from UTC when the camera wrote one) and the GPS position are read first and stored in the database (`taken_at`, `lat`, `lon`), for the later features; GPS stored only in XMP is not read. Removing a location sets both columns to null.

**Copies.** Per photo there are three files: the cleaned original, a screen-sized JPEG (2048 pixels on the long side) and a thumbnail (400), both upright, without metadata. The browser gets pictures with its normal request (the `X-AI-Journal` header is required) and shows them from `blob:` URLs, which are revoked when the journal locks, so no photo stays visible or fetchable after a lock. Responses carry `Cache-Control: no-store`, `nosniff`, `Content-Disposition: inline` without a file name, and a `sandbox` policy. If a file is missing, cut short, changed or swapped for another, the server answers with an error before sending any byte, and the page says so instead of showing a broken picture.

**Duplicates.** Each photo gets a SHA-256 of the cleaned bytes it stores (so a motion photo and the same still without its video count as exact copies) and a perceptual hash of what it looks like (a near duplicate differs in at most 6 of 64 bits). A duplicate is warned about after it is added; it is never blocked.

**Where photos belong, and what happens to them.**

- A photo added to an entry that exists belongs to the entry at once, whatever happens to the text edits.
- A photo added to a **new entry that is not saved yet** belongs to its draft. The page first stores the (possibly empty) draft, so it exists on the server; the draft then appears under "Unsaved text" with its photo count if you leave. **Save** moves the photos to the entry in the same step that deletes the draft. Discarding a draft that has photos says how many go with it and asks first; the server refuses to delete such a draft without being told. A crash or a lock changes nothing: the photos are on disk and in the database, and the draft is offered again after you unlock. If the entry gets saved while a photo is still arriving, the photo is sent again to the entry.
- "Save mine as a new entry" in a conflict does not copy photos: those added to the entry stay with the original.
- Deleting an entry deletes its photos, and the delete dialog says how many. Removing one photo deletes its three files. Nothing is kept hidden.

**Storage.** Photos are files in `media/` (originals) and `thumbs/` (screen versions and thumbnails) next to the database, mode `0700`/`0600`, with random 32-character names and no extension. A file is written to a temporary name, flushed, renamed, and the folder flushed; only then is the database row written. The database keeps a list of files to delete: those of deleted photos, added in the same transaction as the deletion, and those of an upload, added before they are written and taken off in the transaction that records the photo. A start or unlock works off that list, so an upload that was cut off leaves nothing behind. Any other file in the photo folders that no photo refers to is never deleted; you are told about it. That protects newer photos if you put back an older copy of the database.

**Encryption of photos.** In an encrypted journal every photo file is encrypted with its own random 256-bit key and AES-256-GCM, in 64 KiB chunks (so that a 30 MB photo can be encrypted and checked in constant memory). Each chunk's nonce holds the chunk number and a flag that is set on the last chunk only, so cutting a file short, adding to it, or reordering chunks fails to authenticate. The header, the photo id and the kind of file (original, screen, thumbnail) are authenticated too, so a file cannot be swapped for another photo's or used in another role. The file key is stored in the database, wrapped (AES-256-GCM, bound to the same id and kind) by a key derived from the vault's data key with HKDF under its own label. The server decrypts into memory and checks every chunk before it sends the first byte. No plain photo byte is ever written to disk, including a temporary file; if the journal locks while a photo is being sent, the transfer is cancelled and its key is wiped.

**Encrypting a plain journal with photos.** Each photo file is copied, encrypted, into `media.new/` and `thumbs.new/` under a **new** random name, read back and compared with the plain file by hash, and recorded in the new database only. Nothing plain is touched until `vault.json` is renamed into place, which is the commit point. Before the commit a crash leaves the complete old journal (the next start deletes the unfinished `.new` folders without needing to read a database). After the commit the next start finishes the job: `media` becomes `media.old` and `media.new` becomes `media` (the same for `thumbs`), then the new database is put in place, then the plain files are deleted file by file. Every step can be repeated. A deletion that fails is reported on the page, like `journal.pre-v*`, and retried at every start. If a photo file is missing or does not match its record, or the photo folders hold files no photo refers to, encryption does not start and nothing is changed. The free-space check includes the photos, and there is no fixed time limit for the request.

### Files in the data folder

| File | What it is |
| --- | --- |
| `journal.db` | The database. Plain SQLite, or SQLCipher when encrypted (the file header tells which). |
| `journal.db-wal`, `journal.db-shm` | SQLite's write-ahead log, while the journal is open. Encrypted when the journal is. |
| `vault.json` | Only when encrypted: the random data key, wrapped once by your passphrase (Argon2id) and once by the recovery key. It holds no readable secret, but **without it the database cannot be opened, so keep it in every backup.** |
| `journal.pre-v<N>.<time>.db` | A copy made before a schema upgrade. Plain copies are deleted when you encrypt. |
| `journal.new.db`, `vault.json.tmp` | Exist only during setup, encryption or a passphrase change. If you see them after a crash, start the app: it finishes or undoes the step. |
| `media/`, `thumbs/` | Photo files: cleaned originals in `media/`, screen-sized copies and thumbnails in `thumbs/`. Encrypted when the journal is. Back up together with `journal.db` (and `vault.json`). |
| `media.new/`, `thumbs.new/`, `media.old/`, `thumbs.old/` | Exist only while a plain journal is being encrypted (see Photos). After a crash, start the app: it finishes or undoes the step. |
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

The vault tests include crash tests: a child process is killed with SIGKILL at each step of setup, encryption (including every photo step) and passphrase change, and the folder must then open with all data and all photos. The photo code has short fuzz tests for its parsers and decryption (`go test -fuzz FuzzClean ./internal/media`, and `FuzzParseExif`, `FuzzDecryptStream`, `FuzzProcess`). The script uses Podman if it is installed, otherwise Docker (set `ENGINE` to choose). Go tests never need the UI to be built.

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
