import { describe, expect, it } from "vitest";
import { Autosaver, type Clock, type Outcome } from "./autosave";

/** A clock that only moves when the test says so. */
class FakeClock implements Clock {
  t = 0;
  private timers: { id: number; at: number; fn: () => void }[] = [];
  private next = 1;
  now() {
    return this.t;
  }
  setTimeout(fn: () => void, ms: number) {
    const id = this.next++;
    this.timers.push({ id, at: this.t + ms, fn });
    return id;
  }
  clearTimeout(h: unknown) {
    this.timers = this.timers.filter((x) => x.id !== h);
  }
  async advance(ms: number) {
    const end = this.t + ms;
    for (;;) {
      this.timers.sort((a, b) => a.at - b.at);
      const first = this.timers[0];
      if (!first || first.at > end) break;
      this.timers.shift();
      this.t = first.at;
      first.fn();
      await settle();
    }
    this.t = end;
    await settle();
  }
  get pending() {
    return this.timers.length;
  }
}

const settle = async () => {
  for (let i = 0; i < 20; i++) await Promise.resolve();
};

type Call = { value: string; seq: number; keepalive: boolean; kind: "draft" | "publish"; resolve: (o: Outcome) => void };

/** Saves that wait for the test to answer them. */
function harness(opts: ConstructorParameters<typeof Autosaver<string>>[2] = {}, initial = "") {
  const clock = new FakeClock();
  const calls: Call[] = [];
  const make = (kind: Call["kind"]) => (value: string, seq: number, keepalive = false) =>
    new Promise<Outcome>((resolve) => calls.push({ value, seq, keepalive, kind, resolve }));
  const a = new Autosaver<string>({ clock, saveDraft: make("draft"), publish: make("publish") }, initial, opts);
  const ok: Outcome = { kind: "saved" };
  return { clock, calls, a, ok };
}

describe("autosave timing", () => {
  it("saves about one second after typing stops", async () => {
    const { clock, calls, a } = harness();
    a.update("h");
    await clock.advance(600);
    a.update("hello");
    await clock.advance(999);
    expect(calls).toHaveLength(0);
    await clock.advance(1);
    expect(calls).toHaveLength(1);
    expect(calls[0]?.value).toBe("hello");
  });

  it("saves at least every two seconds during continuous typing", async () => {
    const { clock, calls, a, ok } = harness();
    let text = "";
    const savedAt: number[] = [];
    for (let i = 0; i < 40; i++) {
      text += "x";
      a.update(text);
      await clock.advance(300); // never pauses for a full second
      const c = calls.at(-1);
      if (c && !savedAt.includes(c.seq)) {
        savedAt.push(c.seq);
        c.resolve(ok);
        await settle();
      }
    }
    // 12 s of typing without a one-second pause: a save every ~2 s.
    expect(calls.length).toBeGreaterThanOrEqual(5);
    expect(clock.t).toBe(12000);
    // The first save came no later than 2 s after the first keystroke.
    expect(calls[0]?.value.length).toBeLessThanOrEqual(7);
  });

  it("never has two saves in flight and always ends with the newest text", async () => {
    const { clock, calls, a, ok } = harness();
    a.update("one");
    await clock.advance(1000);
    expect(calls).toHaveLength(1);
    a.update("one two");
    await clock.advance(1000);
    a.update("one two three");
    await clock.advance(5000);
    expect(calls).toHaveLength(1); // the first is still unanswered, however long it takes
    calls[0]?.resolve(ok);
    await settle();
    await clock.advance(1000);
    expect(calls).toHaveLength(2);
    expect(calls[1]?.value).toBe("one two three");
    expect(a.isUnsaved()).toBe(true);
    calls[1]?.resolve(ok);
    await settle();
    expect(a.isUnsaved()).toBe(false);
    expect(a.getState().phase).toBe("clean");
  });

  it("numbers saves upwards from the start seq", async () => {
    const { clock, calls, a, ok } = harness({ startSeq: 7 });
    for (const t of ["a", "ab", "abc"]) {
      a.update(t);
      await clock.advance(1000);
      calls.at(-1)?.resolve(ok);
      await settle();
    }
    expect(calls.map((c) => c.seq)).toEqual([7, 8, 9]);
  });
});

describe("failures", () => {
  it("keeps the text, retries with growing waits, and recovers by itself", async () => {
    const { clock, calls, a, ok } = harness();
    a.update("precious");
    await clock.advance(1000);
    calls[0]?.resolve({ kind: "retry", reason: "Cannot reach the server." });
    await settle();
    expect(a.getState()).toMatchObject({ phase: "retrying", unsaved: true, reason: "Cannot reach the server." });

    a.update("precious text, typed while the server is down");
    await clock.advance(999);
    expect(calls).toHaveLength(1);
    await clock.advance(1);
    expect(calls).toHaveLength(2); // after 1 s
    expect(calls[1]?.value).toBe("precious text, typed while the server is down");
    calls[1]?.resolve({ kind: "retry", reason: "x" });
    await settle();
    await clock.advance(1999);
    expect(calls).toHaveLength(2);
    await clock.advance(1);
    expect(calls).toHaveLength(3); // after 2 s more
    calls[2]?.resolve({ kind: "retry", reason: "x" });
    await settle();
    await clock.advance(4000);
    expect(calls).toHaveLength(4);
    expect(a.isUnsaved()).toBe(true);
    calls[3]?.resolve(ok);
    await settle();
    expect(a.getState()).toMatchObject({ phase: "clean", unsaved: false });
  });

  it("caps the wait between retries", async () => {
    const { clock, calls, a } = harness();
    a.update("x");
    await clock.advance(1000);
    for (let i = 0; i < 8; i++) {
      calls.at(-1)?.resolve({ kind: "retry", reason: "down" });
      await settle();
      await clock.advance(15000);
    }
    expect(calls.length).toBeGreaterThanOrEqual(8);
  });

  it("treats a rejected request like a failure", async () => {
    const clock = new FakeClock();
    let n = 0;
    const a = new Autosaver<string>(
      {
        clock,
        saveDraft: async () => {
          if (n++ === 0) throw new Error("boom");
          return { kind: "saved" };
        },
        publish: async () => ({ kind: "saved" }),
      },
      "",
    );
    a.update("x");
    await clock.advance(1000);
    expect(a.getState().phase).toBe("retrying");
    await clock.advance(1000);
    expect(a.getState().phase).toBe("clean");
  });

  it("resume() retries at once", async () => {
    const { clock, calls, a, ok } = harness();
    a.update("x");
    await clock.advance(1000);
    calls[0]?.resolve({ kind: "retry", reason: "locked" });
    await settle();
    a.resume(); // the journal was unlocked
    expect(calls).toHaveLength(2);
    calls[1]?.resolve(ok);
    await settle();
    expect(a.isUnsaved()).toBe(false);
  });

  it("stops when the owner must decide, and carries on after unblock()", async () => {
    const { clock, calls, a, ok } = harness();
    a.update("x");
    await clock.advance(1000);
    calls[0]?.resolve({ kind: "blocked", code: "draft_taken", reason: "Another tab has this draft." });
    await settle();
    expect(a.getState()).toMatchObject({ phase: "blocked", blockedCode: "draft_taken", unsaved: true });
    a.update("xy");
    await clock.advance(60000);
    expect(calls).toHaveLength(1);
    expect(await a.flush()).toBe(false);
    expect(clock.pending).toBe(0);
    a.unblock();
    expect(calls).toHaveLength(2);
    expect(calls[1]?.value).toBe("xy");
    calls[1]?.resolve(ok);
    await settle();
    expect(a.isUnsaved()).toBe(false);
  });
});

describe("refused text", () => {
  it("resumes by itself when the owner edits the text that was refused", async () => {
    const { clock, calls, a, ok } = harness();
    a.update("too long");
    await clock.advance(1000);
    calls[0]?.resolve({ kind: "blocked", code: "invalid", reason: "The entry is too long.", retryOnEdit: true });
    await settle();
    expect(a.getState()).toMatchObject({ phase: "blocked", unsaved: true });
    await clock.advance(30000);
    expect(calls).toHaveLength(1); // nothing is sent until the text changes
    a.update("short");
    await clock.advance(1000);
    expect(calls[1]?.value).toBe("short");
    calls[1]?.resolve(ok);
    await settle();
    expect(a.getState().phase).toBe("clean");
  });
});

describe("flush and closing", () => {
  it("flush saves now and resolves when the newest text is stored", async () => {
    const { calls, a, ok } = harness();
    a.update("abc");
    const done = a.flush();
    expect(calls).toHaveLength(1);
    calls[0]?.resolve(ok);
    expect(await done).toBe(true);
    expect(await a.flush()).toBe(true); // nothing left: no new request
    expect(calls).toHaveLength(1);
  });

  it("flush waits for the save in flight, then saves the newer text", async () => {
    const { calls, a, ok } = harness();
    a.update("one");
    const first = a.flush();
    a.update("one two");
    const second = a.flush();
    expect(calls).toHaveLength(1);
    calls[0]?.resolve(ok);
    expect(await first).toBe(true);
    expect(calls).toHaveLength(2);
    expect(calls[1]?.value).toBe("one two");
    calls[1]?.resolve(ok);
    expect(await second).toBe(true);
  });

  it("flush says false when saving fails", async () => {
    const { calls, a } = harness();
    a.update("abc");
    const done = a.flush();
    calls[0]?.resolve({ kind: "retry", reason: "down" });
    expect(await done).toBe(false);
    expect(a.isUnsaved()).toBe(true);
  });

  it("unloading() sends a keepalive save that may overtake the one in flight", async () => {
    const { clock, calls, a, ok } = harness();
    a.update("one");
    await clock.advance(1000);
    a.update("one two");
    a.unloading();
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({ value: "one two", keepalive: true });
    expect(calls[1]!.seq).toBeGreaterThan(calls[0]!.seq);
    // The newer one lands first; the older answer must not make the text look unsaved.
    calls[1]?.resolve(ok);
    await settle();
    expect(a.isUnsaved()).toBe(false);
    calls[0]?.resolve(ok);
    await settle();
    expect(a.isUnsaved()).toBe(false);
  });

  it("unloading() does nothing when everything is saved", async () => {
    const { calls, a } = harness();
    a.unloading();
    expect(calls).toHaveLength(0);
  });

  it("reset() takes a stored version as the clean text", async () => {
    const { clock, calls, a } = harness();
    a.update("mine");
    a.reset("theirs");
    expect(a.getValue()).toBe("theirs");
    expect(a.isUnsaved()).toBe(false);
    await clock.advance(10000);
    expect(calls).toHaveLength(0);
  });
});

describe("publishing", () => {
  it("retries with the same text, then saves what was typed meanwhile as a draft", async () => {
    const { clock, calls, a, ok } = harness();
    a.update("final");
    const first = a.publish();
    expect(calls[0]).toMatchObject({ kind: "publish", value: "final" });
    calls[0]?.resolve({ kind: "retry", reason: "lost the response" });
    expect(await first).toBe(false);

    a.update("final, and more");
    await clock.advance(1000);
    expect(calls[1]).toMatchObject({ kind: "publish", value: "final" }); // same payload as before
    calls[1]?.resolve(ok);
    await settle();
    expect(a.isUnsaved()).toBe(true);
    await clock.advance(1000);
    expect(calls[2]).toMatchObject({ kind: "draft", value: "final, and more" });
    calls[2]?.resolve(ok);
    await settle();
    expect(a.isUnsaved()).toBe(false);
  });

  it("waits for a draft save in flight, then publishes the newest text", async () => {
    const { clock, calls, a, ok } = harness();
    a.update("a");
    await clock.advance(1000);
    a.update("ab");
    const done = a.publish();
    expect(calls).toHaveLength(1);
    calls[0]?.resolve(ok);
    await settle();
    expect(calls[1]).toMatchObject({ kind: "publish", value: "ab" });
    calls[1]?.resolve(ok);
    expect(await done).toBe(true);
    expect(a.isUnsaved()).toBe(false);
  });

  it("a conflict blocks it and keeps the text", async () => {
    const { calls, a } = harness();
    a.update("mine");
    const done = a.publish();
    calls[0]?.resolve({ kind: "blocked", code: "conflict", reason: "changed elsewhere" });
    expect(await done).toBe(false);
    expect(a.getState()).toMatchObject({ phase: "blocked", blockedCode: "conflict", unsaved: true });
    expect(a.getValue()).toBe("mine");
  });
});

describe("touch (an empty draft that a photo needs)", () => {
  it("stores the unchanged text, and flush then resolves true", async () => {
    const { clock, calls, a, ok } = harness({}, "");
    const done = a.flush();
    await settle();
    expect(calls).toHaveLength(0); // nothing changed: flush alone sends nothing
    await done;
    a.touch();
    const flushed = a.flush();
    await settle();
    expect(calls).toHaveLength(1);
    expect(calls[0]?.value).toBe("");
    calls[0]?.resolve(ok);
    expect(await flushed).toBe(true);
    expect(a.isUnsaved()).toBe(false);
    expect(clock.pending).toBe(0);
  });

  it("reports failure when the save cannot be stored", async () => {
    const { calls, a } = harness();
    a.touch();
    const flushed = a.flush();
    await settle();
    calls[0]?.resolve({ kind: "blocked", code: "refused", reason: "no" });
    expect(await flushed).toBe(false);
  });
});
