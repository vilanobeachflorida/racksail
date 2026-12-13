import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Activity, Eraser, Flame, Moon, Pencil, RefreshCw, Square, Trash2 } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { deleteResource, runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { DialogFooter } from "@/design/components/ui/dialog";
import {
  Alert,
  Badge,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
  Progress,
} from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { type Previewer, type Sender, useStorageChange } from "./change";
import { type DiskSpec, type DiskStatus, diskName, kindNames, useInventory, useOne } from "./data";
import { DiskKind } from "./disks";
import { m } from "./ids";
import {
  base,
  Fact,
  Facts,
  Gate,
  HealthDot,
  ProblemList,
  ScreenHeader,
  Section,
  StorageScreen,
} from "./parts";

/** Asks how many passes a burn-in makes, then previews it. */
function BurnInForm({
  serial,
  send,
  preview,
  busy,
}: {
  serial: string;
  send: (passes: number) => Sender;
  preview: Previewer;
  busy: boolean;
}) {
  const intl = useIntl();
  const id = useId();
  const [passes, setPasses] = useState("1");
  const submit = (event: FormEvent) => {
    event.preventDefault();
    preview(send(Number(passes)), serial);
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <Alert tone="danger" title={intl.formatMessage(m("storage.burnIn.destroys"))}>
        {intl.formatMessage(m("storage.burnIn.destroysHelp"), { serial })}
      </Alert>
      <div className="flex flex-col gap-2">
        <p id={`${id}-passes`} className="font-medium text-sm">
          {intl.formatMessage(m("storage.burnIn.passes"))}
        </p>
        <RadioGroup
          aria-labelledby={`${id}-passes`}
          value={passes}
          onValueChange={setPasses}
          className="gap-2"
        >
          {["1", "2", "4"].map((value) => (
            <div key={value} className="flex items-start gap-3">
              <RadioGroupItem id={`${id}-${value}`} value={value} className="mt-0.5" />
              <Label htmlFor={`${id}-${value}`} className="flex flex-col items-start gap-0.5">
                <span>
                  {intl.formatMessage(m("storage.burnIn.passCount"), { count: Number(value) })}
                </span>
                <span className="font-normal text-muted-foreground text-xs">
                  {intl.formatMessage(
                    value === "1"
                      ? m("storage.burnIn.passOne")
                      : value === "2"
                        ? m("storage.burnIn.passTwo")
                        : m("storage.burnIn.passFour"),
                  )}
                </span>
              </Label>
            </div>
          ))}
        </RadioGroup>
      </div>
      <DialogFooter>
        <Button type="submit" busy={busy}>
          {intl.formatMessage(m("storage.action.preview"))}
        </Button>
      </DialogFooter>
    </Form>
  );
}

/** A burn-in's progress or how it ended. */
function BurnInState({ status }: { status: DiskStatus }) {
  const intl = useIntl();
  const f = useFormat();
  const b = status.burnIn;
  if (!b || b.state === "idle") {
    return null;
  }
  if (b.state === "running") {
    return (
      <div className="flex flex-col gap-2" aria-live="polite">
        <Progress
          value={b.percent}
          aria-label={intl.formatMessage(m("storage.burnIn.running"), {
            percent: f.percent(b.percent / 100, 0),
          })}
        />
        <p className="text-sm">
          {intl.formatMessage(m("storage.burnIn.runningDetail"), {
            percent: f.percent(b.percent / 100, 0),
            pass: b.pass ?? 1,
            pattern: b.pattern ?? 1,
          })}
        </p>
        {b.badBlocks > 0 ? (
          <p className="text-danger text-sm">
            {intl.formatMessage(m("storage.burnIn.badBlocks"), { count: b.badBlocks })}
          </p>
        ) : null}
      </div>
    );
  }
  const tone = b.state === "passed" ? "success" : b.state === "failed" ? "danger" : "warning";
  const title =
    b.state === "passed"
      ? m("storage.burnIn.passed")
      : b.state === "failed"
        ? m("storage.burnIn.failed")
        : m("storage.burnIn.stopped");
  return (
    <Alert tone={tone} title={intl.formatMessage(title)}>
      {b.finished
        ? intl.formatMessage(m("storage.burnIn.endedAt"), {
            when: f.dateTime(new Date(b.finished)),
          })
        : null}
      {b.badBlocks > 0
        ? ` ${intl.formatMessage(m("storage.burnIn.badBlocks"), { count: b.badBlocks })}`
        : null}
    </Alert>
  );
}

function DiskDetail() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const { diskId } = useParams({ strict: false }) as { diskId?: string };
  const one = useOne<DiskSpec, DiskStatus>(kindNames.disk, diskId);
  const inventory = useInventory();
  const change = useStorageChange();
  const disk = one.item;
  const kind = one.kind;
  if (!disk || !kind) {
    return (
      <Gate
        pending={one.pending}
        error={one.error}
        failed={intl.formatMessage(m("storage.disk.failed"))}
        onRetry={() => void one.refetch()}
      >
        {null}
      </Gate>
    );
  }
  const s = disk.status;
  const serial = disk.spec.serial;
  const name = diskName(disk.spec);
  const inServer = (inventory.data?.disks ?? []).find((d) => d.serial === serial);
  const free = Boolean(inServer?.available && !inServer.system && !inServer.pool);
  const running = s?.burnIn?.state === "running";
  const canAct = allowed("storage.disk.update");
  const act = (action: string, input?: unknown): Sender => {
    return (options) => runAction(api, kind, disk.id, action, input, options);
  };
  const simple = (action: string, title: string, description: string, input?: unknown) =>
    change.launch({ title, description, send: act(action, input) });
  const burnIn = () =>
    change.launch({
      title: intl.formatMessage(m("storage.burnIn.title"), { disk: name }),
      description: intl.formatMessage(m("storage.burnIn.help")),
      keep: true,
      form: (preview, busy) => (
        <BurnInForm
          serial={serial}
          busy={busy}
          preview={preview}
          send={(passes) => act("burn_in", { confirm: serial, passes })}
        />
      ),
    });
  const wipe = () =>
    change.launch({
      title: intl.formatMessage(m("storage.disk.wipeTitle"), { disk: name }),
      description: intl.formatMessage(m("storage.disk.wipeHelp")),
      send: act("wipe", { confirm: serial }),
      confirmText: serial,
    });
  const forget = () =>
    change.launch({
      title: intl.formatMessage(m("storage.disk.forgetTitle"), { disk: name }),
      description: intl.formatMessage(m("storage.disk.forgetHelp")),
      send: (options) => deleteResource(api, kind, disk.id, disk.resource.revision, options),
      onApplied: () => void navigate({ to: `${base}/disks` }),
    });
  const subtitle = [
    s?.model,
    s?.sizeBytes ? f.bytes(s.sizeBytes) : undefined,
    s?.name ? (
      <span key="device" translate="no">
        /dev/{s.name}
      </span>
    ) : undefined,
  ].filter(Boolean);
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <ScreenHeader
        back={{ to: `${base}/disks`, label: intl.formatMessage(m("storage.disks.title")) }}
        title={name}
        description={intl.formatList(subtitle, { type: "unit" })}
        badges={
          <>
            <HealthDot health={s?.health} />
            {inServer ? <DiskKind disk={inServer} /> : null}
            {s?.power === "standby" ? (
              <Badge variant="neutral">
                <Moon aria-hidden="true" />
                {intl.formatMessage(m("storage.disk.asleep"))}
              </Badge>
            ) : null}
          </>
        }
        actions={
          canAct ? (
            <>
              <Button
                variant="outline"
                onClick={() =>
                  simple(
                    "refresh",
                    intl.formatMessage(m("storage.disk.refreshTitle"), { disk: name }),
                    intl.formatMessage(m("storage.disk.refreshHelp")),
                  )
                }
              >
                <RefreshCw aria-hidden="true" />
                {intl.formatMessage(m("storage.disk.refresh"))}
              </Button>
              <Button asChild variant="outline">
                <Link to={`${base}/disks/${disk.id}/edit`}>
                  <Pencil aria-hidden="true" />
                  {intl.formatMessage(m("storage.disk.edit"))}
                </Link>
              </Button>
            </>
          ) : null
        }
      />
      {s && !s.present ? (
        <Alert tone="danger" title={intl.formatMessage(m("storage.disk.gone"))}>
          {intl.formatMessage(m("storage.disk.goneHelp"), { serial })}
        </Alert>
      ) : s?.health === "failing" || s?.health === "warning" ? (
        <Alert
          tone={s.health === "failing" ? "danger" : "warning"}
          title={intl.formatMessage(
            s.health === "failing"
              ? m("storage.disk.failingTitle")
              : m("storage.disk.warningTitle"),
          )}
          actions={
            s.pool ? (
              <Button asChild size="sm" variant="outline">
                <Link to={`${base}/pools/${s.pool}`}>
                  {intl.formatMessage(m("storage.disk.replaceInPool"))}
                </Link>
              </Button>
            ) : null
          }
        >
          <ProblemList problems={s.problems} of="disk" />
          <p className="mt-1">
            {intl.formatMessage(
              s.health === "failing"
                ? m("storage.disk.failingHelp")
                : m("storage.disk.warningHelp"),
            )}
          </p>
        </Alert>
      ) : null}
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("storage.disk.health"))}</CardTitle>
        </CardHeader>
        <CardContent>
          <Facts>
            <Fact label={intl.formatMessage(m("storage.disk.temperature"))}>
              {s?.temperatureC
                ? intl.formatMessage(m("storage.disk.celsius"), { value: s.temperatureC })
                : intl.formatMessage(m("storage.disk.notKnown"))}
            </Fact>
            <Fact label={intl.formatMessage(m("storage.disk.powerOn"))}>
              {s?.powerOnHours
                ? f.duration(s.powerOnHours * 3600)
                : intl.formatMessage(m("storage.disk.notKnown"))}
            </Fact>
            {s?.rotational !== false ? (
              <>
                <Fact label={intl.formatMessage(m("storage.disk.reallocated"))}>
                  {f.number(s?.reallocatedSectors ?? 0)}
                </Fact>
                <Fact label={intl.formatMessage(m("storage.disk.pending"))}>
                  {f.number(s?.pendingSectors ?? 0)}
                </Fact>
              </>
            ) : (
              <>
                <Fact label={intl.formatMessage(m("storage.disk.wear"))}>
                  {f.percent((s?.percentageUsed ?? 0) / 100, 0)}
                </Fact>
                <Fact label={intl.formatMessage(m("storage.disk.mediaErrors"))}>
                  {f.number(s?.mediaErrors ?? 0)}
                </Fact>
              </>
            )}
            <Fact label={intl.formatMessage(m("storage.disk.checked"))}>
              {s?.checkedAt
                ? f.relative(new Date(s.checkedAt))
                : intl.formatMessage(m("storage.disk.notKnown"))}
            </Fact>
            <Fact label={intl.formatMessage(m("storage.disk.serial"))}>
              <span className="font-mono text-xs">{serial}</span>
            </Fact>
            {s?.pool ? (
              <Fact label={intl.formatMessage(m("storage.disk.pool"))}>
                <Link
                  to={`${base}/pools/${s.pool}`}
                  className="hover:underline focus-visible:focus-ring"
                >
                  {inServer?.poolName ?? s.pool}
                </Link>
              </Fact>
            ) : null}
            <Fact label={intl.formatMessage(m("storage.disk.spinDown"))}>
              {disk.spec.spinDownMinutes
                ? intl.formatMessage(m("storage.disk.spinDownAfter"), {
                    minutes: disk.spec.spinDownMinutes,
                  })
                : intl.formatMessage(m("storage.disk.spinDownOff"))}
            </Fact>
          </Facts>
        </CardContent>
      </Card>
      <Section
        title={intl.formatMessage(m("storage.disk.selfTest"))}
        description={intl.formatMessage(m("storage.disk.selfTestHelp"))}
        actions={
          canAct && s?.present ? (
            <>
              <Button
                variant="outline"
                onClick={() =>
                  simple(
                    "self_test",
                    intl.formatMessage(m("storage.disk.shortTestTitle"), { disk: name }),
                    intl.formatMessage(m("storage.disk.shortTestHelp")),
                    { long: false },
                  )
                }
              >
                <Activity aria-hidden="true" />
                {intl.formatMessage(m("storage.disk.shortTest"))}
              </Button>
              <Button
                variant="outline"
                onClick={() =>
                  simple(
                    "self_test",
                    intl.formatMessage(m("storage.disk.longTestTitle"), { disk: name }),
                    intl.formatMessage(m("storage.disk.longTestHelp")),
                    { long: true },
                  )
                }
              >
                <Activity aria-hidden="true" />
                {intl.formatMessage(m("storage.disk.longTest"))}
              </Button>
              {s.rotational && s.power !== "standby" ? (
                <Button
                  variant="outline"
                  onClick={() =>
                    simple(
                      "spin_down",
                      intl.formatMessage(m("storage.disk.spinDownTitle"), { disk: name }),
                      intl.formatMessage(m("storage.disk.spinDownHelp")),
                    )
                  }
                >
                  <Moon aria-hidden="true" />
                  {intl.formatMessage(m("storage.disk.spinDownNow"))}
                </Button>
              ) : null}
            </>
          ) : null
        }
      >
        <p className="text-sm">
          {s?.selfTest
            ? intl.formatMessage(m("storage.disk.selfTestResult"), {
                status: s.selfTest.status,
                type: s.selfTest.type ?? "",
                remaining: s.selfTest.remainingPercent ?? 0,
              })
            : intl.formatMessage(m("storage.disk.selfTestNone"))}
        </p>
      </Section>
      <Section
        title={intl.formatMessage(m("storage.burnIn.section"))}
        description={intl.formatMessage(m("storage.burnIn.sectionHelp"))}
        actions={
          canAct ? (
            running ? (
              <Button
                variant="outline"
                onClick={() =>
                  simple(
                    "stop_burn_in",
                    intl.formatMessage(m("storage.burnIn.stopTitle"), { disk: name }),
                    intl.formatMessage(m("storage.burnIn.stopHelp")),
                  )
                }
              >
                <Square aria-hidden="true" />
                {intl.formatMessage(m("storage.burnIn.stop"))}
              </Button>
            ) : (
              <Button variant="destructive" disabled={!free || !s?.present} onClick={burnIn}>
                <Flame aria-hidden="true" />
                {intl.formatMessage(m("storage.burnIn.start"))}
              </Button>
            )
          ) : null
        }
      >
        {s ? <BurnInState status={s} /> : null}
        {!free && !running ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("storage.burnIn.notFree"))}
          </p>
        ) : null}
      </Section>
      {(s?.attributes ?? []).length > 0 ? (
        <Collapsible>
          <CollapsibleTrigger>
            {intl.formatMessage(m("storage.disk.attributes"))}
          </CollapsibleTrigger>
          <CollapsibleContent>
            <Table aria-label={intl.formatMessage(m("storage.disk.attributes"))}>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("storage.disk.attr.id"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("storage.disk.attr.name"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("storage.disk.attr.value"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("storage.disk.attr.worst"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("storage.disk.attr.threshold"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("storage.disk.attr.raw"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(s?.attributes ?? []).map((a) => (
                  <TableRow key={a.id} className={a.failing ? "text-danger" : undefined}>
                    <TableCell className="tabular-nums">{a.id}</TableCell>
                    <TableCell className="font-mono text-xs">{a.name}</TableCell>
                    <TableCell className="tabular-nums">{a.value}</TableCell>
                    <TableCell className="tabular-nums">{a.worst}</TableCell>
                    <TableCell className="tabular-nums">{a.threshold}</TableCell>
                    <TableCell className="tabular-nums">{f.number(a.raw)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CollapsibleContent>
        </Collapsible>
      ) : null}
      {canAct ? (
        <Section
          title={intl.formatMessage(m("storage.danger.title"))}
          className="critical-area rounded-lg border p-4"
        >
          <div className="flex flex-col gap-3">
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="flex max-w-xl flex-col gap-0.5">
                <p className="font-medium">{intl.formatMessage(m("storage.disk.wipe"))}</p>
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(
                    free ? m("storage.disk.wipeHelp") : m("storage.disk.wipeNotFree"),
                  )}
                </p>
              </div>
              <Button variant="critical" disabled={!free || inServer?.blank} onClick={wipe}>
                <Eraser aria-hidden="true" />
                {intl.formatMessage(m("storage.disk.wipe"))}
              </Button>
            </div>
            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="flex max-w-xl flex-col gap-0.5">
                <p className="font-medium">{intl.formatMessage(m("storage.disk.forget"))}</p>
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(m("storage.disk.forgetHelp"))}
                </p>
              </div>
              <Button variant="outline" disabled={Boolean(s?.pool)} onClick={forget}>
                <Trash2 aria-hidden="true" />
                {intl.formatMessage(m("storage.disk.forget"))}
              </Button>
            </div>
          </div>
        </Section>
      ) : null}
      {change.dialog}
    </div>
  );
}

export default function DiskScreen() {
  return (
    <StorageScreen>
      <DiskDetail />
    </StorageScreen>
  );
}
