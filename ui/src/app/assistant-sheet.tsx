import { useIntl } from "react-intl";
import { Sheet, SheetContent, SheetTitle } from "@/design/components/ui/dialog";
import type { AssistantContribution } from "@/modules/types";
import { PanelBody } from "./assistant-panel";
import { messages } from "./messages";
import { useShell } from "./shell-state";

/** The assistant on phones: a bottom sheet over the screen. */
export default function AssistantSheet({
  assistant,
  onClose,
}: {
  assistant: AssistantContribution;
  onClose: () => void;
}) {
  const intl = useIntl();
  const shell = useShell();
  return (
    <Sheet open={shell.assistantOpen} onOpenChange={shell.setAssistantOpen}>
      {/* The assistant has a header of its own, which closes it. */}
      <SheetContent
        side="bottom"
        hideClose
        className="h-[85dvh] gap-1 p-0 pt-3"
        aria-describedby={undefined}
        // In a terminal the key belongs to its program.
        onEscapeKeyDown={(event) => {
          if (document.activeElement?.closest('[data-slot="terminal"]')) {
            event.preventDefault();
          }
        }}
      >
        <SheetTitle className="sr-only">{intl.formatMessage(messages.assistantLabel)}</SheetTitle>
        <div id="assistant" className="min-h-0 flex-1 overflow-hidden">
          {shell.assistantOpen ? <PanelBody assistant={assistant} onClose={onClose} /> : null}
        </div>
      </SheetContent>
    </Sheet>
  );
}
