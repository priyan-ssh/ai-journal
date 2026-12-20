// One open editor: the text, the autosaver, and what the server knows.
//
// Sessions live in module memory, not in React and never in browser storage.
// That is what lets the text survive the journal locking: the page unmounts the
// editor (so no journal text stays in the DOM), the session keeps only what the
// server does not have yet, keeps trying to save it, and hands it back when
// the editor returns after unlocking. A session that is saved and not shown is
// dropped at once.
import { ApiError, deleteDraft, publishDraft, putDraft, type Draft, type DraftBody, type PhotoTarget } from "../api";
import { uuidv7 } from "../lib/ids";
import { tzOffsetMin } from "../lib/dates";
import { beforeNavigate } from "../router";
import { queryClient } from "../queryClient";
import { onBeforeLock, vaultKey } from "../vault/session";
import { Autosaver, type Clock, type Outcome } from "./autosave";

export type Fields = { title: string; content: string; date: string };

export const sameFields = (a: Fields, b: Fields) => a.title === b.title && a.content === b.content && a.date === b.date;

const realClock: Clock = {
  now: () => Date.now(),
  setTimeout: (fn, ms) => setTimeout(fn, ms),
  clearTimeout: (h) => clearTimeout(h as ReturnType<typeof setTimeout>),
};

// Browsers refuse a keepalive request with a body over 64 KiB.
const KEEPALIVE_LIMIT = 60_000;

export type SessionInit = {
  draftId: string;
  entryId: string | null;
  /** updated_at of the entry the text started from. */
  base: string | null;
  fields: Fields;
  /** What is stored as the entry now; null for an entry that does not exist yet. */
  published: Fields | null;
  /** The text came from a stored draft, so the server already has it. */
  fromDraft?: Draft;
  /** This page was already the draft's editor (it is back after a lock): no takeover is needed. */
  resumeEditor?: string;
};

export class EditorSession {
  readonly draftId: string;
  readonly editorId: string;
  entryId: string | null;
  base: string | null;
  newEntryId = uuidv7();
  readonly tz = tzOffsetMin();
  readonly saver: Autosaver<Fields>;
  published: Fields | null;
  /** Bumped when the text is replaced from outside the editor box. */
  replaced = 0;
  attached = 0;
  /** Changes whenever anything shown by the page changes; for useSyncExternalStore. */
  version = 0;
  private takeover: boolean;
  /** The server holds a draft of this editor, so photos can be attached to it. */
  private draftStored: boolean;
  private listeners = new Set<() => void>();

  constructor(init: SessionInit) {
    this.draftId = init.draftId;
    this.editorId = init.resumeEditor ?? uuidv7();
    this.entryId = init.entryId;
    this.base = init.base;
    this.published = init.published;
    this.takeover = !!init.fromDraft && !init.resumeEditor;
    this.draftStored = !!init.fromDraft;
    this.saver = new Autosaver<Fields>(
      {
        clock: realClock,
        saveDraft: (v, seq, keepalive) => this.saveDraft(v, seq, keepalive),
        publish: (v, seq) => this.publish(v, seq),
      },
      init.fields,
      { startSeq: (init.fromDraft?.seq ?? 0) + 1, same: sameFields },
    );
    this.saver.subscribe(() => {
      this.notify();
      maybeDrop(this);
    });
  }

  get fields(): Fields {
    return this.saver.getValue();
  }

  /** Text that is not part of the entry as saved. */
  get unpublished(): boolean {
    const f = this.fields;
    if (this.published) return !sameFields(f, this.published);
    return f.title !== "" || f.content !== "";
  }

  setFields(patch: Partial<Fields>) {
    this.saver.update({ ...this.fields, ...patch });
  }

  save(): Promise<boolean> {
    return this.saver.publish();
  }

  /**
   * Where a new photo goes: the entry, or for a new entry the draft, which
   * must exist on the server first (even with no text yet). null if it could not be stored.
   */
  async photoTarget(): Promise<PhotoTarget | null> {
    if (!this.entryId && !this.draftStored) {
      this.saver.touch();
      if (!(await this.saver.flush())) return null;
    }
    return this.entryId ? { entry_id: this.entryId } : { draft_id: this.draftId };
  }

  subscribe = (fn: () => void): (() => void) => {
    this.listeners.add(fn);
    return () => void this.listeners.delete(fn);
  };

  private notify() {
    this.version++;
    for (const l of [...this.listeners]) l();
  }

  private body(v: Fields, seq: number): DraftBody {
    return {
      ...(this.entryId ? { entry_id: this.entryId, base_updated_at: this.base ?? undefined } : {}),
      title: v.title,
      content: v.content,
      entry_date: v.date,
      tz_offset_min: this.tz,
      editor_id: this.editorId,
      seq,
      ...(this.takeover ? { takeover: true } : {}),
    };
  }

  private async saveDraft(v: Fields, seq: number, keepalive: boolean): Promise<Outcome> {
    const body = this.body(v, seq);
    const small = new Blob([JSON.stringify(body)]).size <= KEEPALIVE_LIMIT;
    try {
      await putDraft(this.draftId, body, keepalive && small);
      this.takeover = false;
      this.draftStored = true;
      return { kind: "saved" };
    } catch (e) {
      return classify(e);
    }
  }

  private async publish(v: Fields, seq: number): Promise<Outcome> {
    const body = { ...this.body(v, seq), ...(this.entryId ? {} : { new_entry_id: this.newEntryId }) };
    try {
      const e = await publishDraft(this.draftId, body);
      this.takeover = false;
      this.entryId = e.id;
      this.base = e.updated_at;
      this.published = { title: e.title, content: e.content, date: e.entry_date };
      void queryClient.invalidateQueries({ queryKey: ["entries"] });
      void queryClient.invalidateQueries({ queryKey: ["drafts"] });
      this.notify();
      return { kind: "saved" };
    } catch (e) {
      return classify(e);
    }
  }

  // --- ways out of a refused save; each is the owner's choice ---

  /**
   * Keep my text. Over a changed entry it is saved as the entry; over another
   * tab's draft it only takes the draft back, and saving to entries stays a
   * separate press of Save.
   */
  keepMine(stored: { entryUpdatedAt?: string; draftSeq?: number }) {
    if (stored.entryUpdatedAt) this.base = stored.entryUpdatedAt;
    if (stored.draftSeq) {
      this.saver.raiseSeq(stored.draftSeq);
      this.takeover = true;
    }
    this.saver.unblock();
    if (stored.entryUpdatedAt) void this.saver.publish();
  }

  /** Use the version saved as the entry; my text is dropped, and the draft holding it goes too. */
  useEntry(f: Fields, updatedAt: string) {
    this.base = updatedAt;
    this.published = f;
    this.replaced++;
    this.saver.reset(f);
    void deleteDraft(this.draftId).catch(() => {}); // or it would be offered again
  }

  /**
   * Use the other tab's draft; my text is dropped. The stored draft is the only
   * copy of the text just chosen, so it must stay, and it is still a draft: the
   * entry, if there is one, has not changed.
   */
  useDraft(f: Fields, base: string | null, entryId: string | null, seq: number) {
    this.entryId = entryId;
    this.base = base;
    this.saver.raiseSeq(seq);
    this.takeover = true;
    this.replaced++;
    this.saver.reset(f);
  }

  /** Save my text as a new entry and leave the other one alone. */
  saveAsNew(storedDraftSeq?: number): Promise<boolean> {
    this.entryId = null;
    this.base = null;
    this.newEntryId = uuidv7();
    this.published = null;
    this.draftStored = false; // the stored one belongs to the old entry
    this.takeover = true;
    if (storedDraftSeq) this.saver.raiseSeq(storedDraftSeq);
    this.saver.unblock();
    return this.saver.publish();
  }
}

/** The server's own words, as a sentence. They never contain the text itself. */
function refusal(e: ApiError): string {
  if (/too long|too large/.test(e.message)) return "The entry is too long. The limit is 1 MiB; shorten it and saving resumes.";
  return e.message.charAt(0).toUpperCase() + e.message.slice(1).replace(/\.?$/, ".");
}

function classify(e: unknown): Outcome {
  if (!(e instanceof ApiError)) return { kind: "retry", reason: "Could not save." };
  if (e.status === 0) return { kind: "retry", reason: "Cannot reach the server. Your text is kept and saving will resume." };
  if (e.status === 423) {
    // The journal locked behind the page's back: let the page see it.
    void queryClient.invalidateQueries({ queryKey: vaultKey });
    return { kind: "retry", reason: "The journal is locked. Unlock it and saving will resume." };
  }
  switch (e.code) {
    case "conflict":
      return { kind: "blocked", code: "conflict", reason: "This entry was changed somewhere else." };
    case "draft_taken":
      return { kind: "blocked", code: "draft_taken", reason: "This draft is being edited in another tab." };
    case "entry_gone":
      return { kind: "blocked", code: "entry_gone", reason: "This entry was deleted somewhere else." };
    case "stale_draft":
      return { kind: "retry", reason: "A newer save was already stored." };
    case "invalid_request":
    case "payload_too_large":
      return { kind: "blocked", code: "invalid", reason: refusal(e), retryOnEdit: true };
  }
  if (e.status >= 400 && e.status < 500) return { kind: "blocked", code: "refused", reason: refusal(e), retryOnEdit: true };
  return { kind: "retry", reason: "The server had a problem. Saving will be tried again." };
}

// --- the registry ---

const sessions = new Map<string, EditorSession>();

// Which editor this page used for a draft that is saved and no longer shown. Only
// two ids, no text. It lets the page carry on with its own stored draft after a
// lock or a visit elsewhere, without offering it back as if it came from a crash.
// A reload forgets it, and then the draft is offered, as it should be.
const owned = new Map<string, string>();
export const ownEditor = (draftId: string) => owned.get(draftId);

export const getSession = (draftId: string) => sessions.get(draftId);

export function addSession(init: SessionInit): EditorSession {
  const existing = sessions.get(init.draftId);
  if (existing) return existing;
  const s = new EditorSession(init);
  sessions.set(init.draftId, s);
  return s;
}

/** The editor shows this session. */
export function attach(s: EditorSession) {
  s.attached++;
}

/** The editor went away (navigation, lock, server trouble). Save what is left. */
export function detach(s: EditorSession) {
  s.attached--;
  if (s.attached === 0) void s.saver.flush().finally(() => maybeDrop(s));
}

/** Forget a session that has nothing the server lacks and that nobody is looking at. */
function maybeDrop(s: EditorSession) {
  if (s.attached > 0 || s.saver.isUnsaved() || s.saver.isBusy() || s.saver.getState().phase === "blocked") return;
  s.saver.dispose();
  if (sessions.get(s.draftId) === s) sessions.delete(s.draftId);
  owned.set(s.draftId, s.editorId);
}

export function dropSession(s: EditorSession) {
  s.saver.dispose();
  sessions.delete(s.draftId);
}

export const anyUnsaved = () => [...sessions.values()].some((s) => s.saver.isUnsaved());

const flushAll = () => Promise.all([...sessions.values()].map((s) => s.saver.flush()));
const resumeAll = () => sessions.forEach((s) => s.saver.resume());

export { resumeAll };

if (typeof window !== "undefined") {
  onBeforeLock(flushAll);
  beforeNavigate(flushAll);
  // Closing the tab with text that is not stored: ask first. Only then.
  window.addEventListener("beforeunload", (e) => {
    if (anyUnsaved()) {
      e.preventDefault();
      e.returnValue = "";
    }
  });
  const leaving = () => sessions.forEach((s) => s.saver.unloading());
  window.addEventListener("pagehide", leaving);
  document.addEventListener("visibilitychange", () => {
    if (document.visibilityState === "hidden") leaving();
    else resumeAll();
  });
  window.addEventListener("online", resumeAll);
  window.addEventListener("focus", resumeAll);
}
