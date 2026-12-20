// A tiny router. Paths hold ids only, never titles or text, so nothing the
// owner wrote ends up in the address bar, the history or the page title.
import { useSyncExternalStore, type AnchorHTMLAttributes, type MouseEvent } from "react";

const ID = "([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})";

export type Route =
  | { name: "entries" }
  | { name: "new" }
  | { name: "write"; draftId: string; entryId: string | null }
  | { name: "edit"; entryId: string }
  | { name: "entry"; id: string }
  | { name: "mood" }
  | { name: "moodEdit"; id: string }
  | { name: "security" }
  | { name: "notfound" };

const patterns: [RegExp, (m: RegExpMatchArray) => Route][] = [
  [/^\/$/, () => ({ name: "entries" })],
  [/^\/new$/, () => ({ name: "new" })],
  [new RegExp(`^/new/${ID}$`), (m) => ({ name: "write", draftId: m[1]!, entryId: null })],
  [new RegExp(`^/entries/${ID}$`), (m) => ({ name: "entry", id: m[1]! })],
  [new RegExp(`^/entries/${ID}/edit$`), (m) => ({ name: "edit", entryId: m[1]! })],
  [new RegExp(`^/entries/${ID}/edit/${ID}$`), (m) => ({ name: "write", entryId: m[1]!, draftId: m[2]! })],
  [/^\/mood$/, () => ({ name: "mood" })],
  [new RegExp(`^/mood/${ID}$`), (m) => ({ name: "moodEdit", id: m[1]! })],
  [/^\/security$/, () => ({ name: "security" })],
];

export function matchRoute(path: string): Route {
  for (const [re, make] of patterns) {
    const m = path.match(re);
    if (m) return make(m);
  }
  return { name: "notfound" };
}

export const paths = {
  entries: "/",
  newEntry: "/new",
  entry: (id: string) => `/entries/${id}`,
  edit: (id: string) => `/entries/${id}/edit`,
  write: (draftId: string, entryId: string | null) => (entryId ? `/entries/${entryId}/edit/${draftId}` : `/new/${draftId}`),
  mood: "/mood",
  moodEdit: (id: string) => `/mood/${id}`,
  security: "/security",
};

const changed = "ai-journal:navigate";
const subscribe = (fn: () => void) => {
  window.addEventListener("popstate", fn);
  window.addEventListener(changed, fn);
  return () => {
    window.removeEventListener("popstate", fn);
    window.removeEventListener(changed, fn);
  };
};

export const usePath = () => useSyncExternalStore(subscribe, () => location.pathname);
export const useSearch = () => useSyncExternalStore(subscribe, () => location.search);

// Work to finish before the page changes, such as saving the open draft.
const before = new Set<() => Promise<unknown>>();
export function beforeNavigate(fn: () => Promise<unknown>): () => void {
  before.add(fn);
  return () => void before.delete(fn);
}

// Reasons to ask before leaving a page, such as photos still being added.
const guards = new Set<() => string | null>();
export function askBeforeLeaving(reason: () => string | null): () => void {
  guards.add(reason);
  return () => void guards.delete(reason);
}

/** Go to a path inside the app, after saving what is unsaved (waiting at most 3 s). */
export async function navigate(to: string, opts: { replace?: boolean } = {}): Promise<void> {
  if (!opts.replace) {
    for (const g of guards) {
      const reason = g();
      if (reason && !window.confirm(reason)) return;
    }
    await Promise.race([Promise.allSettled([...before].map((f) => f())), new Promise((r) => setTimeout(r, 3000))]);
  }
  if (to !== location.pathname + location.search) {
    if (opts.replace) history.replaceState(null, "", to);
    else history.pushState(null, "", to);
  }
  window.dispatchEvent(new Event(changed));
}

export function Link({ to, onClick, ...rest }: Omit<AnchorHTMLAttributes<HTMLAnchorElement>, "href"> & { to: string }) {
  return (
    <a
      {...rest}
      href={to}
      onClick={(e: MouseEvent<HTMLAnchorElement>) => {
        onClick?.(e);
        if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        void navigate(to);
      }}
    />
  );
}
