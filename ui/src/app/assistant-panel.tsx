import { Suspense } from "react";
import type { AssistantContribution } from "@/modules/types";
import { AssistantLoading, assistantPanel } from "./assistant-dock";
import { useAssistantHints } from "./contributions";
import { useShell } from "./shell-state";

/** The assistant module's panel, which loads the first time it shows. */
export function PanelBody({
  assistant,
  onClose,
}: {
  assistant: AssistantContribution;
  onClose: () => void;
}) {
  const shell = useShell();
  const { Panel } = assistantPanel(assistant);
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
