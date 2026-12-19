// Every request goes to this page's own server, under /api.

export type Health = { status: "ok"; locked: boolean };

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
  return (await res.json()) as T;
}

export const getHealth = () => request<Health>("/api/health");

export const listEntries = (cursor?: string | null) =>
  request<EntryPage>(`/api/entries?limit=30${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ""}`);
