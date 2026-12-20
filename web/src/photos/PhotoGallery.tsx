import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useId, useRef, useState } from "react";
import { ApiError, deletePhoto, listPhotos, removeLocation, uploadPhoto, type Photo, type PhotoTarget } from "../api";
import { formatLocal } from "../lib/dates";
import { uuidv7 } from "../lib/ids";
import { askBeforeLeaving } from "../router";
import { Button, ConfirmDialog, Notice } from "../vault/ui";
import { forgetPhoto, photoUrl } from "./blobs";
import { ACCEPT, ALLOWED, refusal } from "./formats";

const targetKey = (t: PhotoTarget) => ("entry_id" in t ? (["entry", t.entry_id] as const) : (["draft", t.draft_id] as const));

/** The photos of an entry or of a draft, for the page and for whatever needs their number. */
export function usePhotos(target: PhotoTarget) {
  return useQuery({ queryKey: ["photos", ...targetKey(target)], queryFn: () => listPhotos(target) });
}

function usePhotoUrl(id: string, kind: "thumb" | "screen") {
  const [state, setState] = useState<{ url?: string; error?: string }>({});
  useEffect(() => {
    let off = false;
    setState({});
    photoUrl(id, kind).then(
      (url) => !off && setState({ url }),
      (e) => !off && !(e instanceof DOMException) && setState({ error: e instanceof Error ? e.message : "Could not load the photo." }),
    );
    return () => {
      off = true;
    };
  }, [id, kind]);
  return state;
}

const takenText = (p: Photo) => (p.taken_local ? `Taken ${formatLocal(p.taken_local)}` : "No date in the photo");

type Item = {
  key: string;
  name: string;
  status: "uploading" | "failed" | "refused" | "added";
  progress: number;
  message?: string;
  warning?: string;
};

/**
 * The photos of one entry (or of a draft that is not yet an entry): add by
 * picking, dropping or pasting, see them as thumbnails, open them larger, remove them.
 * resolveTarget says where a new photo goes, and may have to save a draft
 * first; null means it could not.
 */
export function PhotoGallery({ target, resolveTarget }: { target: PhotoTarget; resolveTarget: () => Promise<PhotoTarget | null> }) {
  const qc = useQueryClient();
  const { data, error, isPending, refetch } = usePhotos(target);
  const photos = data?.photos ?? [];
  const [items, setItems] = useState<Item[]>([]);
  const [dragging, setDragging] = useState(false);
  const [viewing, setViewing] = useState<number | null>(null);
  const [removing, setRemoving] = useState<Photo | null>(null);
  const [unlocating, setUnlocating] = useState<Photo | null>(null);
  const [problem, setProblem] = useState<string | null>(null);
  const input = useRef<HTMLInputElement>(null);
  const files = useRef(new Map<string, File>());
  const queue = useRef<string[]>([]);
  const running = useRef(false);
  const abort = useRef(new AbortController());
  const headingId = useId();
  const resolve = useRef(resolveTarget);
  resolve.current = resolveTarget;

  const patch = useCallback((key: string, p: Partial<Item>) => setItems((list) => list.map((i) => (i.key === key ? { ...i, ...p } : i))), []);

  const send = useCallback(
    async (key: string) => {
      const file = files.current.get(key);
      if (!file) return;
      patch(key, { status: "uploading", progress: 0, message: undefined });
      try {
        let t = await resolve.current();
        if (!t) throw new ApiError(0, "unsaved", "The entry could not be saved first, so the photo was not added. Your text is kept.");
        const go = (to: PhotoTarget) => uploadPhoto(key, to, file, (f) => patch(key, { progress: f }), abort.current.signal);
        let res;
        try {
          res = await go(t);
        } catch (e) {
          // The new entry was saved while the photo was on its way: the photo goes to the entry.
          if (!(e instanceof ApiError && e.code === "draft_gone")) throw e;
          t = await resolve.current();
          if (!t || !("entry_id" in t)) throw e;
          res = await go(t);
        }
        files.current.delete(key);
        const exact = res.duplicates.some((d) => d.exact);
        patch(key, {
          status: "added",
          progress: 1,
          warning: res.duplicates.length ? (exact ? "This is an exact copy of a photo already in the journal. It was added anyway." : "This looks like a photo already in the journal. It was added anyway.") : undefined,
        });
        void qc.invalidateQueries({ queryKey: ["photos"] });
        void qc.invalidateQueries({ queryKey: ["drafts"] });
        if (!res.duplicates.length) setItems((list) => list.filter((i) => i.key !== key));
      } catch (e) {
        if (e instanceof DOMException) return; // left the page, or the journal locked
        patch(key, { status: "failed", message: e instanceof Error ? e.message : "The upload failed." });
      }
    },
    [patch, qc],
  );

  const pump = useCallback(async () => {
    if (running.current) return;
    running.current = true;
    for (let key = queue.current.shift(); key; key = queue.current.shift()) await send(key);
    running.current = false;
  }, [send]);

  const add = useCallback(
    async (list: File[]) => {
      const fresh: Item[] = [];
      for (const file of list) {
        const key = uuidv7();
        const why = await refusal(file);
        if (why) {
          fresh.push({ key, name: file.name, status: "refused", progress: 0, message: why });
        } else {
          files.current.set(key, file);
          queue.current.push(key);
          fresh.push({ key, name: file.name, status: "uploading", progress: 0 });
        }
      }
      setItems((cur) => [...cur, ...fresh]);
      void pump();
    },
    [pump],
  );

  const retry = (key: string) => {
    queue.current.push(key);
    void pump();
  };
  const dismiss = (key: string) => {
    files.current.delete(key);
    setItems((cur) => cur.filter((i) => i.key !== key));
  };

  // Dropped and pasted files work anywhere on the page, so that a photo dropped
  // beside the box does not make the browser leave the journal.
  useEffect(() => {
    const hasFiles = (e: DragEvent) => !!e.dataTransfer?.types.includes("Files");
    let depth = 0;
    const over = (e: DragEvent) => hasFiles(e) && e.preventDefault();
    const enter = (e: DragEvent) => hasFiles(e) && (depth++, setDragging(true));
    const leave = (e: DragEvent) => hasFiles(e) && --depth <= 0 && (depth = 0, setDragging(false));
    const drop = (e: DragEvent) => {
      if (!hasFiles(e)) return;
      e.preventDefault();
      depth = 0;
      setDragging(false);
      void add([...e.dataTransfer!.files]);
    };
    const paste = (e: ClipboardEvent) => {
      const c = e.clipboardData;
      // Text that comes with a picture (copied from a page or a sheet) is text.
      if (!c || c.files.length === 0 || c.types.includes("text/plain")) return;
      e.preventDefault();
      void add([...c.files]);
    };
    window.addEventListener("dragover", over);
    window.addEventListener("dragenter", enter);
    window.addEventListener("dragleave", leave);
    window.addEventListener("drop", drop);
    window.addEventListener("paste", paste);
    return () => {
      window.removeEventListener("dragover", over);
      window.removeEventListener("dragenter", enter);
      window.removeEventListener("dragleave", leave);
      window.removeEventListener("drop", drop);
      window.removeEventListener("paste", paste);
    };
  }, [add]);

  // Leaving the page stops the uploads, so ask first.
  const pending = useRef(0);
  pending.current = items.filter((i) => i.status === "uploading").length;
  useEffect(() => {
    const stop = askBeforeLeaving(() =>
      pending.current === 0
        ? null
        : `${pending.current === 1 ? "1 photo is" : `${pending.current} photos are`} still being added. If you leave now, ${pending.current === 1 ? "it is" : "they are"} not added to the journal. Leave anyway?`,
    );
    const unload = (e: BeforeUnloadEvent) => pending.current > 0 && e.preventDefault();
    window.addEventListener("beforeunload", unload);
    return () => {
      stop();
      window.removeEventListener("beforeunload", unload);
    };
  }, []);

  useEffect(() => {
    const a = abort.current;
    return () => a.abort();
  }, []);

  async function remove(p: Photo) {
    try {
      await deletePhoto(p.id);
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 404)) {
        setProblem(e instanceof Error ? e.message : "Could not remove the photo.");
        setRemoving(null);
        return;
      }
    }
    forgetPhoto(p.id);
    setRemoving(null);
    setViewing(null);
    void qc.invalidateQueries({ queryKey: ["photos"] });
    void qc.invalidateQueries({ queryKey: ["drafts"] });
  }

  async function dropLocation(p: Photo) {
    try {
      await removeLocation(p.id);
    } catch (e) {
      setProblem(e instanceof Error ? e.message : "Could not remove the location.");
    }
    setUnlocating(null);
    void qc.invalidateQueries({ queryKey: ["photos"] });
  }

  return (
    <section
      aria-labelledby={headingId}
      className={`space-y-3 rounded-lg border p-4 ${dragging ? "border-indigo-600 bg-indigo-50 dark:border-indigo-400 dark:bg-indigo-950" : "border-stone-200 bg-white dark:border-stone-800 dark:bg-stone-900"}`}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <h3 id={headingId} className="font-medium">
          Photos{photos.length > 0 && <span className="font-normal text-stone-600 dark:text-stone-400"> ({photos.length})</span>}
        </h3>
        <Button variant="secondary" onClick={() => input.current?.click()}>
          Add photos
        </Button>
        <input
          ref={input}
          type="file"
          multiple
          accept={ACCEPT}
          className="sr-only"
          tabIndex={-1}
          aria-hidden="true"
          onChange={(e) => {
            void add([...(e.target.files ?? [])]);
            e.target.value = "";
          }}
        />
      </div>
      <p className="text-sm text-stone-600 dark:text-stone-400">
        {dragging ? "Drop the photos to add them." : `${ALLOWED}. Pick, drop or paste them here.`} Place, camera and other hidden details are removed from the file. The journal keeps the date, and the place until you remove it.
      </p>
      {problem && (
        <p role="alert" className="rounded-md border border-red-300 bg-red-50 p-2 text-sm text-red-900 dark:border-red-900 dark:bg-red-950 dark:text-red-100">
          {problem}
        </p>
      )}
      {items.length > 0 && (
        <ul aria-label="Uploads" className="space-y-2">
          {items.map((i) => (
            <li key={i.key} className="rounded-md border border-stone-200 p-2 text-sm dark:border-stone-700">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="min-w-0 truncate font-medium">{i.name}</span>
                {i.status === "uploading" && <progress className="w-32" max={1} value={i.progress} aria-label={`Uploading ${i.name}`} />}
                {i.status === "added" && <span>Added</span>}
                {(i.status === "failed" || i.status === "refused" || i.warning) && (
                  <span className="flex gap-2">
                    {i.status === "failed" && (
                      <Button variant="secondary" onClick={() => retry(i.key)}>
                        Try again
                      </Button>
                    )}
                    <Button variant="secondary" onClick={() => dismiss(i.key)}>
                      Dismiss
                    </Button>
                  </span>
                )}
              </div>
              {i.message && (
                <p role="alert" className="mt-1 text-red-900 dark:text-red-200">
                  {i.message}
                </p>
              )}
              {i.warning && <p className="mt-1 text-amber-900 dark:text-amber-200">{i.warning}</p>}
            </li>
          ))}
        </ul>
      )}
      {isPending && <p role="status" className="text-sm text-stone-600 dark:text-stone-400">Loading photos…</p>}
      {error && (
        <div role="alert" className="text-sm">
          Could not load the photos: {error.message}{" "}
          <Button variant="secondary" onClick={() => void refetch()}>
            Try again
          </Button>
        </div>
      )}
      {photos.length > 0 && (
        <ul className="grid grid-cols-[repeat(auto-fill,minmax(9rem,1fr))] gap-3">
          {photos.map((p, n) => (
            <li key={p.id} className="space-y-1">
              <Tile photo={p} n={n} total={photos.length} onOpen={() => setViewing(n)} />
              <p className="text-xs text-stone-700 dark:text-stone-300">{takenText(p)}</p>
              {p.has_location && (
                <p className="text-xs text-stone-700 dark:text-stone-300">
                  A location is stored.{" "}
                  <button type="button" className="underline focus-visible:outline-2 focus-visible:outline-indigo-700 dark:focus-visible:outline-indigo-400" onClick={() => setUnlocating(p)}>
                    Remove location<span className="sr-only"> of photo {n + 1}</span>
                  </button>
                </p>
              )}
              <Button variant="secondary" onClick={() => setRemoving(p)}>
                Remove<span className="sr-only"> photo {n + 1}</span>
              </Button>
            </li>
          ))}
        </ul>
      )}
      {viewing !== null && photos[viewing] && <Viewer photos={photos} index={viewing} onIndex={setViewing} onClose={() => setViewing(null)} />}
      {removing && (
        <ConfirmDialog title="Remove this photo?" confirmLabel="Remove photo" onCancel={() => setRemoving(null)} onConfirm={() => void remove(removing)}>
          <p>The photo and its smaller copies are deleted from the journal for good. {takenText(removing)}.</p>
          <Notice>This cannot be undone.</Notice>
        </ConfirmDialog>
      )}
      {unlocating && (
        <ConfirmDialog title="Remove the location?" confirmLabel="Remove location" onCancel={() => setUnlocating(null)} onConfirm={() => void dropLocation(unlocating)}>
          The place stored with this photo is deleted. The photo stays. This cannot be undone.
        </ConfirmDialog>
      )}
    </section>
  );
}

function Tile({ photo, n, total, onOpen }: { photo: Photo; n: number; total: number; onOpen: () => void }) {
  const { url, error } = usePhotoUrl(photo.id, "thumb");
  if (error) {
    return (
      <p role="alert" className="flex aspect-square items-center justify-center rounded-md border border-red-300 bg-red-50 p-2 text-center text-xs text-red-900 dark:border-red-900 dark:bg-red-950 dark:text-red-100">
        {error}
      </p>
    );
  }
  return (
    <button
      type="button"
      onClick={onOpen}
      aria-label={`Open photo ${n + 1} of ${total}`}
      className="block aspect-square w-full overflow-hidden rounded-md bg-stone-200 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 dark:bg-stone-800 dark:focus-visible:outline-indigo-400"
    >
      {url && <img src={url} alt="" className="h-full w-full object-cover" />}
    </button>
  );
}

function Viewer({ photos, index, onIndex, onClose }: { photos: Photo[]; index: number; onIndex: (n: number) => void; onClose: () => void }) {
  const ref = useRef<HTMLDialogElement>(null);
  const close = useRef<HTMLButtonElement>(null);
  const p = photos[index]!;
  const { url, error } = usePhotoUrl(p.id, "screen");
  useEffect(() => {
    const d = ref.current;
    const opener = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    if (d && !d.open) d.showModal();
    close.current?.focus(); // otherwise the browser picks the first enabled button
    return () => {
      if (d?.open) d.close();
      if (opener?.isConnected) opener.focus();
    };
  }, []);
  const go = (n: number) => n >= 0 && n < photos.length && onIndex(n);
  return (
    <dialog
      ref={ref}
      aria-label={`Photo ${index + 1} of ${photos.length}`}
      onCancel={(e) => {
        e.preventDefault();
        onClose();
      }}
      onKeyDown={(e) => {
        if (e.key === "ArrowLeft") go(index - 1);
        else if (e.key === "ArrowRight") go(index + 1);
      }}
      className="m-auto w-[min(64rem,calc(100vw-1.5rem))] rounded-lg border border-stone-300 bg-white p-4 text-stone-900 backdrop:bg-black/70 dark:border-stone-700 dark:bg-stone-900 dark:text-stone-100"
    >
      <div className="flex min-h-[40vh] items-center justify-center">
        {error ? (
          <p role="alert" className="max-w-md text-center text-sm text-red-900 dark:text-red-200">
            {error}
          </p>
        ) : url ? (
          <img src={url} alt={`Photo ${index + 1} of ${photos.length}. ${takenText(p)}.`} className="max-h-[72vh] max-w-full object-contain" />
        ) : (
          <p role="status" className="text-sm">Loading…</p>
        )}
      </div>
      <div className="mt-3 flex flex-wrap items-center justify-between gap-2">
        <p className="text-sm text-stone-700 dark:text-stone-300">
          {index + 1} of {photos.length}. {takenText(p)}.{p.has_location && " A location is stored."}
        </p>
        <div className="flex gap-2">
          <Button variant="secondary" onClick={() => go(index - 1)} disabled={index === 0}>
            Previous
          </Button>
          <Button variant="secondary" onClick={() => go(index + 1)} disabled={index === photos.length - 1}>
            Next
          </Button>
          <Button ref={close} onClick={onClose}>
            Close
          </Button>
        </div>
      </div>
    </dialog>
  );
}
