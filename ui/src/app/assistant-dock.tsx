import { lazy, Suspense, useState } from "react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { messages } from "./messages";
import { useShell } from "./shell-state";

// What the dock holds and the bottom sheet phones show the assistant in
// load the first time they show. A dock left open shows on the first
// screen, so its frame is here and holds its place until then.
const DockContent = lazy(() => import("./assistant-dock-content"));
const AssistantSheet = lazy(() => import("./assistant-sheet"));

/** What the assistant shows while its panel loads. */
export function AssistantLoading() {
  const intl = useIntl();
  return (
    <div
      role="status"
      aria-label={intl.formatMessage(messages.assistantLoading)}
      className="flex flex-col gap-3 p-4"
    >
      <Skeleton className="h-6 w-1/2" />
      <Skeleton className="h-24 w-full" />
    </div>
  );
}

/**
 * The assistant dock: the right third of the screen, resizable and
 * collapsible, and a bottom sheet on phones. It isn't there at all while
 * the assistant module is off.
 */
export function AssistantDock() {
  const intl = useIntl();
  const shell = useShell();
  // Once the sheet has opened it stays, so it closes smoothly.
  const [sheetShown, setSheetShown] = useState(false);
  if (!shell.docked && shell.assistantOpen && !sheetShown) {
    setSheetShown(true);
  }
  const assistant = shell.assistant;
  if (!assistant) {
    return null;
  }
  const close = () => shell.setAssistantOpen(false);

  if (!shell.docked) {
    return sheetShown ? (
      <Suspense fallback={null}>
        <AssistantSheet assistant={assistant} onClose={close} />
      </Suspense>
    ) : null;
  }
  if (!shell.assistantOpen) {
    return null;
  }
  return (
    <aside
      id="assistant"
      tabIndex={-1}
      aria-label={intl.formatMessage(messages.assistantLabel)}
      className="relative flex min-h-0 flex-col border-border border-s bg-card outline-none"
      style={{ width: `${(shell.dockWidth * 100).toFixed(2)}vw` }}
    >
      <Suspense fallback={<AssistantLoading />}>
        <DockContent assistant={assistant} onClose={close} />
      </Suspense>
    </aside>
  );
}
