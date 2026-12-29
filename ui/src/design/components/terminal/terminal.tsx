import "@xterm/xterm/css/xterm.css";
import "./terminal.css";
import { ArrowDown, ArrowLeft, ArrowRight, ArrowUp, X } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { useOptionalTheme } from "@/design/theme/provider";
import { useMediaQuery } from "@/lib/media";
import { cn } from "@/lib/utils";
import { words as m, useDesignIntl } from "../../words";
import { Button } from "../ui/button";
import { StatusDot } from "../ui/states";
import { endKeptTerminal, keepTerminal, keptTerminal } from "./kept";
import { type Asked, type LiveState, LiveTerminal, type TerminalKey, terminalTheme } from "./live";
import type { TerminalTransport } from "./transport";

export interface TerminalProps {
  /** Names the terminal for screen readers: "Shell on web1". */
  label: string;
  /** Opens a session; called again by Reconnect, which passes how many it opened before. */
  connect: (before: number) => TerminalTransport;
  /** Has the terminal read output aloud with screen readers. */
  screenReaderMode?: boolean;
  /**
   * Keeps the session under this name while no screen shows it, with
   * everything it shows: the next terminal with the name goes on with it.
   * endKeptTerminal ends it, as the button onEnd shows does, and so does
   * signing out.
   */
  keep?: string;
  /** Shows a button that ends the session; called once it did. */
  onEnd?: () => void;
  /** Lets the program copy to the clipboard, right after its person did something in it. */
  copies?: boolean;
  /** What Shift and Enter type, for programs that take several lines. */
  shiftEnter?: string;
  /** Puts the cursor in the terminal once it shows, as after pressing the button that opens it. */
  focus?: boolean;
  className?: string;
}

const starting: LiveState = { phase: "connecting", reason: "", asked: null, copied: 0 };

/** How long the terminal says that its program copied something. */
const copiedFor = 4000;

/**
 * A terminal in the browser (xterm.js) connected to a shell on the server.
 * It takes the theme's colors and font, fits its container, makes links
 * clickable and can reconnect when the session ends.
 */
export default function Terminal({
  label,
  connect,
  screenReaderMode = false,
  keep,
  onEnd,
  copies = false,
  shiftEnter,
  focus = false,
  className,
}: TerminalProps) {
  const intl = useDesignIntl();
  const host = useRef<HTMLDivElement>(null);
  const live = useRef<LiveTerminal | null>(null);
  const [state, setState] = useState<LiveState>(() => {
    const kept = keep ? keptTerminal(keep) : undefined;
    return kept instanceof LiveTerminal ? kept.state : starting;
  });
  const [attempt, setAttempt] = useState(0);
  const hintId = useId();
  const tokensKey = useOptionalTheme()?.tokensKey;
  const touch = useMediaQuery("(pointer: coarse)", false);
  const latest = useRef({ connect, focus });
  useEffect(() => {
    latest.current = { connect, focus };
  });

  useEffect(() => {
    const parent = host.current;
    if (!parent) {
      return;
    }
    const kept = keep ? keptTerminal(keep) : undefined;
    const terminal =
      kept instanceof LiveTerminal
        ? kept
        : new LiveTerminal({
            connect: () => latest.current.connect(attempt),
            screenReaderMode,
            copies,
            shiftEnter,
          });
    if (keep && terminal !== kept) {
      keepTerminal(keep, terminal);
    }
    live.current = terminal;
    terminal.attach(parent, label, hintId);
    const off = terminal.listen(setState);
    if (latest.current.focus) {
      terminal.term.focus();
    }
    return () => {
      off();
      live.current = null;
      if (keep && keptTerminal(keep) === terminal) {
        terminal.detach();
      } else {
        terminal.close();
      }
    };
  }, [attempt, label, screenReaderMode, hintId, keep, copies, shiftEnter]);

  // biome-ignore lint/correctness/useExhaustiveDependencies: tokensKey changes when the theme's colors do
  useEffect(() => {
    if (live.current) {
      live.current.term.options.theme = terminalTheme();
    }
  }, [tokensKey]);

  const status = {
    connecting: { dot: "pending" as const, text: intl.formatMessage(m.terminalConnecting) },
    open: { dot: "ok" as const, text: intl.formatMessage(m.terminalConnected) },
    closed: {
      dot: "off" as const,
      text: state.reason
        ? intl.formatMessage(m.terminalClosedReason, { reason: state.reason })
        : intl.formatMessage(m.terminalClosed),
    },
  }[state.phase];

  return (
    <div
      data-slot="terminal"
      className={cn(
        "flex min-h-64 flex-col overflow-hidden rounded-lg border border-border-strong",
        className,
      )}
    >
      <div className="flex items-center justify-between gap-2 border-border border-b bg-muted px-3 py-1.5">
        <StatusDot status={status.dot} label={status.text} className="text-xs" />
        <Copied times={state.copied} />
        {state.phase === "closed" ? (
          <Button
            size="sm"
            variant="outline"
            onClick={() => {
              if (keep) {
                endKeptTerminal(keep);
              }
              setAttempt((a) => a + 1);
            }}
          >
            {intl.formatMessage(m.terminalReconnect)}
          </Button>
        ) : null}
        {onEnd ? (
          <Button
            size="sm"
            variant="outline"
            onClick={() => {
              if (keep) {
                endKeptTerminal(keep);
              }
              onEnd();
            }}
          >
            {intl.formatMessage(state.phase === "closed" ? m.terminalClose : m.terminalEnd)}
          </Button>
        ) : null}
      </div>
      {state.asked ? (
        <AskedBar asked={state.asked} onAnswer={() => live.current?.answered()} />
      ) : null}
      <p id={hintId} className="sr-only">
        {intl.formatMessage(m.terminalLeave)}
      </p>
      <div ref={host} className="min-h-0 flex-1 bg-surface-sunken" />
      {touch && state.phase === "open" ? (
        <Keys
          onKey={(key) => live.current?.press(key)}
          onPaste={(text) => live.current?.paste(text)}
        />
      ) : null}
    </div>
  );
}

const keys = [
  { key: "escape", label: m.terminalEsc },
  { key: "tab", label: m.terminalTab },
  { key: "interrupt", label: m.terminalInterrupt },
] as const;

const arrowKeys = [
  { key: "up", label: m.terminalUp, icon: ArrowUp },
  { key: "down", label: m.terminalDown, icon: ArrowDown },
  { key: "left", label: m.terminalLeft, icon: ArrowLeft },
  { key: "right", label: m.terminalRight, icon: ArrowRight },
] as const;

/** The keys that phones' and tablets' keyboards lack, and pasting, for which a terminal has no menu there. */
function Keys({
  onKey,
  onPaste,
}: {
  onKey: (key: TerminalKey) => void;
  onPaste: (text: string) => void;
}) {
  const intl = useDesignIntl();
  return (
    <div
      role="toolbar"
      aria-label={intl.formatMessage(m.terminalKeys)}
      className="flex shrink-0 gap-1 overflow-x-auto border-border border-t bg-muted p-1.5 [scrollbar-width:none]"
      // The keyboard stays while the terminal keeps the focus.
      onPointerDown={(event) => event.preventDefault()}
    >
      {keys.map(({ key, label }) => (
        <Button key={key} size="sm" variant="outline" className="px-2" onClick={() => onKey(key)}>
          {intl.formatMessage(label)}
        </Button>
      ))}
      {arrowKeys.map(({ key, label, icon: Icon }) => (
        <Button
          key={key}
          size="icon-sm"
          variant="outline"
          aria-label={intl.formatMessage(label)}
          onClick={() => onKey(key)}
        >
          <Icon aria-hidden="true" />
        </Button>
      ))}
      <Button
        size="sm"
        variant="outline"
        className="px-2"
        onClick={() => {
          // The browser asks first, or refuses, and then nothing is typed.
          navigator.clipboard?.readText().then(onPaste, () => {});
        }}
      >
        {intl.formatMessage(m.terminalPaste)}
      </Button>
    </div>
  );
}

/** Says for a moment that the terminal's program copied something. */
function Copied({ times }: { times: number }) {
  const intl = useDesignIntl();
  const [shown, setShown] = useState(false);
  const before = useRef(times);
  useEffect(() => {
    if (times === before.current) {
      return;
    }
    before.current = times;
    setShown(true);
    const timer = setTimeout(() => setShown(false), copiedFor);
    return () => clearTimeout(timer);
  }, [times]);
  return (
    <span role="status" className="ms-auto text-muted-foreground text-xs">
      {shown ? intl.formatMessage(m.terminalCopied) : null}
    </span>
  );
}

/** What the program in the terminal asks: to open a link, or to copy something. */
function AskedBar({ asked, onAnswer }: { asked: Asked; onAnswer: () => void }) {
  const intl = useDesignIntl();
  const link = "link" in asked ? asked.link : null;
  const copy = async (text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      onAnswer();
    } catch {
      // The browser refuses; the bar stays, with the address to open.
    }
  };
  return (
    <div
      role="status"
      className="flex flex-wrap items-center gap-2 border-border border-b bg-card px-3 py-1.5 text-xs"
    >
      {/* The host is there in full: its end is what says whose it is. */}
      <span
        className={cn("flex-1", link ? "min-w-48 break-all" : "min-w-32 truncate")}
        {...(link ? { title: link } : {})}
      >
        {link
          ? intl.formatMessage(m.terminalLink, { host: hostOf(link) })
          : intl.formatMessage(m.terminalCopy)}
      </span>
      {link ? (
        <Button asChild size="sm" variant="outline">
          <a href={link} target="_blank" rel="noreferrer noopener" onClick={onAnswer}>
            {intl.formatMessage(m.terminalLinkOpen)}
          </a>
        </Button>
      ) : null}
      <Button
        size="sm"
        variant={link ? "ghost" : "outline"}
        onClick={() => void copy("link" in asked ? asked.link : asked.copy)}
      >
        {intl.formatMessage(link ? m.terminalLinkCopy : m.terminalCopyNow)}
      </Button>
      <Button
        size="icon-sm"
        variant="ghost"
        aria-label={intl.formatMessage(m.terminalDismiss)}
        onClick={onAnswer}
      >
        <X aria-hidden="true" />
      </Button>
    </div>
  );
}

/** Where a link goes, by its host. */
function hostOf(link: string): string {
  try {
    return new URL(link).host;
  } catch {
    return link;
  }
}
