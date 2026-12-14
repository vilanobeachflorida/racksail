import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Trash2 } from "lucide-react";
import { type FormEvent, useEffect, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { createResource, updateResource } from "@/app/screens/resources/api";
import type { Resource } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { words as designWords, useDesignIntl } from "@/design/words";
import { useApi } from "@/lib/api/context";
import {
  customerState,
  type MeterInfo,
  type PlanSpec,
  type Unit,
  useAccounts,
  useCustomers,
  useMeters,
  usePlan,
} from "../api";
import { ChangeDialog } from "../change-dialog";
import {
  CustomerLink,
  LabelledCheckbox,
  LabelledSwitch,
  Section,
  StateBadge,
  useHostingKind,
  useMeterWords,
} from "../components";
import { m } from "../ids";

/**
 * Features plans turn on, by the names the modules that offer them read
 * through hosting.plans, in the server's order (capabilities.PlanFeatures).
 */
export const knownFeatures = [
  "always-on",
  "git-deploy",
  "staging",
  "cron",
  "ssh-keys",
  "custom-runtimes",
  "waf",
  "page-cache",
  "object-cache",
  "containers",
  "assistant",
  "analytics",
] as const;

type BackupFrequency = NonNullable<NonNullable<PlanSpec["backups"]>["frequency"]>;

/** How often a plan's accounts can be backed up, as the plan screen offers it. */
const backupFrequencies: readonly BackupFrequency[] = ["hourly", "daily", "weekly", "none"];

const gib = 1024 ** 3;

/** Whether a meter counts bytes, which the form takes in GiB. */
function inBytes(unit: Unit): boolean {
  return unit === "bytes" || unit === "bytes-per-month";
}

/** A limit as the form shows it: GiB for sizes, empty for none. */
export function toInput(value: number | undefined, unit: Unit): string {
  if (value === undefined) {
    return "";
  }
  return inBytes(unit) ? String(Math.round((value / gib) * 100) / 100) : String(value);
}

/** A limit as the form took it, or undefined for none. */
export function fromInput(text: string, unit: Unit): number | undefined {
  const t = text.trim();
  if (t === "") {
    return undefined;
  }
  const n = Number(t);
  if (!Number.isFinite(n) || n < 0) {
    return undefined;
  }
  return inBytes(unit) ? Math.round(n * gib) : Math.round(n);
}

/** A code made from a plan's name: lowercase letters, digits and hyphens. */
export function codeFrom(name: string): string {
  return name
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48);
}

const blank: PlanSpec = { name: "", code: "" };

type OverLimitAction = "notify" | "throttle" | "suspend";
const overLimitActions: readonly OverLimitAction[] = ["notify", "throttle", "suspend"];

/** The value of a meter's own action that leaves it to the plan's. */
const planAction = "plan";

/**
 * The actions of single meters with the one a meter's select set: the
 * plan's own action drops the meter's.
 */
export function withMeterAction(
  meters: Readonly<Record<string, string>> | undefined,
  meter: string,
  action: string,
): Record<string, OverLimitAction> | undefined {
  const next = { ...(meters ?? {}) } as Record<string, OverLimitAction>;
  if (action === planAction) {
    delete next[meter];
  } else {
    next[meter] = action as OverLimitAction;
  }
  return Object.keys(next).length > 0 ? next : undefined;
}

function NumberField({
  label,
  description,
  value,
  onChange,
  step,
  placeholder,
}: {
  label: string;
  description?: string;
  value: string;
  onChange: (v: string) => void;
  step?: string;
  /** What applies while the field is empty, such as a default. */
  placeholder?: string;
}) {
  return (
    <Field label={label} {...(description ? { description } : {})}>
      <Input
        type="number"
        min={0}
        step={step ?? "1"}
        inputMode="decimal"
        value={value}
        {...(placeholder ? { placeholder } : {})}
        onChange={(e) => onChange(e.target.value)}
      />
    </Field>
  );
}

/**
 * A plan, every limit of it on one screen: the resources an account's
 * processes get, the limits of each meter, what it turns on and what
 * happens over a limit. Saving shows what changes for the accounts on it
 * first.
 */
export default function PlanEditor() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const design = useDesignIntl();
  const requiredLabel = design.formatMessage(designWords.formRequiredMark);
  const api = useApi();
  const navigate = useNavigate();
  const can = usePermission();
  const { session } = useSession();
  const params = useParams({ strict: false }) as { planId?: string };
  const isNew = !params.planId;
  const id = params.planId ?? "";
  const plan = usePlan(id, !isNew);
  const kind = useHostingKind("hosting.plan");
  const home = session?.user.home;
  const scope =
    plan.data?.scope ??
    (home?.level === "reseller" && home.id
      ? { level: "reseller" as const, id: home.id }
      : { level: "server" as const });
  const meters = useMeters(scope.level === "reseller" ? `reseller:${scope.id}` : "server");
  const customers = useCustomers();
  const accounts = useAccounts();
  const changes = useResourceChanges();
  const meterWords = useMeterWords();
  const [draft, setDraft] = useState<PlanSpec>(blank);
  const [limits, setLimits] = useState<Record<string, string>>({});
  const [codeTouched, setCodeTouched] = useState(false);
  const [open, setOpen] = useState(false);
  const formId = useId();
  usePageTitle(isNew ? t(m("hosting.plans.new")) : plan.data?.spec.name);

  const revision = plan.data?.revision;
  const loaded = plan.data?.spec;
  const meterList = meters.data ?? [];
  useEffect(() => {
    if (loaded) {
      setDraft(loaded);
      setCodeTouched(true);
    }
  }, [loaded]);
  useEffect(() => {
    if (!loaded || meterList.length === 0) {
      return;
    }
    const next: Record<string, string> = {};
    for (const meter of meterList) {
      next[meter.name] = toInput(loaded.limits?.[meter.name], meter.unit);
    }
    for (const [name, v] of Object.entries(loaded.limits ?? {})) {
      next[name] ??= String(v);
    }
    setLimits(next);
  }, [loaded, meterList]);

  const flow = useChangeFlow({
    onApplied: () => (isNew ? void navigate({ to: "/hosting/plans" }) : undefined),
  });
  const onPlan = useMemo(
    () => (customers.data ?? []).filter((c) => !isNew && c.spec.plan === id),
    [customers.data, isNew, id],
  );

  if (!isNew && plan.isPending) {
    return <Skeleton className="h-96" />;
  }
  if (!isNew && (plan.isError || !plan.data)) {
    return (
      <ErrorState
        headingLevel={1}
        title={t(m("hosting.plan.failed"))}
        error={plan.error}
        onRetry={() => void plan.refetch()}
      />
    );
  }
  const editable = isNew ? can("hosting.plan.create") : can("hosting.plan.update");
  const set = (patch: Partial<PlanSpec>) => setDraft((d) => ({ ...d, ...patch }));
  const res = draft.resources ?? {};
  const setRes = (patch: Partial<NonNullable<PlanSpec["resources"]>>) =>
    set({ resources: { ...res, ...patch } });
  const over = draft.overLimit ?? {};
  const setOver = (patch: Partial<NonNullable<PlanSpec["overLimit"]>>) =>
    set({ overLimit: { ...over, ...patch } });
  const backups = draft.backups ?? {};
  const setBackups = (patch: Partial<NonNullable<PlanSpec["backups"]>>) =>
    set({ backups: { ...backups, ...patch } });
  const num = (v: string): number | undefined =>
    v.trim() === "" ? undefined : Math.max(0, Math.round(Number(v)));
  const unitOf = (name: string): Unit => meterList.find((x) => x.name === name)?.unit ?? "count";

  const spec = (): PlanSpec => {
    const out: Record<string, number> = {};
    for (const [name, text] of Object.entries(limits)) {
      const v = fromInput(text, unitOf(name));
      if (v !== undefined) {
        out[name] = v;
      }
    }
    return { ...draft, name: draft.name.trim(), limits: out };
  };
  const save = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    setOpen(true);
    const body = spec();
    flow
      .preview({
        send: (options) =>
          isNew
            ? createResource(api, kind, { spec: body, scope }, options)
            : updateResource(
                api,
                kind,
                id,
                { spec: body, ...(revision ? { revision } : {}) },
                options,
              ),
      })
      .catch(() => {});
  };

  const meterField = (meter: MeterInfo) => {
    const title = meterWords.title(meter.name, meter.title);
    const description = meterWords.description(meter.name, meter.description);
    return (
      <NumberField
        key={meter.name}
        label={inBytes(meter.unit) ? t(m("hosting.plan.limitGiB"), { what: title }) : title}
        {...(description ? { description } : {})}
        step={inBytes(meter.unit) ? "0.01" : "1"}
        value={limits[meter.name] ?? ""}
        onChange={(v) => setLimits((l) => ({ ...l, [meter.name]: v }))}
      />
    );
  };
  // Each limit the plan sets may be handled its own way when an account
  // stays over it.
  const limited = meterList.filter(
    (meter) => (limits[meter.name] ?? "").trim() !== "" || over.meters?.[meter.name],
  );

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {isNew ? t(m("hosting.plans.new")) : plan.data?.spec.name}
          </h1>
          <p className="text-muted-foreground text-sm">{t(m("hosting.plan.description"))}</p>
        </div>
        <div className="flex gap-2">
          {!isNew && plan.data && kind && can("hosting.plan.delete") ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              disabled={onPlan.length > 0}
              title={onPlan.length > 0 ? t(m("hosting.plan.inUse")) : undefined}
              onClick={() =>
                changes.launch({ kind, resources: [plan.data as unknown as Resource] })
              }
            >
              <Trash2 aria-hidden="true" />
              {t(m("hosting.plan.delete"))}
            </Button>
          ) : null}
          {editable ? (
            <Button type="submit" form={formId}>
              {t(m("hosting.preview"))}
            </Button>
          ) : null}
        </div>
      </header>

      <Form id={formId} className="flex flex-col gap-6" onSubmit={save}>
        <fieldset disabled={!editable} className="flex flex-col gap-6">
          <Section title={t(m("hosting.plan.basics"))}>
            <div className="grid gap-4 md:grid-cols-2">
              <Field
                label={t(m("hosting.plan.name"))}
                check={
                  draft.name.trim() ? undefined : design.formatMessage(designWords.formRequired)
                }
                required
                requiredLabel={requiredLabel}
              >
                <Input
                  required
                  value={draft.name}
                  maxLength={64}
                  onChange={(e) =>
                    set({
                      name: e.target.value,
                      ...(codeTouched ? {} : { code: codeFrom(e.target.value) }),
                    })
                  }
                />
              </Field>
              <Field
                label={t(m("hosting.plan.code"))}
                description={t(m("hosting.plan.codeHelp"))}
                required
                requiredLabel={requiredLabel}
              >
                <Input
                  required
                  value={draft.code}
                  maxLength={48}
                  className="font-mono"
                  onChange={(e) => {
                    setCodeTouched(true);
                    set({ code: e.target.value });
                  }}
                />
              </Field>
              <Field label={t(m("hosting.plan.about"))} className="md:col-span-2">
                <Textarea
                  value={draft.description ?? ""}
                  maxLength={500}
                  rows={2}
                  onChange={(e) => set({ description: e.target.value })}
                />
              </Field>
              <LabelledSwitch
                checked={Boolean(draft.retired)}
                onCheckedChange={(retired) => set({ retired })}
              >
                {t(m("hosting.plan.retired"))}
              </LabelledSwitch>
            </div>
          </Section>

          <Section
            title={t(m("hosting.plan.resources"))}
            description={t(m("hosting.plan.resourcesHelp"))}
          >
            <div className="grid gap-4 md:grid-cols-3">
              <NumberField
                label={t(m("hosting.plan.cpu"))}
                description={t(m("hosting.plan.cpuHelp"))}
                value={res.cpu === undefined ? "" : String(res.cpu)}
                onChange={(v) => setRes({ cpu: num(v) })}
              />
              <NumberField
                label={t(m("hosting.plan.memoryGiB"))}
                step="0.25"
                value={toInput(res.memory, "bytes")}
                onChange={(v) => setRes({ memory: fromInput(v, "bytes") })}
              />
              <NumberField
                label={t(m("hosting.plan.processes"))}
                value={res.processes === undefined ? "" : String(res.processes)}
                onChange={(v) => setRes({ processes: num(v) })}
              />
              <NumberField
                label={t(m("hosting.plan.diskSpeed"))}
                description={t(m("hosting.plan.weightHelp"))}
                value={res.diskSpeed === undefined ? "" : String(res.diskSpeed)}
                onChange={(v) => setRes({ diskSpeed: num(v) })}
              />
              <NumberField
                label={t(m("hosting.plan.cpuWeight"))}
                description={t(m("hosting.plan.weightHelp"))}
                value={res.cpuWeight === undefined ? "" : String(res.cpuWeight)}
                onChange={(v) => setRes({ cpuWeight: num(v) })}
              />
            </div>
          </Section>

          <Section
            title={t(m("hosting.plan.limits"))}
            description={t(m("hosting.plan.limitsHelp"))}
          >
            {meters.isError ? (
              <ErrorState
                title={t(m("hosting.plan.metersFailed"))}
                error={meters.error}
                onRetry={() => void meters.refetch()}
              />
            ) : meters.isPending ? (
              <Skeleton className="h-32" />
            ) : (
              <div className="grid gap-4 md:grid-cols-3">{meterList.map(meterField)}</div>
            )}
          </Section>

          <Section title={t(m("hosting.plan.features"))}>
            <div className="grid gap-4 md:grid-cols-3">
              <LabelledSwitch
                checked={Boolean(draft.shell)}
                onCheckedChange={(shell) => set({ shell })}
              >
                {t(m("hosting.plan.shell"))}
              </LabelledSwitch>
              <LabelledSwitch
                checked={Boolean(draft.dedicatedIp)}
                onCheckedChange={(dedicatedIp) => set({ dedicatedIp })}
              >
                {t(m("hosting.plan.dedicatedIp"))}
              </LabelledSwitch>
              <Field
                label={t(m("hosting.plan.isolation"))}
                description={t(m("hosting.plan.isolationHelp"))}
              >
                {(control) => (
                  <Select
                    value={draft.isolation ?? "sandbox"}
                    onValueChange={(v) => set({ isolation: v as PlanSpec["isolation"] })}
                  >
                    <SelectTrigger {...control}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {(["sandbox", "container", "vm"] as const).map((v) => (
                        <SelectItem key={v} value={v}>
                          {t(m("hosting.plan.isolationValue"), { isolation: v })}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              </Field>
            </div>
            <fieldset className="flex flex-col gap-2">
              <legend className="mb-1 font-medium text-sm">{t(m("hosting.plan.turnsOn"))}</legend>
              <p className="mb-2 text-muted-foreground text-xs">
                {t(m("hosting.plan.turnsOnHelp"))}
              </p>
              <div className="grid gap-2 sm:grid-cols-2 md:grid-cols-3">
                {knownFeatures.map((feature) => {
                  const on = (draft.features ?? []).includes(feature);
                  return (
                    <LabelledCheckbox
                      key={feature}
                      checked={on}
                      onCheckedChange={(checked) =>
                        set({
                          features: checked
                            ? [...(draft.features ?? []), feature]
                            : (draft.features ?? []).filter((f) => f !== feature),
                        })
                      }
                    >
                      {t(m("hosting.feature"), { key: feature.replaceAll("-", "_"), feature })}
                    </LabelledCheckbox>
                  );
                })}
              </div>
            </fieldset>
          </Section>

          <Section
            title={t(m("hosting.plan.backups"))}
            description={t(m("hosting.plan.backupsHelp"))}
          >
            <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-5">
              <Field label={t(m("hosting.plan.frequency"))}>
                {(control) => (
                  <Select
                    value={backups.frequency ?? "daily"}
                    onValueChange={(v) => setBackups({ frequency: v as BackupFrequency })}
                  >
                    <SelectTrigger {...control}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {backupFrequencies.map((v) => (
                        <SelectItem key={v} value={v}>
                          {t(m("hosting.plan.frequencyValue"), { frequency: v })}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              </Field>
              <NumberField
                label={t(m("hosting.plan.keepHourly"))}
                value={backups.keepHourly === undefined ? "" : String(backups.keepHourly)}
                onChange={(v) => setBackups({ keepHourly: num(v) })}
              />
              <NumberField
                label={t(m("hosting.plan.keepDaily"))}
                value={backups.keepDaily === undefined ? "" : String(backups.keepDaily)}
                onChange={(v) => setBackups({ keepDaily: num(v) })}
              />
              <NumberField
                label={t(m("hosting.plan.keepWeekly"))}
                value={backups.keepWeekly === undefined ? "" : String(backups.keepWeekly)}
                onChange={(v) => setBackups({ keepWeekly: num(v) })}
              />
              <NumberField
                label={t(m("hosting.plan.keepMonthly"))}
                value={backups.keepMonthly === undefined ? "" : String(backups.keepMonthly)}
                onChange={(v) => setBackups({ keepMonthly: num(v) })}
              />
            </div>
          </Section>

          <Section
            title={t(m("hosting.plan.overLimit"))}
            description={t(m("hosting.plan.overLimitHelp"))}
          >
            <div className="grid gap-4 md:grid-cols-3">
              <Field label={t(m("hosting.plan.action"))}>
                {(control) => (
                  <Select
                    value={over.action ?? "notify"}
                    onValueChange={(v) => setOver({ action: v as OverLimitAction })}
                  >
                    <SelectTrigger {...control}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {overLimitActions.map((v) => (
                        <SelectItem key={v} value={v}>
                          {t(m("hosting.plan.actionValue"), { action: v })}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              </Field>
              <NumberField
                label={t(m("hosting.plan.warnPercent"))}
                placeholder="80"
                value={over.warnPercent === undefined ? "" : String(over.warnPercent)}
                onChange={(v) => setOver({ warnPercent: num(v) })}
              />
              <NumberField
                label={t(m("hosting.plan.graceHours"))}
                placeholder="0"
                value={over.graceHours === undefined ? "" : String(over.graceHours)}
                onChange={(v) => setOver({ graceHours: num(v) })}
              />
              <NumberField
                label={t(m("hosting.plan.throttleCpu"))}
                placeholder="25"
                value={over.throttle?.cpu === undefined ? "" : String(over.throttle.cpu)}
                onChange={(v) => setOver({ throttle: { ...over.throttle, cpu: num(v) } })}
              />
              <NumberField
                label={t(m("hosting.plan.throttleDisk"))}
                placeholder="10"
                value={
                  over.throttle?.diskSpeed === undefined ? "" : String(over.throttle.diskSpeed)
                }
                onChange={(v) => setOver({ throttle: { ...over.throttle, diskSpeed: num(v) } })}
              />
            </div>
            {limited.length > 0 ? (
              <fieldset className="flex flex-col gap-3">
                <legend className="mb-1 font-medium text-sm">
                  {t(m("hosting.plan.meterActions"))}
                </legend>
                <p className="text-muted-foreground text-sm">
                  {t(m("hosting.plan.meterActionsHelp"))}
                </p>
                <div className="grid gap-4 md:grid-cols-3">
                  {limited.map((meter) => (
                    <Field key={meter.name} label={meterWords.title(meter.name, meter.title)}>
                      {(control) => (
                        <Select
                          value={over.meters?.[meter.name] ?? planAction}
                          onValueChange={(v) =>
                            setOver({ meters: withMeterAction(over.meters, meter.name, v) })
                          }
                        >
                          <SelectTrigger {...control}>
                            <SelectValue />
                          </SelectTrigger>
                          <SelectContent>
                            <SelectItem value={planAction}>
                              {t(m("hosting.plan.meterActionPlan"), {
                                action: over.action ?? "notify",
                              })}
                            </SelectItem>
                            {overLimitActions.map((v) => (
                              <SelectItem key={v} value={v}>
                                {t(m("hosting.plan.actionValue"), { action: v })}
                              </SelectItem>
                            ))}
                          </SelectContent>
                        </Select>
                      )}
                    </Field>
                  ))}
                </div>
              </fieldset>
            ) : null}
          </Section>
        </fieldset>
      </Form>

      {!isNew ? (
        <Section title={t(m("hosting.plan.accounts"), { count: onPlan.length })}>
          {customers.isError ? (
            <ErrorState
              title={t(m("hosting.customers.failed"))}
              error={customers.error}
              onRetry={() => void customers.refetch()}
            />
          ) : onPlan.length === 0 ? (
            <p className="text-muted-foreground text-sm">{t(m("hosting.plan.noAccounts"))}</p>
          ) : (
            <ul className="flex flex-col gap-2">
              {onPlan.map((c) => (
                <li key={c.id} className="flex items-center justify-between gap-3">
                  <CustomerLink id={c.id}>
                    {accounts.data?.get(c.scope.id ?? "")?.spec.name ?? c.scope.id}
                  </CustomerLink>
                  <StateBadge state={customerState(c)} />
                </li>
              ))}
            </ul>
          )}
        </Section>
      ) : (
        <p className="text-muted-foreground text-sm">
          <Link
            activeOptions={{ exact: true }}
            to="/hosting/plans"
            className="underline-offset-4 hover:underline"
          >
            {t(m("hosting.plan.back"))}
          </Link>
        </p>
      )}
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={isNew ? t(m("hosting.plans.new")) : t(m("hosting.plan.save"))}
        flow={flow}
      />
      {changes.dialog}
    </div>
  );
}
