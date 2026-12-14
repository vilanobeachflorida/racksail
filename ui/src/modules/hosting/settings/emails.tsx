import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { Mail, Pencil, Plus, RotateCcw } from "lucide-react";
import { type FormEvent, useEffect, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { usePermission } from "@/app/modules";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { createResource, deleteResource, updateResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { words as designWords, useDesignIntl } from "@/design/words";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { type EmailTemplate, useTemplates } from "../api";
import { ChangeDialog } from "../change-dialog";
import { useHostingKind, useSettled } from "../components";
import { m } from "../ids";

/** The customer emails, in the order customers meet them. */
export const emailTemplates = [
  "welcome",
  "usage_warning",
  "usage_exceeded",
  "throttled",
  "unthrottled",
  "suspended",
  "unsuspended",
  "terminated",
  "reinstated",
  "notice",
] as const;

export type TemplateName = (typeof emailTemplates)[number];

/** The variables each email can use, as the server checks them. */
export const emailVariables: Record<TemplateName, readonly string[]> = {
  welcome: ["name", "account", "plan", "panelUrl", "brand", "support"],
  usage_warning: [
    "name",
    "account",
    "what",
    "used",
    "limit",
    "percent",
    "brand",
    "support",
    "panelUrl",
  ],
  usage_exceeded: [
    "name",
    "account",
    "what",
    "used",
    "limit",
    "action",
    "brand",
    "support",
    "panelUrl",
  ],
  suspended: ["name", "account", "reason", "message", "brand", "support"],
  unsuspended: ["name", "account", "brand", "support", "panelUrl"],
  terminated: ["name", "account", "removeAt", "brand", "support"],
  reinstated: ["name", "account", "brand", "support", "panelUrl"],
  throttled: ["name", "account", "reason", "brand", "support"],
  unthrottled: ["name", "account", "brand", "support"],
  notice: ["name", "account", "subject", "body", "brand", "support"],
};

/** The variables a text names that its email doesn't have. */
export function unknownVariables(text: string, template: TemplateName): string[] {
  const known = new Set(emailVariables[template]);
  const out: string[] = [];
  for (const match of text.matchAll(/\{\s*([A-Za-z][A-Za-z0-9_]*)\s*[,}]/g)) {
    const name = match[1] ?? "";
    if (!known.has(name) && !out.includes(name)) {
      out.push(name);
    }
  }
  return out;
}

interface Editing {
  template: TemplateName;
  existing?: EmailTemplate;
}

/** What the preview of an email is asked with. */
interface Draft {
  template: TemplateName;
  locale: string;
  subject: string;
  body: string;
}

/** How an email reads as a customer gets it, with the words of a draft or those it has now. */
function usePreview(owner: string, draft: Draft) {
  const api = useApi();
  return useQuery({
    queryKey: ["resources", "hosting", "email-preview", owner, draft],
    queryFn: () =>
      unwrap(
        api.POST("/api/v1/hosting/emails/preview", {
          body: {
            template: draft.template,
            owner,
            ...(draft.locale ? { locale: draft.locale } : {}),
            ...(draft.subject ? { subject: draft.subject } : {}),
            ...(draft.body ? { body: draft.body } : {}),
          },
        }),
      ),
    placeholderData: keepPreviousData,
    retry: false,
  });
}

/** The email as its customers read it, while it is reworded. */
function Reading({ owner, draft }: { owner: string; draft: Draft }) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const id = useId();
  const preview = usePreview(owner, draft);
  return (
    <section aria-labelledby={id} className="flex flex-col gap-2">
      <h3 id={id} className="font-medium text-sm">
        {t(m("hosting.emails.reads"))}
      </h3>
      {preview.isPending ? (
        <Skeleton className="h-32" />
      ) : preview.isError ? (
        <p className="text-muted-foreground text-sm">{t(m("hosting.emails.readsFailed"))}</p>
      ) : (
        <div className="flex flex-col gap-2 rounded-md border border-border bg-muted/40 p-3">
          <p className="font-medium text-sm">{preview.data.subject}</p>
          <p className="whitespace-pre-wrap text-muted-foreground text-sm">{preview.data.text}</p>
        </div>
      )}
    </section>
  );
}

/** The form that rewords one email, in the change dialog. */
function Editor({
  editing,
  scope,
  onClose,
}: {
  editing: Editing;
  scope: { level: "server" } | { level: "reseller"; id: string };
  onClose: () => void;
}) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const api = useApi();
  const kind = useHostingKind("hosting.email_template");
  const flow = useChangeFlow({ onApplied: onClose });
  const [locale, setLocale] = useState(editing.existing?.spec.locale ?? "");
  const [subject, setSubject] = useState(editing.existing?.spec.subject ?? "");
  const [body, setBody] = useState(editing.existing?.spec.body ?? "");
  const unknown = unknownVariables(`${subject} ${body}`, editing.template);
  const design = useDesignIntl();
  // What's wrong with the subject or the body: left empty, or with
  // variables the email doesn't have.
  const problem = (text: string) => {
    if (!text.trim()) {
      return design.formatMessage(designWords.formRequired);
    }
    const names = unknownVariables(text, editing.template);
    return names.length > 0
      ? t(m("hosting.emails.unknown"), { names: names.map((n) => `{${n}}`).join(", ") })
      : undefined;
  };
  const owner = scope.level === "reseller" ? `reseller:${scope.id}` : "server";
  // New words start from those the email has now.
  const current = usePreview(owner, {
    template: editing.template,
    locale: "",
    subject: "",
    body: "",
  });
  const started = useRef(Boolean(editing.existing));
  useEffect(() => {
    const words = current.data?.words;
    if (started.current || !words) {
      return;
    }
    started.current = true;
    setSubject((s) => s || words.subject);
    setBody((b) => b || words.body);
  }, [current.data]);
  const draft = useSettled<Draft>({
    template: editing.template,
    locale: locale.trim(),
    subject: unknown.length > 0 ? "" : subject.trim(),
    body: unknown.length > 0 ? "" : body.trim(),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const spec = {
      template: editing.template,
      subject: subject.trim(),
      body: body.trim(),
      ...(locale.trim() ? { locale: locale.trim() } : {}),
    };
    const existing = editing.existing;
    flow
      .preview({
        send: (options) =>
          existing
            ? updateResource(api, kind, existing.id, { spec, revision: existing.revision }, options)
            : createResource(api, kind, { scope, spec }, options),
      })
      .catch(() => {});
  };
  const form = (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <Field label={t(m("hosting.emails.locale"))} description={t(m("hosting.emails.localeHelp"))}>
        <Input
          value={locale}
          onChange={(e) => setLocale(e.target.value)}
          placeholder="de"
          translate="no"
          className="max-w-40"
        />
      </Field>
      <Field
        label={t(m("hosting.emails.subject"))}
        check={problem(subject)}
        required
        requiredLabel={design.formatMessage(designWords.formRequiredMark)}
      >
        <Input
          required
          value={subject}
          onChange={(e) => setSubject(e.target.value)}
          maxLength={200}
        />
      </Field>
      <Field
        label={t(m("hosting.emails.body"))}
        description={t(m("hosting.emails.bodyHelp"))}
        check={problem(body)}
        required
        requiredLabel={design.formatMessage(designWords.formRequiredMark)}
      >
        <Textarea
          required
          value={body}
          onChange={(e) => setBody(e.target.value)}
          rows={8}
          maxLength={20000}
        />
      </Field>
      <div className="flex flex-col gap-1.5">
        <p className="text-muted-foreground text-xs">{t(m("hosting.emails.variables"))}</p>
        <ul className="flex flex-wrap gap-1.5">
          {emailVariables[editing.template].map((v) => (
            <li key={v}>
              <Badge variant="outline" className="font-mono" translate="no">
                {`{${v}}`}
              </Badge>
            </li>
          ))}
        </ul>
      </div>
      <Reading owner={owner} draft={draft} />
      <div className="flex justify-end gap-2">
        <Button type="button" variant="outline" onClick={onClose}>
          {t(m("hosting.cancel"))}
        </Button>
        <Button type="submit">{t(m("hosting.preview"))}</Button>
      </div>
    </Form>
  );
  return (
    <ChangeDialog
      open
      onOpenChange={(open) => (open ? undefined : onClose())}
      title={t(m("hosting.emails.reword"), {
        email: t(m("hosting.emails.template"), { template: editing.template }),
      })}
      description={t(m("hosting.emails.about"), { template: editing.template })}
      flow={flow}
      form={form}
    />
  );
}

/** Puts back Racksail's own words for one email, by removing the reworded one. */
function Restore({ template, onClose }: { template: EmailTemplate; onClose: () => void }) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const api = useApi();
  const kind = useHostingKind("hosting.email_template");
  const flow = useChangeFlow({ onApplied: onClose });
  const started = useRef(false);
  const { preview } = flow;
  useEffect(() => {
    if (!kind || started.current) {
      return;
    }
    started.current = true;
    preview({
      send: (options) => deleteResource(api, kind, template.id, template.revision, options),
    }).catch(() => {});
  }, [api, kind, preview, template.id, template.revision]);
  return (
    <ChangeDialog
      open
      onOpenChange={(open) => (open ? undefined : onClose())}
      title={t(m("hosting.emails.restore"), {
        email: t(m("hosting.emails.template"), { template: template.spec.template }),
      })}
      flow={flow}
    />
  );
}

/**
 * The customer emails of the server's customers, or of a reseller's own:
 * which keep Racksail's words, translated into each customer's language,
 * and which have words of their own, per language.
 */
export default function EmailSettings() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const can = usePermission();
  const { session } = useSession();
  const home = session?.user.home;
  const scope =
    home?.level === "reseller" && home.id
      ? ({ level: "reseller", id: home.id } as const)
      : ({ level: "server" } as const);
  const templates = useTemplates(scope.level === "reseller" ? `reseller:${scope.id}` : "server");
  const [editing, setEditing] = useState<Editing | null>(null);
  const [restoring, setRestoring] = useState<EmailTemplate | null>(null);
  const mayCreate = can("hosting.email_template.create");
  const mayUpdate = can("hosting.email_template.update");
  const mayDelete = can("hosting.email_template.delete");
  if (templates.isPending) {
    return <Skeleton className="h-64" />;
  }
  if (templates.isError) {
    return (
      <ErrorState
        title={t(m("hosting.emails.failed"))}
        error={templates.error}
        onRetry={() => void templates.refetch()}
      />
    );
  }
  const own = templates.data ?? [];
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">{t(m("hosting.emails.intro"))}</p>
      {own.length === 0 && !mayCreate ? (
        <EmptyState
          icon={Mail}
          title={t(m("hosting.emails.empty"))}
          description={t(m("hosting.emails.emptyHelp"))}
        />
      ) : null}
      <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
        {emailTemplates.map((name) => {
          const words = own.filter((tpl) => tpl.spec.template === name);
          return (
            <li key={name} className="flex flex-col gap-2 p-4">
              <div className="flex flex-wrap items-start justify-between gap-3">
                <div className="flex flex-col gap-0.5">
                  <span className="font-medium text-sm">
                    {t(m("hosting.emails.template"), { template: name })}
                  </span>
                  <span className="text-muted-foreground text-xs">
                    {t(m("hosting.emails.about"), { template: name })}
                  </span>
                </div>
                {mayCreate ? (
                  <Button
                    aria-haspopup="dialog"
                    size="sm"
                    variant="outline"
                    onClick={() => setEditing({ template: name })}
                  >
                    <Plus aria-hidden="true" />
                    {t(m("hosting.emails.add"))}
                  </Button>
                ) : null}
              </div>
              {words.length === 0 ? (
                <p className="text-muted-foreground text-xs">
                  {t(m("hosting.emails.racksailWords"))}
                </p>
              ) : (
                <ul className="flex flex-col gap-2">
                  {words.map((tpl) => (
                    <li
                      key={tpl.id}
                      className="flex flex-wrap items-center justify-between gap-3 rounded-md bg-muted/40 px-3 py-2"
                    >
                      <div className="flex min-w-0 flex-col gap-0.5">
                        <span className="truncate text-sm">{tpl.spec.subject}</span>
                        <span className="text-muted-foreground text-xs">
                          {tpl.spec.locale
                            ? t(m("hosting.emails.forLocale"), { locale: tpl.spec.locale })
                            : t(m("hosting.emails.everyLocale"))}
                        </span>
                      </div>
                      <div className="flex gap-1">
                        {mayUpdate ? (
                          <Button
                            aria-haspopup="dialog"
                            size="sm"
                            variant="ghost"
                            onClick={() => setEditing({ template: name, existing: tpl })}
                          >
                            <Pencil aria-hidden="true" />
                            {t(m("hosting.emails.edit"))}
                          </Button>
                        ) : null}
                        {mayDelete ? (
                          <Button
                            aria-haspopup="dialog"
                            size="sm"
                            variant="ghost"
                            onClick={() => setRestoring(tpl)}
                          >
                            <RotateCcw aria-hidden="true" />
                            {t(m("hosting.emails.useOurs"))}
                          </Button>
                        ) : null}
                      </div>
                    </li>
                  ))}
                </ul>
              )}
            </li>
          );
        })}
      </ul>
      {editing ? <Editor editing={editing} scope={scope} onClose={() => setEditing(null)} /> : null}
      {restoring ? <Restore template={restoring} onClose={() => setRestoring(null)} /> : null}
    </div>
  );
}
