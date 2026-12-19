import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { type VaultState, type VaultStatus } from "./api";
import { resumeAll } from "./editor/session";
import { EditorPage, EditStartPage, NewEntryPage } from "./pages/EditorPage";
import { EntryListPage } from "./pages/EntryListPage";
import { EntryViewPage } from "./pages/EntryViewPage";
import { MoodEditPage, MoodPage } from "./pages/MoodPage";
import { Link, matchRoute, paths, usePath, type Route } from "./router";
import { Security } from "./vault/Security";
import { lockNow, useActivityReporter, useVaultStatus } from "./vault/session";
import { Button, PageTitle } from "./vault/ui";
import { VaultGate } from "./vault/VaultGate";

export default function App() {
  return (
    <div className="min-h-screen bg-stone-50 text-stone-900 dark:bg-stone-950 dark:text-stone-100">
      <a
        href="#main"
        className="sr-only focus:not-sr-only focus:absolute focus:left-3 focus:top-3 focus:rounded focus:bg-indigo-700 focus:px-3 focus:py-2 focus:text-white"
      >
        Skip to content
      </a>
      <header className="border-b border-stone-200 dark:border-stone-800">
        <div className="mx-auto flex max-w-3xl items-center justify-between px-4 py-4">
          <h1 className="text-lg font-semibold tracking-tight">AI Journal</h1>
          <ServerStatus />
        </div>
      </header>
      <main id="main" className="mx-auto max-w-3xl px-4 py-8">
        <VaultGate>{(status) => <Journal status={status} />}</VaultGate>
      </main>
    </div>
  );
}

function Journal({ status }: { status: VaultStatus }) {
  const qc = useQueryClient();
  const [lockError, setLockError] = useState<string | null>(null);
  const path = usePath();
  const route = matchRoute(path);
  // Typing and clicking count as use; background polling does not.
  useActivityReporter(status.encrypted);
  // The journal was just opened or unlocked: text that could not be saved while it
  // was locked or the server was away is sent now, without waiting for the next retry.
  useEffect(() => resumeAll(), []);
  // Titles say where you are, never what you wrote.
  useEffect(() => {
    document.title = `${pageNames[route.name]} · AI Journal`;
  }, [route.name]);

  async function lock() {
    setLockError(null);
    try {
      await lockNow(qc);
    } catch (e) {
      setLockError(e instanceof Error ? e.message : "Could not lock.");
    }
  }

  const editing = route.name === "write" && route.entryId !== null;
  const here = (...names: Route["name"][]) => (names.includes(route.name) ? ("page" as const) : undefined);
  const writing = route.name === "new" || (route.name === "write" && !editing) ? ("page" as const) : undefined;
  return (
    <>
      {status.notice && (
        <p role="status" className="mb-4 rounded-md border border-amber-300 bg-amber-50 p-3 text-sm text-amber-950 dark:border-amber-800 dark:bg-amber-950 dark:text-amber-100">
          {status.notice}
        </p>
      )}
      <nav aria-label="Journal" className="mb-6 flex flex-wrap items-center gap-2">
        <NavLink to={paths.entries} current={editing ? "page" : here("entries", "entry", "edit")}>
          Entries
        </NavLink>
        <NavLink to={paths.newEntry} current={writing}>
          New entry
        </NavLink>
        <NavLink to={paths.mood} current={here("mood", "moodEdit")}>
          Mood
        </NavLink>
        <NavLink to={paths.security} current={here("security")}>
          Security
        </NavLink>
        {status.encrypted && (
          <Button onClick={() => void lock()} className="ml-auto">
            Lock now
          </Button>
        )}
      </nav>
      {lockError && (
        <p role="alert" className="mb-4 text-sm text-red-800 dark:text-red-200">
          {lockError}
        </p>
      )}
      <Page route={route} status={status} />
    </>
  );
}

const pageNames: Record<Route["name"], string> = {
  entries: "Entries",
  new: "New entry",
  write: "Editor",
  edit: "Editor",
  entry: "Entry",
  mood: "Mood",
  moodEdit: "Mood",
  security: "Security",
  notfound: "Not found",
};

function Page({ route, status }: { route: Route; status: VaultStatus }) {
  switch (route.name) {
    case "entries":
      return <EntryListPage />;
    case "new":
      return <NewEntryPage />;
    case "write":
      return <EditorPage draftId={route.draftId} entryId={route.entryId} />;
    case "edit":
      return <EditStartPage entryId={route.entryId} />;
    case "entry":
      return <EntryViewPage key={route.id} id={route.id} />;
    case "mood":
      return <MoodPage />;
    case "moodEdit":
      return <MoodEditPage id={route.id} />;
    case "security":
      return <Security status={status} />;
    case "notfound":
      return (
        <div className="space-y-3">
          <PageTitle>Page not found</PageTitle>
          <Link to={paths.entries} className="underline">
            Back to entries
          </Link>
        </div>
      );
  }
}

function NavLink({ to, current, children }: { to: string; current?: "page"; children: string }) {
  return (
    <Link
      to={to}
      aria-current={current}
      className="rounded-md border border-stone-300 px-3 py-1.5 text-sm font-medium hover:bg-stone-100 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-indigo-700 aria-[current=page]:bg-stone-200 dark:border-stone-700 dark:hover:bg-stone-900 dark:focus-visible:outline-indigo-400 dark:aria-[current=page]:bg-stone-800"
    >
      {children}
    </Link>
  );
}

const statusLabels: Record<VaultState, string> = {
  needs_setup: "Journal not set up",
  locked: "Journal locked",
  open: "Journal open",
  working: "Working",
  problem: "Needs attention",
};

// Uses the same status as the page below it, so the two never disagree.
function ServerStatus() {
  const { data, isError } = useVaultStatus();

  let label = "Checking server";
  let dot = "bg-stone-400";
  if (isError) {
    label = "Server unreachable";
    dot = "bg-red-600 dark:bg-red-500";
  } else if (data) {
    label = statusLabels[data.state];
    dot = data.state === "open" ? "bg-emerald-600 dark:bg-emerald-500" : "bg-amber-500";
  }

  // The text carries the meaning; the dot is decoration.
  return (
    <p role="status" className="flex items-center gap-2 text-sm text-stone-700 dark:text-stone-300">
      <span aria-hidden="true" className={`h-2.5 w-2.5 rounded-full ${dot}`} />
      {label}
    </p>
  );
}
