import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cachedPhotoCount, forgetPhoto, photoUrl, revokeAllPhotos } from "./blobs";
import { ALLOWED, refusal, sniff } from "./formats";

const bytes = (...b: number[]) => Uint8Array.from([...b, ...new Array(16).fill(0)]);
const ascii = (s: string) => [...s].map((c) => c.charCodeAt(0));

describe("what the page accepts", () => {
  it("knows JPEG, PNG and WebP by their first bytes", () => {
    expect(sniff(bytes(0xff, 0xd8, 0xff, 0xe0))).toBe("jpeg");
    expect(sniff(bytes(0x89, ...ascii("PNG\r\n"), 0x1a, 0x0a))).toBe("png");
    expect(sniff(bytes(...ascii("RIFF"), 1, 2, 3, 4, ...ascii("WEBP")))).toBe("webp");
  });

  it("recognises HEIC so it can say so, and everything else as other", () => {
    expect(sniff(bytes(0, 0, 0, 24, ...ascii("ftypheic")))).toBe("heic");
    expect(sniff(bytes(0, 0, 0, 24, ...ascii("ftypmif1")))).toBe("heic");
    for (const brand of ["avif", "mp42", "isom"]) expect(sniff(bytes(0, 0, 0, 24, ...ascii("ftyp" + brand)))).toBe("other");
    expect(sniff(bytes(...ascii("GIF89a")))).toBe("other");
    expect(sniff(bytes(...ascii("<svg ")))).toBe("other");
    expect(sniff(bytes(...ascii("RIFF"), 1, 2, 3, 4, ...ascii("WAVE")))).toBe("other");
    expect(sniff(new Uint8Array(0))).toBe("other");
  });

  it("judges by content, not by name", async () => {
    const jpeg = new File([bytes(0xff, 0xd8, 0xff, 0xe0)], "scan.txt");
    expect(await refusal(jpeg)).toBeNull();
    const heic = new File([bytes(0, 0, 0, 24, ...ascii("ftypheic"))], "IMG_1.jpg", { type: "image/jpeg" });
    const msg = await refusal(heic);
    expect(msg).toContain('"IMG_1.jpg"');
    expect(msg).toContain("HEIC");
    expect(msg).toContain(ALLOWED);
  });

  it("names the file and the allowed formats for anything else", async () => {
    for (const [name, content] of [["clip.mp4", bytes(0, 0, 0, 24, ...ascii("ftypmp42"))], ["a.gif", bytes(...ascii("GIF89a"))], ["x.svg", bytes(...ascii("<svg"))]] as const) {
      const msg = await refusal(new File([content], name));
      expect(msg, name).toContain(`"${name}"`);
      expect(msg, name).toContain("JPEG, PNG or WebP");
    }
    expect(await refusal(new File([], "empty.jpg"))).toContain("empty");
  });
});

describe("picture URLs", () => {
  let n = 0;
  const made = new Set<string>();
  const revoked = new Set<string>();
  beforeEach(() => {
    n = 0;
    made.clear();
    revoked.clear();
    vi.stubGlobal("URL", { createObjectURL: () => (made.add(`blob:${++n}`), `blob:${n}`), revokeObjectURL: (u: string) => revoked.add(u) });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(new Blob(["x"]), { status: 200 })));
  });
  afterEach(() => {
    revokeAllPhotos();
    vi.unstubAllGlobals();
  });

  it("caches, and revokes every URL when the journal locks", async () => {
    const a = await photoUrl("p1", "thumb");
    expect(await photoUrl("p1", "thumb")).toBe(a);
    await photoUrl("p2", "thumb");
    expect(made.size).toBe(2);
    revokeAllPhotos();
    await Promise.resolve();
    expect([...revoked].sort()).toEqual([...made].sort());
    expect(cachedPhotoCount()).toBe(0);
  });

  it("does not keep a picture whose bytes arrive after the lock", async () => {
    let finish!: () => void;
    vi.stubGlobal("fetch", vi.fn(() => new Promise<Response>((r) => (finish = () => r(new Response(new Blob(["x"])))))));
    const p = photoUrl("late", "screen");
    await Promise.resolve();
    revokeAllPhotos(); // locked while the request is out
    finish();
    await expect(p).rejects.toThrow();
    expect(made.size).toBe(0);
  });

  it("does not cache a failure, so a retry asks again", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ error: { code: "photo_file_damaged", message: "damaged" } }), { status: 500 })));
    await expect(photoUrl("bad", "thumb")).rejects.toThrow("damaged");
    await Promise.resolve();
    expect(cachedPhotoCount()).toBe(0);
  });

  it("forgets one photo's pictures", async () => {
    await photoUrl("gone", "thumb");
    await photoUrl("gone", "screen");
    await photoUrl("kept", "thumb");
    forgetPhoto("gone");
    await Promise.resolve();
    expect(revoked.size).toBe(2);
    expect(cachedPhotoCount()).toBe(1);
  });

  it("keeps only a few full-size pictures", async () => {
    for (let i = 0; i < 10; i++) await photoUrl(`s${i}`, "screen");
    expect(cachedPhotoCount()).toBeLessThanOrEqual(6);
    expect(revoked.size).toBeGreaterThanOrEqual(4);
  });
});
