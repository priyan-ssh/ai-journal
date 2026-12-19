#define _GNU_SOURCE
#include <string.h>
#include <sqlite3.h>
#include "hook.h"

/*
 * SQLite calls auto-extensions inside sqlite3_open_v2, on the opening thread and
 * before the file is read. Keying there means the key never has to be written
 * into a "PRAGMA key" statement, which would leave it in an unwipeable Go string.
 */
static _Thread_local unsigned char pending[AIJ_KEY_LEN];
static _Thread_local int has_pending;
static _Thread_local int was_used;

static int key_hook(sqlite3 *db, char **err, const struct sqlite3_api_routines *api) {
    (void)err;
    (void)api;
    if (!has_pending) return SQLITE_OK;

    /* SQLCipher reads x'<64 hex digits>' as a raw key and skips its own KDF. */
    static const char digits[] = "0123456789abcdef";
    char raw[3 + 2 * AIJ_KEY_LEN];
    size_t n = 0;
    raw[n++] = 'x';
    raw[n++] = '\'';
    for (int i = 0; i < AIJ_KEY_LEN; i++) {
        raw[n++] = digits[pending[i] >> 4];
        raw[n++] = digits[pending[i] & 15];
    }
    raw[n++] = '\'';

    int rc = sqlite3_key(db, raw, (int)n);
    explicit_bzero(raw, sizeof raw);
    was_used = 1;
    return rc;
}

int aij_register(void) {
    return sqlite3_auto_extension((void (*)(void))key_hook);
}

void aij_set_pending_key(const unsigned char *key) {
    memcpy(pending, key, AIJ_KEY_LEN);
    has_pending = 1;
    was_used = 0;
}

int aij_clear_pending_key(void) {
    int used = was_used;
    explicit_bzero(pending, sizeof pending);
    has_pending = 0;
    was_used = 0;
    return used;
}

/*
 * SQLCipher prints "failed to decrypt" style lines to stderr when a key is
 * wrong. That is an expected outcome here (a mistyped passphrase), and the
 * Go error already says it. The log level is process-wide, so one throwaway
 * connection is enough to set it.
 */
void aij_silence_cipher_log(void) {
    sqlite3 *db = NULL;
    if (sqlite3_open(":memory:", &db) == SQLITE_OK) {
        sqlite3_exec(db, "PRAGMA cipher_log_level = NONE", NULL, NULL, NULL);
    }
    sqlite3_close(db);
}
