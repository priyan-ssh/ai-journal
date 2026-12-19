import { useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { ApiError, changePassphrase, unlock, type VaultStatus } from "../api";
import { NewPassphraseFields, usePassphraseChoice } from "./PassphraseFields";
import { applyStatus } from "./session";
import { Button, ErrorMessage, Notice, Panel, TextField } from "./ui";

export function Unlock({ status }: { status: VaultStatus }) {
  const qc = useQueryClient();
  const [useRecovery, setUseRecovery] = useState(false);
  const [pass, setPass] = useState("");
  const [recovery, setRecovery] = useState("");
  const [reset, setReset] = useState(false);
  const choice = usePassphraseChoice(status.min_passphrase_chars);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setError(null);
    if (useRecovery && reset && choice.problem) return setError(choice.problem);
    setBusy(true);
    try {
      let next: VaultStatus;
      if (!useRecovery) {
        next = await unlock({ passphrase: pass });
      } else if (reset) {
        // The recovery key replaces the forgotten passphrase, then the new one unlocks.
        await changePassphrase({ recovery_key: recovery }, choice.pass);
        next = await unlock({ passphrase: choice.pass });
      } else {
        next = await unlock({ recovery_key: recovery });
      }
      setPass("");
      setRecovery("");
      choice.reset();
      applyStatus(qc, next);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Something went wrong.");
      setPass("");
    } finally {
      setBusy(false);
    }
  }

  return (
    <Panel title="Your journal is locked">
      <form onSubmit={(e) => void submit(e)} className="space-y-4">
        {!useRecovery ? (
          <TextField
            label="Passphrase"
            type="password"
            name="passphrase"
            autoComplete="current-password"
            value={pass}
            onChange={(e) => setPass(e.target.value)}
            autoFocus
            required
          />
        ) : (
          <>
            <TextField
              label="Recovery key"
              name="recovery-key"
              autoComplete="off"
              spellCheck={false}
              autoCapitalize="characters"
              mono
              value={recovery}
              onChange={(e) => setRecovery(e.target.value)}
              hint="Capital or small letters, with or without dashes and spaces."
              autoFocus
              required
            />
            <label className="flex items-center gap-2 text-sm">
              <input type="checkbox" checked={reset} onChange={(e) => setReset(e.target.checked)} />I forgot my passphrase
              and want to choose a new one
            </label>
            {reset && <NewPassphraseFields choice={choice} min={status.min_passphrase_chars} label="New passphrase" />}
          </>
        )}
        <ErrorMessage message={error} />
        <div className="flex items-center gap-3">
          <Button type="submit" disabled={busy} aria-busy={busy}>
            {busy ? "Unlocking…" : "Unlock"}
          </Button>
          <button
            type="button"
            onClick={() => {
              setUseRecovery(!useRecovery);
              setError(null);
            }}
            className="text-sm underline underline-offset-2 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 dark:focus-visible:outline-indigo-400"
          >
            {useRecovery ? "Use my passphrase instead" : "Use my recovery key instead"}
          </button>
        </div>
        {busy && (
          <p role="status" className="text-sm text-stone-600 dark:text-stone-400">
            Checking. This takes a second on purpose.
          </p>
        )}
      </form>
      {status.notice && <Notice>{status.notice}</Notice>}
    </Panel>
  );
}
