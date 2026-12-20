// The autosave state machine. No React, no fetch, no real clock: everything
// outside comes in through Deps, so tests can drive it with a fake clock and
// saves that fail.
//
// Rules it keeps:
//  - at most one save in flight (the one exception is the keepalive save when
//    the page is being closed, which the server orders by seq);
//  - typing is saved ~1 s after it stops, and at the latest 2 s after the first
//    unsaved change, however long the typing goes on;
//  - a failed save is retried by itself, with growing waits, and the text is
//    kept until a save succeeds;
//  - the last save always carries the newest text.

export type Outcome =
  | { kind: "saved" }
  | { kind: "retry"; reason: string } // not saved, but trying again may work
  // Needs a decision from the owner. With retryOnEdit, changing the text is the
  // decision (the text was refused for being invalid, and the owner fixes it).
  | { kind: "blocked"; code: string; reason: string; retryOnEdit?: boolean };

export type Clock = {
  now(): number;
  setTimeout(fn: () => void, ms: number): unknown;
  clearTimeout(handle: unknown): void;
};

export type Deps<T> = {
  clock: Clock;
  /** Store the text as the draft. seq always grows; keepalive is for a closing page. */
  saveDraft(value: T, seq: number, keepalive: boolean): Promise<Outcome>;
  /** Turn the text into an entry (and remove the draft). */
  publish(value: T, seq: number): Promise<Outcome>;
};

export type Options<T> = {
  /** The first seq to use; a takeover starts above the stored one. */
  startSeq?: number;
  debounceMs?: number;
  maxWaitMs?: number;
  retryMs?: number[];
  same?: (a: T, b: T) => boolean;
};

export type Phase = "clean" | "dirty" | "saving" | "retrying" | "blocked";

export type State = {
  phase: Phase;
  /** There is text the server does not have (as a draft). */
  unsaved: boolean;
  /** Why the last save failed or is blocked. */
  reason?: string;
  blockedCode?: string;
  lastSavedAt?: number;
};

export class Autosaver<T> {
  private value: T;
  private version = 0; // counts changes
  private savedVersion = 0; // newest change the server has
  private seq: number;
  private inflight = false;
  private retrying = false;
  private failures = 0;
  private reason: string | undefined;
  private blocked: { code: string; reason: string; retryOnEdit?: boolean } | undefined;
  private lastSavedAt: number | undefined;
  private firstDirtyAt: number | undefined;
  private lastChangeAt = 0;
  private timer: unknown;
  private waiters: { target: number; resolve: (ok: boolean) => void }[] = [];
  private publishWanted = false;
  private publishSnap: { value: T; version: number } | undefined;
  private publishWaiters: ((ok: boolean) => void)[] = [];
  private listeners = new Set<() => void>();
  private disposed = false;
  private readonly debounceMs: number;
  private readonly maxWaitMs: number;
  private readonly retryMs: number[];
  private readonly same: (a: T, b: T) => boolean;

  constructor(
    private readonly deps: Deps<T>,
    initial: T,
    opts: Options<T> = {},
  ) {
    this.value = initial;
    this.seq = (opts.startSeq ?? 1) - 1;
    this.debounceMs = opts.debounceMs ?? 1000;
    this.maxWaitMs = opts.maxWaitMs ?? 2000;
    this.retryMs = opts.retryMs ?? [1000, 2000, 4000, 8000, 15000];
    this.same = opts.same ?? ((a, b) => a === b);
  }

  getValue(): T {
    return this.value;
  }

  isUnsaved(): boolean {
    return this.version > this.savedVersion;
  }

  isBusy(): boolean {
    return this.inflight || this.publishWanted;
  }

  getState(): State {
    let phase: Phase = "clean";
    if (this.blocked) phase = "blocked";
    else if (this.inflight) phase = "saving";
    else if (this.retrying) phase = "retrying";
    else if (this.isUnsaved() || this.publishWanted) phase = "dirty";
    return {
      phase,
      unsaved: this.isUnsaved(),
      reason: this.blocked?.reason ?? this.reason,
      blockedCode: this.blocked?.code,
      lastSavedAt: this.lastSavedAt,
    };
  }

  subscribe(fn: () => void): () => void {
    this.listeners.add(fn);
    return () => void this.listeners.delete(fn);
  }

  /** The text changed. */
  update(next: T): void {
    if (this.disposed || this.same(next, this.value)) return;
    this.value = next;
    this.version++;
    this.lastChangeAt = this.deps.clock.now();
    this.firstDirtyAt ??= this.lastChangeAt;
    if (this.blocked?.retryOnEdit) {
      this.blocked = undefined;
      this.failures = 0;
    }
    this.notify();
    // While a save is in flight, or waiting to be retried, that already decides
    // what happens next; typing must not start more requests.
    if (!this.blocked && !this.inflight && !this.retrying) this.schedule();
  }

  /** Count the text as changed though it is not, so that the next save stores it: an empty draft that a photo needs. */
  touch(): void {
    if (this.disposed) return;
    this.version++;
    this.lastChangeAt = this.deps.clock.now();
    this.firstDirtyAt ??= this.lastChangeAt;
    this.notify();
    if (!this.blocked && !this.inflight && !this.retrying) this.schedule();
  }

  /** Save the newest text now. Resolves true once the server has it, false if it could not. */
  flush(): Promise<boolean> {
    if (this.blocked) return Promise.resolve(false);
    if (!this.isUnsaved() && !this.inflight) return Promise.resolve(true);
    return new Promise((resolve) => {
      this.waiters.push({ target: this.version, resolve });
      if (!this.inflight) this.pump();
    });
  }

  /** Save the newest text as an entry. Resolves true when that worked. */
  publish(): Promise<boolean> {
    if (this.blocked) return Promise.resolve(false);
    this.publishWanted = true;
    this.notify();
    return new Promise((resolve) => {
      this.publishWaiters.push(resolve);
      if (!this.inflight) this.pump();
    });
  }

  /**
   * The page is going away: send what is unsaved with a keepalive request and
   * do not wait. It may overtake the save in flight; the server keeps the
   * higher seq, so the older text cannot win.
   */
  unloading(): void {
    if (this.blocked || !this.isUnsaved() || this.publishWanted) return;
    const v = this.version;
    void this.deps
      .saveDraft(this.value, ++this.seq, true)
      .then((o) => {
        if (o.kind === "saved") this.markSaved(v);
      })
      .catch(() => {});
  }

  /** Try again now: the network is back, the journal was unlocked. */
  resume(): void {
    if (this.blocked || this.inflight || this.disposed) return;
    if (this.retrying || this.isUnsaved() || this.publishWanted) this.pump();
  }

  /** The owner decided what to do about a blocked save. */
  unblock(): void {
    if (!this.blocked) return;
    this.blocked = undefined;
    this.failures = 0;
    this.retrying = false;
    this.notify();
    if (this.isUnsaved()) this.pump();
  }

  /** Make sure the next seq is above one the server already holds (taking a draft over). */
  raiseSeq(stored: number): void {
    this.seq = Math.max(this.seq, stored);
  }

  /** Replace the text with a version that is already stored. */
  reset(value: T): void {
    this.cancelTimer();
    this.value = value;
    this.version++;
    this.savedVersion = this.version;
    this.firstDirtyAt = undefined;
    this.blocked = undefined;
    this.retrying = false;
    this.failures = 0;
    this.reason = undefined;
    this.publishWanted = false;
    this.publishSnap = undefined;
    this.settle(false, true);
    this.notify();
  }

  dispose(): void {
    this.disposed = true;
    this.cancelTimer();
    this.listeners.clear();
  }

  // --- internals ---

  private notify() {
    for (const l of [...this.listeners]) l();
  }

  private cancelTimer() {
    if (this.timer !== undefined) this.deps.clock.clearTimeout(this.timer);
    this.timer = undefined;
  }

  private schedule() {
    this.cancelTimer();
    const now = this.deps.clock.now();
    const due = Math.min(this.lastChangeAt + this.debounceMs, (this.firstDirtyAt ?? now) + this.maxWaitMs);
    this.timer = this.deps.clock.setTimeout(() => {
      this.timer = undefined;
      this.pump();
    }, Math.max(0, due - now));
    this.notify();
  }

  /** Start a save if one is due and none is running. */
  private pump() {
    this.cancelTimer();
    if (this.inflight || this.blocked || this.disposed) return;
    if (!this.isUnsaved() && !this.publishWanted) return;
    this.inflight = true;
    this.retrying = false;
    this.firstDirtyAt = undefined;
    const seq = ++this.seq;
    let run: Promise<Outcome>;
    let sent: number;
    try {
      if (this.publishWanted) {
        // After a failure of unknown outcome, ask again with the same text, so
        // that "already done" can be recognised. Newer typing follows as a draft.
        this.publishSnap ??= { value: this.value, version: this.version };
        sent = this.publishSnap.version;
        run = this.deps.publish(this.publishSnap.value, seq);
      } else {
        sent = this.version;
        run = this.deps.saveDraft(this.value, seq, false);
      }
    } catch (e) {
      run = Promise.reject(e);
      sent = this.savedVersion;
    }
    const wasPublish = this.publishWanted;
    this.notify();
    void run
      .catch((): Outcome => ({ kind: "retry", reason: "Could not save." }))
      .then((o) => this.finish(o, sent, wasPublish));
  }

  private markSaved(version: number) {
    this.savedVersion = Math.max(this.savedVersion, version);
    this.lastSavedAt = this.deps.clock.now();
  }

  private finish(o: Outcome, sent: number, wasPublish: boolean) {
    this.inflight = false;
    if (this.disposed) return;
    if (o.kind === "saved") {
      this.markSaved(sent);
      this.failures = 0;
      this.retrying = false;
      this.reason = undefined;
      if (wasPublish) {
        this.publishWanted = false;
        this.publishSnap = undefined;
        this.settlePublish(true);
      }
      this.settle(true);
      if (this.isUnsaved() || this.publishWanted) {
        // Typing during the save, or a publish asked for during it.
        if (this.waiters.length > 0 || this.publishWanted) this.pump();
        else this.schedule();
      }
    } else if (o.kind === "retry") {
      this.failures++;
      this.retrying = true;
      this.reason = o.reason;
      this.settle(false);
      this.settlePublish(false);
      const wait = this.retryMs[Math.min(this.failures - 1, this.retryMs.length - 1)] ?? 15000;
      this.cancelTimer();
      this.timer = this.deps.clock.setTimeout(() => {
        this.timer = undefined;
        this.pump();
      }, wait);
    } else {
      this.blocked = { code: o.code, reason: o.reason, retryOnEdit: o.retryOnEdit };
      this.publishWanted = false;
      this.publishSnap = undefined;
      this.cancelTimer();
      this.settle(false, true);
    }
    this.notify();
  }

  /** Resolve flush() callers whose text is saved (ok), or all of them (failure). */
  private settle(ok: boolean, all = false) {
    const keep: typeof this.waiters = [];
    for (const w of this.waiters) {
      if (all || !ok) w.resolve(false);
      else if (w.target <= this.savedVersion) w.resolve(true);
      else keep.push(w);
    }
    this.waiters = keep;
    if (all) this.settlePublish(false);
  }

  private settlePublish(ok: boolean) {
    const list = this.publishWaiters;
    this.publishWaiters = [];
    for (const r of list) r(ok);
  }
}
