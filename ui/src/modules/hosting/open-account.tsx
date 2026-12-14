import { useNavigate } from "@tanstack/react-router";
import { type FormEvent, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { useChangeFlow } from "@/app/screens/changes/flow";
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
import { words as designWords, useDesignIntl } from "@/design/words";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { provision, usePlans } from "./api";
import { ChangeDialog } from "./change-dialog";
import { m } from "./ids";

interface Draft {
  name: string;
  slug: string;
  plan: string;
  email: string;
  owner: string;
}

const empty: Draft = { name: "", slug: "", plan: "", email: "", owner: "" };

/** A short name made from what an account is called: lowercase letters and digits. */
export function slugFrom(name: string): string {
  const letters = name
    .toLowerCase()
    .normalize("NFKD")
    .replace(/[^a-z0-9]/g, "");
  const start = letters.replace(/^[0-9]+/, "");
  return start.slice(0, 16);
}

/**
 * Opens an account on a plan, with an owner when one is given, as one
 * change: the account, its hosting and its owner are added together, so
 * none is left behind when another can't be.
 */
export function OpenAccount({
  open,
  onOpenChange,
  onCancel,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** Called when the dialog closes without opening an account. */
  onCancel?: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const t = intl.formatMessage;
  const design = useDesignIntl();
  const requiredLabel = design.formatMessage(designWords.formRequiredMark);
  // The account is opened as a customer of whoever opens it, the server's
  // own or a reseller's, so only their plans can take it.
  const { session } = useSession();
  const home = session?.user.home;
  const seller = home?.level === "reseller" && home.id ? `reseller:${home.id}` : "server";
  const plans = usePlans(seller);
  const [draft, setDraft] = useState<Draft>(empty);
  const [slugTouched, setSlugTouched] = useState(false);
  // Whether the account was opened, which goes to its screen rather than back.
  const opened = useRef(false);
  const flow = useChangeFlow({
    onApplied: (applied: ChangeSet) => {
      opened.current = true;
      const customer = (applied.changes ?? []).find((c) => c.kind === "hosting.customer");
      if (customer?.id) {
        void navigate({ to: `/hosting/customers/${customer.id}` });
      }
    },
  });
  const offered = (plans.data ?? []).filter((p) => !p.spec.retired);

  const set = (patch: Partial<Draft>) => setDraft((d) => ({ ...d, ...patch }));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const owner = draft.owner.trim();
    const body = {
      name: draft.name.trim(),
      slug: draft.slug,
      plan: draft.plan,
      ...(draft.email.trim()
        ? { contact: { email: draft.email.trim(), name: draft.name.trim() } }
        : {}),
      ...(owner
        ? { owner: { username: owner, name: draft.name.trim(), email: draft.email.trim() } }
        : {}),
    };
    flow
      .preview({
        send: async (options) =>
          (await provision(api, body, options)).changeSet as unknown as ChangeSet,
      })
      .catch(() => {});
  };
  const close = (next: boolean) => {
    if (!next) {
      setDraft(empty);
      setSlugTouched(false);
      if (!opened.current) {
        onCancel?.();
      }
      opened.current = false;
    }
    onOpenChange(next);
  };

  const form = (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <Field
        label={t(m("hosting.open.name"))}
        check={draft.name.trim() ? undefined : design.formatMessage(designWords.formRequired)}
        required
        requiredLabel={requiredLabel}
      >
        <Input
          required
          value={draft.name}
          maxLength={128}
          onChange={(e) =>
            set({
              name: e.target.value,
              ...(slugTouched ? {} : { slug: slugFrom(e.target.value) }),
            })
          }
        />
      </Field>
      <Field
        label={t(m("hosting.open.slug"))}
        description={t(m("hosting.open.slugHelp"))}
        required
        requiredLabel={requiredLabel}
      >
        <Input
          required
          value={draft.slug}
          maxLength={16}
          pattern="[a-z][a-z0-9]{2,15}"
          onChange={(e) => {
            setSlugTouched(true);
            set({ slug: e.target.value });
          }}
        />
      </Field>
      <Field
        label={t(m("hosting.open.plan"))}
        check={draft.plan ? undefined : design.formatMessage(designWords.formEnum)}
        required
        requiredLabel={requiredLabel}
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
      <Field label={t(m("hosting.open.email"))} description={t(m("hosting.open.emailHelp"))}>
        <Input type="email" value={draft.email} onChange={(e) => set({ email: e.target.value })} />
      </Field>
      <Field label={t(m("hosting.open.owner"))} description={t(m("hosting.open.ownerHelp"))}>
        <Input
          value={draft.owner}
          maxLength={64}
          onChange={(e) => set({ owner: e.target.value })}
        />
      </Field>
      <div className="flex justify-end gap-2">
        <Button type="button" variant="outline" onClick={() => close(false)}>
          {t(m("hosting.cancel"))}
        </Button>
        <Button type="submit">{t(m("hosting.preview"))}</Button>
      </div>
    </Form>
  );

  return (
    <ChangeDialog
      open={open}
      onOpenChange={close}
      title={t(m("hosting.open.title"))}
      description={t(m("hosting.open.description"))}
      flow={flow}
      form={form}
    />
  );
}
