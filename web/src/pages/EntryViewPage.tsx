import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { ApiError, deleteEntry, getEntry, listMoods } from "../api";
import { Markdown } from "../editor/Markdown";
import { PhotoGallery, usePhotos } from "../photos/PhotoGallery";
import { formatDate, formatInstant } from "../lib/dates";
import { Link, navigate, paths } from "../router";
import { Button, ConfirmDialog, ErrorMessage, Notice, PageTitle } from "../vault/ui";

const linkButton =
  "rounded-md border border-stone-300 px-3 py-1.5 text-sm font-medium hover:bg-stone-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 dark:border-stone-700 dark:hover:bg-stone-900 dark:focus-visible:outline-indigo-400";

export function EntryViewPage({ id }: { id: string }) {
  const qc = useQueryClient();
  const { data: entry, error, isPending } = useQuery({ queryKey: ["entry", id], queryFn: () => getEntry(id) });
  const moods = useQuery({ queryKey: ["moods", "entry", id], queryFn: () => listMoods(null, id) });
  const photoCount = usePhotos({ entry_id: id }).data?.photos.length ?? 0;
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);

  async function remove() {
    setBusy(true);
    setProblem(null);
    try {
      await deleteEntry(id);
    } catch (e) {
      // Deleted in another tab already: the goal is met.
      if (!(e instanceof ApiError && e.status === 404)) {
        setProblem(e instanceof Error ? e.message : "Could not delete.");
        setBusy(false);
        setConfirming(false);
        return;
      }
    }
    qc.removeQueries({ queryKey: ["entry", id] });
    qc.removeQueries({ queryKey: ["photos"] });
    void qc.invalidateQueries({ queryKey: ["entries"] });
    void qc.invalidateQueries({ queryKey: ["drafts"] });
    void navigate(paths.entries);
  }

  if (isPending) return <p role="status" className="text-sm text-stone-600 dark:text-stone-400">Loading…</p>;
  if (error) {
    const missing = error instanceof ApiError && error.status === 404;
    return (
      <div className="space-y-3">
        <PageTitle>{missing ? "This entry does not exist" : "Could not load the entry"}</PageTitle>
        <p role="alert" className="text-sm">
          {missing ? "It may have been deleted." : error.message}
        </p>
        <Link to={paths.entries} className={linkButton}>
          Back to entries
        </Link>
      </div>
    );
  }

  return (
    <article className="space-y-6">
      <header className="space-y-1">
        <PageTitle>{entry.title || "Untitled"}</PageTitle>
        <p className="text-sm text-stone-600 dark:text-stone-400">
          <time dateTime={entry.entry_date}>{formatDate(entry.entry_date, { weekday: "long", year: "numeric", month: "long", day: "numeric" })}</time>
          {entry.updated_at !== entry.created_at && <> · edited {formatInstant(entry.updated_at)}</>}
        </p>
      </header>
      <ErrorMessage message={problem} />
      <div className="flex flex-wrap gap-2">
        <Link to={paths.edit(entry.id)} className={linkButton}>
          Edit
        </Link>
        <Link to={`${paths.mood}?entry=${entry.id}`} className={linkButton}>
          Log a mood
        </Link>
        <Button variant="secondary" onClick={() => setConfirming(true)}>
          Delete
        </Button>
        <Link to={paths.entries} className={linkButton}>
          Back to entries
        </Link>
      </div>
      <div className="rounded-lg border border-stone-200 bg-white p-5 dark:border-stone-800 dark:bg-stone-900">
        {entry.content ? <Markdown>{entry.content}</Markdown> : <p className="text-stone-600 dark:text-stone-400">This entry is empty.</p>}
      </div>
      <PhotoGallery target={{ entry_id: id }} resolveTarget={async () => ({ entry_id: id })} />
      {moods.data && moods.data.moods.length > 0 && (
        <section aria-labelledby="linked-moods">
          <h3 id="linked-moods" className="mb-2 text-sm font-medium text-stone-600 dark:text-stone-400">
            Moods logged with this entry
          </h3>
          <ul className="space-y-1 text-sm">
            {moods.data.moods.map((m) => (
              <li key={m.id}>
                <Link to={paths.moodEdit(m.id)} className="underline">
                  {formatInstant(m.logged_at)}: {m.score} of 5{m.emotions.length > 0 && `, ${m.emotions.join(", ")}`}
                </Link>
              </li>
            ))}
          </ul>
        </section>
      )}
      {confirming && (
        <ConfirmDialog title="Delete this entry?" confirmLabel="Delete entry" busy={busy} onCancel={() => setConfirming(false)} onConfirm={() => void remove()}>
          <p>
            The entry{photoCount > 0 && `, its ${photoCount} ${photoCount === 1 ? "photo" : "photos"}`} and any unsaved drafts of it are deleted for good. Moods linked to it stay, without the link.
          </p>
          <Notice>This cannot be undone.</Notice>
        </ConfirmDialog>
      )}
    </article>
  );
}
