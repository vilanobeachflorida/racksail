import { useId } from "react";
import { useIntl } from "react-intl";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Label } from "@/design/components/ui/field";
import { messages as m } from "./messages";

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
