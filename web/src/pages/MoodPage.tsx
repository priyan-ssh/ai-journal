import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef, useState, type FormEvent } from "react";
import { ApiError, createMood, deleteMood, getMood, listEntries, listMoods, updateMood, type Mood, type MoodInput } from "../api";
import { formatInstant, tzOffsetMin } from "../lib/dates";
import { uuidv7 } from "../lib/ids";
import { Link, navigate, paths, useSearch } from "../router";
import { Button, ConfirmDialog, ErrorMessage, fieldClass, PageTitle, TextAreaField } from "../vault/ui";

const WORDS = ["Very low", "Low", "Okay", "Good", "Great"];
const SUGGESTED = ["Calm", "Happy", "Grateful", "Excited", "Tired", "Anxious", "Stressed", "Sad", "Irritated", "Lonely"];
const MAX_EMOTIONS = 12;
const ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

const focusRing = "focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 dark:focus-visible:outline-indigo-400";

export function MoodPage() {
  const search = useSearch();
  const entry = new URLSearchParams(search).get("entry") ?? "";
  return (
    <div className="space-y-8">
      <PageTitle>Mood</PageTitle>
      <MoodForm key="new" entryId={ID.test(entry) ? entry : ""} />
      <MoodHistory />
    </div>
  );
}

export function MoodEditPage({ id }: { id: string }) {
  const { data, error, isPending } = useQuery({ queryKey: ["mood", id], queryFn: () => getMood(id) });
  if (isPending) return <p role="status" className="text-sm">Loading…</p>;
  if (error) {
    return (
      <div className="space-y-3">
        <PageTitle>{error instanceof ApiError && error.status === 404 ? "This check-in does not exist" : "Could not load the check-in"}</PageTitle>
        <p role="alert" className="text-sm">{error.message}</p>
        <Link to={paths.mood} className="underline">
          Back to mood
        </Link>
      </div>
    );
  }
  return (
    <div className="space-y-6">
      <PageTitle>Edit check-in</PageTitle>
      <MoodForm key={data.id} mood={data} />
    </div>
  );
}

function MoodForm({ mood, entryId = "" }: { mood?: Mood; entryId?: string }) {
  const qc = useQueryClient();
  const [score, setScore] = useState<number | null>(mood?.score ?? null);
  const [emotions, setEmotions] = useState<string[]>(mood?.emotions ?? []);
  const [custom, setCustom] = useState("");
  const [energy, setEnergy] = useState(mood?.energy ? String(mood.energy) : "");
  const [sleep, setSleep] = useState(mood?.sleep_hours != null ? String(mood.sleep_hours) : "");
  const [note, setNote] = useState(mood?.note ?? "");
  const [link, setLink] = useState(mood?.entry_id ?? entryId);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [confirming, setConfirming] = useState(false);
  // One id per check-in: pressing the button twice, or a retry, saves it once.
  const newId = useRef(uuidv7());
  const entries = useQuery({ queryKey: ["entries", "for-mood"], queryFn: () => listEntries(null) });

  const has = (e: string) => emotions.some((x) => x.toLowerCase() === e.toLowerCase());
  function toggle(e: string) {
    setError(null);
    if (has(e)) return setEmotions(emotions.filter((x) => x.toLowerCase() !== e.toLowerCase()));
    if (emotions.length >= MAX_EMOTIONS) return setError(`At most ${MAX_EMOTIONS} emotions.`);
    setEmotions([...emotions, e]);
  }
  function addCustom() {
    const e = custom.trim();
    if (!e) return;
    if (!has(e)) toggle(e);
    setCustom("");
  }

  async function submit(ev: FormEvent) {
    ev.preventDefault();
    if (score === null) return setError("Choose how you feel, from 1 to 5.");
    const sleepN = sleep === "" ? undefined : Number(sleep);
    if (sleepN !== undefined && !(sleepN >= 0 && sleepN <= 24)) return setError("Sleep must be between 0 and 24 hours.");
    const body: MoodInput = {
      score,
      emotions,
      note: note.trim(),
      ...(energy ? { energy: Number(energy) } : {}),
      ...(sleepN !== undefined ? { sleep_hours: sleepN } : {}),
      ...(link ? { entry_id: link } : {}),
    };
    setBusy(true);
    setError(null);
    setDone(null);
    try {
      if (mood) {
        await updateMood(mood.id, { ...body, ...(mood.tz_offset_min != null ? { tz_offset_min: mood.tz_offset_min } : {}) });
        void qc.invalidateQueries({ queryKey: ["moods"] });
        qc.removeQueries({ queryKey: ["mood", mood.id] });
        void navigate(paths.mood);
        return;
      }
      await createMood({ ...body, id: newId.current, logged_at: new Date().toISOString(), tz_offset_min: tzOffsetMin() });
      newId.current = uuidv7();
      void qc.invalidateQueries({ queryKey: ["moods"] });
      setScore(null);
      setEmotions([]);
      setEnergy("");
      setSleep("");
      setNote("");
      setDone("Mood logged.");
    } catch (e) {
      setError(e instanceof Error ? e.message : "Could not save.");
    } finally {
      setBusy(false);
    }
  }

  async function remove() {
    if (!mood) return;
    setBusy(true);
    try {
      await deleteMood(mood.id);
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 404)) {
        setError(e instanceof Error ? e.message : "Could not delete.");
        setBusy(false);
        setConfirming(false);
        return;
      }
    }
    void qc.invalidateQueries({ queryKey: ["moods"] });
    qc.removeQueries({ queryKey: ["mood", mood.id] });
    void navigate(paths.mood);
  }

  const options = entries.data?.entries ?? [];
  const custom_ = emotions.filter((e) => !SUGGESTED.some((s) => s.toLowerCase() === e.toLowerCase()));

  return (
    <form onSubmit={(e) => void submit(e)} className="space-y-5 rounded-lg border border-stone-200 bg-white p-5 dark:border-stone-800 dark:bg-stone-900">
      <fieldset>
        <legend className="text-sm font-medium">How are you feeling?</legend>
        <div className="mt-2 grid grid-cols-5 gap-2">
          {WORDS.map((w, i) => (
            <label key={w} className="block cursor-pointer">
              <input type="radio" name="score" value={i + 1} checked={score === i + 1} onChange={() => setScore(i + 1)} className="peer sr-only" />
              <span className="flex flex-col items-center rounded-md border border-stone-300 px-1 py-2 text-center peer-checked:border-indigo-700 peer-checked:bg-indigo-700 peer-checked:text-white peer-focus-visible:outline-2 peer-focus-visible:outline-offset-2 peer-focus-visible:outline-indigo-700 dark:border-stone-700 dark:peer-checked:border-indigo-300 dark:peer-checked:bg-indigo-300 dark:peer-checked:text-indigo-950 dark:peer-focus-visible:outline-indigo-400">
                <span className="text-lg font-semibold">{i + 1}</span>
                <span className="text-xs">{w}</span>
              </span>
            </label>
          ))}
        </div>
      </fieldset>

      <fieldset>
        <legend className="text-sm font-medium">Emotions (optional)</legend>
        <div className="mt-2 flex flex-wrap gap-2">
          {[...SUGGESTED, ...custom_].map((e) => (
            <button
              key={e}
              type="button"
              aria-pressed={has(e)}
              onClick={() => toggle(e)}
              className={`rounded-full border px-3 py-1 text-sm ${focusRing} ${has(e) ? "border-indigo-700 bg-indigo-700 text-white dark:border-indigo-300 dark:bg-indigo-300 dark:text-indigo-950" : "border-stone-300 hover:bg-stone-100 dark:border-stone-700 dark:hover:bg-stone-800"}`}
            >
              {e}
            </button>
          ))}
        </div>
        <div className="mt-3 flex gap-2">
          <div className="grow">
            <label htmlFor="custom-emotion" className="sr-only">
              Add your own emotion
            </label>
            <input
              id="custom-emotion"
              value={custom}
              maxLength={32}
              placeholder="Add your own"
              onChange={(e) => setCustom(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === "Enter") {
                  e.preventDefault();
                  addCustom();
                }
              }}
              className={fieldClass.replace("mt-1 ", "")}
            />
          </div>
          <Button variant="secondary" onClick={addCustom}>
            Add
          </Button>
        </div>
      </fieldset>

      <div className="grid gap-4 sm:grid-cols-2">
        <div>
          <label htmlFor="energy" className="block text-sm font-medium">
            Energy (optional)
          </label>
          <select id="energy" value={energy} onChange={(e) => setEnergy(e.target.value)} className={fieldClass}>
            <option value="">Not set</option>
            {["1 (very low)", "2", "3", "4", "5 (very high)"].map((l, i) => (
              <option key={l} value={i + 1}>
                {l}
              </option>
            ))}
          </select>
        </div>
        <div>
          <label htmlFor="sleep" className="block text-sm font-medium">
            Hours slept (optional)
          </label>
          <input id="sleep" type="number" inputMode="decimal" min={0} max={24} step={0.25} value={sleep} onChange={(e) => setSleep(e.target.value)} className={fieldClass} />
        </div>
      </div>

      <TextAreaField label="Note (optional)" rows={3} maxLength={10000} value={note} onChange={(e) => setNote(e.target.value)} />

      <div>
        <label htmlFor="entry-link" className="block text-sm font-medium">
          Linked entry (optional)
        </label>
        <select id="entry-link" value={link} onChange={(e) => setLink(e.target.value)} className={fieldClass}>
          <option value="">None</option>
          {link && !options.some((o) => o.id === link) && <option value={link}>The linked entry</option>}
          {options.map((o) => (
            <option key={o.id} value={o.id}>
              {o.entry_date}: {o.title || "Untitled"}
            </option>
          ))}
        </select>
      </div>

      <ErrorMessage message={error} />
      {done && (
        <p role="status" className="text-sm font-medium text-emerald-800 dark:text-emerald-300">
          {done}
        </p>
      )}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={busy}>
          {mood ? "Save changes" : "Log mood"}
        </Button>
        {mood && (
          <>
            <Button variant="secondary" onClick={() => setConfirming(true)}>
              Delete
            </Button>
            <Link to={paths.mood} className="rounded-md border border-stone-300 px-3 py-1.5 text-sm font-medium hover:bg-stone-100 dark:border-stone-700 dark:hover:bg-stone-900">
              Cancel
            </Link>
          </>
        )}
      </div>
      {confirming && (
        <ConfirmDialog title="Delete this check-in?" confirmLabel="Delete check-in" busy={busy} onCancel={() => setConfirming(false)} onConfirm={() => void remove()}>
          This cannot be undone.
        </ConfirmDialog>
      )}
    </form>
  );
}

function MoodHistory() {
  const qc = useQueryClient();
  const { data, isPending, error, hasNextPage, fetchNextPage, isFetchingNextPage } = useInfiniteQuery({
    queryKey: ["moods"],
    queryFn: ({ pageParam }) => listMoods(pageParam),
    initialPageParam: null as string | null,
    getNextPageParam: (last) => last.next_cursor,
  });
  const [deleting, setDeleting] = useState<Mood | null>(null);
  const [problem, setProblem] = useState<string | null>(null);

  async function remove(m: Mood) {
    try {
      await deleteMood(m.id);
    } catch (e) {
      if (!(e instanceof ApiError && e.status === 404)) {
        setProblem(e instanceof Error ? e.message : "Could not delete.");
        setDeleting(null);
        return;
      }
    }
    setDeleting(null);
    void qc.invalidateQueries({ queryKey: ["moods"] });
  }

  if (isPending) return <p role="status" className="text-sm">Loading check-ins…</p>;
  if (error) return <p role="alert" className="text-sm">Could not load check-ins: {error.message}</p>;
  const moods = data.pages.flatMap((p) => p.moods);
  return (
    <section aria-labelledby="history-h" className="space-y-3">
      <h3 id="history-h" className="text-sm font-medium uppercase tracking-wide text-stone-600 dark:text-stone-400">
        Earlier check-ins
      </h3>
      <ErrorMessage message={problem} />
      {moods.length === 0 && <p className="text-sm text-stone-600 dark:text-stone-400">No check-ins yet.</p>}
      <ul className="space-y-3">
        {moods.map((m) => (
          <li key={m.id} className="rounded-lg border border-stone-200 bg-white p-4 dark:border-stone-800 dark:bg-stone-900">
            <div className="flex flex-wrap items-baseline justify-between gap-2">
              <p className="font-medium">
                {m.score} of 5 <span className="font-normal text-stone-600 dark:text-stone-400">({WORDS[m.score - 1]})</span>
              </p>
              <time dateTime={m.logged_at} className="text-sm text-stone-600 dark:text-stone-400">
                {formatInstant(m.logged_at)}
              </time>
            </div>
            {m.emotions.length > 0 && <p className="mt-1 text-sm">{m.emotions.join(", ")}</p>}
            {(m.energy != null || m.sleep_hours != null) && (
              <p className="mt-1 text-sm text-stone-700 dark:text-stone-300">
                {[m.energy != null && `Energy ${m.energy} of 5`, m.sleep_hours != null && `Slept ${m.sleep_hours} h`].filter(Boolean).join(" · ")}
              </p>
            )}
            {m.note && <p className="mt-1 whitespace-pre-wrap text-sm">{m.note}</p>}
            <div className="mt-2 flex flex-wrap gap-3 text-sm">
              {m.entry_id && (
                <Link to={paths.entry(m.entry_id)} className="underline">
                  Linked entry
                </Link>
              )}
              <Link to={paths.moodEdit(m.id)} className="underline">
                Edit
              </Link>
              <button type="button" onClick={() => setDeleting(m)} className={`underline ${focusRing}`}>
                Delete
              </button>
            </div>
          </li>
        ))}
      </ul>
      {hasNextPage && (
        <Button variant="secondary" onClick={() => void fetchNextPage()} disabled={isFetchingNextPage}>
          {isFetchingNextPage ? "Loading…" : "Load more"}
        </Button>
      )}
      {deleting && (
        <ConfirmDialog title="Delete this check-in?" confirmLabel="Delete check-in" onCancel={() => setDeleting(null)} onConfirm={() => void remove(deleting)}>
          The check-in from {formatInstant(deleting.logged_at)} will be deleted. This cannot be undone.
        </ConfirmDialog>
      )}
    </section>
  );
}
