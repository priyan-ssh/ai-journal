import { useState, type FormEvent } from "react";
import { Button, ErrorMessage, Notice, TextField } from "./ui";

type Props = {
  recoveryKey: string;
  groups: [number, number];
  submitLabel: string;
  busy: boolean;
  error: string | null;
  onSubmit: (typed: string[]) => void;
  onBack: () => void;
};

/** Shows the recovery key once, and asks for two of its groups back. */
export function RecoveryKeyStep({ recoveryKey, groups, submitLabel, busy, error, onSubmit, onBack }: Props) {
  const [first, setFirst] = useState("");
  const [second, setSecond] = useState("");
  const [copied, setCopied] = useState<"idle" | "yes" | "failed">("idle");
  const parts = recoveryKey.split("-");

  async function copy() {
    try {
      await navigator.clipboard.writeText(recoveryKey);
      setCopied("yes");
    } catch {
      setCopied("failed");
    }
  }

  function submit(e: FormEvent) {
    e.preventDefault();
    onSubmit([first, second]);
  }

  return (
    <div className="space-y-4">
      <p className="text-sm">
        This recovery key opens your journal if you forget your passphrase. It is shown <strong>only once</strong>.
        Write it on paper, or save it in a password manager, somewhere other than this computer.
      </p>
      <div className="rounded-md border border-stone-300 bg-stone-50 p-3 dark:border-stone-700 dark:bg-stone-950">
        <p className="sr-only">Your recovery key, in groups of four characters:</p>
        <ol className="grid grid-cols-4 gap-x-3 gap-y-1 font-mono text-sm" aria-label="Recovery key groups">
          {parts.map((p, i) => (
            <li key={i} className="flex gap-1">
              <span className="w-4 text-xs text-stone-500 dark:text-stone-400" aria-hidden="true">
                {i + 1}
              </span>
              <span className={groups.includes(i + 1) ? "font-semibold" : ""}>{p}</span>
            </li>
          ))}
        </ol>
      </div>
      <div className="flex items-center gap-3">
        <Button variant="secondary" onClick={() => void copy()}>
          Copy recovery key
        </Button>
        <p role="status" className="text-sm text-stone-700 dark:text-stone-300">
          {copied === "yes" && "Copied. Clipboard managers may keep it; clear it after saving."}
          {copied === "failed" && "Could not copy. Select the key and copy it by hand."}
        </p>
      </div>
      <Notice tone="warn">
        If you lose both your passphrase and this recovery key, your journal cannot be opened by anyone, ever. There
        is no reset.
      </Notice>
      <form onSubmit={submit} className="space-y-3" autoComplete="off">
        <p className="text-sm font-medium">To check you saved it, type groups {groups[0]} and {groups[1]}:</p>
        <TextField
          label={`Group ${groups[0]}`}
          value={first}
          onChange={(e) => setFirst(e.target.value)}
          mono
          autoComplete="off"
          spellCheck={false}
          autoCapitalize="characters"
          maxLength={8}
          required
        />
        <TextField
          label={`Group ${groups[1]}`}
          value={second}
          onChange={(e) => setSecond(e.target.value)}
          mono
          autoComplete="off"
          spellCheck={false}
          autoCapitalize="characters"
          maxLength={8}
          required
        />
        <ErrorMessage message={error} />
        <div className="flex gap-3">
          <Button type="submit" disabled={busy} aria-busy={busy}>
            {busy ? "Working…" : submitLabel}
          </Button>
          <Button variant="secondary" onClick={onBack} disabled={busy}>
            Back
          </Button>
        </div>
      </form>
    </div>
  );
}
