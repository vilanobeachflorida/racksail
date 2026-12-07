import { lazy, Suspense, useMemo } from "react";
import type { AssistantContribution } from "@/modules/types";
import { AssistantLoading } from "./assistant-dock";
import { useAssistantHints } from "./contributions";
import { useShell } from "./shell-state";

// One lazy component per panel loader, so re-rendering never reloads it.
const panels = new WeakMap<AssistantContribution["panel"], ReturnType<typeof lazy>>();

function usePanel(assistant: AssistantContribution) {
  return useMemo(() => {
    let panel = panels.get(assistant.panel);
    if (!panel) {
      panel = lazy(assistant.panel);
      panels.set(assistant.panel, panel);
    }
    return panel;
  }, [assistant]);
}

/** The assistant module's panel, which loads the first time it shows. */
export function PanelBody({
  assistant,
  onClose,
}: {
  assistant: AssistantContribution;
  onClose: () => void;
}) {
  const shell = useShell();
  const Panel = usePanel(assistant);
  const hints = useAssistantHints();
  return (
    <Suspense fallback={<AssistantLoading />}>
      <Panel
        onClose={onClose}
        hints={hints}
        {...(shell.question
          ? {
              question: shell.question.text,
              questionId: shell.question.id,
              ...(shell.question.excerpt ? { excerpt: shell.question.excerpt } : {}),
              ...(shell.question.job ? { job: shell.question.job } : {}),
            }
          : {})}
      />
    </Suspense>
  );
}
