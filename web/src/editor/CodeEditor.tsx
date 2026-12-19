import { defaultKeymap, history, historyKeymap } from "@codemirror/commands";
import { markdown } from "@codemirror/lang-markdown";
import { HighlightStyle, syntaxHighlighting } from "@codemirror/language";
import { EditorState } from "@codemirror/state";
import { drawSelection, EditorView, keymap } from "@codemirror/view";
import { tags } from "@lezer/highlight";
import { useEffect, useRef } from "react";

// The page's policy has no 'unsafe-inline' for styles, and CodeMirror adds
// <style> elements to the document. In a shadow root it does not: style-mod
// then uses a constructable stylesheet (adoptedStyleSheets), which the policy
// does not govern. So the editor lives in a shadow root, and its look comes from
// CSS variables (defined in index.css, which inherit into the shadow tree).
const theme = EditorView.theme({
  "&": { backgroundColor: "var(--editor-bg)", color: "var(--editor-fg)", minHeight: "22rem", fontSize: "1rem" },
  "&.cm-focused": { outline: "2px solid var(--editor-focus)", outlineOffset: "2px" },
  ".cm-scroller": { fontFamily: "ui-sans-serif, system-ui, sans-serif", lineHeight: "1.65" },
  ".cm-content": { padding: "0.75rem", caretColor: "var(--editor-fg)" },
  ".cm-cursor": { borderLeftColor: "var(--editor-fg)" },
  ".cm-selectionBackground": { backgroundColor: "var(--editor-sel)" },
  "&.cm-focused .cm-selectionBackground": { backgroundColor: "var(--editor-sel)" },
});

const highlight = HighlightStyle.define([
  { tag: tags.heading, fontWeight: "700" },
  { tag: tags.strong, fontWeight: "700" },
  { tag: tags.emphasis, fontStyle: "italic" },
  { tag: tags.strikethrough, textDecoration: "line-through" },
  { tag: [tags.link, tags.url], color: "var(--editor-link)" },
  { tag: tags.monospace, fontFamily: "ui-monospace, monospace", color: "var(--editor-muted)" },
  { tag: [tags.quote, tags.processingInstruction, tags.meta, tags.contentSeparator], color: "var(--editor-muted)" },
]);

type Props = {
  initial: string;
  /** Changes when the text is replaced from outside (e.g. "use the other version"). */
  replaceToken: number;
  replaceWith: () => string;
  label: string;
  onChange: (text: string) => void;
  onBlur: () => void;
  onSave: () => void;
};

export function CodeEditor(props: Props) {
  const host = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const latest = useRef(props);
  latest.current = props;

  useEffect(() => {
    const el = host.current;
    if (!el) return;
    const shadow = el.shadowRoot ?? el.attachShadow({ mode: "open" });
    shadow.replaceChildren();
    const mount = document.createElement("div");
    shadow.append(mount);
    const v = new EditorView({
      parent: mount,
      root: shadow,
      state: EditorState.create({
        doc: latest.current.initial,
        extensions: [
          history(),
          drawSelection(),
          // No Tab binding: Tab must leave the editor, or keyboard users get stuck.
          keymap.of([
            { key: "Mod-s", preventDefault: true, run: () => (latest.current.onSave(), true) },
            ...defaultKeymap,
            ...historyKeymap,
          ]),
          markdown(),
          syntaxHighlighting(highlight),
          EditorView.lineWrapping,
          theme,
          EditorView.contentAttributes.of({ "aria-label": latest.current.label, "aria-multiline": "true" }),
          EditorView.updateListener.of((u) => {
            if (u.docChanged) latest.current.onChange(u.state.doc.toString());
          }),
          EditorView.domEventHandlers({ blur: () => void latest.current.onBlur() }),
        ],
      }),
    });
    view.current = v;
    return () => {
      v.destroy();
      view.current = null;
    };
  }, []);

  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    const v = view.current;
    if (v) v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: latest.current.replaceWith() } });
  }, [props.replaceToken]);

  return <div ref={host} className="overflow-hidden rounded-md border border-stone-300 dark:border-stone-700" />;
}
