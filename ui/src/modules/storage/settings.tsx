import { useQueryClient } from "@tanstack/react-query";
import { CircleCheck, CircleDashed, KeyRound, ShieldCheck } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { useIntl } from "react-intl";
import { useStepUp } from "@/app/identity/step-up";
import { usePermission } from "@/app/modules";
import { newIdempotencyKey } from "@/app/screens/changes/api";
import { createResource, updateResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { RadioGroup, RadioGroupItem, Switch } from "@/design/components/ui/choice";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { useStorageChange } from "./change";
import { type SettingsSpec, useKind, useOne, useSettingsList, useZFS, zfsKey } from "./data";
import { m } from "./ids";
import { StorageScreen } from "./parts";

/** Where the server keeps what the compiler said when ZFS's module failed to compile. */
const zfsBuildLog = "/var/log/racksail-zfs-build.log";

/** What applies while nobody saved settings, as the server has it. */
const defaults: Required<SettingsSpec> = {
  monitoring: true,
  shortTest: "weekly",
  longTest: "monthly",
  testHour: 2,
  temperatureWarnC: 50,
  temperatureCritC: 60,
  capacityWarnPercent: 85,
  forecastWarnDays: 30,
};

function whole(text: string, min: number, max: number): number | undefined {
  if (!/^\d{1,3}$/.test(text)) {
    return undefined;
  }
  const n = Number(text);
  return n >= min && n <= max ? n : undefined;
}

/** How Racksail watches the disks: smartd, self-tests, temperatures and pools filling up. */
function MonitoringSettings() {
  const intl = useIntl();
  const api = useApi();
  const id = useId();
  const allowed = usePermission();
  const list = useSettingsList();
  const change = useStorageChange();
  const saved = list.items[0];
  const start: Required<SettingsSpec> = { ...defaults, ...(saved?.spec ?? {}) };
  const [form, setForm] = useState<Record<keyof SettingsSpec, string | boolean> | null>(null);
  const value = form ?? {
    monitoring: start.monitoring,
    shortTest: start.shortTest,
    longTest: start.longTest,
    testHour: String(start.testHour),
    temperatureWarnC: String(start.temperatureWarnC),
    temperatureCritC: String(start.temperatureCritC),
    capacityWarnPercent: String(start.capacityWarnPercent),
    forecastWarnDays: String(start.forecastWarnDays),
  };
  const set = (key: keyof SettingsSpec, v: string | boolean) => setForm({ ...value, [key]: v });
  const testHour = whole(String(value.testHour), 0, 23);
  const warn = whole(String(value.temperatureWarnC), 30, 80);
  const crit = whole(String(value.temperatureCritC), 35, 90);
  const capacity = whole(String(value.capacityWarnPercent), 50, 99);
  const days = whole(String(value.forecastWarnDays), 1, 365);
  const order = warn !== undefined && crit !== undefined && crit <= warn;
  const valid =
    testHour !== undefined &&
    warn !== undefined &&
    crit !== undefined &&
    !order &&
    capacity !== undefined &&
    days !== undefined;
  const kind = list.kind;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (!valid || !kind) {
      return;
    }
    const spec: SettingsSpec = {
      monitoring: value.monitoring === true,
      shortTest: value.shortTest as SettingsSpec["shortTest"],
      longTest: value.longTest as SettingsSpec["longTest"],
      testHour,
      temperatureWarnC: warn,
      temperatureCritC: crit,
      capacityWarnPercent: capacity,
      forecastWarnDays: days,
    };
    change.launch({
      title: intl.formatMessage(m("storage.settings.saveTitle")),
      send: (options) =>
        saved
          ? updateResource(
              api,
              kind,
              saved.id,
              { spec, revision: saved.resource.revision },
              options,
            )
          : createResource(api, kind, { spec, scope: { level: "server" } }, options),
      onApplied: () => setForm(null),
    });
  };
  if (list.pending) {
    return <Skeleton className="h-64 w-full" />;
  }
  if (list.error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("storage.settings.failed"))}
        error={list.error}
        onRetry={() => void list.refetch()}
      />
    );
  }
  const canEdit = allowed(saved ? "storage.settings.update" : "storage.settings.create");
  const radios = (key: "shortTest" | "longTest", options: string[]) => (
    <RadioGroup
      aria-labelledby={`${id}-${key}`}
      value={String(value[key])}
      onValueChange={(v) => set(key, v)}
      className="flex flex-wrap gap-4"
      disabled={!canEdit}
    >
      {options.map((o) => (
        <div key={o} className="flex items-center gap-2">
          <RadioGroupItem id={`${id}-${key}-${o}`} value={o} />
          <Label htmlFor={`${id}-${key}-${o}`}>
            {intl.formatMessage(m("storage.settings.often"), { often: o })}
          </Label>
        </div>
      ))}
    </RadioGroup>
  );
  const number = (key: keyof SettingsSpec, label: string, error?: string, help?: string) => (
    <Field label={label} {...(help ? { description: help } : {})} error={error}>
      <Input
        inputMode="numeric"
        value={String(value[key])}
        onChange={(e) => set(key, e.target.value)}
        className="w-28"
        disabled={!canEdit}
      />
    </Field>
  );
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("storage.settings.monitoring"))}</CardTitle>
        <CardDescription>
          {intl.formatMessage(m("storage.settings.monitoringHelp"))}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <Form className="flex flex-col gap-5" onSubmit={submit}>
          <div className="flex items-start gap-3">
            <Switch
              id={`${id}-monitoring`}
              checked={value.monitoring === true}
              onCheckedChange={(v) => set("monitoring", v)}
              disabled={!canEdit}
            />
            <Label htmlFor={`${id}-monitoring`} className="flex flex-col items-start gap-0.5">
              <span>{intl.formatMessage(m("storage.settings.smartd"))}</span>
              <span className="font-normal text-muted-foreground text-xs">
                {intl.formatMessage(m("storage.settings.smartdHelp"))}
              </span>
            </Label>
          </div>
          <div className="flex flex-col gap-2">
            <p id={`${id}-shortTest`} className="font-medium text-sm">
              {intl.formatMessage(m("storage.settings.shortTest"))}
            </p>
            {radios("shortTest", ["daily", "weekly", "off"])}
          </div>
          <div className="flex flex-col gap-2">
            <p id={`${id}-longTest`} className="font-medium text-sm">
              {intl.formatMessage(m("storage.settings.longTest"))}
            </p>
            {radios("longTest", ["weekly", "monthly", "off"])}
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            {number(
              "testHour",
              intl.formatMessage(m("storage.settings.testHour")),
              testHour === undefined
                ? intl.formatMessage(m("storage.settings.range"), { min: 0, max: 23 })
                : undefined,
            )}
            {number(
              "temperatureWarnC",
              intl.formatMessage(m("storage.settings.warnC")),
              warn === undefined
                ? intl.formatMessage(m("storage.settings.range"), { min: 30, max: 80 })
                : undefined,
            )}
            {number(
              "temperatureCritC",
              intl.formatMessage(m("storage.settings.critC")),
              crit === undefined
                ? intl.formatMessage(m("storage.settings.range"), { min: 35, max: 90 })
                : order
                  ? intl.formatMessage(m("storage.settings.critAboveWarn"))
                  : undefined,
            )}
            {number(
              "capacityWarnPercent",
              intl.formatMessage(m("storage.settings.capacity")),
              capacity === undefined
                ? intl.formatMessage(m("storage.settings.range"), { min: 50, max: 99 })
                : undefined,
              intl.formatMessage(m("storage.settings.capacityHelp")),
            )}
            {number(
              "forecastWarnDays",
              intl.formatMessage(m("storage.settings.forecast")),
              days === undefined
                ? intl.formatMessage(m("storage.settings.range"), { min: 1, max: 365 })
                : undefined,
              intl.formatMessage(m("storage.settings.forecastHelp")),
            )}
          </div>
          {canEdit ? (
            <div className="flex justify-end">
              <Button type="submit" disabled={!valid || form === null}>
                {intl.formatMessage(m("storage.settings.save"))}
              </Button>
            </div>
          ) : null}
        </Form>
      </CardContent>
      {change.dialog}
    </Card>
  );
}

type ModuleSpec = Schemas["ModuleSpec"];
type ZFSStep = Schemas["StorageZFSSetupStep"];

/** One step of setting ZFS up, with whether it is done. */
function Step({ step, title, children }: { step: ZFSStep; title: string; children?: ReactNode }) {
  const intl = useIntl();
  const Icon = step.done ? CircleCheck : CircleDashed;
  return (
    <li className="flex gap-3">
      <Icon
        className={
          step.done
            ? "mt-0.5 size-5 shrink-0 text-success"
            : "mt-0.5 size-5 shrink-0 text-muted-foreground"
        }
        aria-hidden="true"
      />
      <div className="flex min-w-0 flex-1 flex-col gap-2">
        <p className="flex flex-wrap items-center gap-2 font-medium">
          {title}
          <Badge variant={step.done ? "success" : "outline"}>
            {intl.formatMessage(step.done ? m("storage.zfs.done") : m("storage.zfs.todo"))}
          </Badge>
        </p>
        {children}
      </div>
    </li>
  );
}

/** Lets ZFS be installed, and explains the Secure Boot key it may need. */
function ZFSSettings() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const queryClient = useQueryClient();
  const allowed = usePermission();
  const { guard } = useStepUp();
  const zfs = useZFS();
  const moduleKind = useKind("core.module").kind;
  const mod = useOne<ModuleSpec, unknown>("core.module", zfs.data?.module);
  const change = useStorageChange();
  const [password, setPassword] = useState("");
  const [again, setAgain] = useState("");
  const [busy, setBusy] = useState(false);
  // The idempotency key of the enrollment previewed, while its dialog is open.
  const [key, setKey] = useState<string | null>(null);
  if (zfs.isPending) {
    return <Skeleton className="h-64 w-full" />;
  }
  if (zfs.error || !zfs.data) {
    return (
      <ErrorState
        title={intl.formatMessage(m("storage.zfs.failed"))}
        error={zfs.error}
        onRetry={() => void zfs.refetch()}
      />
    );
  }
  const st = zfs.data;
  const step = (id: ZFSStep["id"]): ZFSStep =>
    (st.steps ?? []).find((s) => s.id === id) ?? { id, done: false, needed: true };
  const allow = () => {
    const current = mod.item;
    if (!moduleKind || !current) {
      return;
    }
    const spec: ModuleSpec = { ...current.spec, optIn: [...(current.spec.optIn ?? []), "zfs"] };
    change.launch({
      title: intl.formatMessage(m("storage.zfs.allowTitle")),
      description: intl.formatMessage(m("storage.zfs.allowHelp")),
      send: (options) =>
        updateResource(
          api,
          moduleKind,
          current.id,
          { spec, revision: current.resource.revision },
          options,
        ),
      onApplied: () => void queryClient.invalidateQueries({ queryKey: zfsKey }),
    });
  };
  const send = (dryRun: boolean, key?: string) =>
    guard(() =>
      unwrap(
        api.POST("/api/v1/storage/zfs/key", {
          params: {
            ...(dryRun ? { query: { dryRun: true } } : {}),
            ...(key ? { header: { "Idempotency-Key": key } } : {}),
          },
          body: { password },
        }),
      ),
    );
  // The key goes to the firmware outside the change pipeline, so its preview
  // is a dry run that checks the password and the server, and what it found
  // is asked about before the firmware is.
  const check = async (event: FormEvent) => {
    event.preventDefault();
    setBusy(true);
    try {
      const found = await send(true);
      if (found.pending) {
        setKey(newIdempotencyKey());
      } else {
        // The firmware trusts the key already, or Secure Boot went off, since the card loaded.
        toast.info(intl.formatMessage(m("storage.zfs.nothingToEnroll")));
        await queryClient.invalidateQueries({ queryKey: zfsKey });
      }
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };
  const enroll = async () => {
    if (!key) {
      return;
    }
    setBusy(true);
    try {
      await send(false, key);
    } catch (error) {
      // The dialog stays open, and a retry sends the same key.
      toast.error(errorMessage(intl, error));
      throw error;
    } finally {
      setBusy(false);
    }
    toast.success(intl.formatMessage(m("storage.zfs.enrolled")));
    setKey(null);
    setPassword("");
    setAgain("");
    await queryClient.invalidateQueries({ queryKey: zfsKey });
  };
  const short = password.length > 0 && password.length < 8;
  const differ = again.length > 0 && again !== password;
  const canAllow = allowed("core.module.update") && mod.item !== undefined;
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <ShieldCheck className="size-5" aria-hidden="true" />
          {intl.formatMessage(m("storage.zfs.title"))}
        </CardTitle>
        <CardDescription>{intl.formatMessage(m("storage.zfs.description"))}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {st.loaded ? (
          <Alert
            tone="success"
            title={intl.formatMessage(m("storage.zfs.ready"), { version: st.version ?? "" })}
          >
            {intl.formatMessage(m("storage.zfs.readyHelp"))}
          </Alert>
        ) : null}
        {(st.problems ?? []).map((p) =>
          p.code === "not_compiled" ? (
            <Alert
              key={p.code}
              tone="warning"
              title={intl.formatMessage(m("storage.zfs.notCompiled"), { kernel: p.kernel ?? "" })}
            >
              {intl.formatMessage(m("storage.zfs.notCompiledHelp"), { log: zfsBuildLog })}
            </Alert>
          ) : p.code === "next_kernel" ? (
            <Alert
              key={p.code}
              tone="warning"
              title={intl.formatMessage(m("storage.zfs.nextKernel"))}
            >
              {intl.formatMessage(m("storage.zfs.nextKernelHelp"), { kernel: p.kernel ?? "" })}
            </Alert>
          ) : null,
        )}
        <ol className="flex flex-col gap-5">
          <Step step={step("allow")} title={intl.formatMessage(m("storage.zfs.stepAllow"))}>
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("storage.zfs.stepAllowHelp"))}
            </p>
            {(st.software ?? []).map((s) => (
              <p key={s.id} className="text-muted-foreground text-xs">
                {intl.formatMessage(m("storage.zfs.software"), {
                  name: s.name,
                  license: s.license,
                  download: f.bytes(s.downloadBytes ?? 0),
                  disk: f.bytes(s.diskBytes ?? 0),
                })}
              </p>
            ))}
            {!st.allowed && canAllow ? (
              <Button className="w-fit" variant="outline" onClick={allow}>
                {intl.formatMessage(m("storage.zfs.allow"))}
              </Button>
            ) : null}
          </Step>
          <Step step={step("install")} title={intl.formatMessage(m("storage.zfs.stepInstall"))}>
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("storage.zfs.stepInstallHelp"))}
            </p>
          </Step>
          {st.secureBoot ? (
            <>
              <Step step={step("enroll")} title={intl.formatMessage(m("storage.zfs.stepEnroll"))}>
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(m("storage.zfs.stepEnrollHelp"))}
                </p>
                {st.installed &&
                !st.keyEnrolled &&
                !st.keyPending &&
                allowed("storage.pool.create") ? (
                  <Form className="flex flex-col gap-3" onSubmit={check}>
                    <Field
                      label={intl.formatMessage(m("storage.zfs.password"))}
                      description={intl.formatMessage(m("storage.zfs.passwordHelp"))}
                      error={short ? intl.formatMessage(m("storage.zfs.passwordShort")) : undefined}
                      check={
                        password.length < 8
                          ? intl.formatMessage(m("storage.zfs.passwordShort"))
                          : undefined
                      }
                    >
                      <Input
                        type="password"
                        autoComplete="new-password"
                        value={password}
                        onChange={(e) => setPassword(e.target.value)}
                        className="max-w-xs"
                      />
                    </Field>
                    <Field
                      label={intl.formatMessage(m("storage.zfs.passwordAgain"))}
                      error={
                        differ ? intl.formatMessage(m("storage.zfs.passwordDiffer")) : undefined
                      }
                      check={
                        again !== password
                          ? intl.formatMessage(m("storage.zfs.passwordDiffer"))
                          : undefined
                      }
                    >
                      <Input
                        type="password"
                        autoComplete="new-password"
                        value={again}
                        onChange={(e) => setAgain(e.target.value)}
                        className="max-w-xs"
                      />
                    </Field>
                    <Button type="submit" className="w-fit" busy={busy}>
                      <KeyRound aria-hidden="true" />
                      {intl.formatMessage(m("storage.zfs.enroll"))}
                    </Button>
                    <ConfirmDialog
                      open={key !== null}
                      onOpenChange={(open) => (open ? undefined : setKey(null))}
                      title={intl.formatMessage(m("storage.zfs.enrollTitle"))}
                      description={intl.formatMessage(m("storage.zfs.enrollPreview"))}
                      confirmLabel={intl.formatMessage(m("storage.zfs.enroll"))}
                      destructive={false}
                      busy={busy}
                      onConfirm={enroll}
                    />
                  </Form>
                ) : null}
              </Step>
              <Step step={step("reboot")} title={intl.formatMessage(m("storage.zfs.stepReboot"))}>
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(m("storage.zfs.stepRebootHelp"))}
                </p>
                {st.keyPending ? (
                  <Alert tone="warning" title={intl.formatMessage(m("storage.zfs.pendingTitle"))}>
                    {intl.formatMessage(m("storage.zfs.pendingHelp"))}
                  </Alert>
                ) : null}
              </Step>
            </>
          ) : (
            <li className="text-muted-foreground text-sm">
              {intl.formatMessage(m("storage.zfs.noSecureBoot"))}
            </li>
          )}
        </ol>
      </CardContent>
      {change.dialog}
    </Card>
  );
}

/** The storage settings: how disks are watched, and setting ZFS up. */
export default function StorageSettingsPage() {
  return (
    <StorageScreen>
      <div className="flex flex-col gap-6">
        <MonitoringSettings />
        <ZFSSettings />
      </div>
    </StorageScreen>
  );
}
