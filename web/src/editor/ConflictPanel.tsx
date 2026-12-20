import { useEffect, useRef, useState } from "react";
import { ApiError, deleteDraft, getDraft, getEntry } from "../api";
import { formatDate, formatInstant } from "../lib/dates";
import { navigate, paths } from "../router";
import { Button, ConfirmDialog } from "../vault/ui";
import { dropSession, type EditorSession, type Fields } from "./session";

type Theirs =
  | { kind: "loading" }
  | { kind: "error"; message: string }
  | { kind: "gone" }
  | { kind: "entry"; fields: Fields; updatedAt: string; entryId: string }
  | { kind: "draft"; fields: Fields; updatedAt: string; seq: number; base: string | null; entryId: string | null };

/**
 * A save was refused because the same entry or draft was changed in another
 * tab. Both versions are shown, and nothing is thrown away until the owner
 * chooses.
 */
export function ConflictPanel({ session, code }: { session: EditorSession; code: string }) {
  const heading = useRef<HTMLHeadingElement>(null);
  const [theirs, setTheirs] = useState<Theirs>({ kind: "loading" });
  const [confirm, setConfirm] = useState<"use" | "discard" | null>(null);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);

  useEffect(() => heading.current?.focus(), [code]);
  useEffect(() => {
    let off = false;
    setTheirs({ kind: "loading" });
    const done = (t: Theirs) => !off && setTheirs(t);
    const fail = (e: unknown) => done(e instanceof ApiError && e.status === 404 ? { kind: "gone" } : { kind: "error", message: e instanceof Error ? e.message : "Could not load." });
    if (code === "draft_taken") {
      getDraft(session.draftId)
        .then((d) => done({ kind: "draft", fields: { title: d.title, content: d.content, date: d.entry_date }, updatedAt: d.updated_at, seq: d.seq, base: d.base_updated_at, entryId: d.entry_id }))
        .catch(fail);
    } else if (code === "conflict" && session.entryId) {
      getEntry(session.entryId)
        .then((e) => done({ kind: "entry", fields: { title: e.title, content: e.content, date: e.entry_date }, updatedAt: e.updated_at, entryId: e.id }))
        .catch(fail);
    } else {
      done({ kind: "gone" });
    }
    return () => {
      off = true;
    };
  }, [session, code]);

  const gone = code === "entry_gone" || theirs.kind === "gone";
  const draftSeq = theirs.kind === "draft" ? theirs.seq : undefined;

  async function asNew() {
    setBusy(true);
    const ok = await session.saveAsNew(draftSeq);
    setBusy(false);
    if (ok && session.entryId) void navigate(paths.entry(session.entryId));
  }

  async function discardMine() {
    setBusy(true);
    try {
      await deleteDraft(session.draftId);
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 404)) {
        setProblem("Could not discard the text. Nothing was changed.");
        setBusy(false);
        setConfirm(null);
        return;
      }
    }
    dropSession(session);
    void navigate(paths.entries);
  }

  const title = gone
    ? "This entry was deleted somewhere else"
    : code === "draft_taken"
      ? "This draft was continued in another tab"
      : "This entry was changed somewhere else";

  return (
    <section role="alert" aria-labelledby="conflict-h" className="space-y-4 rounded-lg border border-red-300 bg-red-50 p-4 text-red-950 dark:border-red-900 dark:bg-red-950 dark:text-red-50">
      <h3 id="conflict-h" ref={heading} tabIndex={-1} className="font-semibold focus:outline-none">
        {title}
      </h3>
      <p className="text-sm">
        Your text is safe in this tab and has not been saved over theirs. Choose what to do.
      </p>
      {theirs.kind === "loading" && <p className="text-sm">Loading the other version…</p>}
      {theirs.kind === "error" && <p className="text-sm">Could not load the other version: {theirs.message}</p>}
      {problem && <p className="text-sm">{problem}</p>}
      <div className="grid gap-4 md:grid-cols-2">
        <Version heading="Your version" fields={session.fields} />
        {(theirs.kind === "entry" || theirs.kind === "draft") && (
          <Version
            heading={theirs.kind === "entry" ? "Version saved in the journal" : "Version in the other tab"}
            fields={theirs.fields}
            note={`Saved ${formatInstant(theirs.updatedAt)}`}
          />
        )}
      </div>
      <div className="flex flex-wrap gap-2">
        {!gone && (theirs.kind === "entry" || theirs.kind === "draft") && (
          <>
            <Button
              disabled={busy}
              onClick={() =>
                session.keepMine({
                  entryUpdatedAt: theirs.kind === "entry" ? theirs.updatedAt : undefined,
                  draftSeq: theirs.kind === "draft" ? theirs.seq : undefined,
                })
              }
            >
              Keep mine
            </Button>
            <Button variant="secondary" disabled={busy} onClick={() => setConfirm("use")}>
              Use the other version
            </Button>
          </>
        )}
        <Button variant="secondary" disabled={busy || theirs.kind === "loading"} onClick={() => void asNew()}>
          Save mine as a new entry
        </Button>
        {session.entryId && <p className="basis-full text-sm">Photos are not copied: those added to the entry stay with the original.</p>}
        {gone && (
          <Button variant="secondary" disabled={busy} onClick={() => setConfirm("discard")}>
            Discard my text
          </Button>
        )}
      </div>
      {confirm === "use" && (theirs.kind === "entry" || theirs.kind === "draft") && (
        <ConfirmDialog
          title="Use the other version?"
          confirmLabel="Discard mine and use theirs"
          onCancel={() => setConfirm(null)}
          onConfirm={() => {
            if (theirs.kind === "entry") session.useEntry(theirs.fields, theirs.updatedAt);
            else session.useDraft(theirs.fields, theirs.base, theirs.entryId, theirs.seq);
            setConfirm(null);
          }}
        >
          Your version in this tab is discarded and replaced by the other one. This cannot be undone.
        </ConfirmDialog>
      )}
      {confirm === "discard" && (
        <ConfirmDialog title="Discard your text?" confirmLabel="Discard" busy={busy} onCancel={() => setConfirm(null)} onConfirm={() => void discardMine()}>
          The entry no longer exists, so your text has nowhere to go. It will be deleted. This cannot be undone.
        </ConfirmDialog>
      )}
    </section>
  );
}

function Version({ heading, fields, note }: { heading: string; fields: Fields; note?: string }) {
  return (
    <div className="min-w-0 rounded-md border border-red-200 bg-white p-3 text-stone-900 dark:border-red-900 dark:bg-stone-900 dark:text-stone-100">
      <h4 className="text-sm font-semibold">{heading}</h4>
      {note && <p className="text-xs text-stone-600 dark:text-stone-400">{note}</p>}
      <p className="mt-2 text-sm font-medium">{fields.title || "Untitled"}</p>
      <p className="text-xs text-stone-600 dark:text-stone-400">{formatDate(fields.date)}</p>
      {/* Focusable so the keyboard can scroll a long text. */}
      <pre tabIndex={0} aria-label={`${heading}, text`} className="mt-2 max-h-64 overflow-auto whitespace-pre-wrap break-words font-sans text-sm focus-visible:outline-2 focus-visible:outline-indigo-700 dark:focus-visible:outline-indigo-400">
        {fields.content || "(empty)"}
      </pre>
    </div>
  );
}
