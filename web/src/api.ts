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
  photo_count: number;
};

export type DraftSummary = {
  id: string;
  entry_id: string | null;
  title: string;
  snippet: string;
  entry_date: string;
  seq: number;
  updated_at: string;
  photo_count: number;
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
/** A draft with photos is only deleted when withPhotos says the owner agreed to losing them. */
export const deleteDraft = (id: string, withPhotos = false) =>
  request<void>(`/api/drafts/${id}${withPhotos ? "?photos=delete" : ""}`, { method: "DELETE" });
/** keepalive lets the request finish while the page closes; browsers allow at most 64 KiB of it. */
export const putDraft = (id: string, body: DraftBody, keepalive = false) =>
  request<{ draft: Draft; applied: boolean }>(`/api/drafts/${id}`, { method: "PUT", body: JSON.stringify(body), keepalive });
export const publishDraft = (id: string, body: DraftBody & { new_entry_id?: string }) =>
  request<Entry>(`/api/drafts/${id}/publish`, { method: "POST", body: JSON.stringify(body) });

// Photos. The location itself never reaches the page: only whether one is stored.

export type Photo = {
  id: string;
  entry_id: string | null;
  draft_id: string | null;
  mime: string;
  width: number;
  height: number;
  size: number;
  /** The camera's own clock, as written: no time zone. */
  taken_local: string | null;
  has_location: boolean;
  created_at: string;
};

/** Photos hang on an entry, or, until a new entry is saved, on its draft. */
export type PhotoTarget = { entry_id: string } | { draft_id: string };
export type Duplicate = { id: string; entry_id: string | null; draft_id: string | null; exact: boolean };
export type PhotoKind = "original" | "screen" | "thumb";

export const listPhotos = (t: PhotoTarget) => {
  const q = new URLSearchParams(t);
  return request<{ photos: Photo[] }>(`/api/media?${q}`);
};
export const deletePhoto = (id: string) => request<void>(`/api/media/${id}`, { method: "DELETE" });
export const removeLocation = (id: string) => request<void>(`/api/media/${id}/location`, { method: "DELETE" });

async function failure(status: number, text: string): Promise<ApiError> {
  let body: { error?: { code?: string; message?: string } } | null = null;
  try {
    body = JSON.parse(text);
  } catch {
    // not JSON
  }
  return new ApiError(status, body?.error?.code ?? "unknown", body?.error?.message ?? `Request failed (${status}).`);
}

/**
 * The picture itself. It is fetched with the app's own request, not by an img
 * tag, so a missing or damaged file shows the server's message, and the bytes
 * are only ever held as a blob that the page can revoke.
 */
export async function fetchPhoto(id: string, kind: PhotoKind, signal?: AbortSignal): Promise<Blob> {
  let res: Response;
  try {
    res = await fetch(`/api/media/${id}${kind === "original" ? "" : `/${kind}`}`, { credentials: "same-origin", cache: "no-store", signal });
  } catch (e) {
    if (e instanceof DOMException && e.name === "AbortError") throw e;
    throw new ApiError(0, "unreachable", "Cannot reach the journal server.");
  }
  if (!res.ok) throw await failure(res.status, await res.text().catch(() => ""));
  return res.blob();
}

/** The raw file as the body, with progress. The browser's own file name and type are not sent. */
export function uploadPhoto(
  id: string,
  target: PhotoTarget,
  file: Blob,
  onProgress: (fraction: number) => void,
  signal?: AbortSignal,
): Promise<{ photo: Photo; duplicates: Duplicate[] }> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open("POST", `/api/media?${new URLSearchParams({ id, ...target })}`);
    xhr.setRequestHeader("X-AI-Journal", "1");
    xhr.setRequestHeader("Content-Type", "application/octet-stream");
    xhr.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total);
    xhr.onload = async () => {
      if (xhr.status >= 200 && xhr.status < 300) {
        try {
          return resolve(JSON.parse(xhr.responseText));
        } catch {
          // fall through to the error below
        }
      }
      reject(await failure(xhr.status, xhr.responseText));
    };
    xhr.onerror = xhr.ontimeout = () => reject(new ApiError(0, "unreachable", "Cannot reach the journal server."));
    xhr.onabort = () => reject(new DOMException("aborted", "AbortError"));
    signal?.addEventListener("abort", () => xhr.abort(), { once: true });
    xhr.send(file);
  });
}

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
