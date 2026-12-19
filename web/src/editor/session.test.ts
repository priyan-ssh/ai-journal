import { beforeEach, expect, test, vi } from "vitest";
import * as api from "../api";
import { attach, EditorSession, type Fields } from "./session";

vi.mock("../api", async (original) => ({
  ...(await original<typeof api>()),
  putDraft: vi.fn(async () => ({})),
  deleteDraft: vi.fn(async () => undefined),
}));

const draftId = "01930000-0000-7000-8000-00000000000d";
const entryId = "01930000-0000-7000-8000-00000000000e";
const text = (content: string): Fields => ({ title: "", content, date: "2026-12-20" });
const entryText = text("the entry");

function open() {
  const s = new EditorSession({ draftId, entryId, base: "2026-12-20T08:00:00.000Z", fields: entryText, published: entryText });
  attach(s); // a session nobody looks at drops itself once saved
  return s;
}

beforeEach(() => vi.clearAllMocks());

test("choosing the other tab's draft keeps the stored draft, which is its only copy", async () => {
  const s = open();
  s.setFields({ content: "mine" });
  s.useDraft(text("theirs"), "2026-12-20T08:00:00.000Z", entryId, 41);

  expect(s.fields.content).toBe("theirs");
  expect(api.deleteDraft).not.toHaveBeenCalled();
  expect(s.unpublished).toBe(true); // it is a draft, not the saved entry

  // Going on typing replaces the other tab's draft, on purpose and with a newer number.
  s.setFields({ content: "theirs, and more" });
  expect(await s.saver.flush()).toBe(true);
  const [id, body] = vi.mocked(api.putDraft).mock.calls[0]!;
  expect(id).toBe(draftId);
  expect(body).toMatchObject({ content: "theirs, and more", takeover: true, seq: 42 });
});

test("choosing the saved entry removes the draft that held my text", () => {
  const s = open();
  s.setFields({ content: "mine" });
  s.useEntry(text("changed entry"), "2026-12-20T09:00:00.000Z");

  expect(s.fields.content).toBe("changed entry");
  expect(api.deleteDraft).toHaveBeenCalledWith(draftId);
  expect(s.unpublished).toBe(false);
  expect(s.saver.isUnsaved()).toBe(false);
});
