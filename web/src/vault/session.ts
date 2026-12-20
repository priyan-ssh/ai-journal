import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useEffect } from "react";
import { getVaultStatus, lock, sendActivity, type VaultStatus } from "../api";
import { revokeAllPhotos } from "../photos/blobs";

export const vaultKey = ["vault", "status"] as const;

// Tabs tell each other that the vault changed. The message carries no data.
const channel = typeof BroadcastChannel === "undefined" ? null : new BroadcastChannel("ai-journal-vault");
export const notifyOtherTabs = () => channel?.postMessage("changed");

/** Everything cached for the journal goes. The vault status itself stays. */
export function forgetJournalData(qc: QueryClient) {
  revokeAllPhotos(); // pictures are held as blob: URLs; none may outlive the unlocked journal
  void qc.cancelQueries({ predicate: (q) => q.queryKey[0] !== "vault" });
  qc.removeQueries({ predicate: (q) => q.queryKey[0] !== "vault" });
}

export function applyStatus(qc: QueryClient, status: VaultStatus) {
  qc.setQueryData(vaultKey, status);
  if (status.state !== "open") forgetJournalData(qc);
  notifyOtherTabs();
}

const beforeLock = new Set<() => unknown>();

/**
 * Register work to finish before the journal locks, such as saving the open
 * draft. The editor calls this. It runs when the owner presses Lock, for at
 * most 3 seconds; an automatic lock cannot wait for the browser, so the editor
 * must also autosave on its own.
 */
export function onBeforeLock(fn: () => unknown): () => void {
  beforeLock.add(fn);
  return () => void beforeLock.delete(fn);
}

export async function lockNow(qc: QueryClient) {
  const work = Promise.allSettled([...beforeLock].map(async (fn) => fn()));
  await Promise.race([work, new Promise((r) => setTimeout(r, 3000))]);
  applyStatus(qc, await lock());
}

export function useVaultStatus() {
  const qc = useQueryClient();
  const query = useQuery({
    queryKey: vaultKey,
    queryFn: getVaultStatus,
    refetchInterval: 5000,
    refetchOnWindowFocus: true,
  });
  const state = query.data?.state;
  useEffect(() => {
    // Whatever is on screen when the journal locks disappears with it.
    if (state && state !== "open") forgetJournalData(qc);
  }, [state, qc]);
  useEffect(() => {
    if (!channel) return;
    const onMessage = () => void qc.invalidateQueries({ queryKey: vaultKey });
    channel.addEventListener("message", onMessage);
    return () => channel.removeEventListener("message", onMessage);
  }, [qc]);
  return query;
}

const ACTIVITY_EVERY_MS = 30_000;
let lastSent = 0;

/**
 * Tells the server the owner is really using the journal, so the idle timer
 * restarts. Polling does not call this. The editor can call it directly, but
 * it does not need to: keystrokes anywhere on the page already count.
 */
export function reportActivity() {
  const now = Date.now();
  if (now - lastSent < ACTIVITY_EVERY_MS) return;
  lastSent = now;
  sendActivity().catch(() => {
    lastSent = 0; // try again on the next input
  });
}

export function useActivityReporter(enabled: boolean) {
  useEffect(() => {
    if (!enabled) return;
    const events = ["keydown", "pointerdown", "wheel", "touchstart", "scroll"] as const;
    for (const e of events) window.addEventListener(e, reportActivity, { passive: true, capture: true });
    return () => {
      for (const e of events) window.removeEventListener(e, reportActivity, { capture: true });
    };
  }, [enabled]);
}
