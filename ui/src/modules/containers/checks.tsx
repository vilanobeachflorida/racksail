import { useId } from "react";
import { useIntl } from "react-intl";
import { Checkbox, RadioGroup, RadioGroupItem, Switch } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { messages as m, selectKey } from "./messages";
import type { Risk } from "./model";

// The fields that tick a box or pick one of a few bring the choice
// controls' code, which a new stack's form leaves to what it shows once the
// panel has read its compose file.

/** A checkbox with its label beside it, and help under it. */
export function CheckField({
  checked,
  onChange,
  label,
  description,
  disabled,
  toggle,
}: {
  checked: boolean;
  onChange: (checked: boolean) => void;
  label: string;
  description?: string;
  disabled?: boolean;
  /** A switch rather than a checkbox, for something that shows more of the form. */
  toggle?: boolean;
}) {
  const id = useId();
  const describedBy = description ? `${id}-help` : undefined;
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-2">
        {toggle ? (
          <Switch
            id={id}
            checked={checked}
            onCheckedChange={(v) => onChange(v)}
            {...(disabled ? { disabled } : {})}
            {...(describedBy ? { "aria-describedby": describedBy } : {})}
          />
        ) : (
          <Checkbox
            id={id}
            checked={checked}
            onCheckedChange={(v) => onChange(v === true)}
            {...(disabled ? { disabled } : {})}
            {...(describedBy ? { "aria-describedby": describedBy } : {})}
          />
        )}
        <Label htmlFor={id} className="font-normal">
          {label}
        </Label>
      </div>
      {description ? (
        <p id={describedBy} className="ms-6 text-muted-foreground text-xs">
          {description}
        </p>
      ) : null}
    </div>
  );
}

/**
 * Who may reach a published web interface: people signed in to the panel
 * who may use the app, which the edge asks the panel about each request,
 * or everyone, for interfaces with a sign-in of their own.
 */
export function AccessChoice({
  value,
  onChange,
}: {
  value: "public" | "panel";
  onChange: (value: "public" | "panel") => void;
}) {
  const intl = useIntl();
  const id = useId();
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="mb-1 font-medium text-sm">{intl.formatMessage(m.access)}</legend>
      <RadioGroup
        value={value}
        onValueChange={(v) => onChange(v === "public" ? "public" : "panel")}
      >
        {(["panel", "public"] as const).map((v) => (
          <div key={v} className="flex items-center gap-2">
            <RadioGroupItem id={`${id}-${v}`} value={v} />
            <Label htmlFor={`${id}-${v}`} className="font-normal">
              {intl.formatMessage(v === "panel" ? m.accessPanel : m.accessPublic)}
            </Label>
          </div>
        ))}
      </RadioGroup>
    </fieldset>
  );
}

/**
 * The warnings settings come with, before they go ahead: each says what
 * the setting gives the containers and asks to be accepted.
 */
export function RiskWarnings({
  needed,
  accepted,
  onChange,
}: {
  needed: readonly Risk[];
  accepted: readonly Risk[];
  onChange: (accepted: Risk[]) => void;
}) {
  const intl = useIntl();
  if (needed.length === 0) {
    return null;
  }
  return (
    <div className="flex flex-col gap-3">
      {needed.map((risk) => (
        <Alert
          key={risk}
          tone="warning"
          title={intl.formatMessage(m.riskTitle, { risk: selectKey(risk) })}
        >
          <div className="flex flex-col gap-3">
            <p>{intl.formatMessage(m.riskBody, { risk: selectKey(risk) })}</p>
            <CheckField
              checked={accepted.includes(risk)}
              onChange={(on) =>
                onChange(on ? [...accepted, risk] : accepted.filter((r) => r !== risk))
              }
              label={intl.formatMessage(m.riskAccept)}
            />
          </div>
        </Alert>
      ))}
    </div>
  );
}
