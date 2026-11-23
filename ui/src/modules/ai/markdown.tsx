import { Link } from "@tanstack/react-router";
import type { ReactNode } from "react";

/*
 * The assistant answers in Markdown. This shows the part of it answers use,
 * paragraphs, headings, lists, code, emphasis and links, as React elements,
 * never as HTML, so nothing in an answer can run in the panel. Links to the
 * panel's own pages open in place; links elsewhere open in a new tab; any
 * other kind of link stays text.
 */

const inline = /(`[^`\n]+`)|(\*\*[^*\n]+\*\*)|(\[[^\]\n]+\]\([^)\s]+\))|(\*[^*\s][^*\n]*\*)/g;

/** Where a link may go: the panel's own pages, or web pages. */
export function safeHref(href: string): { internal: boolean; href: string } | null {
  // Browsers read a backslash as a slash and drop tabs and line breaks, so
  // "/\evil.example" would look like a page of the panel and leave it.
  if (/[\\\s\p{Cc}]/u.test(href)) {
    return null;
  }
  if (href.startsWith("/") && !href.startsWith("//")) {
    return { internal: true, href };
  }
  if (/^https?:\/\//i.test(href)) {
    return { internal: false, href };
  }
  return null;
}

const linkClass = "text-primary underline underline-offset-2";

function renderInline(text: string, key: string): ReactNode[] {
  const out: ReactNode[] = [];
  let at = 0;
  for (const match of text.matchAll(inline)) {
    const start = match.index ?? 0;
    if (start > at) {
      out.push(text.slice(at, start));
    }
    const token = match[0];
    const k = `${key}.${start}`;
    if (match[1]) {
      out.push(
        <code key={k} className="rounded bg-muted px-1 font-mono text-xs" translate="no">
          {token.slice(1, -1)}
        </code>,
      );
    } else if (match[2]) {
      out.push(<strong key={k}>{renderInline(token.slice(2, -2), k)}</strong>);
    } else if (match[3]) {
      const cut = token.indexOf("](");
      const label = token.slice(1, cut);
      const target = safeHref(token.slice(cut + 2, -1));
      if (!target) {
        out.push(label);
      } else if (target.internal) {
        out.push(
          <Link key={k} to={target.href} className={linkClass}>
            {renderInline(label, k)}
          </Link>,
        );
      } else {
        out.push(
          <a
            key={k}
            href={target.href}
            target="_blank"
            rel="noreferrer noopener"
            className={linkClass}
          >
            {renderInline(label, k)}
          </a>,
        );
      }
    } else {
      out.push(<em key={k}>{renderInline(token.slice(1, -1), k)}</em>);
    }
    at = start + token.length;
  }
  if (at < text.length) {
    out.push(text.slice(at));
  }
  return out;
}

/** A line of a list, with the line it starts at. */
interface Item {
  line: number;
  text: string;
}

/** A block of an answer, with the line it starts at. */
export type Block =
  | { type: "p" | "h" | "code"; line: number; text: string }
  | { type: "ul" | "ol"; line: number; items: Item[] };

/** Splits Markdown into its blocks. */
export function blocks(source: string): Block[] {
  const out: Block[] = [];
  const lines = source.replace(/\r\n/g, "\n").split("\n");
  let paragraph: string[] = [];
  let start = 0;
  const flush = () => {
    if (paragraph.length > 0) {
      out.push({ type: "p", line: start, text: paragraph.join("\n") });
      paragraph = [];
    }
  };
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i] ?? "";
    if (line.trimStart().startsWith("```")) {
      flush();
      const from = i;
      const code: string[] = [];
      i++;
      while (i < lines.length && !(lines[i] ?? "").trimStart().startsWith("```")) {
        code.push(lines[i] ?? "");
        i++;
      }
      out.push({ type: "code", line: from, text: code.join("\n") });
      continue;
    }
    const heading = /^#{1,6}\s+(.*)$/.exec(line);
    if (heading) {
      flush();
      out.push({ type: "h", line: i, text: heading[1] ?? "" });
      continue;
    }
    const bullet = /^\s*[-*+]\s+(.*)$/.exec(line);
    const numbered = /^\s*\d+[.)]\s+(.*)$/.exec(line);
    const item = bullet ?? numbered;
    if (item) {
      flush();
      const type = bullet ? "ul" : "ol";
      const last = out[out.length - 1];
      const entry = { line: i, text: item[1] ?? "" };
      if (last && last.type === type) {
        last.items.push(entry);
      } else {
        out.push({ type, line: i, items: [entry] });
      }
      continue;
    }
    if (line.trim() === "") {
      flush();
      continue;
    }
    if (paragraph.length === 0) {
      start = i;
    }
    paragraph.push(line);
  }
  flush();
  return out;
}

function renderBlock(block: Block): ReactNode {
  const key = `l${block.line}`;
  switch (block.type) {
    case "h":
      return (
        <p key={key} className="font-semibold">
          {renderInline(block.text, key)}
        </p>
      );
    case "code":
      return (
        <pre
          key={key}
          className="overflow-x-auto rounded-md bg-muted p-2 font-mono text-xs leading-snug"
        >
          <code>{block.text}</code>
        </pre>
      );
    case "ul":
    case "ol": {
      const List = block.type;
      return (
        <List key={key} className={block.type === "ul" ? "list-disc ps-5" : "list-decimal ps-5"}>
          {block.items.map((item) => (
            <li key={`l${item.line}`}>{renderInline(item.text, `l${item.line}`)}</li>
          ))}
        </List>
      );
    }
    default:
      return (
        <p key={key} className="whitespace-pre-wrap">
          {renderInline(block.text, key)}
        </p>
      );
  }
}

/** An answer's Markdown, shown safely. */
export function Markdown({ text }: { text: string }) {
  return (
    <div className="flex flex-col gap-2 break-words text-sm leading-relaxed">
      {blocks(text).map(renderBlock)}
    </div>
  );
}
