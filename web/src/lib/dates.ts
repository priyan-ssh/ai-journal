const pad = (n: number) => String(n).padStart(2, "0");

/** The owner's calendar date, as YYYY-MM-DD. Not the UTC date: late evening must not become tomorrow. */
export function localDate(d: Date = new Date()): string {
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}`;
}

/**
 * Minutes east of UTC, which is what the server stores (+330 for India).
 * JavaScript's getTimezoneOffset has the opposite sign, so it is negated.
 */
export function tzOffsetMin(d: Date = new Date()): number {
  const v = -d.getTimezoneOffset();
  return v === 0 ? 0 : v; // not -0
}

/** A stored calendar date shown without any time zone shift. */
export function formatDate(d: string, opts: Intl.DateTimeFormatOptions = { year: "numeric", month: "short", day: "numeric" }): string {
  const [y, m, day] = d.split("-").map(Number);
  if (!y || !m || !day) return d;
  return new Date(y, m - 1, day).toLocaleDateString(undefined, opts);
}

/** A stored UTC timestamp shown in the owner's local time. */
export function formatInstant(ts: string, opts: Intl.DateTimeFormatOptions = { dateStyle: "medium", timeStyle: "short" }): string {
  const d = new Date(ts);
  return Number.isNaN(d.getTime()) ? ts : d.toLocaleString(undefined, opts);
}

/** A photo's own date and time ("2024-07-14T20:30:05", no zone) as written, with no shift. */
export function formatLocal(ts: string, opts: Intl.DateTimeFormatOptions = { dateStyle: "medium", timeStyle: "short" }): string {
  const m = ts.match(/^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})/);
  if (!m) return ts;
  const [y, mo, d, h, mi] = m.slice(1).map(Number) as [number, number, number, number, number];
  return new Date(y, mo - 1, d, h, mi).toLocaleString(undefined, opts);
}
