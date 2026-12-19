import { useQueryClient } from "@tanstack/react-query";
import { useState, type FormEvent } from "react";
import { ApiError, begin, confirm, getVaultStatus, setupPlain, type Begun, type VaultStatus } from "../api";
import { NewPassphraseFields, usePassphraseChoice } from "./PassphraseFields";
import { RecoveryKeyStep } from "./RecoveryKeyStep";
import { applyStatus } from "./session";
import { Button, ErrorMessage, Notice, Panel } from "./ui";

export function Setup({ status }: { status: VaultStatus }) {
  const qc = useQueryClient();
  const [encrypt, setEncrypt] = useState(true);
  const choice = usePassphraseChoice(status.min_passphrase_chars);
  const [begun, setBegun] = useState<Begun | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function start(e: FormEvent) {
    e.preventDefault();
    setError(null);
    if (encrypt && choice.problem) return setError(choice.problem);
    setBusy(true);
    try {
      if (encrypt) setBegun(await begin("setup", choice.pass));
      else applyStatus(qc, await setupPlain());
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
      const done = await confirm("setup", begun.token, groups);
      setBegun(null);
      choice.reset();
      applyStatus(qc, done.status);
    } catch (err) {
      // A reply lost on the way back does not mean it failed: look.
      const now = err instanceof ApiError && err.status === 0 ? await getVaultStatus().catch(() => null) : null;
      if (now && now.state !== "needs_setup") {
        setBegun(null);
        choice.reset();
        applyStatus(qc, now);
      } else if (err instanceof ApiError && err.code === "setup_expired") {
        setBegun(null);
        setError(err.message);
      } else {
        setError(err instanceof ApiError ? err.message : "Something went wrong.");
      }
    } finally {
      setBusy(false);
    }
  }

  if (begun) {
    return (
      <Panel title="Save your recovery key">
        <RecoveryKeyStep
          recoveryKey={begun.recovery_key}
          groups={begun.confirm_groups}
          submitLabel="Create my journal"
          busy={busy}
          error={error}
          onSubmit={(g) => void finish(g)}
          onBack={() => {
            setBegun(null);
            setError(null);
          }}
        />
      </Panel>
    );
  }

  return (
    <Panel title="Set up your journal">
      <form onSubmit={(e) => void start(e)} className="space-y-4">
        <fieldset className="space-y-3">
          <legend className="text-sm font-medium">Should your journal be encrypted?</legend>
          <label className="flex gap-3 rounded-md border border-stone-300 p-3 dark:border-stone-700">
            <input type="radio" name="mode" checked={encrypt} onChange={() => setEncrypt(true)} className="mt-1" />
            <span className="text-sm">
              <strong>Yes, encrypt it (recommended)</strong>
              <br />
              Entries are unreadable without your passphrase, even to someone who copies the files. The journal locks
              itself after {Math.round(status.idle_timeout_seconds / 60)} minutes of inactivity.
            </span>
          </label>
          <label className="flex gap-3 rounded-md border border-stone-300 p-3 dark:border-stone-700">
            <input type="radio" name="mode" checked={!encrypt} onChange={() => setEncrypt(false)} className="mt-1" />
            <span className="text-sm">
              <strong>No, keep it as plain files</strong>
              <br />
              Anyone who can read this computer&rsquo;s disk can read your journal. You can turn encryption on later,
              but not off.
            </span>
          </label>
        </fieldset>

        {encrypt && (
          <>
            <NewPassphraseFields choice={choice} min={status.min_passphrase_chars} />
            <Notice tone="warn">
              <strong>There is no password reset.</strong> If you lose both your passphrase and the recovery key you
              are about to get, nobody can open your journal, including its developers. Your entries would be gone for
              good.
            </Notice>
          </>
        )}
        <ErrorMessage message={error} />
        <Button type="submit" disabled={busy} aria-busy={busy}>
          {busy ? "Working…" : encrypt ? "Continue" : "Start my journal"}
        </Button>
      </form>
    </Panel>
  );
}
