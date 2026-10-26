import { lazy, Suspense, useMemo } from "react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import type { AssistantContribution } from "@/modules/types";
import { useAssistantHints } from "./contributions";
import { messages } from "./messages";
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
  const intl = useIntl();
  const shell = useShell();
  const Panel = usePanel(assistant);
  const hints = useAssistantHints();
  return (
    <Suspense
      fallback={
        <div
          role="status"
          aria-label={intl.formatMessage(messages.assistantLoading)}
          className="flex flex-col gap-3 p-4"
        >
          <Skeleton className="h-6 w-1/2" />
          <Skeleton className="h-24 w-full" />
        </div>
      }
    >
      <Panel
        onClose={onClose}
        hints={hints}
        {...(shell.question
          ? { question: shell.question.text, questionId: shell.question.id }
          : {})}
      />
    </Suspense>
  );
}
