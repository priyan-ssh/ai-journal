import type { ReactNode } from "react";
import type { VaultStatus } from "../api";
import { Setup } from "./Setup";
import { useVaultStatus } from "./session";
import { Unlock } from "./Unlock";
import { Button, Panel } from "./ui";

/**
 * Shows the journal only while the vault is open or was last seen open and the
 * server is merely out of reach. When the vault is locked, the children are not
 * rendered, so no journal text stays on the screen.
 */
export function VaultGate({ children }: { children: (status: VaultStatus) => ReactNode }) {
  const { data, error, isPending, refetch, isRefetching } = useVaultStatus();

  if (isPending) {
    return (
      <p role="status" className="text-sm text-stone-600 dark:text-stone-400">
        Checking your journal…
      </p>
    );
  }
  // The server went away while the journal was open: the page stays as it is, so
  // an editor keeps its text and goes on trying to save. The header says the
  // server is unreachable. Only a journal that was never seen open shows the panel.
  const wasOpen = data?.state === "open";
  if ((error && !wasOpen) || !data) {
    return (
      <Panel title="Cannot reach the journal server">
        <p className="text-sm">{error?.message ?? "No answer."}</p>
        <Button onClick={() => void refetch()} disabled={isRefetching}>
          Try again
        </Button>
      </Panel>
    );
  }

  switch (data.state) {
    case "needs_setup":
      return <Setup status={data} />;
    case "locked":
      return <Unlock status={data} />;
    case "working":
      return (
        <Panel title="Working on your journal">
          <p role="status" className="text-sm">
            Locking or encrypting. This page updates when it is done.
          </p>
        </Panel>
      );
    case "problem":
      return (
        <Panel title="Your journal needs attention">
          <p role="alert" className="text-sm">
            {data.problem?.message}
          </p>
          <p className="text-sm text-stone-700 dark:text-stone-300">
            Nothing has been changed or deleted. After you fix it, check again; no restart is needed.
          </p>
          <Button onClick={() => void refetch()} disabled={isRefetching}>
            {isRefetching ? "Checking…" : "Check again"}
          </Button>
        </Panel>
      );
    case "open":
      return <>{children(data)}</>;
  }
}
