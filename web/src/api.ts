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
