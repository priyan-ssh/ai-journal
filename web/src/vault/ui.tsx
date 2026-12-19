import { useEffect, useId, useRef, type ReactNode } from "react";

const focusRing =
  "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 dark:focus-visible:outline-indigo-400";

export function Button({
  variant = "primary",
  ...props
}: React.ButtonHTMLAttributes<HTMLButtonElement> & { variant?: "primary" | "secondary" | "danger" }) {
  const styles = {
    primary: "bg-indigo-700 text-white hover:bg-indigo-800 dark:bg-indigo-300 dark:text-indigo-950 dark:hover:bg-indigo-200",
    secondary:
      "border border-stone-300 hover:bg-stone-100 dark:border-stone-700 dark:hover:bg-stone-900",
    danger: "bg-red-800 text-white hover:bg-red-900 dark:bg-red-200 dark:text-red-950 dark:hover:bg-red-100",
  }[variant];
  return (
    <button
      type="button"
      {...props}
      className={`rounded-md px-3 py-1.5 text-sm font-medium disabled:opacity-60 ${styles} ${focusRing} ${props.className ?? ""}`}
    />
  );
}

export function TextField({
  label,
  hint,
  error,
  mono,
  ...props
}: React.InputHTMLAttributes<HTMLInputElement> & { label: string; hint?: string; error?: boolean; mono?: boolean }) {
  const id = useId();
  const hintId = `${id}-hint`;
  return (
    <div>
      <label htmlFor={id} className="block text-sm font-medium">
        {label}
      </label>
      <input
        id={id}
        aria-describedby={hint ? hintId : undefined}
        aria-invalid={error || undefined}
        {...props}
        className={`mt-1 block w-full rounded-md border bg-white px-3 py-2 text-sm dark:bg-stone-900 ${
          error ? "border-red-600 dark:border-red-400" : "border-stone-300 dark:border-stone-700"
        } ${mono ? "font-mono tracking-wide" : ""} ${focusRing}`}
      />
      {hint && (
        <p id={hintId} className="mt-1 text-sm text-stone-600 dark:text-stone-400">
          {hint}
        </p>
      )}
    </div>
  );
}

/** Errors are announced as they appear. The element exists before the message does. */
export function ErrorMessage({ message }: { message: string | null }) {
  return (
    <div role="alert" aria-live="assertive">
      {message && (
        <p className="rounded-md border border-red-300 bg-red-50 p-3 text-sm text-red-900 dark:border-red-900 dark:bg-red-950 dark:text-red-100">
          {message}
        </p>
      )}
    </div>
  );
}

export function Notice({ tone = "info", children }: { tone?: "info" | "warn"; children: ReactNode }) {
  const styles =
    tone === "warn"
      ? "border-amber-300 bg-amber-50 text-amber-950 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-100"
      : "border-stone-200 bg-stone-100 text-stone-800 dark:border-stone-800 dark:bg-stone-900 dark:text-stone-200";
  return <div className={`rounded-md border p-3 text-sm ${styles}`}>{children}</div>;
}

/** A centred panel for the screens shown instead of the journal. */
export function Panel({ title, children }: { title: string; children: ReactNode }) {
  const heading = useRef<HTMLHeadingElement>(null);
  // Moving focus to the new screen's heading tells keyboard and screen reader users it changed.
  useEffect(() => heading.current?.focus(), [title]);
  return (
    <section className="mx-auto max-w-md rounded-lg border border-stone-200 bg-white p-6 dark:border-stone-800 dark:bg-stone-900">
      <h2 ref={heading} tabIndex={-1} className="text-xl font-semibold tracking-tight focus:outline-none">
        {title}
      </h2>
      <div className="mt-4 space-y-4">{children}</div>
    </section>
  );
}
