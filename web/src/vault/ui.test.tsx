import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { Button } from "./ui";

describe("buttons that choose one of a group", () => {
  it("show which is chosen, in light and dark, like the navigation does", () => {
    const html = renderToStaticMarkup(
      <Button variant="secondary" aria-pressed={true}>
        Write
      </Button>,
    );
    expect(html).toContain('aria-pressed="true"');
    expect(html).toContain("aria-pressed:bg-stone-200");
    expect(html).toContain("dark:aria-pressed:bg-stone-800");
  });
});
