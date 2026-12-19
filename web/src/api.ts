// Every request goes to this page's own server, under /api.

export type EntrySummary = {
  id: string;
  title: string;
  snippet: string;
  entry_date: string;
  created_at: string;
  updated_at: string;
};

export type EntryPage = { entries: EntrySummary[]; next_cursor: string | null };

export type Entry = {
  id: string;
  title: string;
  content: string;
  entry_date: string;
  created_at: string;
  updated_at: string;
  tz_offset_min: number | null;
};

export type Draft = {
  id: string;
  entry_id: string | null;
  title: string;
  content: string;
  entry_date: string;
  tz_offset_min: number | null;
  base_updated_at: string | null;
  editor_id: string;
  seq: number;
  updated_at: string;
};

export type DraftSummary = {
  id: string;
  entry_id: string | null;
  title: string;
  snippet: string;
  entry_date: string;
  seq: number;
  updated_at: string;
};

/** What the editor sends for every autosave and for a publish. */
export type DraftBody = {
  entry_id?: string;
  title: string;
  content: string;
  entry_date: string;
  tz_offset_min: number;
  base_updated_at?: string;
  editor_id: string;
  seq: number;
  takeover?: boolean;
};

export type Mood = {
  id: string;
  logged_at: string;
  tz_offset_min: number | null;
  score: number;
  emotions: string[];
  energy: number | null;
  sleep_hours: number | null;
  entry_id: string | null;
  note: string;
};

export type MoodInput = {
  id?: string;
  logged_at?: string;
  tz_offset_min?: number;
  score: number;
  emotions: string[];
  energy?: number;
  sleep_hours?: number;
  entry_id?: string;
  note: string;
};

export class ApiError extends Error {
  readonly code: string;
  readonly status: number;
  constructor(status: number, code: string, message: string) {
    super(message);
    this.status = status;
    this.code = code;
  }
}

async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const method = init?.method ?? "GET";
  const headers = new Headers(init?.headers);
  if (method !== "GET") {
    // The server refuses writes without this, so other websites cannot make them.
    headers.set("X-AI-Journal", "1");
    headers.set("Content-Type", "application/json");
  }
  let res: Response;
  try {
    res = await fetch(path, { ...init, method, headers, credentials: "same-origin", cache: "no-store" });
  } catch {
    throw new ApiError(0, "unreachable", "Cannot reach the journal server.");
  }
  if (!res.ok) {
    const body = (await res.json().catch(() => null)) as { error?: { code?: string; message?: string } } | null;
    throw new ApiError(res.status, body?.error?.code ?? "unknown", body?.error?.message ?? `Request failed (${res.status}).`);
  }
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}

export const listEntries = (cursor?: string | null) =>
  request<EntryPage>(`/api/entries?limit=30${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`);
export const getEntry = (id: string) => request<Entry>(`/api/entries/${id}`);
export const deleteEntry = (id: string) => request<void>(`/api/entries/${id}`, { method: "DELETE" });

export const listDrafts = () => request<{ drafts: DraftSummary[] }>("/api/drafts");
export const getDraft = (id: string) => request<Draft>(`/api/drafts/${id}`);
export const deleteDraft = (id: string) => request<void>(`/api/drafts/${id}`, { method: "DELETE" });
/** keepalive lets the request finish while the page closes; browsers allow at most 64 KiB of it. */
export const putDraft = (id: string, body: DraftBody, keepalive = false) =>
  request<{ draft: Draft; applied: boolean }>(`/api/drafts/${id}`, { method: "PUT", body: JSON.stringify(body), keepalive });
export const publishDraft = (id: string, body: DraftBody & { new_entry_id?: string }) =>
  request<Entry>(`/api/drafts/${id}/publish`, { method: "POST", body: JSON.stringify(body) });

export const listMoods = (cursor?: string | null, entryId?: string) => {
  const q = new URLSearchParams({ limit: "30" });
  if (cursor) q.set("cursor", cursor);
  if (entryId) q.set("entry_id", entryId);
  return request<{ moods: Mood[]; next_cursor: string | null }>(`/api/mood?${q}`);
};
export const getMood = (id: string) => request<Mood>(`/api/mood/${id}`);
export const createMood = (m: MoodInput) => request<Mood>("/api/mood", { method: "POST", body: JSON.stringify(m) });
export const updateMood = (id: string, m: MoodInput) => request<Mood>(`/api/mood/${id}`, { method: "PUT", body: JSON.stringify(m) });
export const deleteMood = (id: string) => request<void>(`/api/mood/${id}`, { method: "DELETE" });

// Vault: encryption, locking and recovery. Secrets are sent in request bodies
// only, never in URLs, and are not kept anywhere by this module.

export type VaultState = "needs_setup" | "locked" | "open" | "problem" | "working";

export type VaultStatus = {
  state: VaultState;
  encrypted: boolean;
  problem?: { code: string; message: string };
  notice?: string;
  idle_timeout_seconds: number;
  min_passphrase_chars: number;
};

export type Begun = { token: string; recovery_key: string; confirm_groups: [number, number]; expires_in_seconds: number };

export type Confirmed = { status: VaultStatus; removed_copies: number; failed_removals: string[] | null };

const post = <T>(path: string, body?: unknown) =>
  request<T>(path, { method: "POST", body: JSON.stringify(body ?? {}) });

export const getVaultStatus = () => request<VaultStatus>("/api/vault/status");
export const setupPlain = () => post<VaultStatus>("/api/vault/setup", { mode: "plain" });
export const begin = (endpoint: "setup" | "encrypt", passphrase: string) =>
  post<Begun>(`/api/vault/${endpoint}`, { mode: "begin", passphrase });
export const confirm = (endpoint: "setup" | "encrypt", token: string, groups: string[]) =>
  post<Confirmed>(`/api/vault/${endpoint}`, { mode: "confirm", token, groups });
export const unlock = (secret: { passphrase: string } | { recovery_key: string }) =>
  post<VaultStatus>("/api/vault/unlock", secret);
export const lock = () => post<VaultStatus>("/api/vault/lock");
export const changePassphrase = (current: { current_passphrase: string } | { recovery_key: string }, newPassphrase: string) =>
  post<VaultStatus>("/api/vault/passphrase", { ...current, new_passphrase: newPassphrase });
export const sendActivity = () => post<void>("/api/vault/activity");
