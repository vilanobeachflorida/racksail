import { ArrowUp, Square } from "lucide-react";
import { type KeyboardEvent, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { useResourceSearch } from "@/app/screens/search/api";
import { Button } from "@/design/components/ui/button";
import { Textarea } from "@/design/components/ui/input";
import { m } from "./ids";

/** A resource the message @-mentions, by the name it shows in the text. */
export interface Mention {
  id: string;
  title: string;
}

/** The dock's slash commands, with what each does. */
export const commands = [
  { name: "explain", description: m("ai.slash.explain") },
  { name: "fix", description: m("ai.slash.fix") },
  { name: "logs", description: m("ai.slash.logs") },
  { name: "index", description: m("ai.slash.index") },
  { name: "diagnose", description: m("ai.slash.diagnose") },
  { name: "docs", description: m("ai.slash.docs") },
  { name: "new", description: m("ai.slash.new") },
  { name: "mode", description: m("ai.slash.mode") },
  { name: "model", description: m("ai.slash.model") },
  { name: "help", description: m("ai.slash.help") },
] as const;

const typeId = /@([a-z][a-z0-9]*_[0-9a-z]{26})\b/g;

/** The resources a message mentions: those picked from the list whose names it still has, and IDs written out. */
export function mentionsOf(text: string, picked: readonly Mention[]): string[] {
  const ids = new Set<string>();
  for (const p of picked) {
    if (text.includes(`@${p.title}`)) {
      ids.add(p.id);
    }
  }
  for (const match of text.matchAll(typeId)) {
    if (match[1]) {
      ids.add(match[1]);
    }
  }
  return [...ids].slice(0, 20);
}

/** The @word being typed at the caret, if any. */
function mentionAt(text: string, caret: number): { start: number; query: string } | null {
  const before = text.slice(0, caret);
  const match = /(^|\s)@([^\s@]*)$/.exec(before);
  if (!match) {
    return null;
  }
  const query = match[2] ?? "";
  return { start: caret - query.length - 1, query };
}

/**
 * Where a message is written: Enter sends it and Shift+Enter starts a new
 * line; / offers the slash commands and @ the resources to mention.
 */
export function Composer({
  running,
  disabled,
  onSend,
  onStop,
}: {
  running: boolean;
  disabled: boolean;
  onSend: (text: string, mentions: string[]) => void;
  onStop: () => void;
}) {
  const intl = useIntl();
  const [text, setText] = useState("");
  const [caret, setCaret] = useState(0);
  const [picked, setPicked] = useState<Mention[]>([]);
  const input = useRef<HTMLTextAreaElement>(null);
  const mention = mentionAt(text, caret);
  const search = useResourceSearch(mention && mention.query.length >= 2 ? mention.query : "", 6);
  const results = mention && mention.query.length >= 2 ? (search.data?.results ?? []) : [];
  const slash = /^\/(\S*)$/.exec(text);
  const suggestions = slash ? commands.filter((c) => c.name.startsWith(slash[1] ?? "")) : [];

  const send = () => {
    const trimmed = text.trim();
    if (trimmed === "" || disabled) {
      return;
    }
    onSend(trimmed, mentionsOf(trimmed, picked));
    setText("");
    setPicked([]);
  };
  const pick = (id: string, title: string) => {
    if (!mention) {
      return;
    }
    const next = `${text.slice(0, mention.start)}@${title} ${text.slice(caret)}`;
    setText(next);
    setPicked((p) => [...p.filter((x) => x.id !== id), { id, title }]);
    const at = mention.start + title.length + 2;
    setCaret(at);
    requestAnimationFrame(() => {
      input.current?.focus();
      input.current?.setSelectionRange(at, at);
    });
  };
  const complete = (name: string) => {
    setText(`/${name} `);
    input.current?.focus();
  };
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      send();
    } else if (e.key === "Tab" && suggestions[0] && !e.shiftKey) {
      e.preventDefault();
      complete(suggestions[0].name);
    } else if (e.key === "Tab" && results[0] && !e.shiftKey) {
      e.preventDefault();
      pick(results[0].id, results[0].title);
    }
  };

  return (
    <div className="relative flex flex-col gap-2">
      {suggestions.length > 0 ? (
        <ul
          aria-label={intl.formatMessage(m("ai.composer.commands"))}
          className="flex flex-col rounded-md border border-border bg-popover p-1 text-sm shadow-sm"
        >
          {suggestions.map((c) => (
            <li key={c.name}>
              <button
                type="button"
                className="flex w-full gap-2 rounded px-2 py-1 text-start hover:bg-accent focus-visible:focus-ring"
                onClick={() => complete(c.name)}
              >
                <span className="font-mono">/{c.name}</span>
                <span className="truncate text-muted-foreground">
                  {intl.formatMessage(c.description)}
                </span>
              </button>
            </li>
          ))}
        </ul>
      ) : null}
      {results.length > 0 ? (
        <ul
          aria-label={intl.formatMessage(m("ai.composer.mentions"))}
          className="flex flex-col rounded-md border border-border bg-popover p-1 text-sm shadow-sm"
        >
          {results.map((r) => (
            <li key={r.id}>
              <button
                type="button"
                className="flex w-full items-baseline gap-2 rounded px-2 py-1 text-start hover:bg-accent focus-visible:focus-ring"
                onClick={() => pick(r.id, r.title)}
              >
                <span>@{r.title}</span>
                <span className="truncate text-muted-foreground text-xs">{r.kind}</span>
              </button>
            </li>
          ))}
        </ul>
      ) : null}
      <div className="flex items-end gap-2">
        <Textarea
          ref={input}
          value={text}
          rows={2}
          aria-label={intl.formatMessage(m("ai.composer.label"))}
          placeholder={intl.formatMessage(m("ai.composer.placeholder"))}
          className="max-h-40 min-h-16 flex-1 resize-none"
          onChange={(e) => {
            setText(e.target.value);
            setCaret(e.target.selectionStart ?? e.target.value.length);
          }}
          onSelect={(e) => setCaret(e.currentTarget.selectionStart ?? 0)}
          onKeyDown={onKeyDown}
        />
        {running ? (
          <Button
            size="icon"
            variant="outline"
            aria-label={intl.formatMessage(m("ai.stop"))}
            onClick={onStop}
          >
            <Square aria-hidden="true" />
          </Button>
        ) : (
          <Button
            size="icon"
            aria-label={intl.formatMessage(m("ai.send"))}
            onClick={send}
            disabled={disabled || text.trim() === ""}
          >
            <ArrowUp aria-hidden="true" />
          </Button>
        )}
      </div>
    </div>
  );
}
