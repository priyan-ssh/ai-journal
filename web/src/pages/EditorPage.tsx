import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState, useSyncExternalStore } from "react";
import { ApiError, deleteDraft, getDraft, getEntry, listDrafts, type Draft, type Entry, type PhotoTarget } from "../api";
import { PhotoGallery, usePhotos } from "../photos/PhotoGallery";
import { ConflictPanel } from "../editor/ConflictPanel";
import { CodeEditor } from "../editor/CodeEditor";
import { Markdown } from "../editor/Markdown";
import { addSession, attach, detach, getSession, ownEditor, type EditorSession, type Fields } from "../editor/session";
import { formatInstant, localDate } from "../lib/dates";
import { uuidv7 } from "../lib/ids";
import { Link, navigate, paths } from "../router";
import { Button, ConfirmDialog, Notice, PageTitle, TextField } from "../vault/ui";

/** /new: pick a draft id, then continue at its own address, so a reload finds the same draft. */
export function NewEntryPage() {
  useEffect(() => void navigate(paths.write(uuidv7(), null), { replace: true }), []);
  return null;
}

/** /entries/:id/edit: continue the unsaved draft of this entry if there is one, else start a new one. */
export function EditStartPage({ entryId }: { entryId: string }) {
  const [problem, setProblem] = useState<string | null>(null);
  useEffect(() => {
    let off = false;
    listDrafts()
      .then(({ drafts }) => {
        if (off) return;
        const existing = drafts.find((d) => d.entry_id === entryId);
        void navigate(paths.write(existing?.id ?? uuidv7(), entryId), { replace: true });
      })
      .catch((e) => !off && setProblem(e instanceof Error ? e.message : "Could not open the editor."));
    return () => {
      off = true;
    };
  }, [entryId]);
  return problem ? <p role="alert">{problem}</p> : <p role="status" className="text-sm">Opening the editor…</p>;
}

type Load =
  | { kind: "loading" }
  | { kind: "error"; message: string }
  | { kind: "missing" }
  | { kind: "offer"; draft: Draft; entry: Entry | null }
  | { kind: "ready"; session: EditorSession };

const fieldsOf = (e: Entry): Fields => ({ title: e.title, content: e.content, date: e.entry_date });

export function EditorPage({ draftId, entryId }: { draftId: string; entryId: string | null }) {
  const [load, setLoad] = useState<Load>({ kind: "loading" });
  const [attempt, setAttempt] = useState(0);

  // Only the draft id decides what is loaded: when saving a new entry the address
  // gains the entry id, and that must not reload the editor.
  useEffect(() => {
    let off = false;
    const existing = getSession(draftId);
    if (existing) {
      // Back from a lock or a lost connection: the text that was not saved is still here.
      setLoad({ kind: "ready", session: existing });
      return;
    }
    setLoad({ kind: "loading" });
    (async () => {
      // Ask the list first: a 404 for a draft that does not exist yet is normal, but the browser logs it as an error.
      const { drafts } = await listDrafts();
      const draft = drafts.some((d) => d.id === draftId)
        ? await getDraft(draftId).catch((e) => {
            if (e instanceof ApiError && e.status === 404) return null;
            throw e;
          })
        : null;
      const eid = draft?.entry_id ?? entryId;
      const entry = eid ? await getEntry(eid).catch((e) => (e instanceof ApiError && e.status === 404 ? "gone" : Promise.reject(e))) : null;
      if (off) return;
      if (entry === "gone") return setLoad({ kind: "missing" });
      if (draft && ownEditor(draft.id) === draft.editor_id) return setLoad({ kind: "ready", session: fromDraft(draft, entry, draft.editor_id) });
      if (draft) return setLoad({ kind: "offer", draft, entry });
      setLoad({ kind: "ready", session: fresh(draftId, entry) });
    })().catch((e) => !off && setLoad({ kind: "error", message: e instanceof Error ? e.message : "Could not open the editor." }));
    return () => {
      off = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [draftId, attempt]);

  switch (load.kind) {
    case "loading":
      return <p role="status" className="text-sm text-stone-600 dark:text-stone-400">Opening the editor…</p>;
    case "error":
      return (
        <div className="space-y-3">
          <p role="alert">{load.message}</p>
          <Button onClick={() => setAttempt((n) => n + 1)}>Try again</Button>
        </div>
      );
    case "missing":
      return (
        <div className="space-y-3">
          <PageTitle>This entry does not exist</PageTitle>
          <p className="text-sm">It may have been deleted, together with its unsaved text.</p>
          <Link to={paths.entries} className="underline">
            Back to entries
          </Link>
        </div>
      );
    case "offer":
      return <DraftOffer draft={load.draft} entry={load.entry} onChoose={(s) => setLoad({ kind: "ready", session: s })} />;
    case "ready":
      return <Editor key={load.session.draftId} session={load.session} />;
  }
}

function fresh(draftId: string, entry: Entry | null): EditorSession {
  const fields = entry ? fieldsOf(entry) : { title: "", content: "", date: localDate() };
  return addSession({ draftId, entryId: entry?.id ?? null, base: entry?.updated_at ?? null, fields, published: entry ? fields : null });
}

function fromDraft(draft: Draft, entry: Entry | null, resumeEditor?: string): EditorSession {
  return addSession({
    draftId: draft.id,
    entryId: draft.entry_id,
    base: draft.base_updated_at,
    fields: { title: draft.title, content: draft.content, date: draft.entry_date },
    published: entry ? fieldsOf(entry) : null,
    fromDraft: draft,
    resumeEditor,
  });
}

function DraftOffer({ draft, entry, onChoose }: { draft: Draft; entry: Entry | null; onChoose: (s: EditorSession) => void }) {
  const qc = useQueryClient();
  const [confirming, setConfirming] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);

  const carryOn = () => onChoose(fromDraft(draft, entry));

  async function discard() {
    try {
      await deleteDraft(draft.id, draft.photo_count > 0);
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 404)) {
        setProblem("Could not discard it. Nothing was changed.");
        setConfirming(false);
        return;
      }
    }
    void qc.invalidateQueries({ queryKey: ["drafts"] });
    onChoose(fresh(draft.id, entry));
  }

  const changed = entry && draft.base_updated_at && entry.updated_at !== draft.base_updated_at;
  return (
    <section aria-labelledby="offer-h" className="mx-auto max-w-xl space-y-4 rounded-lg border border-amber-300 bg-amber-50 p-6 text-amber-950 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-100">
      <PageTitle id="offer-h">You have unsaved text from {formatInstant(draft.updated_at)}</PageTitle>
      <p className="text-sm">
        {draft.entry_id ? "These are changes to an entry." : "This is a new entry that was never saved."} Continue where you stopped, or discard it.
      </p>
      {changed && <Notice tone="warn">The entry was changed after this text was started. When you save, you will be asked how to combine them.</Notice>}
      <p className="truncate rounded-md bg-white/70 p-2 text-sm text-stone-900 dark:bg-black/30 dark:text-stone-100">{draft.title || draft.content.slice(0, 160) || "Empty"}</p>
      {problem && <p role="alert" className="text-sm">{problem}</p>}
      <div className="flex gap-2">
        <Button onClick={carryOn}>Continue</Button>
        <Button variant="secondary" onClick={() => setConfirming(true)}>
          Discard
        </Button>
      </div>
      {confirming && (
        <ConfirmDialog title="Discard this unsaved text?" confirmLabel="Discard" onCancel={() => setConfirming(false)} onConfirm={() => void discard()}>
          The text from {formatInstant(draft.updated_at)} will be deleted
          {draft.photo_count > 0 && `, together with its ${draft.photo_count} ${draft.photo_count === 1 ? "photo" : "photos"}`}. This cannot be undone.
        </ConfirmDialog>
      )}
    </section>
  );
}

function statusText(session: EditorSession): { label: string; detail: string; tone: "ok" | "wait" | "bad" } {
  const s = session.saver.getState();
  if (s.phase === "blocked" || s.phase === "retrying") return { label: "Not saved", detail: s.reason ?? "", tone: "bad" };
  if (s.phase === "saving") return { label: "Saving…", detail: "", tone: "wait" };
  if (s.phase === "dirty") return { label: "Not saved yet", detail: "It is saved a moment after you stop typing.", tone: "wait" };
  if (session.unpublished) {
    return { label: "Saved", detail: "as a draft. Press Save to add it to your entries.", tone: "ok" };
  }
  return { label: "Saved", detail: "", tone: "ok" };
}

function Editor({ session }: { session: EditorSession }) {
  // Re-render on anything the session reports.
  useSyncExternalStore(session.subscribe, () => session.version);
  const [preview, setPreview] = useState(false);
  const [closing, setClosing] = useState(false);
  const f = session.fields;
  const state = session.saver.getState();

  useEffect(() => {
    attach(session);
    return () => detach(session);
  }, [session]);

  // A new entry that has just been saved lives at its own address from then on.
  useEffect(() => {
    if (session.entryId && !location.pathname.startsWith(`/entries/${session.entryId}/`)) {
      void navigate(paths.write(session.draftId, session.entryId), { replace: true });
    }
  });

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && !e.altKey && e.key.toLowerCase() === "s") {
        e.preventDefault();
        void session.save();
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [session]);

  const st = statusText(session);
  const target: PhotoTarget = session.entryId ? { entry_id: session.entryId } : { draft_id: session.draftId };
  const photoCount = usePhotos(target).data?.photos.length ?? 0;
  const empty = !session.entryId && f.title === "" && f.content === "" && photoCount === 0;

  async function done() {
    setClosing(true);
    const ok = await session.save();
    setClosing(false);
    if (ok && session.entryId) void navigate(paths.entry(session.entryId));
  }

  return (
    <div className="space-y-4">
      <PageTitle>{session.entryId && session.published ? "Edit entry" : "New entry"}</PageTitle>
      {state.phase === "blocked" && state.blockedCode && ["conflict", "draft_taken", "entry_gone"].includes(state.blockedCode) && (
        <ConflictPanel session={session} code={state.blockedCode} />
      )}
      <div className="grid gap-4 sm:grid-cols-[1fr_auto]">
        <TextField label="Title" value={f.title} maxLength={500} onChange={(e) => session.setFields({ title: e.target.value })} />
        <TextField label="Date" type="date" value={f.date} onChange={(e) => e.target.value && session.setFields({ date: e.target.value })} />
      </div>
      <div className="flex items-center justify-between gap-2">
        <span id="text-label" className="text-sm font-medium">
          Entry text <span className="font-normal text-stone-600 dark:text-stone-400">(Markdown; Tab moves on to the next control)</span>
        </span>
        <div role="group" aria-label="View" className="flex gap-1">
          <Button variant="secondary" aria-pressed={!preview} onClick={() => setPreview(false)}>
            Write
          </Button>
          <Button variant="secondary" aria-pressed={preview} onClick={() => setPreview(true)}>
            Preview
          </Button>
        </div>
      </div>
      <div hidden={preview}>
        <CodeEditor
          initial={f.content}
          label="Entry text"
          replaceToken={session.replaced}
          replaceWith={() => session.fields.content}
          onChange={(content) => session.setFields({ content })}
          onBlur={() => void session.saver.flush()}
          onSave={() => void session.save()}
        />
      </div>
      {preview && (
        <div aria-label="Preview" className="min-h-[22rem] rounded-md border border-stone-300 bg-white p-4 dark:border-stone-700 dark:bg-stone-900">
          {f.content ? <Markdown>{f.content}</Markdown> : <p className="text-stone-600 dark:text-stone-400">Nothing to preview yet.</p>}
        </div>
      )}
      <div className="flex flex-wrap items-center gap-3">
        <Button onClick={() => void session.save()} disabled={empty} aria-keyshortcuts="Control+S Meta+S">
          Save
        </Button>
        <Button variant="secondary" onClick={() => void done()} disabled={empty || closing}>
          Save and close
        </Button>
        <p role="status" aria-live="polite" className="text-sm text-stone-700 dark:text-stone-300">
          <span
            className={`font-semibold ${st.tone === "bad" ? "text-red-800 dark:text-red-300" : st.tone === "ok" ? "text-emerald-800 dark:text-emerald-300" : ""}`}
          >
            {st.label}
          </span>{" "}
          {st.detail}
        </p>
      </div>
      <PhotoGallery target={target} resolveTarget={() => session.photoTarget()} />
    </div>
  );
}
