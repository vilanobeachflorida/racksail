import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { Settings } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { updateResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Switch } from "@/design/components/ui/choice";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { kinds, type MailDomain, type MailMailbox } from "../api";
import { ListField, lines, numberOrUndefined, TextField } from "../forms";
import { useDomains, useMailboxes, useServer } from "../hooks";
import { withMessages } from "../i18n";
import { t } from "../messages";
import { ListSkeleton, MailPage, NoDomains, Section, useKind, useMailFlow } from "../parts";
import { QuarantineView } from "../quarantine";

const everyone = "*";

/** The lists of senders a mailbox's or a domain's mail is never spam from, or always refused from. */
function SenderLists({
  allow,
  block,
  onAllow,
  onBlock,
  problems,
}: {
  allow: string[];
  block: string[];
  onAllow: (v: string[]) => void;
  onBlock: (v: string[]) => void;
  problems: Record<string, string>;
}) {
  const intl = useIntl();
  return (
    <div className="grid gap-4 md:grid-cols-2">
      <ListField
        label={intl.formatMessage(t("mail.spam.allow"))}
        description={intl.formatMessage(t("mail.spam.allowHelp"))}
        values={allow}
        onChange={onAllow}
        error={problems["spam.allowList"]}
        placeholder={intl.formatMessage(t("mail.placeholder.sender"))}
        addLabel={intl.formatMessage(t("mail.spam.addSender"))}
        itemLabel={(n) => intl.formatMessage(t("mail.spam.allowed"), { n })}
        max={1000}
      />
      <ListField
        label={intl.formatMessage(t("mail.spam.block"))}
        description={intl.formatMessage(t("mail.spam.blockHelp"))}
        values={block}
        onChange={onBlock}
        error={problems["spam.blockList"]}
        placeholder={intl.formatMessage(t("mail.placeholder.senderDomain"))}
        addLabel={intl.formatMessage(t("mail.spam.addSender"))}
        itemLabel={(n) => intl.formatMessage(t("mail.spam.blocked"), { n })}
        max={1000}
      />
    </div>
  );
}

/** A mailbox's own spam settings: whether its mail is filtered, its scores and its lists. */
function MailboxSpam({ mailbox }: { mailbox: MailMailbox }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kind = useKind(kinds.mailbox);
  const spam = mailbox.spec.spam ?? {};
  const [on, setOn] = useState(spam.filter !== "off");
  const [junk, setJunk] = useState(spam.junkScore ? String(spam.junkScore) : "");
  const [quarantine, setQuarantine] = useState(
    spam.quarantineScore ? String(spam.quarantineScore) : "",
  );
  const [allow, setAllow] = useState(spam.allowList ?? []);
  const [block, setBlock] = useState(spam.blockList ?? []);
  const flow = useMailFlow();
  const p = flow.problems;
  const may = allowed(`${kinds.mailbox}.update`);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const spec = {
      ...mailbox.spec,
      spam: {
        filter: on ? "on" : "off",
        ...(numberOrUndefined(junk) !== undefined ? { junkScore: Number(junk) } : {}),
        ...(numberOrUndefined(quarantine) !== undefined
          ? { quarantineScore: Number(quarantine) }
          : {}),
        ...(lines(allow).length > 0 ? { allowList: lines(allow) } : {}),
        ...(lines(block).length > 0 ? { blockList: lines(block) } : {}),
      },
    };
    void flow.preview(
      intl.formatMessage(t("mail.spam.reviewMailbox"), { address: mailbox.spec.address }),
      {
        send: (options) =>
          updateResource(api, kind, mailbox.id, { spec, revision: mailbox.revision }, options),
      },
    );
  };
  return (
    <Section
      title={intl.formatMessage(t("mail.spam.mailboxSettings"), { address: mailbox.spec.address })}
      description={intl.formatMessage(t("mail.spam.mailboxSettingsHelp"))}
    >
      <Form onSubmit={submit} className="flex flex-col gap-4">
        <div className="flex items-center gap-2">
          <Switch id="mail-spam-on" checked={on} onCheckedChange={setOn} disabled={!may} />
          <Label htmlFor="mail-spam-on">{intl.formatMessage(t("mail.spam.filterOn"))}</Label>
        </div>
        <div className="grid max-w-xl gap-4 sm:grid-cols-2">
          <TextField
            label={intl.formatMessage(t("mail.spam.junkScore"))}
            description={intl.formatMessage(t("mail.spam.junkScoreHelp"))}
            value={junk}
            onChange={setJunk}
            error={p["spam.junkScore"]}
            inputMode="numeric"
          />
          <TextField
            label={intl.formatMessage(t("mail.spam.quarantineScore"))}
            description={intl.formatMessage(t("mail.spam.quarantineScoreHelp"))}
            value={quarantine}
            onChange={setQuarantine}
            error={p["spam.quarantineScore"]}
            inputMode="numeric"
          />
        </div>
        <SenderLists
          allow={allow}
          block={block}
          onAllow={setAllow}
          onBlock={setBlock}
          problems={p}
        />
        {may ? (
          <Button type="submit" className="self-start" busy={flow.busy} disabled={!kind}>
            {intl.formatMessage(t("mail.form.review"))}
          </Button>
        ) : null}
      </Form>
      {flow.dialog}
    </Section>
  );
}

/** A domain's own lists of senders, which apply to every mailbox at it. */
function DomainSpam({ domain }: { domain: MailDomain }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kind = useKind(kinds.domain);
  const [allow, setAllow] = useState(domain.spec.spam?.allowList ?? []);
  const [block, setBlock] = useState(domain.spec.spam?.blockList ?? []);
  const flow = useMailFlow();
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const spec = {
      ...domain.spec,
      spam: {
        ...(lines(allow).length > 0 ? { allowList: lines(allow) } : {}),
        ...(lines(block).length > 0 ? { blockList: lines(block) } : {}),
      },
    };
    void flow.preview(intl.formatMessage(t("mail.spam.reviewDomain"), { name: domain.spec.name }), {
      send: (options) =>
        updateResource(api, kind, domain.id, { spec, revision: domain.revision }, options),
    });
  };
  return (
    <Section
      title={intl.formatMessage(t("mail.spam.domainSettings"), { name: domain.spec.name })}
      description={intl.formatMessage(t("mail.spam.domainSettingsHelp"))}
    >
      <Form onSubmit={submit} className="flex flex-col gap-4">
        <SenderLists
          allow={allow}
          block={block}
          onAllow={setAllow}
          onBlock={setBlock}
          problems={flow.problems}
        />
        {allowed(`${kinds.domain}.update`) ? (
          <Button type="submit" className="self-start" busy={flow.busy} disabled={!kind}>
            {intl.formatMessage(t("mail.form.review"))}
          </Button>
        ) : null}
      </Form>
      {flow.dialog}
    </Section>
  );
}

/** The server's filter as the mail server's settings have it. */
function ServerSpam() {
  const intl = useIntl();
  const server = useServer();
  const s = server.data?.spec.spam;
  if (!server.data || !s) {
    return null;
  }
  return (
    <Section
      title={intl.formatMessage(t("mail.spam.serverSettings"))}
      description={intl.formatMessage(t("mail.spam.serverSettingsHelp"))}
      actions={
        <Button asChild variant="outline" size="sm">
          <Link to="/settings/mail/server">
            <Settings aria-hidden="true" />
            {intl.formatMessage(t("mail.spam.editServer"))}
          </Link>
        </Button>
      }
    >
      <p className="text-sm">
        {intl.formatMessage(t("mail.spam.scores"), {
          junk: s.junkScore ?? 0,
          quarantine: s.quarantineScore ?? 0,
          reject: s.rejectScore ?? 0,
        })}
      </p>
      <p className="text-sm">
        {intl.formatMessage(s.greylisting ? t("mail.spam.greylistOn") : t("mail.spam.greylistOff"))}
      </p>
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(t("mail.spam.serverLists"), {
          allow: (s.allowList ?? []).length,
          block: (s.blockList ?? []).length,
        })}
      </p>
    </Section>
  );
}

/** /mail/spam: what the filter holds, released or deleted, and how it treats each mailbox's mail. */
function Spam() {
  const intl = useIntl();
  const navigate = useNavigate();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { mailbox?: unknown };
  const domains = useDomains();
  const mailboxes = useMailboxes();
  const server = useServer();
  const admin = allowed(`${kinds.server}.read`) && Boolean(server.data);
  const boxes = mailboxes.data ?? [];
  const asked = typeof search.mailbox === "string" ? search.mailbox : "";
  const chosen = asked || (admin ? everyone : (boxes[0]?.id ?? ""));
  const mailbox = boxes.find((b) => b.id === chosen);
  const domain = (domains.data ?? []).find((d) =>
    mailbox?.spec.address.endsWith(`@${d.spec.name}`),
  );
  return (
    <MailPage
      title={intl.formatMessage(t("mail.spam.title"))}
      description={intl.formatMessage(t("mail.spam.description"))}
      back={{ to: "/mail", label: intl.formatMessage(t("mail.common.backToMail")) }}
    >
      {domains.isPending || mailboxes.isPending ? (
        <ListSkeleton />
      ) : mailboxes.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.mailboxes.loadFailed"))}
          error={mailboxes.error}
          onRetry={() => void mailboxes.refetch()}
        />
      ) : (domains.data ?? []).length === 0 ? (
        <NoDomains />
      ) : (
        <>
          <Field label={intl.formatMessage(t("mail.spam.mailbox"))} className="max-w-sm">
            {(control) => (
              <Select
                value={chosen || undefined}
                onValueChange={(v) => void navigate({ to: "/mail/spam", search: { mailbox: v } })}
              >
                <SelectTrigger {...control}>
                  <SelectValue placeholder={intl.formatMessage(t("mail.common.chooseMailbox"))} />
                </SelectTrigger>
                <SelectContent>
                  {admin ? (
                    <SelectItem value={everyone}>
                      {intl.formatMessage(t("mail.spam.everyMailbox"))}
                    </SelectItem>
                  ) : null}
                  {boxes.map((b) => (
                    <SelectItem key={b.id} value={b.id}>
                      {b.spec.address}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
          <Section
            title={intl.formatMessage(t("mail.spam.quarantine"))}
            description={intl.formatMessage(t("mail.spam.quarantineHelp"))}
          >
            {chosen === everyone && server.data ? (
              <QuarantineView held={{ server: server.data }} />
            ) : mailbox ? (
              <QuarantineView key={mailbox.id} held={{ mailbox }} />
            ) : (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(t("mail.spam.chooseMailboxHelp"))}
              </p>
            )}
          </Section>
          {mailbox ? (
            <MailboxSpam key={`m-${mailbox.id}-${mailbox.revision}`} mailbox={mailbox} />
          ) : null}
          {domain ? <DomainSpam key={`d-${domain.id}-${domain.revision}`} domain={domain} /> : null}
          <ServerSpam />
        </>
      )}
    </MailPage>
  );
}

export default withMessages(Spam);
