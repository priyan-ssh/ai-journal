import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { Markdown, safeUrl } from "./Markdown";

const html = (md: string) => renderToStaticMarkup(<Markdown>{md}</Markdown>);

const TAGS = new Set(["div", "p", "h1", "h2", "h3", "h4", "h5", "h6", "em", "strong", "code", "pre", "ul", "ol", "li", "blockquote", "a", "br", "hr", "span"]);
const ATTRS = new Set(["class", "href", "target", "rel"]);

/**
 * Looks at the real tags only (typed "<" is escaped to &lt;, so text that
 * merely looks like HTML is not mistaken for it): every tag and attribute must
 * be on a short list, and every link must be safe.
 */
function assertSafe(out: string) {
  for (const tag of out.match(/<[a-zA-Z][^>]*>/g) ?? []) {
    const name = tag.match(/^<([a-zA-Z0-9]+)/)![1]!.toLowerCase();
    expect(TAGS, `tag ${tag}`).toContain(name);
    for (const m of tag.replace(/="[^"]*"/g, "").matchAll(/\s([a-zA-Z-]+)/g)) expect(ATTRS, `attribute in ${tag}`).toContain(m[1]);
  }
  for (const m of out.matchAll(/<a\b[^>]*>/g)) {
    expect(m[0]).toContain('rel="noopener noreferrer"');
    expect(m[0]).toContain('target="_blank"');
    expect(m[0].match(/href="([^"]*)"/)?.[1]).toMatch(/^(https?:|mailto:)/i);
  }
}

describe("markdown rendering", () => {
  it("renders ordinary markdown", () => {
    const out = html("# Title\n\nSome *emphasis*, **bold** and `code`.\n\n- one\n- two\n\n> quote");
    expect(out).toContain("<h1>Title</h1>");
    expect(out).toContain("<em>emphasis</em>");
    expect(out).toContain("<strong>bold</strong>");
    expect(out).toContain("<li>two</li>");
    expect(out).toContain("<blockquote>");
  });

  it("does not render raw HTML; it shows as the typed text", () => {
    const out = html('<script>alert(1)</script>\n\n<img src=x onerror=alert(1)>\n\n<b onclick="x()">bold</b>\n\n<iframe src="https://evil.example"></iframe>');
    assertSafe(out);
    expect(out).toContain("&lt;script&gt;");
  });

  it.each([
    ["javascript url", "[x](javascript:alert(1))"],
    ["JavaScript mixed case", "[x](JaVaScRiPt:alert(1))"],
    ["tab inside scheme", "[x](java\tscript:alert(1))"],
    ["entity in scheme", "[x](jav&#x09;ascript:alert(1))"],
    ["entity colon", "[x](javascript&colon;alert(1))"],
    ["encoded scheme", "[x](%6aavascript:alert(1))"],
    ["leading whitespace", "[x]( javascript:alert(1))"],
    ["control chars", "[x](\u0001javascript:alert(1))"],
    ["data url", "[x](data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==)"],
    ["vbscript", "[x](vbscript:msgbox(1))"],
    ["file url", "[x](file:///etc/passwd)"],
    ["ftp", "[x](ftp://example.com/a)"],
    ["relative path", "[x](/api/entries)"],
    ["protocol-relative", "[x](//evil.example/a)"],
    ["fragment", "[x](#top)"],
    ["reference link", "[x][r]\n\n[r]: javascript:alert(1)"],
    ["autolink javascript", "<javascript:alert(1)>"],
    ["html anchor", '<a href="javascript:alert(1)">x</a>'],
    ["nested in emphasis", "*[**x**](javascript:alert(1))*"],
    ["image javascript", "![x](javascript:alert(1))"],
    ["image data", "![x](data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=)"],
    ["image onerror in alt", '![" onerror="alert(1)](https://example.com/a.png)'],
    ["quote break out of href", '[x](https://example.com/" onmouseover="alert(1))'],
  ])("is safe against %s", (_name, md) => {
    assertSafe(html(md));
  });

  it("keeps http, https and mailto links, with noopener and noreferrer", () => {
    const out = html("[a](https://example.com/a?b=1) [b](http://example.com) [c](mailto:me@example.com)");
    assertSafe(out);
    expect(out.match(/<a /g)).toHaveLength(3);
    expect(out).toContain('href="https://example.com/a?b=1"');
  });

  it("turns unsafe links into plain text", () => {
    const out = html("[click me](javascript:alert(1))");
    expect(out).not.toContain("<a ");
    expect(out).toContain("click me");
  });

  it("never loads a remote image: it becomes a link", () => {
    const out = html("![a cat](https://tracker.example/pixel.png?id=1)");
    assertSafe(out);
    expect(out).not.toContain("<img");
    expect(out).toContain("[image: a cat]");
    expect(out).toContain('href="https://tracker.example/pixel.png?id=1"');
  });

  it("shows an image with an unsafe address as text only", () => {
    const out = html("![alt text](javascript:alert(1))");
    assertSafe(out);
    expect(out).toContain("[image: alt text]");
    expect(out).not.toContain("<a ");
  });

  it("survives a pile of odd input", () => {
    const nasty = "<<script>script>alert(1)<</script>/script>\n`<img src=x onerror=1>`\n&lt;script&gt;\n" + "[".repeat(500) + "](".repeat(200);
    assertSafe(html(nasty));
  });
});

describe("safeUrl", () => {
  it("accepts only absolute http, https and mailto", () => {
    expect(safeUrl("https://example.com")).toBe("https://example.com/");
    expect(safeUrl("mailto:a@b.c")).toBe("mailto:a@b.c");
    for (const bad of ["", undefined, "javascript:1", "data:text/plain,x", "/a", "//a.b", "a.b", "java\nscript:1", "blob:https://a.b/x"]) {
      expect(safeUrl(bad)).toBeNull();
    }
  });
});
