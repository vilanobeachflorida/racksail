import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { type FormEvent, useEffect, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePageTitle } from "@/app/page-title";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { updateResource } from "@/app/screens/resources/api";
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
  type CustomerSpec,
  type Plan,
  useAccounts,
  useCustomer,
  useMeters,
  usePlans,
} from "../api";
import { ChangeDialog } from "../change-dialog";
import { Section, useHostingKind, useMeterWords } from "../components";
import { m } from "../ids";
import { fromInput, toInput } from "./plan";

/**
 * The plans an account can be put on: those of whoever sells it hosting,
 * its reseller's or the server's, that aren't retired, with the one it is
 * on whatever it is.
 */
export function plansFor(plans: readonly Plan[], seller: string, current: string): Plan[] {
  return plans.filter(
    (p) =>
      p.id === current ||
      (!p.spec.retired &&
        (p.scope.level === "reseller" ? `reseller:${p.scope.id}` : "server") === seller),
  );
}

/**
 * A customer's plan and the limits of its own, who its emails go to and
 * where its billing system keeps it. Its state changes through its
 * actions, not here. Saving shows what changes for the account first.
 */
export default function CustomerEditor() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const design = useDesignIntl();
  const api = useApi();
  const navigate = useNavigate();
  const { customerId } = useParams({ strict: false }) as { customerId: string };
  const customer = useCustomer(customerId);
  const accounts = useAccounts();
  const kind = useHostingKind("hosting.customer");
  const c = customer.data;
  const account = c ? accounts.data?.get(c.scope.id ?? "") : undefined;
  const reseller = account?.spec.reseller;
  const seller = reseller ? `reseller:${reseller}` : "server";
  const plans = usePlans(seller);
  const meters = useMeters(seller);
  const meterWords = useMeterWords();
  const [draft, setDraft] = useState<CustomerSpec | null>(null);
  const [overrides, setOverrides] = useState<Record<string, string>>({});
  const [open, setOpen] = useState(false);
  const formId = useId();
  usePageTitle(account?.spec.name);
  const loaded = c?.spec;
  const meterList = meters.data ?? [];
  useEffect(() => {
    if (loaded) {
      setDraft(loaded);
    }
  }, [loaded]);
  useEffect(() => {
    if (!loaded || meterList.length === 0) {
      return;
    }
    const next: Record<string, string> = {};
    for (const meter of meterList) {
      next[meter.name] = toInput(loaded.overrides?.[meter.name], meter.unit);
    }
    setOverrides(next);
  }, [loaded, meterList]);
  const flow = useChangeFlow({
    onApplied: () => void navigate({ to: `/hosting/customers/${customerId}` }),
  });

  if (customer.isPending || !draft) {
    return customer.isError ? (
      <ErrorState
        headingLevel={1}
        title={t(m("hosting.customer.failed"))}
        error={customer.error}
        onRetry={() => void customer.refetch()}
      />
    ) : (
      <Skeleton className="h-96" />
    );
  }
  if (!c) {
    return (
      <ErrorState
        headingLevel={1}
        title={t(m("hosting.customer.failed"))}
        error={null}
        onRetry={() => void customer.refetch()}
      />
    );
  }
  const offered = plansFor(plans.data ?? [], seller, c.spec.plan);
  const contact = draft.contact ?? {};
  const billing = draft.billing ?? {};
  const set = (patch: Partial<CustomerSpec>) => setDraft((d) => (d ? { ...d, ...patch } : d));
  const save = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const own: Record<string, number> = {};
    for (const meter of meterList) {
      const v = fromInput(overrides[meter.name] ?? "", meter.unit);
      if (v !== undefined) {
        own[meter.name] = v;
      }
    }
    const { overrides: _overrides, ...rest } = draft;
    const spec: CustomerSpec = {
      ...rest,
      ...(Object.keys(own).length > 0 ? { overrides: own } : {}),
    };
    setOpen(true);
    flow
      .preview({
        send: (options) =>
          updateResource(
            api,
            kind,
            c.id,
            { spec, ...(c.revision ? { revision: c.revision } : {}) },
            options,
          ),
      })
      .catch(() => {});
  };
  const name = account?.spec.name ?? c.scope.id ?? c.id;

  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{t(m("hosting.customerEdit.title"), { name })}</h1>
          <p className="text-muted-foreground text-sm">
            {t(m("hosting.customerEdit.description"))}
          </p>
        </div>
        <Button type="submit" form={formId}>
          {t(m("hosting.preview"))}
        </Button>
      </header>
      <Form id={formId} className="flex flex-col gap-6" onSubmit={save}>
        <Section
          title={t(m("hosting.customer.plan"))}
          description={t(m("hosting.customerEdit.planHelp"))}
        >
          <Field
            label={t(m("hosting.customers.plan"))}
            check={draft.plan ? undefined : design.formatMessage(designWords.formEnum)}
            required
            requiredLabel={design.formatMessage(designWords.formRequiredMark)}
          >
            {(control) => (
              <Select value={draft.plan} onValueChange={(plan) => set({ plan })}>
                <SelectTrigger {...control}>
                  <SelectValue placeholder={t(m("hosting.open.choosePlan"))} />
                </SelectTrigger>
                <SelectContent>
                  {offered.map((p) => (
                    <SelectItem key={p.id} value={p.id}>
                      {p.spec.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
        </Section>
        <Section
          title={t(m("hosting.customer.overrides"))}
          description={t(m("hosting.customerEdit.overridesHelp"))}
        >
          {meters.isPending ? (
            <Skeleton className="h-32" />
          ) : (
            <div className="grid gap-4 md:grid-cols-3">
              {meterList.map((meter) => {
                const title = meterWords.title(meter.name, meter.title);
                const bytes = meter.unit === "bytes" || meter.unit === "bytes-per-month";
                return (
                  <Field
                    key={meter.name}
                    label={bytes ? t(m("hosting.plan.limitGiB"), { what: title }) : title}
                  >
                    <Input
                      type="number"
                      min={0}
                      step={bytes ? "0.01" : "1"}
                      value={overrides[meter.name] ?? ""}
                      onChange={(e) =>
                        setOverrides((o) => ({ ...o, [meter.name]: e.target.value }))
                      }
                    />
                  </Field>
                );
              })}
            </div>
          )}
        </Section>
        <Section title={t(m("hosting.customer.customer"))}>
          <div className="grid gap-4 md:grid-cols-3">
            <Field label={t(m("hosting.open.name"))}>
              <Input
                value={contact.name ?? ""}
                maxLength={128}
                onChange={(e) => set({ contact: { ...contact, name: e.target.value } })}
              />
            </Field>
            <Field label={t(m("hosting.open.email"))} description={t(m("hosting.open.emailHelp"))}>
              <Input
                type="email"
                value={contact.email ?? ""}
                maxLength={254}
                onChange={(e) => set({ contact: { ...contact, email: e.target.value } })}
              />
            </Field>
            <Field
              label={t(m("hosting.emails.locale"))}
              description={t(m("hosting.customerEdit.localeHelp"))}
            >
              <Input
                value={contact.locale ?? ""}
                maxLength={35}
                onChange={(e) => set({ contact: { ...contact, locale: e.target.value.trim() } })}
              />
            </Field>
          </div>
        </Section>
        <Section
          title={t(m("hosting.customer.billing"))}
          description={t(m("hosting.customerEdit.billingHelp"))}
        >
          <div className="grid gap-4 md:grid-cols-3">
            <Field label={t(m("hosting.billing.provider"))}>
              <Input
                value={billing.system ?? ""}
                maxLength={64}
                onChange={(e) => set({ billing: { ...billing, system: e.target.value } })}
              />
            </Field>
            <Field label={t(m("hosting.customerEdit.billingCustomer"))}>
              <Input
                value={billing.customer ?? ""}
                maxLength={128}
                className="font-mono"
                onChange={(e) => set({ billing: { ...billing, customer: e.target.value } })}
              />
            </Field>
            <Field label={t(m("hosting.customers.billing"))}>
              <Input
                value={billing.service ?? ""}
                maxLength={128}
                className="font-mono"
                onChange={(e) => set({ billing: { ...billing, service: e.target.value } })}
              />
            </Field>
            <Field label={t(m("hosting.reseller.note"))} className="md:col-span-3">
              <Textarea
                value={draft.note ?? ""}
                rows={2}
                maxLength={1000}
                onChange={(e) => set({ note: e.target.value })}
              />
            </Field>
          </div>
        </Section>
      </Form>
      <p className="text-muted-foreground text-sm">
        <Link
          activeOptions={{ exact: true }}
          to="/hosting/customers/$customerId"
          params={{ customerId }}
          className="underline-offset-4 hover:underline"
        >
          {t(m("hosting.customerEdit.back"), { name })}
        </Link>
      </p>
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={t(m("hosting.customerEdit.save"))}
        flow={flow}
      />
    </div>
  );
}
