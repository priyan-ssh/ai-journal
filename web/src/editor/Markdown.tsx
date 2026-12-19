import ReactMarkdown from "react-markdown";

/**
 * The only addresses a link may have. Anything else (javascript:, data:, file:,
 * relative paths, protocol-relative //host) is shown as plain text. The URL
 * parser removes the tabs and newlines browsers ignore, so "java\tscript:" is
 * caught too.
 */
export function safeUrl(url: string | undefined): string | null {
  if (!url) return null;
  try {
    const u = new URL(url);
    return ["http:", "https:", "mailto:"].includes(u.protocol) ? u.href : null;
  } catch {
    return null;
  }
}

/**
 * Markdown as safe React elements. Raw HTML in the text is not parsed: it shows
 * as the text that was typed. Remote images are never loaded, because fetching
 * one would tell that server that, and when, this entry was read; they show as
 * links instead.
 */
export function Markdown({ children }: { children: string }) {
  return (
    <div className="md">
      <ReactMarkdown
        urlTransform={(u) => safeUrl(u) ?? ""}
        components={{
          a({ href, children }) {
            const url = safeUrl(href);
            if (!url) return <span>{children}</span>;
            return (
              <a href={url} target="_blank" rel="noopener noreferrer">
                {children}
              </a>
            );
          },
          img({ src, alt }) {
            const url = safeUrl(typeof src === "string" ? src : undefined);
            const label = `[image: ${alt || "no description"}]`;
            if (!url || url.startsWith("mailto:")) return <span>{label}</span>;
            return (
              <a href={url} target="_blank" rel="noopener noreferrer">
                {label} (not loaded; open the link to see it)
              </a>
            );
          },
        }}
      >
        {children}
      </ReactMarkdown>
    </div>
  );
}

