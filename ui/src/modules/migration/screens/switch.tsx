import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { actionPermission, type DNSRecord, list } from "../api";
import { m } from "../m";
import type { PanelProps } from "./panels";

/** Records to make or remove somewhere, with what they say. */
function Records({
  title,
  description,
  records,
}: {
  title: string;
  description: string;
  records: readonly DNSRecord[];
}) {
  const intl = useIntl();
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <p className="text-muted-foreground text-sm">{description}</p>
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("migration.switch.column.name"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.switch.column.type"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.switch.column.value"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.switch.column.ttl"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {records.map((r) => (
              <TableRow key={`${r.name} ${r.type} ${r.value}`}>
                <TableCell className="font-mono text-sm">{r.name}</TableCell>
                <TableCell>{r.type}</TableCell>
                <TableCell className="break-all font-mono text-sm">{r.value}</TableCell>
                <TableCell>{r.ttl ? intl.formatNumber(r.ttl) : ""}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </CardContent>
    </Card>
  );
}

/** How the switch goes, what to do where the domains' DNS is hosted, and what it did. */
export function SwitchPanel({ mig, kind, change, editable }: PanelProps) {
  const intl = useIntl();
  const format = useFormat();
  const may = usePermission();
  const ids = useId();
  const cutover = mig.status?.cutover;
  const [ttl, setTtl] = useState(String(mig.spec.cutover?.ttl ?? ""));
  const [updateSource, setUpdateSource] = useState(mig.spec.cutover?.updateSource === true);
  const [finalSync, setFinalSync] = useState(true);
  const stage = mig.status?.stage ?? "new";
  const imported = stage === "imported" || stage === "cutover";
  const busy = Boolean(mig.status?.job) || change.busy;
  const save = (event: FormEvent) => {
    event.preventDefault();
    const seconds = Number.parseInt(ttl, 10) || 0;
    change.update({ title: intl.formatMessage(m("migration.switch.change")) }, kind, mig, {
      ...mig.spec,
      cutover: {
        ...(seconds > 0 ? { ttl: seconds } : {}),
        ...(updateSource ? { updateSource: true } : {}),
      },
    });
  };
  const canPrepare = may(actionPermission("prepare_cutover"));
  const canSwitch = may(actionPermission("cutover"));
  const canCatchUp = may(actionPermission("catch_up"));
  const lowerByHand = list(cutover?.lowerByHand);
  return (
    <div className="mt-4 flex flex-col gap-6">
      <p className="max-w-prose text-muted-foreground">
        {intl.formatMessage(m("migration.switch.description"))}
      </p>
      <Form onSubmit={save} className="flex flex-col gap-4">
        <Field label={intl.formatMessage(m("migration.switch.ttl"))}>
          <Input
            value={ttl}
            disabled={!editable}
            inputMode="numeric"
            placeholder="300"
            className="max-w-32"
            onChange={(e) => setTtl(e.target.value)}
          />
        </Field>
        <div className="flex items-start gap-2">
          <Switch
            id={`${ids}-source`}
            checked={updateSource}
            disabled={!editable}
            onCheckedChange={setUpdateSource}
          />
          <Label htmlFor={`${ids}-source`} className="flex flex-col items-start gap-0.5">
            <span>{intl.formatMessage(m("migration.switch.updateSource"))}</span>
            <span className="font-normal text-muted-foreground text-sm">
              {intl.formatMessage(m("migration.switch.updateSourceDescription"))}
            </span>
          </Label>
        </div>
        {editable ? (
          <Button type="submit" variant="outline" className="self-start" disabled={change.busy}>
            {intl.formatMessage(m("migration.switch.save"))}
          </Button>
        ) : null}
      </Form>
      {cutover?.ttlLoweredAt ? (
        <Alert tone="info">
          {intl.formatMessage(m("migration.switch.lowered"), {
            time: format.dateTime(new Date(cutover.ttlLoweredAt)),
            wait: format.dateTime(new Date(cutover.waitUntil ?? cutover.ttlLoweredAt)),
          })}
        </Alert>
      ) : cutover?.preparedAt && lowerByHand.length === 0 ? (
        <Alert tone="info">
          {intl.formatMessage(m("migration.switch.prepared"), {
            time: format.dateTime(new Date(cutover.preparedAt)),
          })}
        </Alert>
      ) : null}
      {lowerByHand.length > 0 && stage !== "cutover" ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.switch.lowerByHand"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("migration.switch.lowerByHandDescription"), {
                ttl: cutover?.ttl ?? 300,
              })}
            </p>
            <ul className="flex flex-col gap-1 font-mono text-sm">
              {lowerByHand.map((d) => (
                <li key={d}>{d}</li>
              ))}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      {mig.status?.cutoverAt ? (
        <Alert tone="success">
          {intl.formatMessage(m("migration.switch.done"), {
            time: format.dateTime(new Date(mig.status.cutoverAt)),
          })}
        </Alert>
      ) : null}
      {imported && (canPrepare || canSwitch || canCatchUp) ? (
        <div className="flex flex-col gap-3">
          {canSwitch ? (
            <div className="flex items-center gap-2">
              <Checkbox
                id={`${ids}-final`}
                checked={finalSync}
                onCheckedChange={(v) => setFinalSync(v === true)}
              />
              <Label htmlFor={`${ids}-final`}>
                {intl.formatMessage(m("migration.switch.finalSync"))}
              </Label>
            </div>
          ) : null}
          <div className="flex flex-wrap gap-2">
            {canPrepare ? (
              <Button
                variant="outline"
                disabled={busy}
                onClick={() =>
                  change.action(
                    { title: intl.formatMessage(m("migration.switch.prepare")) },
                    kind,
                    mig,
                    "prepare_cutover",
                  )
                }
              >
                {intl.formatMessage(m("migration.switch.prepare"))}
              </Button>
            ) : null}
            {canSwitch ? (
              <Button
                variant="outline"
                disabled={busy}
                onClick={() =>
                  change.action(
                    { title: intl.formatMessage(m("migration.switch.go")) },
                    kind,
                    mig,
                    "cutover",
                    finalSync ? { finalSync: true } : {},
                  )
                }
              >
                {intl.formatMessage(m("migration.switch.go"))}
              </Button>
            ) : null}
            {canCatchUp ? (
              <Button
                variant="outline"
                disabled={busy}
                onClick={() =>
                  change.action(
                    { title: intl.formatMessage(m("migration.switch.catchUp")) },
                    kind,
                    mig,
                    "catch_up",
                  )
                }
              >
                {intl.formatMessage(m("migration.switch.catchUp"))}
              </Button>
            ) : null}
          </div>
        </div>
      ) : null}
      {cutover?.catchUps ? (
        <p className="text-muted-foreground">
          {intl.formatMessage(m("migration.switch.caughtUp"), {
            count: cutover.catchUps,
            time: format.dateTime(new Date(cutover.lastCatchUp ?? Date.now())),
            messages: cutover.mailCopied ?? 0,
          })}
        </p>
      ) : null}
      {list(cutover?.sourceZones).length > 0 ? (
        <p className="text-muted-foreground">
          {intl.formatMessage(m("migration.switch.sourceZones"), {
            zones: intl.formatList(list(cutover?.sourceZones)),
          })}
        </p>
      ) : null}
      {list(cutover?.nameservers).length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.switch.nameservers"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <ul className="flex flex-col gap-1 font-mono text-sm">
              {list(cutover?.nameservers).map((ns) => (
                <li key={ns}>{ns}</li>
              ))}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      {list(cutover?.missing).length > 0 ? (
        <Records
          title={intl.formatMessage(m("migration.switch.missing"))}
          description={intl.formatMessage(m("migration.switch.missingDescription"))}
          records={list(cutover?.missing)}
        />
      ) : null}
      {list(cutover?.manual).length > 0 ? (
        <Records
          title={intl.formatMessage(m("migration.switch.manual"))}
          description={intl.formatMessage(m("migration.switch.manualDescription"))}
          records={list(cutover?.manual)}
        />
      ) : null}
      {list(cutover?.remove).length > 0 ? (
        <Records
          title={intl.formatMessage(m("migration.switch.remove"))}
          description={intl.formatMessage(m("migration.switch.removeDescription"))}
          records={list(cutover?.remove)}
        />
      ) : null}
    </div>
  );
}
