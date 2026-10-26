import { Check, Copy, Download } from "lucide-react";
import { type ReactNode, useCallback, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Tooltip } from "@/design/components/ui/overlay";
import { toast } from "@/design/components/ui/toaster";
import type { ChangeSet } from "@/lib/changes";
import { download, type SensorReading } from "./api";
import { m } from "./m";

export { m };

/** Copies text, such as a configuration, and says so; the text can still be selected when the browser won't. */
export function CopyButton({ text, label }: { text: string; label: string }) {
  const intl = useIntl();
  const [copied, setCopied] = useState(false);
  const failed = () => toast.error(intl.formatMessage(m("home.copyFailed")));
  const name = copied ? intl.formatMessage(m("home.copied")) : label;
  return (
    <Tooltip content={name}>
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={name}
        onClick={() => {
          if (!navigator.clipboard) {
            failed();
            return;
          }
          navigator.clipboard.writeText(text).then(() => setCopied(true), failed);
        }}
      >
        {copied ? <Check aria-hidden="true" /> : <Copy aria-hidden="true" />}
      </Button>
    </Tooltip>
  );
}

/**
 * Takes a change the module builds through its preview and applying it,
 * in the panel's change dialog: start opens the dialog on the preview.
 */
export function useChange(options: { onApplied?: (applied: ChangeSet) => void } = {}): {
  start: (title: string, description: string | undefined, request: ChangeRequest) => void;
  dialog: ReactNode;
} {
  const labels = useKindLabels();
  const flow = useChangeFlow(options.onApplied ? { onApplied: options.onApplied } : {});
  const [open, setOpen] = useState(false);
  const [what, setWhat] = useState<{ title: string; description?: string } | null>(null);
  const start = useCallback(
    (title: string, description: string | undefined, request: ChangeRequest) => {
      setWhat(description ? { title, description } : { title });
      setOpen(true);
      // What kept the change from planning shows in the dialog.
      flow.preview(request).catch(() => {});
    },
    [flow],
  );
  const dialog = what ? (
    <ChangeDialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setWhat(null);
        }
      }}
      title={what.title}
      {...(what.description ? { description: what.description } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  ) : null;
  return { start, dialog };
}

/**
 * A secret the panel shows once, such as a peer's configuration with its
 * private key or a pre-auth key: as text to copy, as a file to save and,
 * for a peer, as the QR code the WireGuard apps scan.
 */
export function ShownOnce({
  title,
  text,
  fileName,
  qr,
  note,
  onDone,
}: {
  title: string;
  text: string;
  fileName?: string;
  qr?: string;
  note?: ReactNode;
  onDone: () => void;
}) {
  const intl = useIntl();
  return (
    <Card aria-labelledby="home-shown-once">
      <CardHeader>
        <CardTitle id="home-shown-once">{title}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <Alert tone="warning">{intl.formatMessage(m("home.once.warning"))}</Alert>
        {note ? <div className="text-sm">{note}</div> : null}
        <div className="flex flex-col gap-4 md:flex-row md:items-start">
          {qr ? (
            <img
              src={qr}
              alt={intl.formatMessage(m("home.once.qr"))}
              className="size-56 shrink-0 rounded-md border border-border bg-background p-2"
            />
          ) : null}
          <div className="flex min-w-0 flex-1 flex-col gap-2">
            <div className="flex items-center gap-1">
              <CopyButton text={text} label={intl.formatMessage(m("home.once.copy"))} />
              {fileName ? (
                <Button variant="outline" size="sm" onClick={() => download(fileName, text)}>
                  <Download aria-hidden="true" />
                  {intl.formatMessage(m("home.once.download"), { file: fileName })}
                </Button>
              ) : null}
            </div>
            <pre className="max-h-80 overflow-auto rounded-md border border-border bg-muted p-3 font-mono text-xs">
              {text}
            </pre>
          </div>
        </div>
        <Button className="self-start" onClick={onDone}>
          {intl.formatMessage(m("home.once.done"))}
        </Button>
      </CardContent>
    </Card>
  );
}

/** The unit a sensor's type reads in. */
const sensorUnits: Record<string, string | undefined> = {
  temperature: "celsius",
  voltage: undefined,
  power: undefined,
  current: undefined,
  energy: undefined,
  humidity: "percent",
  fan: undefined,
};

/** A sensor's reading in its unit, in the person's locale. */
export function sensorValue(intl: IntlShape, type: string, value: number): string {
  const unit = sensorUnits[type];
  if (unit) {
    return intl.formatNumber(value, {
      style: "unit",
      unit,
      unitDisplay: "short",
      maximumFractionDigits: 1,
    });
  }
  const number = intl.formatNumber(value, { maximumFractionDigits: type === "fan" ? 0 : 2 });
  switch (type) {
    case "fan":
      return intl.formatMessage(m("home.unit.rpm"), { value: number });
    case "voltage":
      return intl.formatMessage(m("home.unit.volts"), { value: number });
    case "power":
      return intl.formatMessage(m("home.unit.watts"), { value: number });
    case "current":
      return intl.formatMessage(m("home.unit.amperes"), { value: number });
    case "energy":
      return intl.formatMessage(m("home.unit.joules"), { value: number });
    default:
      return number;
  }
}

/** Whether a reading is past the limits its chip reports, or flagged by it. */
export function pastLimit(r: SensorReading): boolean {
  return (
    r.alarm === true ||
    (r.critical !== undefined && r.value >= r.critical) ||
    (r.max !== undefined && r.type !== "fan" && r.value > r.max) ||
    (r.min !== undefined && r.value < r.min)
  );
}

/** A percentage of 0 to 100 as the locale writes it. */
export function percent(intl: IntlShape, value: number): string {
  return intl.formatNumber(value / 100, { style: "percent", maximumFractionDigits: 0 });
}
