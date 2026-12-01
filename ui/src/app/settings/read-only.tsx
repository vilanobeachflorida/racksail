import type { ReactNode } from "react";
import { CardContent } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";

/**
 * The content of a settings card, which shows someone who may see the
 * settings but not change them every field and button in it turned off,
 * under a note that says why, rather than a form whose saving does
 * nothing. The panel refuses the change all the same.
 */
export function SettingsContent({
  readOnly,
  note,
  children,
}: {
  readOnly: boolean;
  /** Why the settings can't be changed, in the module's own words. */
  note: string;
  children: ReactNode;
}) {
  return (
    <CardContent className="flex flex-col gap-4">
      {readOnly ? <Alert tone="info">{note}</Alert> : null}
      <fieldset disabled={readOnly} className="contents">
        {children}
      </fieldset>
    </CardContent>
  );
}
