import { type ComponentType, type LazyExoticComponent, lazy, Suspense, useState } from "react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import type { AssistantContribution, AssistantPanelProps, LazyComponent } from "@/modules/types";
import { messages } from "./messages";
import { useShell } from "./shell-state";

// What the dock holds and the bottom sheet phones show the assistant in
// load the first time they show. A dock left open shows on the first
// screen, so its frame is here and holds its place until then.
const DockContent = lazy(() => import("./assistant-dock-content"));
const AssistantSheet = lazy(() => import("./assistant-sheet"));

interface AssistantPanel {
  /** Loads the panel's code, once; a load that failed is tried again. */
  load: LazyComponent<AssistantPanelProps>;
  Panel: LazyExoticComponent<ComponentType<AssistantPanelProps>>;
}

// One panel per loader, so re-rendering never loads it again.
const panels = new WeakMap<AssistantContribution["panel"], AssistantPanel>();

/** The assistant module's panel, which the dock and the sheet show. */
export function assistantPanel(assistant: AssistantContribution): AssistantPanel {
  let panel = panels.get(assistant.panel);
  if (!panel) {
    let loading: ReturnType<AssistantPanel["load"]> | undefined;
    const load = () => {
      loading ??= assistant.panel().catch((error: unknown) => {
        loading = undefined;
        throw error;
      });
      return loading;
    };
    panel = { load, Panel: lazy(load) };
    panels.set(assistant.panel, panel);
  }
  return panel;
}

/**
 * Starts loading the panel's code beside the dock's or the sheet's, rather
 * than once theirs has, which would take one more round trip before a
 * dock left open shows the assistant. Showing the panel tries again if
 * this fails.
 */
function preloadPanel(assistant: AssistantContribution) {
  assistantPanel(assistant)
    .load()
    .catch(() => {});
}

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
    if (!sheetShown) {
      return null;
    }
    preloadPanel(assistant);
    return (
      <Suspense fallback={null}>
        <AssistantSheet assistant={assistant} onClose={close} />
      </Suspense>
    );
  }
  if (!shell.assistantOpen) {
    return null;
  }
  preloadPanel(assistant);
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
