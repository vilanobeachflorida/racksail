import { useNavigate, useSearch } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { createResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { kinds, type MailboxSpec } from "../api";
import { ListField, lines, numberOrUndefined, PasswordField, TextField } from "../forms";
import { useDomains } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import {
  DomainSelect,
  ListSkeleton,
  MailPage,
  NoDomains,
  problemAt,
  Section,
  useAdvanced,
  useKind,
  useMailFlow,
} from "../parts";

/** The spec's fields the Advanced section holds. */
const advancedFields = ["forwardTo", "keepCopy", "sendPerHour"];

/** /mail/mailboxes/new: a mailbox at one of the domains, with its password and quota. */
function NewMailbox() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const kind = useKind(kinds.mailbox);
  const domains = useDomains();
  const search = useSearch({ strict: false }) as { domain?: unknown };
  const [domainId, setDomainId] = useState(typeof search.domain === "string" ? search.domain : "");
  const [local, setLocal] = useState("");
  const [name, setName] = useState("");
  const [password, setPassword] = useState("");
  const [quota, setQuota] = useState("");
  const [noQuota, setNoQuota] = useState(false);
  const [forward, setForward] = useState<string[]>([]);
  const [keepCopy, setKeepCopy] = useState(true);
  const [perHour, setPerHour] = useState("");
  const [missing, setMissing] = useState(false);
  const flow = useMailFlow({
    onApplied: (cs) => {
      const id = cs.changes?.find((c) => c.kind === kinds.mailbox)?.id;
      void navigate({ to: id ? `/mail/mailboxes/${id}` : "/mail/mailboxes" });
    },
  });
  const p = flow.problems;
  const [advanced, setAdvanced] = useAdvanced(p, advancedFields);
  const list = domains.data ?? [];
  const domain = list.find((d) => d.id === domainId) ?? (list.length === 1 ? list[0] : undefined);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind || !domain) {
      return;
    }
    // A mailbox nobody can sign in to helps nobody; the panel takes one
    // without a password only for hashes carried over from elsewhere.
    setMissing(password === "");
    if (password === "") {
      return;
    }
    const forwardTo = lines(forward);
    const spec: MailboxSpec = {
      address: `${local.trim().toLowerCase()}@${domain.spec.name}`,
      ...(name.trim() ? { name: name.trim() } : {}),
      ...(noQuota ? { noQuota: true } : {}),
      ...(!noQuota && numberOrUndefined(quota) !== undefined
        ? { quotaMB: numberOrUndefined(quota) }
        : {}),
      ...(forwardTo.length > 0 ? { forwardTo, keepCopy: keepCopy ? "yes" : "no" } : {}),
      ...(numberOrUndefined(perHour) !== undefined
        ? { sendPerHour: numberOrUndefined(perHour) }
        : {}),
    };
    void flow.preview(intl.formatMessage(t("mail.newMailbox.review"), { address: spec.address }), {
      carriesSecrets: password !== "",
      send: (options) =>
        createResource(
          api,
          kind,
          {
            spec,
            scope: domain.scope,
            ...(password ? { secrets: { password } } : {}),
          },
          options,
        ),
    });
  };
  return (
    <MailPage
      title={intl.formatMessage(t("mail.newMailbox.title"))}
      description={intl.formatMessage(t("mail.newMailbox.description"))}
      back={{ to: "/mail/mailboxes", label: intl.formatMessage(t("mail.common.backToMailboxes")) }}
    >
      {domains.isPending ? (
        <ListSkeleton />
      ) : domains.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.domains.loadFailed"))}
          error={domains.error}
          onRetry={() => void domains.refetch()}
        />
      ) : list.length === 0 ? (
        <NoDomains />
      ) : (
        <Form onSubmit={submit} problems={p} className="flex flex-col gap-6">
          <Section title={intl.formatMessage(t("mail.newMailbox.basics"))}>
            <DomainSelect
              domains={list}
              value={domain?.id}
              onChange={setDomainId}
              label={intl.formatMessage(t("mail.newMailbox.domain"))}
              check={domain ? undefined : intl.formatMessage(t("mail.common.chooseDomain"))}
            />
            <Field
              label={intl.formatMessage(t("mail.newMailbox.address"))}
              description={intl.formatMessage(t("mail.newMailbox.addressHelp"))}
              error={p.address}
              className="max-w-md"
            >
              {(control) => (
                <div className="flex items-center gap-2">
                  <Input
                    {...control}
                    value={local}
                    onChange={(e) => setLocal(e.target.value)}
                    spellCheck={false}
                    autoComplete="off"
                    placeholder={intl.formatMessage(t("mail.placeholder.mailboxName"))}
                    required
                  />
                  <span className="shrink-0 text-muted-foreground text-sm">
                    @{domain?.spec.name ?? ""}
                  </span>
                </div>
              )}
            </Field>
            <TextField
              label={intl.formatMessage(t("mail.newMailbox.name"))}
              description={intl.formatMessage(t("mail.newMailbox.nameHelp"))}
              value={name}
              onChange={setName}
              error={p.name}
              className="max-w-md"
            />
            <PasswordField
              label={intl.formatMessage(t("mail.newMailbox.password"))}
              description={intl.formatMessage(t("mail.newMailbox.passwordHelp"))}
              value={password}
              onChange={(v) => {
                setPassword(v);
                setMissing(false);
              }}
              error={
                missing ? intl.formatMessage(t("mail.newMailbox.passwordMissing")) : p.password
              }
              required
            />
            <div className="flex flex-col gap-2">
              <TextField
                label={intl.formatMessage(t("mail.newMailbox.quota"))}
                description={intl.formatMessage(t("mail.newMailbox.quotaHelp"), {
                  quota: domain?.spec.defaultQuotaMB ?? 0,
                })}
                value={noQuota ? "" : quota}
                onChange={setQuota}
                error={p.quotaMB}
                inputMode="numeric"
                className="max-w-xs"
              />
              <div className="flex items-center gap-2">
                <Checkbox
                  id="mail-no-quota"
                  checked={noQuota}
                  onCheckedChange={(v) => setNoQuota(v === true)}
                />
                <Label htmlFor="mail-no-quota">
                  {intl.formatMessage(t("mail.newMailbox.noQuota"))}
                </Label>
              </div>
            </div>
          </Section>
          <Collapsible open={advanced} onOpenChange={setAdvanced}>
            <CollapsibleTrigger>{intl.formatMessage(t("mail.form.advanced"))}</CollapsibleTrigger>
            <CollapsibleContent className="mt-4">
              <Section title={intl.formatMessage(t("mail.newMailbox.more"))}>
                <ListField
                  label={intl.formatMessage(t("mail.newMailbox.forward"))}
                  description={intl.formatMessage(t("mail.newMailbox.forwardHelp"))}
                  values={forward}
                  onChange={setForward}
                  error={problemAt(p, "forwardTo")}
                  placeholder={intl.formatMessage(t("mail.placeholder.elsewhere"))}
                  addLabel={intl.formatMessage(t("mail.form.addAddress"))}
                  itemLabel={(n) => intl.formatMessage(t("mail.form.address"), { n })}
                  max={20}
                />
                {lines(forward).length > 0 ? (
                  <div className="flex items-center gap-2">
                    <Checkbox
                      id="mail-keep-copy"
                      checked={keepCopy}
                      onCheckedChange={(v) => setKeepCopy(v === true)}
                    />
                    <Label htmlFor="mail-keep-copy">
                      {intl.formatMessage(t("mail.newMailbox.keepCopy"))}
                    </Label>
                  </div>
                ) : null}
                <TextField
                  label={intl.formatMessage(t("mail.newMailbox.perHour"))}
                  description={intl.formatMessage(t("mail.newMailbox.perHourHelp"))}
                  value={perHour}
                  onChange={setPerHour}
                  error={problemAt(p, "sendPerHour")}
                  inputMode="numeric"
                  className="max-w-xs"
                />
              </Section>
            </CollapsibleContent>
          </Collapsible>
          <div className="flex flex-wrap gap-2">
            <Button type="submit" busy={flow.busy} disabled={!kind}>
              {intl.formatMessage(t("mail.form.review"))}
            </Button>
            <Button
              type="button"
              variant="outline"
              onClick={() => void navigate({ to: "/mail/mailboxes" })}
            >
              {intl.formatMessage(t("mail.form.cancel"))}
            </Button>
          </div>
        </Form>
      )}
      {flow.dialog}
    </MailPage>
  );
}

export default withMessages(NewMailbox);
