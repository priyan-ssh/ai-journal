import { useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { ApiError, begin, changePassphrase, confirm, getVaultStatus, type Begun, type Confirmed, type VaultStatus } from "../api";
import { NewPassphraseFields, usePassphraseChoice } from "./PassphraseFields";
import { RecoveryKeyStep } from "./RecoveryKeyStep";
import { applyStatus } from "./session";
import { Button, ErrorMessage, Notice, TextField } from "./ui";

export function Security({ status }: { status: VaultStatus }) {
  // Once encryption finishes the status says "encrypted" at once, but the
  // result of the encryption still has to be shown, so this view stays.
  const [justEncrypted, setJustEncrypted] = useState(false);
  return (
    <div className="space-y-8">
      <h2 className="text-sm font-medium uppercase tracking-wide text-stone-600 dark:text-stone-400">Security</h2>
      {status.encrypted && !justEncrypted ? (
        <ChangePassphrase status={status} />
      ) : (
        <EncryptExisting status={status} onStart={() => setJustEncrypted(true)} />
      )}
    </div>
  );
}

function ChangePassphrase({ status }: { status: VaultStatus }) {
  const [current, setCurrent] = useState("");
  const [recovery, setRecovery] = useState("");
  const [useRecovery, setUseRecovery] = useState(false);
  const choice = usePassphraseChoice(status.min_passphrase_chars);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState(false);

  async function submit(e: FormEvent) {
    e.preventDefault();
    setError(null);
    setDone(false);
    if (choice.problem) return setError(choice.problem);
    setBusy(true);
    try {
      await changePassphrase(useRecovery ? { recovery_key: recovery } : { current_passphrase: current }, choice.pass);
      setCurrent("");
      setRecovery("");
      choice.reset();
      setDone(true);
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Something went wrong.");
    } finally {
      setBusy(false);
    }
  }

  return (
    <section aria-labelledby="change-heading" className="max-w-md space-y-4">
      <h3 id="change-heading" className="text-lg font-semibold">
        Change passphrase
      </h3>
      <p className="text-sm text-stone-700 dark:text-stone-300">
        Your recovery key stays the same. The journal locks itself after {Math.round(status.idle_timeout_seconds / 60)}{" "}
        minutes of inactivity.
      </p>
      <form onSubmit={(e) => void submit(e)} className="space-y-4">
        {useRecovery ? (
          <TextField
            label="Recovery key"
            name="recovery-key"
            autoComplete="off"
            spellCheck={false}
            mono
            value={recovery}
            onChange={(e) => setRecovery(e.target.value)}
            required
          />
        ) : (
          <TextField
            label="Current passphrase"
            type="password"
            name="current-passphrase"
            autoComplete="current-password"
            value={current}
            onChange={(e) => setCurrent(e.target.value)}
            required
          />
        )}
        <button
          type="button"
          onClick={() => setUseRecovery(!useRecovery)}
          className="text-sm underline underline-offset-2 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 dark:focus-visible:outline-indigo-400"
        >
          {useRecovery ? "Use my current passphrase instead" : "Use my recovery key instead"}
        </button>
        <NewPassphraseFields choice={choice} min={status.min_passphrase_chars} label="New passphrase" />
        <ErrorMessage message={error} />
        <div role="status">{done && <Notice>Passphrase changed. Use the new one the next time you unlock.</Notice>}</div>
        <Button type="submit" disabled={busy} aria-busy={busy}>
          {busy ? "Working…" : "Change passphrase"}
        </Button>
      </form>
    </section>
  );
}

function EncryptExisting({ status, onStart }: { status: VaultStatus; onStart: () => void }) {
  const qc = useQueryClient();
  const choice = usePassphraseChoice(status.min_passphrase_chars);
  const [begun, setBegun] = useState<Begun | null>(null);
  const [result, setResult] = useState<Confirmed | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function start(e: FormEvent) {
    e.preventDefault();
    setError(null);
    if (choice.problem) return setError(choice.problem);
    setBusy(true);
    try {
      setBegun(await begin("encrypt", choice.pass));
      onStart();
    } catch (err) {
      setError(err instanceof ApiError ? err.message : "Something went wrong.");
    } finally {
      setBusy(false);
    }
  }

  async function finish(groups: string[]) {
    if (!begun) return;
    setError(null);
    setBusy(true);
    try {
      const done = await confirm("encrypt", begun.token, groups);
      setBegun(null);
      choice.reset();
      setResult(done);
      applyStatus(qc, done.status);
    } catch (err) {
      // A long encryption can outlast the connection. Ask what happened.
      const now = err instanceof ApiError && err.status === 0 ? await getVaultStatus().catch(() => null) : null;
      if (now?.encrypted) {
        setBegun(null);
        choice.reset();
        setResult({ status: now, removed_copies: 0, failed_removals: null });
        applyStatus(qc, now);
      } else {
        setError(err instanceof ApiError ? err.message : "Something went wrong.");
      }
    } finally {
      setBusy(false);
    }
  }

  if (result) {
    return (
      <section aria-labelledby="done-heading" className="max-w-md space-y-4">
        <h3 id="done-heading" className="text-lg font-semibold">
          Your journal is encrypted
        </h3>
        <div role="status" className="space-y-3">
          {result.removed_copies > 0 && (
            <p className="text-sm">Deleted {result.removed_copies} unencrypted backup copy(ies) from before.</p>
          )}
          {result.failed_removals && result.failed_removals.length > 0 && (
            <Notice tone="warn">
              Could not delete: {result.failed_removals.join(", ")}. They are still readable. The app tries again at the
              next start.
            </Notice>
          )}
          <LingerWarning />
        </div>
      </section>
    );
  }

  if (begun) {
    return (
      <section aria-labelledby="key-heading" className="max-w-md space-y-4">
        <h3 id="key-heading" className="text-lg font-semibold">
          Save your recovery key
        </h3>
        <RecoveryKeyStep
          recoveryKey={begun.recovery_key}
          groups={begun.confirm_groups}
          submitLabel="Encrypt my journal"
          busy={busy}
          error={error}
          onSubmit={(g) => void finish(g)}
          onBack={() => {
            setBegun(null);
            setError(null);
          }}
        />
        {busy && (
          <p role="status" className="text-sm">
            Encrypting. The journal is unavailable until this finishes. Do not close this page.
          </p>
        )}
      </section>
    );
  }

  return (
    <section aria-labelledby="encrypt-heading" className="max-w-md space-y-4">
      <h3 id="encrypt-heading" className="text-lg font-semibold">
        Encrypt this journal
      </h3>
      <p className="text-sm text-stone-700 dark:text-stone-300">
        Your journal is stored as a plain file. Encrypting it makes the file unreadable without your passphrase.
        Encryption cannot be turned off again.
      </p>
      <LingerWarning />
      <form onSubmit={(e) => void start(e)} className="space-y-4">
        <NewPassphraseFields choice={choice} min={status.min_passphrase_chars} />
        <Notice tone="warn">
          <strong>There is no password reset.</strong> If you lose both your passphrase and the recovery key you get
          next, nobody can open your journal.
        </Notice>
        <ErrorMessage message={error} />
        <Button type="submit" disabled={busy} aria-busy={busy}>
          Continue
        </Button>
      </form>
    </section>
  );
}

function LingerWarning() {
  return (
    <Notice tone="warn">
      The old, readable files are deleted afterwards, but deleting is not erasing. On an SSD, and in filesystem
      snapshots (btrfs, for example), pieces of the old data can stay on disk until they are overwritten. Encryption
      protects the journal from now on, not what was written before.
    </Notice>
  );
}
