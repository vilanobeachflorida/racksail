import { Sparkles } from "lucide-react";
import { useEffect, useState } from "react";
import { createPortal } from "react-dom";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { cn } from "@/lib/utils";
import { askAssistant } from "./ask";
import { AiMessages } from "./catalog";
import { m } from "./ids";

// The most of a log one question takes; a long selection is cut short.
const maxText = 4000;

/** Lines picked in a log: what they say, and where to offer to explain them. */
interface PickedLines {
  /** The lines, after the log's name, which go beside the question as what it is about. */
  excerpt: string;
  lines: number;
  /** The dialog the log is in, which the offer shows in; the page when there is none. */
  dialog: Element | null;
  top: number;
  left: number;
}

/** A line's text with its parts apart, such as its time, level and message. */
function lineText(line: Element): string {
  return Array.from(line.childNodes, (n) => n.textContent?.trim() ?? "")
    .filter(Boolean)
    .join(" ");
}

/**
 * The whole lines of a log a selection takes in, so a word picked in a line
 * asks about that line; nothing when the selection is outside every log.
 */
function pickedLines(selection: Selection | null): PickedLines | null {
  if (!selection || selection.isCollapsed || selection.rangeCount === 0) {
    return null;
  }
  const range = selection.getRangeAt(0);
  const node = range.commonAncestorContainer;
  const log = (node instanceof Element ? node : node.parentElement)?.closest('[role="log"]');
  if (!log) {
    return null;
  }
  // A line counts when the selection takes in some of it, not when it only
  // touches its edge, as a triple click on the line before does.
  const lines = Array.from(log.children).filter((line) => {
    const of = document.createRange();
    of.selectNodeContents(line);
    return (
      range.compareBoundaryPoints(Range.START_TO_END, of) > 0 &&
      range.compareBoundaryPoints(Range.END_TO_START, of) < 0
    );
  });
  const text = lines.map(lineText).filter(Boolean).join("\n").slice(0, maxText);
  if (text === "") {
    return null;
  }
  // The log's name, such as a job's title, says what the lines are from.
  const label = log.getAttribute("aria-label");
  // A dialog takes the clicks outside it, so a log in one is offered
  // inside it, placed from the dialog's corner rather than the window's.
  const dialog = log.closest('[role="dialog"]');
  const frame = dialog?.getBoundingClientRect() ?? {
    top: 0,
    left: 0,
    bottom: window.innerHeight,
    right: window.innerWidth,
  };
  const within = (v: number, low: number, high: number) => Math.max(low, Math.min(v, high));
  const box = range.getBoundingClientRect();
  return {
    excerpt: `${label ? `${label}:\n` : ""}${text}`,
    lines: lines.length,
    dialog,
    top:
      within(box.bottom + 6, frame.top + 8, frame.bottom - 44) -
      frame.top +
      (dialog ? dialog.scrollTop - dialog.clientTop : 0),
    left:
      within(box.left, frame.left + 8, frame.right - 220) -
      frame.left +
      (dialog ? dialog.scrollLeft - dialog.clientLeft : 0),
  };
}

/**
 * Offers to explain the lines a person selects in any of the panel's logs,
 * a job's or a site's, beside the selection.
 */
export function LogSelection() {
  const [picked, setPicked] = useState<PickedLines | null>(null);
  useEffect(() => {
    const update = () => setPicked(pickedLines(document.getSelection()));
    document.addEventListener("selectionchange", update);
    // A log that scrolls takes the selection with it.
    window.addEventListener("scroll", update, true);
    return () => {
      document.removeEventListener("selectionchange", update);
      window.removeEventListener("scroll", update, true);
    };
  }, []);
  if (!picked) {
    return null;
  }
  // The words load with the first selection, not with every page.
  return createPortal(
    <AiMessages fallback={null} optional>
      <ExplainLines picked={picked} />
    </AiMessages>,
    picked.dialog ?? document.body,
  );
}

function ExplainLines({ picked }: { picked: PickedLines }) {
  const intl = useIntl();
  return (
    <Button
      size="sm"
      variant="outline"
      className={cn("z-50 shadow-md", picked.dialog ? "absolute" : "fixed")}
      style={{ top: picked.top, left: picked.left }}
      // Pressing it mustn't clear the selection before the click lands.
      onMouseDown={(e) => e.preventDefault()}
      onClick={() => {
        askAssistant("/explain", picked.excerpt);
        document.getSelection()?.removeAllRanges();
      }}
    >
      <Sparkles aria-hidden />
      {intl.formatMessage(m("ai.log.explain"), { lines: picked.lines })}
    </Button>
  );
}
