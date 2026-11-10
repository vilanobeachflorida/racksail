import { type KeyboardEvent, type PointerEvent, useRef } from "react";
import { useIntl } from "react-intl";
import type { AssistantContribution } from "@/modules/types";
import { PanelBody } from "./assistant-panel";
import { messages } from "./messages";
import { dockLimits, useShell } from "./shell-state";

/** What the dock holds: the handle that resizes it and the assistant's panel. */
export default function DockContent({
  assistant,
  onClose,
}: {
  assistant: AssistantContribution;
  onClose: () => void;
}) {
  const intl = useIntl();
  const shell = useShell();
  const dragging = useRef<{ startX: number; startShare: number } | null>(null);
  const rtl = document.documentElement.dir === "rtl";
  const onPointerDown = (e: PointerEvent<HTMLDivElement>) => {
    e.currentTarget.setPointerCapture(e.pointerId);
    dragging.current = { startX: e.clientX, startShare: shell.dockWidth };
  };
  const onPointerMove = (e: PointerEvent<HTMLDivElement>) => {
    const d = dragging.current;
    if (!d) {
      return;
    }
    // Dragging toward the content makes the dock wider.
    const delta = (d.startX - e.clientX) * (rtl ? -1 : 1);
    shell.setDockWidth(d.startShare + delta / window.innerWidth);
  };
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    const step = e.shiftKey ? 0.05 : 0.01;
    const toward = rtl ? "ArrowRight" : "ArrowLeft";
    const away = rtl ? "ArrowLeft" : "ArrowRight";
    if (e.key === toward) {
      shell.setDockWidth(shell.dockWidth + step);
    } else if (e.key === away) {
      shell.setDockWidth(shell.dockWidth - step);
    } else if (e.key === "Home") {
      shell.setDockWidth(dockLimits.min);
    } else if (e.key === "End") {
      shell.setDockWidth(dockLimits.max);
    } else {
      return;
    }
    e.preventDefault();
  };

  return (
    <>
      {/* biome-ignore lint/a11y/useSemanticElements: a focusable separator is the ARIA pattern for a resizable pane */}
      <div
        role="separator"
        aria-orientation="vertical"
        aria-label={intl.formatMessage(messages.assistantResize)}
        aria-valuemin={Math.round(dockLimits.min * 100)}
        aria-valuemax={Math.round(dockLimits.max * 100)}
        aria-valuenow={Math.round(shell.dockWidth * 100)}
        tabIndex={0}
        onPointerDown={onPointerDown}
        onPointerMove={onPointerMove}
        onPointerUp={() => {
          dragging.current = null;
        }}
        onKeyDown={onKeyDown}
        className="absolute inset-y-0 -start-1 z-10 w-2 cursor-col-resize hover:bg-primary/30 focus-visible:bg-primary focus-visible:outline-none"
      />
      <PanelBody assistant={assistant} onClose={onClose} />
    </>
  );
}
