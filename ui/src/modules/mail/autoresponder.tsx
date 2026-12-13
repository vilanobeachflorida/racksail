import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource, updateResource } from "@/app/screens/resources/api";
import type { Resource } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Switch } from "@/design/components/ui/choice";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { type AutoresponderSpec, kinds, type MailAutoresponder, type MailMailbox } from "./api";
import { TextField } from "./forms";
import { t } from "./messages";
import { useKind, useMailActions, useMailFlow } from "./parts";

/** A moment as a datetime-local input shows it, in the browser's time zone. */
export function localInput(iso: string | undefined): string {
  if (!iso) {
    return "";
  }
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) {
    return "";
  }
  const pad = (n: number) => String(n).padStart(2, "0");
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

/** What a datetime-local input holds, as the API takes it. */
export function fromLocalInput(value: string): string | undefined {
  if (!value) {
    return undefined;
  }
  const d = new Date(value);
  return Number.isNaN(d.getTime()) ? undefined : d.toISOString();
}

/**
 * A mailbox's automatic reply: on or off, what it says, between which
 * moments, and how often one sender gets it. Saving it, or removing it,
 * is previewed first.
 */
export function AutoresponderForm({
  mailbox,
  responder,
  onDone,
}: {
  mailbox: MailMailbox;
  responder?: MailAutoresponder | undefined;
  /** Called once the change is applied or the form is left. */
  onDone?: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kind = useKind(kinds.autoresponder);
  const actions = useMailActions();
  const [on, setOn] = useState(responder?.spec.mode !== "off");
  const [subject, setSubject] = useState(
    responder?.spec.subject ?? intl.formatMessage(t("mail.reply.defaultSubject")),
  );
  const [body, setBody] = useState(responder?.spec.body ?? "");
  const [starts, setStarts] = useState(localInput(responder?.spec.starts));
  const [ends, setEnds] = useState(localInput(responder?.spec.ends));
  const [days, setDays] = useState(String(responder?.spec.intervalDays ?? 1));
  const flow = useMailFlow({ onApplied: () => onDone?.() });
  const p = flow.problems;
  const mayChange = allowed(`${kinds.autoresponder}.${responder ? "update" : "create"}`);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const s = fromLocalInput(starts);
    const en = fromLocalInput(ends);
    const n = Number(days);
    const spec: AutoresponderSpec = {
      mailbox: mailbox.id,
      mode: on ? "on" : "off",
      subject: subject.trim(),
      body,
      ...(s ? { starts: s } : {}),
      ...(en ? { ends: en } : {}),
      ...(Number.isInteger(n) && n > 0 ? { intervalDays: n } : {}),
    };
    void flow.preview(
      intl.formatMessage(t("mail.reply.review"), { address: mailbox.spec.address }),
      {
        send: (options) =>
          responder
            ? updateResource(
                api,
                kind,
                responder.id,
                { spec, revision: responder.revision },
                options,
              )
            : createResource(api, kind, { spec, scope: mailbox.scope }, options),
      },
    );
  };
  return (
    <>
      <Form onSubmit={submit} className="flex flex-col gap-4">
        <div className="flex items-center gap-2">
          <Switch
            id={`mail-reply-on-${mailbox.id}`}
            checked={on}
            onCheckedChange={setOn}
            disabled={!mayChange}
          />
          <Label htmlFor={`mail-reply-on-${mailbox.id}`}>
            {intl.formatMessage(t("mail.reply.on"))}
          </Label>
        </div>
        <TextField
          label={intl.formatMessage(t("mail.reply.subject"))}
          value={subject}
          onChange={setSubject}
          error={p.subject}
          required
          className="max-w-xl"
        />
        <Field
          label={intl.formatMessage(t("mail.reply.body"))}
          description={intl.formatMessage(t("mail.reply.bodyHelp"))}
          error={p.body}
        >
          <Textarea
            value={body}
            onChange={(e) => setBody(e.target.value)}
            className="min-h-32 max-w-xl"
            required
          />
        </Field>
        <div className="grid max-w-xl gap-4 sm:grid-cols-2">
          <Field
            label={intl.formatMessage(t("mail.reply.starts"))}
            description={intl.formatMessage(t("mail.reply.startsHelp"))}
            error={p.starts}
          >
            <Input
              type="datetime-local"
              value={starts}
              onChange={(e) => setStarts(e.target.value)}
            />
          </Field>
          <Field
            label={intl.formatMessage(t("mail.reply.ends"))}
            description={intl.formatMessage(t("mail.reply.endsHelp"))}
            error={p.ends}
          >
            <Input type="datetime-local" value={ends} onChange={(e) => setEnds(e.target.value)} />
          </Field>
        </div>
        <TextField
          label={intl.formatMessage(t("mail.reply.days"))}
          description={intl.formatMessage(t("mail.reply.daysHelp"))}
          value={days}
          onChange={setDays}
          error={p.intervalDays}
          inputMode="numeric"
          className="max-w-xs"
        />
        {mayChange ? (
          <div className="flex flex-wrap gap-2">
            <Button type="submit" busy={flow.busy} disabled={!kind}>
              {intl.formatMessage(t("mail.form.review"))}
            </Button>
            {responder && allowed(`${kinds.autoresponder}.delete`) ? (
              <Button
                type="button"
                variant="outline"
                onClick={() =>
                  actions.launch(
                    kinds.autoresponder,
                    responder as unknown as Resource,
                    undefined,
                    () => onDone?.(),
                  )
                }
              >
                {intl.formatMessage(t("mail.reply.remove"))}
              </Button>
            ) : null}
            {onDone ? (
              <Button type="button" variant="ghost" onClick={onDone}>
                {intl.formatMessage(t("mail.form.cancel"))}
              </Button>
            ) : null}
          </div>
        ) : null}
      </Form>
      {flow.dialog}
      {actions.dialog}
    </>
  );
}
