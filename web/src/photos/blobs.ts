// Photos are shown from blob: URLs made from fetched bytes, so the server's
// strict policy and its custom request header stay as they are. Every URL made
// here can be revoked, and is when the journal locks.
import { fetchPhoto, type PhotoKind } from "../api";

const MAX_SCREEN = 6; // full-size pictures are kept for a few, thumbnails for all
const PARALLEL = 4;

let generation = 0;
const urls = new Map<string, Promise<string>>();
const waiting: (() => void)[] = [];
let running = 0;

const slot = () =>
  new Promise<void>((resolve) => {
    const go = () => {
      running++;
      resolve();
    };
    if (running < PARALLEL) go();
    else waiting.push(go);
  });

function done() {
  running--;
  waiting.shift()?.();
}

const revoke = (p: Promise<string>) => void p.then((u) => URL.revokeObjectURL(u), () => {});

/** A blob URL for one picture; the same one while it is cached. */
export function photoUrl(id: string, kind: PhotoKind): Promise<string> {
  const key = `${id}/${kind}`;
  const hit = urls.get(key);
  if (hit) {
    urls.delete(key); // re-insert: most recent last
    urls.set(key, hit);
    return hit;
  }
  const gen = generation;
  const p = (async () => {
    await slot();
    try {
      if (gen !== generation) throw new DOMException("the journal was locked", "AbortError");
      const blob = await fetchPhoto(id, kind);
      // Locked while the bytes were on their way: nothing may stay.
      if (gen !== generation) throw new DOMException("the journal was locked", "AbortError");
      return URL.createObjectURL(blob);
    } finally {
      done();
    }
  })();
  urls.set(key, p);
  p.catch(() => urls.get(key) === p && urls.delete(key));
  const screens = [...urls.keys()].filter((k) => k.endsWith("/screen") || k.endsWith("/original"));
  for (const k of screens.slice(0, Math.max(0, screens.length - MAX_SCREEN))) {
    revoke(urls.get(k)!);
    urls.delete(k);
  }
  return p;
}

/** The photo is gone: drop what was made for it. */
export function forgetPhoto(id: string) {
  for (const k of [...urls.keys()]) {
    if (k.startsWith(id + "/")) {
      revoke(urls.get(k)!);
      urls.delete(k);
    }
  }
}

/** Every picture goes: the journal locked, or the page is leaving. */
export function revokeAllPhotos() {
  generation++;
  for (const p of urls.values()) revoke(p);
  urls.clear();
}

export const cachedPhotoCount = () => urls.size;
