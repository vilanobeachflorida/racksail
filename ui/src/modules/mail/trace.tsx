import { useQuery } from "@tanstack/react-query";
import { Route, Search } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Alert,
  Badge,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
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
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { type TraceMessage, traceMail } from "./api";
import { t } from "./messages";

const ranges = { hour: 3_600_000, day: 86_400_000, week: 7 * 86_400_000 } as const;
type Range = keyof typeof ranges;

const statusVariant: Record<
  TraceMessage["status"],
  "success" | "warning" | "danger" | "neutral" | "info"
> = {
  delivered: "success",
  deferred: "warning",
  bounced: "danger",
  rejected: "danger",
  held: "neutral",
  discarded: "neutral",
  queued: "info",
};

/** One message's way through the server. */
function TraceItem({ message }: { message: TraceMessage }) {
  const intl = useIntl();
  const f = useFormat();
  const received = new Date(message.received);
  const recipients = message.recipients ?? [];
  const events = message.events ?? [];
  return (
    <li className="flex flex-col gap-2 p-4">
      <div className="flex flex-wrap items-center gap-3">
        <Badge variant={statusVariant[message.status] ?? "neutral"}>
          {intl.formatMessage(t("mail.trace.status"), { status: message.status })}
        </Badge>
        <time
          dateTime={message.received}
          className="text-muted-foreground text-sm"
          title={f.dateTime(received)}
        >
          {f.dateTime(received)}
        </time>
        {message.queueId ? (
          <span className="font-mono text-muted-foreground text-xs">
            {intl.formatMessage(t("mail.trace.queueId"), { id: message.queueId })}
          </span>
        ) : null}
      </div>
      <p className="break-all text-sm">
        {intl.formatMessage(t("mail.trace.fromTo"), {
          from: message.from || intl.formatMessage(t("mail.trace.nobody")),
          to: recipients.map((r) => r.address).join(", "),
        })}
      </p>
      <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
        {message.messageId ? (
          <>
            <dt className="text-muted-foreground">
              {intl.formatMessage(t("mail.trace.messageId"))}
            </dt>
            <dd className="break-all font-mono text-xs">{message.messageId}</dd>
          </>
        ) : null}
        {message.client ? (
          <>
            <dt className="text-muted-foreground">{intl.formatMessage(t("mail.trace.client"))}</dt>
            <dd className="break-all">{message.client}</dd>
          </>
        ) : null}
        {message.saslUser ? (
          <>
            <dt className="text-muted-foreground">
              {intl.formatMessage(t("mail.trace.signedIn"))}
            </dt>
            <dd className="break-all">{message.saslUser}</dd>
          </>
        ) : null}
        {message.spam ? (
          <>
            <dt className="text-muted-foreground">{intl.formatMessage(t("mail.trace.spam"))}</dt>
            <dd>
              {intl.formatMessage(t("mail.trace.spamScore"), {
                score: f.number(message.spam.score),
                required: f.number(message.spam.required),
                action: message.spam.action.replaceAll(" ", "_"),
              })}
            </dd>
          </>
        ) : null}
      </dl>
      {recipients.length > 0 ? (
        <ul className="flex flex-col gap-1 text-sm">
          {recipients.map((r) => (
            <li key={r.address} className="flex flex-col gap-0.5 rounded-md bg-surface-sunken p-2">
              <span className="flex flex-wrap items-center gap-2">
                <span className="break-all font-medium">{r.address}</span>
                <span className="text-muted-foreground">
                  {intl.formatMessage(t("mail.trace.recipient"), { status: r.status })}
                </span>
                {r.dsn ? <span className="font-mono text-xs">{r.dsn}</span> : null}
              </span>
              {r.relay ? (
                <span className="break-all text-muted-foreground text-xs">
                  {intl.formatMessage(t("mail.trace.relay"), { relay: r.relay })}
                </span>
              ) : null}
              {r.detail ? <span className="break-words text-xs">{r.detail}</span> : null}
            </li>
          ))}
        </ul>
      ) : null}
      {events.length > 0 ? (
        <Collapsible>
          <CollapsibleTrigger className="text-muted-foreground">
            {intl.formatMessage(t("mail.trace.log"), { count: events.length })}
          </CollapsibleTrigger>
          <CollapsibleContent>
            <ol className="mt-2 flex max-h-64 flex-col gap-1 overflow-auto rounded-md bg-surface-sunken p-3 font-mono text-xs">
              {events.map((e, i) => (
                // Log lines can repeat word for word; their place tells them apart.
                // biome-ignore lint/suspicious/noArrayIndexKey: the lines are in the log's order
                <li key={i} className="break-all">
                  <time dateTime={e.time} className="text-muted-foreground">
                    {f.time(new Date(e.time))}
                  </time>{" "}
                  <span className="text-muted-foreground">{e.program}</span> {e.text}
                </li>
              ))}
            </ol>
          </CollapsibleContent>
        </Collapsible>
      ) : null}
    </li>
  );
}

/**
 * The message trace: finds messages in the server's logs by queue ID,
 * Message-ID, address or domain, and tells each one's way through the
 * server. Kept to a domain's messages when one is given.
 */
export function TraceView({ domain, initial = "" }: { domain?: string; initial?: string }) {
  const intl = useIntl();
  const api = useApi();
  const [text, setText] = useState(initial);
  const [range, setRange] = useState<Range>("day");
  const [asked, setAsked] = useState<{ q: string; range: Range; at: number }>({
    q: initial,
    range: "day",
    at: Date.now(),
  });
  const trace = useQuery({
    queryKey: ["mail", "trace", domain ?? "", asked],
    queryFn: () =>
      traceMail(
        api,
        { q: asked.q, since: new Date(asked.at - ranges[asked.range]).toISOString() },
        domain,
      ),
  });
  const submit = (e: FormEvent) => {
    e.preventDefault();
    setAsked({ q: text.trim(), range, at: Date.now() });
  };
  const messages = trace.data?.messages ?? [];
  return (
    <div className="flex flex-col gap-4">
      <search>
        <Form onSubmit={submit} className="flex flex-wrap items-end gap-3">
          <Field label={intl.formatMessage(t("mail.trace.query"))} className="min-w-64 flex-1">
            <Input
              value={text}
              onChange={(e) => setText(e.target.value)}
              placeholder={intl.formatMessage(t("mail.trace.placeholder"))}
              spellCheck={false}
            />
          </Field>
          <Field label={intl.formatMessage(t("mail.trace.since"))} className="w-48">
            {(control) => (
              <Select value={range} onValueChange={(v) => setRange(v as Range)}>
                <SelectTrigger {...control}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(Object.keys(ranges) as Range[]).map((r) => (
                    <SelectItem key={r} value={r}>
                      {intl.formatMessage(t("mail.trace.range"), { range: r })}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
          <Button type="submit" busy={trace.isFetching}>
            <Search aria-hidden="true" />
            {intl.formatMessage(t("mail.trace.search"))}
          </Button>
        </Form>
      </search>
      {trace.isPending ? (
        <div className="flex flex-col gap-2" aria-busy="true">
          <Skeleton className="h-24 w-full" />
          <Skeleton className="h-24 w-full" />
        </div>
      ) : trace.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.trace.loadFailed"))}
          error={trace.error}
          onRetry={() => void trace.refetch()}
        />
      ) : (
        <>
          {trace.data && !trace.data.complete ? (
            <Alert tone="info">{intl.formatMessage(t("mail.trace.partial"))}</Alert>
          ) : null}
          {messages.length === 0 ? (
            <EmptyState
              icon={Route}
              title={intl.formatMessage(t("mail.trace.empty"))}
              description={intl.formatMessage(t("mail.trace.emptyHelp"))}
            />
          ) : (
            <ul
              aria-label={intl.formatMessage(t("mail.trace.results"), { count: messages.length })}
              className="flex flex-col divide-y divide-border rounded-lg border border-border bg-card"
            >
              {messages.map((msg) => (
                <TraceItem key={`${msg.queueId} ${msg.received}`} message={msg} />
              ))}
            </ul>
          )}
        </>
      )}
    </div>
  );
}
