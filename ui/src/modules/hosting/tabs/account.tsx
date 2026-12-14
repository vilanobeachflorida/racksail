import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { createResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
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
import type { ResourceContext } from "@/modules/types";
import { customerState, useCustomerOf, usePlans, useUsage } from "../api";
import { ChangeDialog } from "../change-dialog";
import { CustomerLink, Section, StateBadge, UsageList, useHostingKind } from "../components";
import { m } from "../ids";

/** Puts an account that has no plan on one. */
function PutOnPlan({
  account,
  name,
  reseller,
}: {
  account: string;
  name: string | undefined;
  reseller: string | undefined;
}) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const design = useDesignIntl();
  const api = useApi();
  const kind = useHostingKind("hosting.customer");
  const plans = usePlans(reseller ? `reseller:${reseller}` : "server");
  const [plan, setPlan] = useState("");
  const [email, setEmail] = useState("");
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow();
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    setOpen(true);
    flow
      .preview({
        send: (options) =>
          createResource(
            api,
            kind,
            {
              scope: { level: "account", id: account },
              spec: {
                plan,
                contact: {
                  ...(name ? { name } : {}),
                  ...(email.trim() ? { email: email.trim() } : {}),
                },
              },
            },
            options,
          ),
      })
      .catch(() => {});
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <p className="text-muted-foreground text-sm">{t(m("hosting.tab.noPlan"))}</p>
      <div className="grid gap-4 md:grid-cols-2">
        <Field
          label={t(m("hosting.open.plan"))}
          check={plan ? undefined : design.formatMessage(designWords.formEnum)}
          required
          requiredLabel={design.formatMessage(designWords.formRequiredMark)}
        >
          {(control) => (
            <Select value={plan} onValueChange={setPlan}>
              <SelectTrigger {...control}>
                <SelectValue placeholder={t(m("hosting.open.choosePlan"))} />
              </SelectTrigger>
              <SelectContent>
                {(plans.data ?? [])
                  .filter((p) => !p.spec.retired)
                  .map((p) => (
                    <SelectItem key={p.id} value={p.id}>
                      {p.spec.name}
                    </SelectItem>
                  ))}
              </SelectContent>
            </Select>
          )}
        </Field>
        <Field label={t(m("hosting.open.email"))} description={t(m("hosting.open.emailHelp"))}>
          <Input type="email" value={email} onChange={(e) => setEmail(e.target.value)} />
        </Field>
      </div>
      <Button type="submit" className="self-start">
        {t(m("hosting.preview"))}
      </Button>
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={t(m("hosting.tab.putOnPlan"))}
        flow={flow}
      />
    </Form>
  );
}

/** The hosting tab on an account's screen: its plan, state and usage, or a plan to put it on. */
export default function AccountTab({ resource }: ResourceContext) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const can = usePermission();
  const customer = useCustomerOf(resource.id);
  const usage = useUsage(resource.id, 30, Boolean(customer.data));
  const spec = resource.spec as { name?: string; reseller?: string };
  if (customer.isPending) {
    return <Skeleton className="h-32" />;
  }
  if (customer.isError) {
    return (
      <ErrorState
        title={t(m("hosting.customer.failed"))}
        error={customer.error}
        onRetry={() => void customer.refetch()}
      />
    );
  }
  const c = customer.data;
  if (!c) {
    return can("hosting.customer.create") ? (
      <PutOnPlan account={resource.id} name={spec.name} reseller={spec.reseller} />
    ) : (
      <p className="text-muted-foreground text-sm">{t(m("hosting.tab.noPlanReadOnly"))}</p>
    );
  }
  return (
    <Section
      title={c.status?.plan?.name ?? c.spec.plan}
      actions={<CustomerLink id={c.id}>{t(m("hosting.tab.open"))}</CustomerLink>}
    >
      <StateBadge state={customerState(c)} />
      <UsageList
        lines={c.status?.usage ?? []}
        {...(usage.data?.history ? { history: usage.data.history } : {})}
      />
    </Section>
  );
}
