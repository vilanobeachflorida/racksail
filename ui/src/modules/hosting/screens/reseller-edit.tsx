import { useNavigate, useParams } from "@tanstack/react-router";
import { type FormEvent, useEffect, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePageTitle } from "@/app/page-title";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { createResource, updateResource } from "@/app/screens/resources/api";
import { newResourceID } from "@/app/screens/resources/ids";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { words as designWords, useDesignIntl } from "@/design/words";
import type { Schemas } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { type Unit, useMeters, useReseller } from "../api";
import { ChangeDialog } from "../change-dialog";
import {
  LabelledSwitch,
  Section,
  useHostingKind,
  useMeterWords,
  useServerAdmin,
} from "../components";
import { m } from "../ids";
import { fromInput, toInput } from "./plan";

type ResellerSpec = Schemas["HostingResellerSpec"];

/** A list typed as words separated by commas or spaces. */
export function words(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((w) => w.trim().toLowerCase())
    .filter(Boolean);
}

/**
 * A reseller's settings: who they are, what they may sell, their brand
 * and their own names for the server's name servers. The allocation and
 * the addresses are the server's admins' to give.
 */
export default function ResellerEditor() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const design = useDesignIntl();
  const api = useApi();
  const navigate = useNavigate();
  const params = useParams({ strict: false }) as { resellerId?: string };
  const isNew = !params.resellerId;
  const reseller = useResellerMaybe(params.resellerId);
  const kind = useHostingKind("hosting.reseller");
  // What a reseller may sell and its addresses are the server's admins'
  // to give; its own people see them and change the rest.
  const admin = useServerAdmin();
  // Its own people read the meters as the reseller's, which they may.
  const meters = useMeters(
    admin || !params.resellerId ? "server" : `reseller:${params.resellerId}`,
  );
  const meterWords = useMeterWords();
  const [draft, setDraft] = useState<ResellerSpec>({ name: "" });
  const [limits, setLimits] = useState<Record<string, string>>({});
  const [nameservers, setNameservers] = useState("");
  const [addresses, setAddresses] = useState("");
  const [open, setOpen] = useState(false);
  const formId = useId();
  const [id] = useState(() => params.resellerId ?? newResourceID("rsl"));
  usePageTitle(isNew ? t(m("hosting.resellers.new")) : reseller.data?.spec.name);
  const loaded = reseller.data?.spec;
  // The query's own list, which keeps between renders, or none yet.
  const meterList = meters.data;
  useEffect(() => {
    if (!loaded) {
      return;
    }
    setDraft(loaded);
    setNameservers((loaded.nameservers ?? []).join("\n"));
    setAddresses((loaded.addresses ?? []).join("\n"));
  }, [loaded]);
  useEffect(() => {
    if (!meterList) {
      return;
    }
    const next: Record<string, string> = {};
    for (const meter of meterList) {
      next[meter.name] = toInput(loaded?.allocation?.limits?.[meter.name], meter.unit);
    }
    setLimits(next);
  }, [loaded, meterList]);
  const flow = useChangeFlow({
    onApplied: () => void navigate({ to: `/hosting/resellers/${id}` }),
  });

  if (!isNew && reseller.isPending) {
    return <Skeleton className="h-96" />;
  }
  if (!isNew && (reseller.isError || !reseller.data)) {
    return (
      <ErrorState
        headingLevel={1}
        title={t(m("hosting.reseller.failed"))}
        error={reseller.error}
        onRetry={() => void reseller.refetch()}
      />
    );
  }
  const set = (patch: Partial<ResellerSpec>) => setDraft((d) => ({ ...d, ...patch }));
  const allocation = draft.allocation ?? {};
  // The most any one plan of the reseller's may give an account.
  const caps = allocation.resources ?? {};
  const setCaps = (patch: Partial<NonNullable<typeof caps>>) =>
    set({ allocation: { ...allocation, resources: { ...caps, ...patch } } });
  const count = (v: string): number | undefined =>
    v.trim() === "" ? undefined : Math.max(0, Math.round(Number(v)));
  const branding = draft.branding ?? {};
  const contact = draft.contact ?? {};
  const save = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    // Lists left empty are left out, as the reseller's spec reads best.
    const { nameservers: _nameservers, addresses: _addresses, ...rest } = draft;
    const ns = words(nameservers);
    const ips = admin ? words(addresses) : (loaded?.addresses ?? []);
    const spec: ResellerSpec = {
      ...rest,
      name: draft.name.trim(),
      allocation: admin ? allocationOf(allocation, limits, meterList) : loaded?.allocation,
      ...(ns.length > 0 ? { nameservers: ns } : {}),
      ...(ips.length > 0 ? { addresses: ips } : {}),
    };
    setOpen(true);
    const revision = reseller.data?.revision;
    flow
      .preview({
        send: (options) =>
          isNew
            ? createResource(api, kind, { id, scope: { level: "reseller", id }, spec }, options)
            : updateResource(api, kind, id, { spec, ...(revision ? { revision } : {}) }, options),
      })
      .catch(() => {});
  };

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {isNew ? t(m("hosting.resellers.new")) : reseller.data?.spec.name}
          </h1>
          <p className="text-muted-foreground text-sm">{t(m("hosting.reseller.editHelp"))}</p>
        </div>
        <Button type="submit" form={formId}>
          {t(m("hosting.preview"))}
        </Button>
      </header>
      <Form id={formId} className="flex flex-col gap-6" onSubmit={save}>
        <Section title={t(m("hosting.reseller.who"))}>
          <div className="grid gap-4 md:grid-cols-2">
            <Field
              label={t(m("hosting.reseller.name"))}
              check={draft.name.trim() ? undefined : design.formatMessage(designWords.formRequired)}
              required
              requiredLabel={design.formatMessage(designWords.formRequiredMark)}
            >
              <Input
                required
                value={draft.name}
                maxLength={128}
                onChange={(e) => set({ name: e.target.value })}
              />
            </Field>
            <Field label={t(m("hosting.reseller.email"))}>
              <Input
                type="email"
                value={contact.email ?? ""}
                onChange={(e) => set({ contact: { ...contact, email: e.target.value } })}
              />
            </Field>
            <Field label={t(m("hosting.reseller.note"))} className="md:col-span-2">
              <Textarea
                value={draft.note ?? ""}
                rows={2}
                maxLength={1000}
                onChange={(e) => set({ note: e.target.value })}
              />
            </Field>
          </div>
        </Section>
        <Section
          title={t(m("hosting.reseller.allocation"))}
          description={t(
            m(admin ? "hosting.reseller.allocationHelp" : "hosting.reseller.allocationGiven"),
          )}
        >
          {meters.isError ? (
            <ErrorState
              title={t(m("hosting.plan.metersFailed"))}
              error={meters.error}
              onRetry={() => void meters.refetch()}
            />
          ) : null}
          <div className="grid gap-4 md:grid-cols-3">
            <Field label={t(m("hosting.reseller.accounts"))}>
              <Input
                type="number"
                min={0}
                disabled={!admin}
                value={allocation.accounts === undefined ? "" : String(allocation.accounts)}
                onChange={(e) =>
                  set({
                    allocation: {
                      ...allocation,
                      accounts: e.target.value === "" ? undefined : Number(e.target.value),
                    },
                  })
                }
              />
            </Field>
            {(meterList ?? []).map((meter) => (
              <Field
                key={meter.name}
                label={
                  meter.unit === "bytes" || meter.unit === "bytes-per-month"
                    ? t(m("hosting.plan.limitGiB"), {
                        what: meterWords.title(meter.name, meter.title),
                      })
                    : meterWords.title(meter.name, meter.title)
                }
              >
                <Input
                  type="number"
                  min={0}
                  step="any"
                  disabled={!admin}
                  value={limits[meter.name] ?? ""}
                  onChange={(e) => setLimits((l) => ({ ...l, [meter.name]: e.target.value }))}
                />
              </Field>
            ))}
            <LabelledSwitch
              disabled={!admin}
              checked={Boolean(allocation.oversell)}
              onCheckedChange={(oversell) => set({ allocation: { ...allocation, oversell } })}
            >
              {t(m("hosting.reseller.oversell"))}
            </LabelledSwitch>
          </div>
          <fieldset className="flex flex-col gap-3">
            <legend className="mb-1 font-medium text-sm">
              {t(m("hosting.reseller.planResources"))}
            </legend>
            <p className="text-muted-foreground text-sm">
              {t(m("hosting.reseller.planResourcesHelp"))}
            </p>
            <div className="grid gap-4 md:grid-cols-3">
              <Field
                label={t(m("hosting.plan.cpu"))}
                description={t(m("hosting.reseller.cpuHelp"))}
              >
                <Input
                  type="number"
                  min={0}
                  disabled={!admin}
                  value={caps.cpu === undefined ? "" : String(caps.cpu)}
                  onChange={(e) => setCaps({ cpu: count(e.target.value) })}
                />
              </Field>
              <Field label={t(m("hosting.plan.memoryGiB"))}>
                <Input
                  type="number"
                  min={0}
                  step="0.25"
                  disabled={!admin}
                  value={toInput(caps.memory, "bytes")}
                  onChange={(e) => setCaps({ memory: fromInput(e.target.value, "bytes") })}
                />
              </Field>
              <Field label={t(m("hosting.plan.processes"))}>
                <Input
                  type="number"
                  min={0}
                  disabled={!admin}
                  value={caps.processes === undefined ? "" : String(caps.processes)}
                  onChange={(e) => setCaps({ processes: count(e.target.value) })}
                />
              </Field>
            </div>
          </fieldset>
        </Section>
        <Section
          title={t(m("hosting.reseller.brand"))}
          description={t(m("hosting.reseller.brandHelp"))}
        >
          <div className="grid gap-4 md:grid-cols-2">
            <Field
              label={t(m("hosting.reseller.panelHostname"))}
              description={t(m("hosting.reseller.panelHostnameHelp"))}
            >
              <Input
                value={branding.panelHostname ?? ""}
                onChange={(e) =>
                  set({
                    branding: { ...branding, panelHostname: e.target.value.trim().toLowerCase() },
                  })
                }
              />
            </Field>
            <Field label={t(m("hosting.reseller.supportEmail"))}>
              <Input
                type="email"
                value={branding.supportEmail ?? ""}
                onChange={(e) => set({ branding: { ...branding, supportEmail: e.target.value } })}
              />
            </Field>
            <Field label={t(m("hosting.reseller.supportUrl"))}>
              <Input
                type="url"
                value={branding.supportUrl ?? ""}
                onChange={(e) => set({ branding: { ...branding, supportUrl: e.target.value } })}
              />
            </Field>
            <Field
              label={t(m("hosting.reseller.nameservers"))}
              description={t(m("hosting.reseller.nameserversHelp"))}
            >
              <Textarea
                rows={2}
                className="font-mono"
                value={nameservers}
                onChange={(e) => setNameservers(e.target.value)}
              />
            </Field>
            <Field
              label={t(m("hosting.reseller.addresses"))}
              description={t(m("hosting.reseller.addressesHelp"))}
            >
              <Textarea
                rows={2}
                className="font-mono"
                disabled={!admin}
                value={addresses}
                onChange={(e) => setAddresses(e.target.value)}
              />
            </Field>
          </div>
        </Section>
      </Form>
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={t(m("hosting.reseller.save"))}
        flow={flow}
      />
    </div>
  );
}

/**
 * The allocation an admin saves: the limits typed for each meter, or the
 * ones it had while the meters haven't loaded, so a failed load never
 * wipes them.
 */
export function allocationOf(
  allocation: NonNullable<ResellerSpec["allocation"]>,
  limits: Record<string, string>,
  meters: readonly { name: string; unit: Unit }[] | undefined,
): NonNullable<ResellerSpec["allocation"]> {
  if (!meters) {
    return allocation;
  }
  const capped: Record<string, number> = {};
  for (const meter of meters) {
    const v = fromInput(limits[meter.name] ?? "", meter.unit);
    if (v !== undefined) {
      capped[meter.name] = v;
    }
  }
  return { ...allocation, limits: capped };
}

/** A reseller being edited, or nothing for a new one. */
function useResellerMaybe(id: string | undefined) {
  const query = useReseller(id ?? "", Boolean(id));
  return id ? query : { ...query, isPending: false, isError: false, data: undefined };
}
