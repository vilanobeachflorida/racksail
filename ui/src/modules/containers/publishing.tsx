import { Link } from "@tanstack/react-router";
import { useId } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { messages as m } from "./messages";
import type { PublishingView } from "./model";

/**
 * Who may reach a published web interface. The panel's sign-in is offered
 * only where the edge can ask the panel about each request; elsewhere it
 * shows why it can't be chosen, and asks for a choice while it is.
 */
export function AccessChoice({
  value,
  onChange,
  panelAccess = true,
}: {
  value: "public" | "panel";
  onChange: (value: "public" | "panel") => void;
  /** Whether the panel's sign-in can be put in front of the interface. */
  panelAccess?: boolean;
}) {
  const intl = useIntl();
  const id = useId();
  return (
    <fieldset
      className="flex flex-col gap-2"
      aria-describedby={panelAccess ? undefined : `${id}-why`}
    >
      <legend className="mb-1 font-medium text-sm">{intl.formatMessage(m.access)}</legend>
      <RadioGroup
        value={value}
        onValueChange={(v) => onChange(v === "public" ? "public" : "panel")}
      >
        {(["panel", "public"] as const).map((v) => (
          <div key={v} className="flex items-center gap-2">
            <RadioGroupItem id={`${id}-${v}`} value={v} disabled={v === "panel" && !panelAccess} />
            <Label htmlFor={`${id}-${v}`} className="font-normal">
              {intl.formatMessage(v === "panel" ? m.accessPanel : m.accessPublic)}
            </Label>
          </div>
        ))}
      </RadioGroup>
      {panelAccess ? null : (
        <p id={`${id}-why`} className="text-muted-foreground text-xs">
          {intl.formatMessage(m.accessPanelUnavailable)}
        </p>
      )}
      {!panelAccess && value === "panel" ? (
        <p className="text-danger text-xs" role="alert">
          {intl.formatMessage(m.accessChoose)}
        </p>
      ) : null}
    </fieldset>
  );
}

/**
 * Says why a web interface asked to be published won't be yet: the module
 * that runs the edge is off. The app runs either way, reached at its port
 * on the server until then.
 */
export function PublishNote({ publishing }: { publishing: PublishingView | undefined }) {
  const intl = useIntl();
  if (!publishing || publishing.available) {
    return null;
  }
  const module = publishing.moduleName || publishing.module;
  if (!module) {
    return <Alert tone="info">{intl.formatMessage(m.publishMissing)}</Alert>;
  }
  return (
    <Alert
      tone="info"
      actions={
        <Button asChild variant="outline" size="sm">
          <Link to="/settings/modules">{intl.formatMessage(m.publishTurnOn, { module })}</Link>
        </Button>
      }
    >
      {intl.formatMessage(m.publishUnavailable, { module })}
    </Alert>
  );
}

/**
 * Whether the access asked for can't be had: the panel's sign-in where
 * the edge publishes but can't ask the panel about requests.
 */
export function accessRefused(
  publishing: PublishingView | undefined,
  publish: boolean,
  access: "public" | "panel",
): boolean {
  return Boolean(publish && access === "panel" && publishing?.available && !publishing.panelAccess);
}
