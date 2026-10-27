import { Plus, Trash2 } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource, updateResource } from "@/app/screens/resources/api";
import { useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import {
  kindNames,
  partsOf,
  type SensorReading,
  type SensorsSpec,
  type SensorsStatus,
  useSensors,
} from "./api";
import { HomeMessages } from "./catalog";
import { m, sensorValue, useChange } from "./parts";

type SensorAlert = NonNullable<SensorsSpec["alerts"]>[number];

/** How often the sensors are read when nobody chose, in seconds. */
const defaultInterval = 60;

/**
 * A number as typed: undefined for nothing, NaN for what isn't one, so a
 * limit left empty is no limit and a mistyped one is caught.
 */
export function typedNumber(text: string): number | undefined {
  const t = text.trim().replace(",", ".");
  if (t === "") {
    return undefined;
  }
  return /^-?\d+(\.\d+)?$/.test(t) ? Number(t) : Number.NaN;
}

/** What is wrong with a new alert's limits, if anything: a message id. */
export function limitsProblem(
  above: number | undefined,
  below: number | undefined,
):
  | "home.sensorSettings.badNumber"
  | "home.sensorSettings.noLimit"
  | "home.sensorSettings.order"
  | null {
  if (Number.isNaN(above) || Number.isNaN(below)) {
    return "home.sensorSettings.badNumber";
  }
  if (above === undefined && below === undefined) {
    return "home.sensorSettings.noLimit";
  }
  if (above !== undefined && below !== undefined && below >= above) {
    return "home.sensorSettings.order";
  }
  return null;
}

const keyOf = (chip: string, label: string) => `${chip}\u0000${label}`;

/** A sensor as a choice's value, which reaches the page and so holds no control character. */
const choiceOf = (r: Pick<SensorReading, "chip" | "label">) => JSON.stringify([r.chip, r.label]);

/** A new alert on one of the sensors read now, or on one named by hand. */
function NewAlert({
  readings,
  taken,
  onAdd,
}: {
  readings: readonly SensorReading[];
  taken: ReadonlySet<string>;
  onAdd: (alert: SensorAlert) => void;
}) {
  const intl = useIntl();
  const free = readings.filter((r) => !taken.has(keyOf(r.chip, r.label)));
  const [sensor, setSensor] = useState("");
  const [chip, setChip] = useState("");
  const [label, setLabel] = useState("");
  const [above, setAbove] = useState("");
  const [below, setBelow] = useState("");
  const [problem, setProblem] = useState<string | null>(null);
  const chosen = free.find((r) => choiceOf(r) === sensor);
  const add = () => {
    const a = typedNumber(above);
    const b = typedNumber(below);
    const named = readings.length > 0 ? chosen : { chip: chip.trim(), label: label.trim() };
    if (!named || named.chip === "" || named.label === "") {
      setProblem(intl.formatMessage(m("home.sensorSettings.noSensor")));
      return;
    }
    if (taken.has(keyOf(named.chip, named.label))) {
      setProblem(intl.formatMessage(m("home.sensorSettings.taken")));
      return;
    }
    const wrong = limitsProblem(a, b);
    if (wrong) {
      setProblem(intl.formatMessage(m(wrong)));
      return;
    }
    onAdd({
      chip: named.chip,
      label: named.label,
      ...(a === undefined ? {} : { above: a }),
      ...(b === undefined ? {} : { below: b }),
    });
    setSensor("");
    setChip("");
    setLabel("");
    setAbove("");
    setBelow("");
    setProblem(null);
  };
  return (
    <fieldset className="flex flex-col gap-3 rounded-md border border-border border-dashed p-4">
      <legend className="px-1 font-medium text-sm">
        {intl.formatMessage(m("home.sensorSettings.add"))}
      </legend>
      {readings.length > 0 ? (
        <Field label={intl.formatMessage(m("home.sensorSettings.sensor"))}>
          {(control) => (
            <Select value={sensor} onValueChange={setSensor}>
              <SelectTrigger {...control}>
                <SelectValue placeholder={intl.formatMessage(m("home.sensorSettings.choose"))} />
              </SelectTrigger>
              <SelectContent>
                {free.map((r) => (
                  <SelectItem key={choiceOf(r)} value={choiceOf(r)}>
                    {intl.formatMessage(m("home.sensorSettings.reading"), {
                      sensor: r.label,
                      chip: r.chip,
                      value: sensorValue(intl, r.type, r.value),
                    })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </Field>
      ) : (
        <div className="grid gap-3 sm:grid-cols-2">
          <Field
            label={intl.formatMessage(m("home.sensorSettings.chip"))}
            description={intl.formatMessage(m("home.sensorSettings.chipHelp"))}
          >
            {(control) => (
              <Input
                {...control}
                value={chip}
                maxLength={128}
                spellCheck={false}
                onChange={(e) => setChip(e.target.value)}
              />
            )}
          </Field>
          <Field
            label={intl.formatMessage(m("home.sensorSettings.label"))}
            description={intl.formatMessage(m("home.sensorSettings.labelHelp"))}
          >
            {(control) => (
              <Input
                {...control}
                value={label}
                maxLength={128}
                onChange={(e) => setLabel(e.target.value)}
              />
            )}
          </Field>
        </div>
      )}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field
          label={intl.formatMessage(m("home.sensorSettings.above"))}
          description={intl.formatMessage(m("home.sensorSettings.aboveHelp"))}
        >
          {(control) => (
            <Input
              {...control}
              inputMode="decimal"
              value={above}
              onChange={(e) => setAbove(e.target.value)}
            />
          )}
        </Field>
        <Field
          label={intl.formatMessage(m("home.sensorSettings.below"))}
          description={intl.formatMessage(m("home.sensorSettings.belowHelp"))}
        >
          {(control) => (
            <Input
              {...control}
              inputMode="decimal"
              value={below}
              onChange={(e) => setBelow(e.target.value)}
            />
          )}
        </Field>
      </div>
      {problem ? (
        <p role="alert" className="text-destructive text-sm">
          {problem}
        </p>
      ) : null}
      <Button type="button" variant="outline" className="self-start" onClick={add}>
        <Plus aria-hidden="true" />
        {intl.formatMessage(m("home.sensorSettings.addButton"))}
      </Button>
    </fieldset>
  );
}

/**
 * The sensors' settings: how often they are read and the limits of yours
 * that raise an alert. Saving them the first time sets the sensors up,
 * which installs lm-sensors, as its preview says.
 */
function SensorSettings() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useKinds();
  const kind = kinds.data?.find((k) => k.name === kindNames.sensors);
  const list = useResourceList(kind);
  const sensors = useSensors();
  const [form, setForm] = useState<{ interval: string; alerts: SensorAlert[] } | null>(null);
  const change = useChange({ onApplied: () => setForm(null) });
  const saved = (list.data?.items ?? []).find((r) => !r.deletedAt);
  const current = saved ? partsOf<SensorsSpec, SensorsStatus>(saved) : undefined;
  const value = form ?? {
    interval: current?.spec.interval ? String(current.spec.interval) : "",
    alerts: current?.spec.alerts ?? [],
  };
  if (kinds.isPending || (kind && list.isPending)) {
    return <Skeleton className="h-64 w-full" />;
  }
  if (kinds.isError || list.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.sensorSettings.failed"))}
        error={kinds.error ?? list.error}
        onRetry={() => void (kinds.isError ? kinds.refetch() : list.refetch())}
      />
    );
  }
  const canEdit = allowed(saved ? "home.sensors.update" : "home.sensors.create");
  const interval = typedNumber(value.interval);
  const intervalWrong =
    interval !== undefined &&
    (Number.isNaN(interval) || !Number.isInteger(interval) || interval < 10 || interval > 3600);
  const taken = new Set(value.alerts.map((a) => keyOf(a.chip, a.label)));
  const readings = sensors.data?.readings ?? [];
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!kind || intervalWrong) {
      return;
    }
    const spec: SensorsSpec = {
      ...(interval === undefined ? {} : { interval }),
      ...(value.alerts.length > 0 ? { alerts: value.alerts } : {}),
    };
    change.start(
      intl.formatMessage(
        saved ? m("home.sensorSettings.saveTitle") : m("home.sensorSettings.setUpTitle"),
      ),
      intl.formatMessage(
        saved ? m("home.sensorSettings.saveHelp") : m("home.sensorSettings.setUpHelp"),
      ),
      {
        send: (options) =>
          saved
            ? updateResource(api, kind, saved.id, { spec, revision: saved.revision }, options)
            : createResource(api, kind, { spec, scope: { level: "server" } }, options),
      },
    );
  };
  return (
    <form className="mx-auto flex max-w-3xl flex-col gap-6" onSubmit={submit}>
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("home.settings.sensors"))}</h1>
        <p className="text-muted-foreground">
          {intl.formatMessage(m("home.settings.sensorsHelp"))}
        </p>
      </div>
      <Card aria-labelledby="home-sensor-settings">
        <CardHeader>
          <CardTitle id="home-sensor-settings">
            {intl.formatMessage(m("home.sensorSettings.title"))}
          </CardTitle>
          <CardDescription>{intl.formatMessage(m("home.sensorSettings.lead"))}</CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {!saved ? (
            <Alert tone="info">{intl.formatMessage(m("home.sensorSettings.notSetUp"))}</Alert>
          ) : null}
          <Field
            label={intl.formatMessage(m("home.sensorSettings.interval"))}
            description={intl.formatMessage(m("home.sensorSettings.intervalHelp"), {
              seconds: defaultInterval,
            })}
            error={intervalWrong ? intl.formatMessage(m("home.sensorSettings.badInterval")) : null}
          >
            {(control) => (
              <Input
                {...control}
                className="max-w-40"
                inputMode="numeric"
                placeholder={String(defaultInterval)}
                value={value.interval}
                disabled={!canEdit}
                onChange={(e) => setForm({ ...value, interval: e.target.value })}
              />
            )}
          </Field>
        </CardContent>
      </Card>
      <Card aria-labelledby="home-sensor-alerts">
        <CardHeader>
          <CardTitle id="home-sensor-alerts">
            {intl.formatMessage(m("home.sensorSettings.alerts"))}
          </CardTitle>
          <CardDescription>
            {intl.formatMessage(m("home.sensorSettings.alertsLead"))}
          </CardDescription>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {value.alerts.length === 0 ? (
            <EmptyState title={intl.formatMessage(m("home.sensorSettings.noAlerts"))} />
          ) : (
            <Table aria-label={intl.formatMessage(m("home.sensorSettings.alerts"))}>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("home.sensorSettings.sensor"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("home.sensorSettings.above"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("home.sensorSettings.below"))}</TableHead>
                  {canEdit ? (
                    <TableHead>
                      <span className="sr-only">
                        {intl.formatMessage(m("home.sensorSettings.actions"))}
                      </span>
                    </TableHead>
                  ) : null}
                </TableRow>
              </TableHeader>
              <TableBody>
                {value.alerts.map((a) => {
                  const type = readings.find((r) => r.chip === a.chip && r.label === a.label)?.type;
                  const shown = (n: number | undefined) =>
                    n === undefined
                      ? "–"
                      : type
                        ? sensorValue(intl, type, n)
                        : intl.formatNumber(n);
                  return (
                    <TableRow key={keyOf(a.chip, a.label)}>
                      <TableCell>
                        <span className="font-medium">{a.label}</span>
                        <span className="ms-2 text-muted-foreground text-xs">{a.chip}</span>
                      </TableCell>
                      <TableCell className="tabular-nums">{shown(a.above)}</TableCell>
                      <TableCell className="tabular-nums">{shown(a.below)}</TableCell>
                      {canEdit ? (
                        <TableCell className="text-end">
                          <Button
                            type="button"
                            variant="ghost"
                            size="icon-sm"
                            aria-label={intl.formatMessage(m("home.sensorSettings.remove"), {
                              sensor: a.label,
                            })}
                            onClick={() =>
                              setForm({
                                ...value,
                                alerts: value.alerts.filter(
                                  (o) => keyOf(o.chip, o.label) !== keyOf(a.chip, a.label),
                                ),
                              })
                            }
                          >
                            <Trash2 aria-hidden="true" />
                          </Button>
                        </TableCell>
                      ) : null}
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          )}
          {canEdit ? (
            <NewAlert
              readings={readings}
              taken={taken}
              onAdd={(alert) => setForm({ ...value, alerts: [...value.alerts, alert] })}
            />
          ) : null}
        </CardContent>
      </Card>
      {canEdit ? (
        <div className="flex flex-wrap gap-2">
          <Button type="submit" disabled={intervalWrong || (saved !== undefined && form === null)}>
            {intl.formatMessage(
              saved ? m("home.sensorSettings.save") : m("home.sensorSettings.setUp"),
            )}
          </Button>
          {form !== null ? (
            <Button type="button" variant="outline" onClick={() => setForm(null)}>
              {intl.formatMessage(m("home.sensorSettings.discard"))}
            </Button>
          ) : null}
        </div>
      ) : null}
      {change.dialog}
    </form>
  );
}

export default function SensorSettingsPage() {
  return (
    <HomeMessages>
      <SensorSettings />
    </HomeMessages>
  );
}
