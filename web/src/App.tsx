import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import { ApiError, getHealth, listEntries, type EntrySummary } from "./api";

export default function App() {
  return (
    <div className="min-h-screen bg-stone-50 text-stone-900 dark:bg-stone-950 dark:text-stone-100">
      <a
        href="#main"
        className="sr-only focus:not-sr-only focus:absolute focus:left-3 focus:top-3 focus:rounded focus:bg-indigo-700 focus:px-3 focus:py-2 focus:text-white"
      >
        Skip to entries
      </a>
      <header className="border-b border-stone-200 dark:border-stone-800">
        <div className="mx-auto flex max-w-3xl items-center justify-between px-4 py-4">
          <h1 className="text-lg font-semibold tracking-tight">AI Journal</h1>
          <ServerStatus />
        </div>
      </header>
      <main id="main" className="mx-auto max-w-3xl px-4 py-8">
        <h2 className="mb-4 text-sm font-medium uppercase tracking-wide text-stone-600 dark:text-stone-400">Entries</h2>
        <EntryList />
      </main>
    </div>
  );
}

function ServerStatus() {
  const { data, isPending, isError } = useQuery({
    queryKey: ["health"],
    queryFn: getHealth,
    refetchInterval: 15_000,
  });

  let label = "Checking server";
  let dot = "bg-stone-400";
  if (isError) {
    label = "Server unreachable";
    dot = "bg-red-600 dark:bg-red-500";
  } else if (!isPending && data) {
    label = data.locked ? "Journal locked" : "Server running";
    dot = data.locked ? "bg-amber-500" : "bg-emerald-600 dark:bg-emerald-500";
  }

  // The text carries the meaning; the dot is decoration.
  return (
    <p role="status" className="flex items-center gap-2 text-sm text-stone-700 dark:text-stone-300">
      <span aria-hidden="true" className={`h-2.5 w-2.5 rounded-full ${dot}`} />
      {label}
    </p>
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
      <div
        role="alert"
        className="rounded-lg border border-red-300 bg-red-50 p-4 text-red-900 dark:border-red-900 dark:bg-red-950 dark:text-red-100"
      >
        <p className="font-medium">{locked ? "The journal is locked." : "Could not load entries."}</p>
        <p className="mt-1 text-sm">{error.message}</p>
        {!locked && (
          <button
            type="button"
            onClick={() => void refetch()}
            disabled={isRefetching}
            className="mt-3 rounded-md bg-red-800 px-3 py-1.5 text-sm font-medium text-white hover:bg-red-900 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-red-800 disabled:opacity-60 dark:bg-red-200 dark:text-red-950 dark:hover:bg-red-100"
          >
            {isRefetching ? "Retrying…" : "Try again"}
          </button>
        )}
      </div>
    );
  }

  const entries = data.pages.flatMap((p) => p.entries);
  if (entries.length === 0) {
    return (
      <div className="rounded-lg border border-dashed border-stone-300 p-10 text-center dark:border-stone-700">
        <p className="font-medium">No entries yet</p>
        <p className="mt-1 text-sm text-stone-600 dark:text-stone-400">Entries you write will show up here.</p>
      </div>
    );
  }

  return (
    <>
      <ul className="space-y-3">
        {entries.map((e) => (
          <EntryItem key={e.id} entry={e} />
        ))}
      </ul>
      {hasNextPage && (
        <button
          type="button"
          onClick={() => void fetchNextPage()}
          disabled={isFetchingNextPage}
          className="mt-4 rounded-md border border-stone-300 px-3 py-1.5 text-sm font-medium hover:bg-stone-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 disabled:opacity-60 dark:border-stone-700 dark:hover:bg-stone-900 dark:focus-visible:outline-indigo-400"
        >
          {isFetchingNextPage ? "Loading…" : "Load more"}
        </button>
      )}
    </>
  );
}

function EntryItem({ entry }: { entry: EntrySummary }) {
  return (
    <li className="rounded-lg border border-stone-200 bg-white p-4 dark:border-stone-800 dark:bg-stone-900">
      <article>
        <header className="flex items-baseline justify-between gap-4">
          <h3 className="truncate font-medium">{entry.title || "Untitled"}</h3>
          <time dateTime={entry.entry_date} className="shrink-0 text-sm text-stone-600 dark:text-stone-400">
            {formatDate(entry.entry_date)}
          </time>
        </header>
        {entry.snippet && (
          <p className="mt-1 line-clamp-2 text-sm text-stone-700 dark:text-stone-300">{entry.snippet}</p>
        )}
      </article>
    </li>
  );
}

// entry_date is a calendar date, so format it without any time zone shift.
function formatDate(d: string): string {
  const [y, m, day] = d.split("-").map(Number);
  if (!y || !m || !day) return d;
  return new Date(y, m - 1, day).toLocaleDateString(undefined, { year: "numeric", month: "short", day: "numeric" });
}
