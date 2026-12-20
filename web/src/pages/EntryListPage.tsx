import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { Fragment, useState } from "react";
import { ApiError, deleteDraft, listDrafts, listEntries, type DraftSummary } from "../api";
import { formatDate, formatInstant } from "../lib/dates";
import { Link, paths } from "../router";
import { Button, ConfirmDialog, ErrorMessage, PageTitle } from "../vault/ui";

export function EntryListPage() {
  return (
    <div className="space-y-6">
      <PageTitle>Entries</PageTitle>
      <Drafts />
      <EntryList />
    </div>
  );
}

/** Text that was typed and never saved as an entry: after a crash, a reload, or leaving the editor. */
function Drafts() {
  const qc = useQueryClient();
  const { data } = useQuery({ queryKey: ["drafts"], queryFn: listDrafts });
  const [discarding, setDiscarding] = useState<DraftSummary | null>(null);
  const [error, setError] = useState<string | null>(null);
  const drafts = data?.drafts ?? [];
  if (drafts.length === 0 && !error) return null;

  async function discard(d: DraftSummary) {
    try {
      await deleteDraft(d.id, d.photo_count > 0);
    } catch (e) {
      // Already gone is what was wanted.
      if (!(e instanceof ApiError && e.status === 404)) {
        setError(e instanceof Error ? e.message : "Could not discard the draft.");
        return;
      }
    }
    setDiscarding(null);
    void qc.invalidateQueries({ queryKey: ["drafts"] });
  }

  return (
    <section aria-labelledby="drafts-h" className="rounded-lg border border-amber-300 bg-amber-50 p-4 text-amber-950 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-100">
      <h3 id="drafts-h" className="font-medium">
        Unsaved text
      </h3>
      <ErrorMessage message={error} />
      <ul className="mt-2 space-y-3">
        {drafts.map((d) => (
          <li key={d.id} className="flex flex-wrap items-center justify-between gap-2">
            <div className="min-w-0">
              <p className="text-sm">
                You have unsaved text from {formatInstant(d.updated_at)}
                {d.entry_id ? " (changes to an entry)" : " (a new entry)"}
                {d.photo_count > 0 && `, with ${d.photo_count} ${d.photo_count === 1 ? "photo" : "photos"}`}.
              </p>
              <p className="truncate text-sm opacity-80">{d.title || d.snippet || "Empty"}</p>
            </div>
            <div className="flex gap-2">
              <Link
                to={paths.write(d.id, d.entry_id)}
                className="rounded-md bg-indigo-700 px-3 py-1.5 text-sm font-medium text-white hover:bg-indigo-800 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 dark:bg-indigo-300 dark:text-indigo-950"
              >
                Continue
              </Link>
              <Button variant="secondary" onClick={() => setDiscarding(d)}>
                Discard
              </Button>
            </div>
          </li>
        ))}
      </ul>
      {discarding && (
        <ConfirmDialog
          title="Discard this unsaved text?"
          confirmLabel="Discard"
          onCancel={() => setDiscarding(null)}
          onConfirm={() => void discard(discarding)}
        >
          The text typed on {formatInstant(discarding.updated_at)} will be deleted
          {discarding.photo_count > 0 && `, together with its ${discarding.photo_count} ${discarding.photo_count === 1 ? "photo" : "photos"}`}. This cannot be undone.
        </ConfirmDialog>
      )}
    </section>
  );
}

function EntryList() {
  const { data, isPending, error, refetch, isRefetching, hasNextPage, fetchNextPage, isFetchingNextPage } =
    useInfiniteQuery({
      queryKey: ["entries"],
      queryFn: ({ pageParam }) => listEntries(pageParam),
      initialPageParam: null as string | null,
      getNextPageParam: (last) => last.next_cursor,
    });

  if (isPending) {
    return (
      <div aria-busy="true" aria-label="Loading entries" role="status">
        <ul className="space-y-3" aria-hidden="true">
          {[0, 1, 2].map((i) => (
            <li key={i} className="h-20 animate-pulse rounded-lg bg-stone-200 motion-reduce:animate-none dark:bg-stone-800" />
          ))}
        </ul>
      </div>
    );
  }

  if (error) {
    const locked = error instanceof ApiError && error.code === "locked";
    return (
      <div role="alert" className="rounded-lg border border-red-300 bg-red-50 p-4 text-red-900 dark:border-red-900 dark:bg-red-950 dark:text-red-100">
        <p className="font-medium">{locked ? "The journal is locked." : "Could not load entries."}</p>
        <p className="mt-1 text-sm">{error.message}</p>
        {!locked && (
          <div className="mt-3">
            <Button variant="danger" onClick={() => void refetch()} disabled={isRefetching}>
              {isRefetching ? "Retrying…" : "Try again"}
            </Button>
          </div>
        )}
      </div>
    );
  }

  const entries = data.pages.flatMap((p) => p.entries);
  if (entries.length === 0) {
    return (
      <div className="rounded-lg border border-dashed border-stone-300 p-10 text-center dark:border-stone-700">
        <p className="font-medium">No entries yet</p>
        <p className="mt-1 text-sm text-stone-600 dark:text-stone-400">
          <Link to={paths.newEntry} className="underline">
            Write your first entry.
          </Link>
        </p>
      </div>
    );
  }

  return (
    <>
      {entries.map((e, i) => (
        <Fragment key={e.id}>
          {entries[i - 1]?.entry_date !== e.entry_date && (
            <h3 className="mb-2 mt-6 text-sm font-medium text-stone-600 first:mt-0 dark:text-stone-400">
              <time dateTime={e.entry_date}>{formatDate(e.entry_date, { weekday: "long", year: "numeric", month: "long", day: "numeric" })}</time>
            </h3>
          )}
          <Link
            to={paths.entry(e.id)}
            className="mb-3 block rounded-lg border border-stone-200 bg-white p-4 hover:border-indigo-400 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 dark:border-stone-800 dark:bg-stone-900 dark:hover:border-indigo-500 dark:focus-visible:outline-indigo-400"
          >
            <p className="truncate font-medium">{e.title || "Untitled"}</p>
            {e.snippet && <p className="mt-1 line-clamp-2 text-sm text-stone-700 dark:text-stone-300">{e.snippet}</p>}
          </Link>
        </Fragment>
      ))}
      {hasNextPage && (
        <Button variant="secondary" onClick={() => void fetchNextPage()} disabled={isFetchingNextPage}>
          {isFetchingNextPage ? "Loading…" : "Load more"}
        </Button>
      )}
    </>
  );
}
