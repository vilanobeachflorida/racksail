import { FitAddon } from "@xterm/addon-fit";
import { WebLinksAddon } from "@xterm/addon-web-links";
import { type ITheme, Terminal as XTerm } from "@xterm/xterm";
import { readToken } from "@/design/tokens";
import { copiedText } from "./clipboard";
import type { Kept } from "./kept";
import type { TerminalTransport } from "./transport";

/** The terminal's colors, from theme tokens: status colors for the ANSI ones. */
export function terminalTheme(): ITheme {
  const t = (name: Parameters<typeof readToken>[0]) => readToken(name) || undefined;
  return {
    background: t("surface-sunken"),
    foreground: t("text"),
    cursor: t("text"),
    cursorAccent: t("surface-sunken"),
    selectionBackground: t("accent-subtle"),
    selectionForeground: t("text"),
    black: t("text-muted"),
    red: t("danger"),
    green: t("success"),
    yellow: t("warning"),
    blue: t("info"),
    magenta: t("chart5"),
    cyan: t("chart3"),
    white: t("text"),
    brightBlack: t("border-strong"),
    brightRed: t("danger"),
    brightGreen: t("success"),
    brightYellow: t("warning"),
    brightBlue: t("accent"),
    // Themes may have only six chart colors.
    brightMagenta: t("chart7") ?? t("chart5"),
    brightCyan: t("chart3"),
    brightWhite: t("text"),
  };
}

/**
 * What the program in a terminal asks its person: to open a link, whose
 * address its text needn't show, or to copy something the browser didn't
 * let it.
 */
export type Asked = { link: string } | { copy: string };

export interface LiveState {
  phase: "connecting" | "open" | "closed";
  /** Why it closed, when the server said. */
  reason: string;
  asked: Asked | null;
  /** How many times the program copied something to the clipboard. */
  copied: number;
}

export interface LiveOptions {
  connect: () => TerminalTransport;
  screenReaderMode: boolean;
  /** Whether the program may copy to the clipboard, right after its person did something in it. */
  copies: boolean;
  /** What Shift and Enter type, for programs that take several lines; the same as Enter without it. */
  shiftEnter: string | undefined;
}

/** Keys that touch keyboards lack, which the terminal has buttons for on touch screens. */
export type TerminalKey = "escape" | "tab" | "interrupt" | "up" | "down" | "left" | "right";

const typed: Partial<Record<TerminalKey, string>> = {
  escape: "\x1b",
  tab: "\t",
  interrupt: "\x03",
};
const arrows: Partial<Record<TerminalKey, string>> = { up: "A", down: "B", right: "C", left: "D" };

/** What someone using a terminal does in it. */
const acts = ["keydown", "input", "paste", "pointerdown", "pointerup", "wheel"] as const;

/** How tall the terminal's letters are, in pixels. */
const fontSize = 13;

/** How long after its person did something in a terminal its program may copy to the clipboard. */
const copyWithin = 5000;

/**
 * How long after its person did something what the terminal sends is still
 * theirs. The rest are answers to what a program asks of the terminal,
 * which it may do as often as it likes, and must not keep a person signed
 * in who left.
 */
const typedWithin = 1000;

/**
 * An xterm.js terminal joined to its transport. It shows where it is
 * attached and goes on while it isn't, so it can move between screens with
 * everything it shows.
 */
export class LiveTerminal implements Kept {
  readonly term: XTerm;
  state: LiveState = { phase: "connecting", reason: "", asked: null, copied: 0 };
  private readonly fit = new FitAddon();
  // What holds xterm's own element, which moves with it.
  private readonly holder = document.createElement("div");
  private readonly transport: TerminalTransport;
  private readonly listeners = new Set<(state: LiveState) => void>();
  private readonly ends: (() => void)[] = [];
  private observer: ResizeObserver | null = null;
  private opened = false;
  private ended = false;
  // When its person last did something in it.
  private active = 0;

  constructor(options: LiveOptions) {
    this.holder.className = "h-full w-full";
    const font = readToken("font-mono") || "monospace";
    const term = new XTerm({
      fontFamily: font,
      fontSize,
      cursorBlink: true,
      scrollback: 5000,
      screenReaderMode: options.screenReaderMode,
      theme: terminalTheme(),
      // Programs that take the mouse, such as editors, leave no way to
      // select text on a Mac without it; elsewhere Shift does.
      macOptionClickForcesSelection: true,
      // A link a program marks as one can say something else than where it
      // goes, so the person sees its address first.
      linkHandler: { activate: (_, uri) => this.update({ asked: { link: uri } }) },
    });
    this.term = term;
    term.loadAddon(this.fit);
    term.loadAddon(new WebLinksAddon());
    const did = () => {
      this.active = Date.now();
    };
    for (const type of acts) {
      this.holder.addEventListener(type, did, { capture: true, passive: true });
    }
    if (options.copies) {
      term.parser.registerOscHandler(52, (data) => {
        const text = copiedText(data);
        if (text !== null) {
          this.copy(text);
        }
        return true;
      });
    }
    // Tab belongs to the shell, so keyboard users leave the terminal with
    // Esc and then Tab, as in the code editor.
    let escaped = false;
    term.attachCustomKeyEventHandler((event) => {
      const alone = !event.ctrlKey && !event.altKey && !event.metaKey;
      if (options.shiftEnter !== undefined && event.key === "Enter" && event.shiftKey && alone) {
        // xterm.js asks about each event of the key; the press types.
        if (event.type === "keydown") {
          event.preventDefault();
          this.transport.send(options.shiftEnter);
        }
        return false;
      }
      if (event.type !== "keydown") {
        return true;
      }
      if (event.key === "Tab" && escaped && alone) {
        escaped = false;
        return false;
      }
      escaped = event.key === "Escape";
      return true;
    });
    const transport = options.connect();
    this.transport = transport;
    this.ends.push(
      transport.onOpen(() => {
        this.update({ phase: "open" });
        this.fitNow();
      }),
      transport.onData((data) => term.write(data)),
      transport.onClose((reason) => this.update({ phase: "closed", reason })),
    );
    const input = term.onData((data) =>
      Date.now() - this.active < typedWithin ? transport.send(data) : transport.answer(data),
    );
    this.ends.push(() => input.dispose());
    void this.fitFont(font);
  }

  /**
   * Shows the terminal in an element, which it fits from then on. Screen
   * readers call it by its label and read how to leave it from the element
   * whose ID is given.
   */
  attach(parent: HTMLElement, label: string, hintId: string) {
    parent.append(this.holder);
    if (!this.opened) {
      this.opened = true;
      this.term.open(this.holder);
    } else {
      this.term.options.theme = terminalTheme();
    }
    this.term.textarea?.setAttribute("aria-label", label);
    this.term.textarea?.setAttribute("aria-describedby", hintId);
    this.observer?.disconnect();
    if (typeof ResizeObserver !== "undefined") {
      this.observer = new ResizeObserver(() => this.fitNow());
      this.observer.observe(parent);
    }
    this.fitNow();
  }

  /** Takes the terminal off the screen, where it goes on. */
  detach() {
    this.observer?.disconnect();
    this.observer = null;
    this.holder.remove();
  }

  /** Follows how the terminal is doing. */
  listen(listener: (state: LiveState) => void): () => void {
    this.listeners.add(listener);
    listener(this.state);
    return () => this.listeners.delete(listener);
  }

  /** Types a key, as a keyboard would. */
  press(key: TerminalKey) {
    this.active = Date.now();
    const arrow = arrows[key];
    // Programs that take over the screen can ask for other arrow keys.
    const lead = this.term.modes.applicationCursorKeysMode ? "\x1bO" : "\x1b[";
    this.term.input(arrow ? lead + arrow : (typed[key] ?? ""), true);
  }

  /** Types a text as pasted, which programs can tell from typing. */
  paste(text: string) {
    this.active = Date.now();
    this.term.paste(text);
  }

  /** Puts what the program asked away, once its person answered. */
  answered() {
    this.update({ asked: null });
  }

  close() {
    if (this.ended) {
      return;
    }
    this.ended = true;
    this.detach();
    for (const end of this.ends.splice(0)) {
      end();
    }
    this.transport.close();
    this.term.dispose();
  }

  private update(change: Partial<LiveState>) {
    this.state = { ...this.state, ...change };
    for (const listener of this.listeners) {
      listener(this.state);
    }
  }

  private fitNow() {
    if (!this.opened || this.ended || !this.holder.isConnected) {
      return;
    }
    try {
      this.fit.fit();
      this.transport.resize(this.term.cols, this.term.rows);
    } catch {
      // A hidden terminal has no size to fit to.
    }
  }

  // The browser loads the font once something is written in it, which is
  // after the terminal counted how many lines have room, with the letters
  // of another. Counted anew, none of them is out of sight.
  private async fitFont(font: string) {
    try {
      await document.fonts?.load(`${fontSize}px ${font}`);
    } catch {
      // It can't be had, so what was counted stays right.
      return;
    }
    if (this.ended) {
      return;
    }
    // xterm.js measures letters again only when it is given another font.
    this.term.options.fontFamily = "monospace";
    this.term.options.fontFamily = font;
    this.fitNow();
  }

  // What a program copies goes to the clipboard while its person is at it,
  // and is otherwise offered, as it is when the browser refuses.
  private copy(text: string) {
    const offer = () => this.update({ asked: { copy: text } });
    if (Date.now() - this.active > copyWithin || !navigator.clipboard) {
      offer();
      return;
    }
    navigator.clipboard
      .writeText(text)
      .then(() => this.update({ asked: null, copied: this.state.copied + 1 }), offer);
  }
}
