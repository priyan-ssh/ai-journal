#ifndef AIJ_HOOK_H
#define AIJ_HOOK_H

#define AIJ_KEY_LEN 32

int aij_register(void);
void aij_silence_cipher_log(void);
void aij_set_pending_key(const unsigned char *key);
/* Wipes the pending key. Returns 1 if a connection used it. */
int aij_clear_pending_key(void);

#endif
