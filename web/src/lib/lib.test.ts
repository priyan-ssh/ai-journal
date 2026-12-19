import { describe, expect, it } from "vitest";
import { localDate, tzOffsetMin } from "./dates";
import { uuidv7 } from "./ids";

describe("tzOffsetMin", () => {
  it("is minutes EAST of UTC: the opposite sign of getTimezoneOffset", () => {
    expect(tzOffsetMin({ getTimezoneOffset: () => -330 } as Date)).toBe(330); // India
    expect(tzOffsetMin({ getTimezoneOffset: () => 300 } as Date)).toBe(-300); // New York in winter
    expect(tzOffsetMin({ getTimezoneOffset: () => 0 } as Date)).toBe(0);
    expect(Object.is(tzOffsetMin({ getTimezoneOffset: () => 0 } as Date), 0)).toBe(true);
  });
});

describe("localDate", () => {
  it("is the calendar date on the clock, not the UTC date", () => {
    expect(localDate(new Date(2026, 11, 19, 23, 59))).toBe("2026-12-19");
    expect(localDate(new Date(2026, 0, 5, 0, 1))).toBe("2026-01-05");
  });
});

describe("uuidv7", () => {
  it("has the form the server accepts and sorts by time", () => {
    const a = uuidv7(1_800_000_000_000);
    const b = uuidv7(1_800_000_000_001);
    expect(a).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
    expect(a < b).toBe(true);
    expect(a.startsWith("01")).toBe(true);
  });
  it("is unique", () => {
    expect(new Set(Array.from({ length: 1000 }, () => uuidv7())).size).toBe(1000);
  });
});
