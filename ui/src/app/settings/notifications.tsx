import { useQuery } from "@tanstack/react-query";
import { Bell } from "lucide-react";
import { type FormEvent, useEffect, useId, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { SchemaForm } from "@/design/components/schema-form";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Switch } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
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
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { toast } from "@/design/components/ui/toaster";
import { ApiError, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import type { UIHints } from "@/lib/forms/model";
import { availableLocales } from "@/lib/i18n";
import type { JSONSchema } from "@/lib/schema";
import { SettingsSections } from "../contributions";
import { messages } from "../messages";
import { notifySettingsMessages as m } from "../screens/messages";
import { channelTypeWord, channelTypeWords } from "../screens/resources/words";
import { ChangeDialog, useChangeFlow } from "./change-flow";
import { useRefreshAt, useResourceUpdates, useTimelineUpdates } from "./live";

/** Why sending last failed, as the panel keeps it, in the person's language. */
export function sendingFailure(
  intl: IntlShape,
  from: { lastError?: string; lastErrorCode?: string; lastErrorParams?: Record<string, unknown> },
): string {
  return codedText(intl, {
    code: from.lastErrorCode,
    message: from.lastError,
    params: from.lastErrorParams,
  });
}

type Severity = "info" | "notice" | "warning" | "error" | "critical";
const severities: Severity[] = ["info", "notice", "warning", "error", "critical"];
type Preferences = Schemas["NotificationPreferences"];

// One stream tells the whole screen what changed. Sending a notification
// records how it went in its channel's or the relay's status, so their
// notices also say the log changed.
const watchedKinds = [
  "core.notification_channel",
  "core.smtp_relay",
  "core.notification_preferences",
];
type QuietHours = NonNullable<Preferences["quietHours"]>;

function patterns(text: string): string[] {
  return text
    .split(",")
    .map((s) => s.trim())
    .filter((s) => s !== "");
}

const forbidden = (error: unknown) => error instanceof ApiError && error.status === 403;

/** A value as JSON with each object's keys in order, so equal values read the same. */
function canonical(value: unknown): string {
  return JSON.stringify(value, (_key, v: unknown) =>
    v !== null && typeof v === "object" && !Array.isArray(v)
      ? Object.fromEntries(Object.entries(v).sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
      : v,
  );
}

/** The mail relay's form while there is none. */
const blankRelay = JSON.stringify({
  host: "",
  from: "",
  security: "starttls",
} satisfies Schemas["RelaySpec"]);

/** The channel types the panel offers, which the form and the list of channels name. */
function useChannelTypes() {
  const api = useApi();
  return useQuery({
    queryKey: ["notifications", "types"],
    queryFn: () => unwrap(api.GET("/api/v1/notifications/types")),
  });
}

/**
 * A channel type's name in the person's language: the catalogs' for the
 * types built into the panel, the panel's English for one an add-on adds,
 * or the type as the channel names it while the types load.
 */
function useChannelTypeTitle(): (type: string) => string {
  const intl = useIntl();
  const types = useChannelTypes();
  return (type) =>
    channelTypeWord(intl, type, "title") ??
    types.data?.types?.find((t) => t.name === type)?.title ??
    type;
}

function SeveritySelect({
  id,
  value,
  onChange,
  allowEmpty,
}: {
  id: string;
  value: string;
  onChange: (v: string) => void;
  allowEmpty?: string;
}) {
  const intl = useIntl();
  return (
    <Select
      value={value === "" ? "any" : value}
      onValueChange={(v) => onChange(v === "any" ? "" : v)}
    >
      <SelectTrigger id={id}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {allowEmpty ? <SelectItem value="any">{allowEmpty}</SelectItem> : null}
        {severities.map((s) => (
          <SelectItem key={s} value={s}>
            {intl.formatMessage(m.notifySeverity, { severity: s })}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

/** Quiet hours, used by people and by channels alike. */
function QuietHoursFields({
  value,
  onChange,
}: {
  value: QuietHours | undefined;
  onChange: (q: QuietHours | undefined) => void;
}) {
  const intl = useIntl();
  const id = useId();
  const on = value !== undefined;
  const q: QuietHours = value ?? { start: "22:00", end: "07:00" };
  return (
    <fieldset className="flex flex-col gap-3">
      <div className="flex items-center gap-2">
        <Switch id={`${id}-on`} checked={on} onCheckedChange={(v) => onChange(v ? q : undefined)} />
        <Label htmlFor={`${id}-on`}>{intl.formatMessage(m.notifyQuietHours)}</Label>
      </div>
      {on ? (
        <div className="grid gap-3 md:grid-cols-3">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-start`}>{intl.formatMessage(m.notifyQuietStart)}</Label>
            <Input
              id={`${id}-start`}
              type="time"
              value={q.start}
              onChange={(e) => onChange({ ...q, start: e.target.value })}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-end`}>{intl.formatMessage(m.notifyQuietEnd)}</Label>
            <Input
              id={`${id}-end`}
              type="time"
              value={q.end}
              onChange={(e) => onChange({ ...q, end: e.target.value })}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-tz`}>{intl.formatMessage(m.notifyQuietZone)}</Label>
            {/* A time zone's name, such as the browser's own, isn't for translating. */}
            <Input
              id={`${id}-tz`}
              translate="no"
              placeholder={Intl.DateTimeFormat().resolvedOptions().timeZone}
              value={q.timeZone ?? ""}
              onChange={(e) => onChange({ ...q, timeZone: e.target.value || undefined })}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-urgent`}>{intl.formatMessage(m.notifyQuietUrgent)}</Label>
            <SeveritySelect
              id={`${id}-urgent`}
              value={q.urgent ?? "critical"}
              onChange={(v) => onChange({ ...q, urgent: (v || undefined) as QuietHours["urgent"] })}
            />
          </div>
          <div className="flex items-center gap-2 md:col-span-2">
            <Switch
              id={`${id}-drop`}
              checked={q.drop ?? false}
              onCheckedChange={(v) => onChange({ ...q, drop: v })}
            />
            <Label htmlFor={`${id}-drop`}>{intl.formatMessage(m.notifyQuietDrop)}</Label>
          </div>
        </div>
      ) : null}
    </fieldset>
  );
}

function MyPreferences() {
  const intl = useIntl();
  const api = useApi();
  const id = useId();
  const prefs = useQuery({
    queryKey: ["notifications", "preferences"],
    queryFn: () => unwrap(api.GET("/api/v1/notifications/preferences")),
    retry: false,
  });
  const flow = useChangeFlow();
  const [draft, setDraft] = useState<Preferences | null>(null);
  const [events, setEvents] = useState("");
  const [muted, setMuted] = useState("");
  const [testing, setTesting] = useState(false);
  // Why the last test couldn't be sent, which stays to fix it by.
  const [failed, setFailed] = useState<string | null>(null);
  useResourceUpdates(watchedKinds, [["notifications", "preferences"]]);
  useEffect(() => {
    if (prefs.data && draft === null) {
      const { updatedAt: _, ...current } = prefs.data;
      setDraft(current);
      setEvents((prefs.data.events ?? []).join(", "));
      setMuted((prefs.data.muted ?? []).join(", "));
    }
  }, [prefs.data, draft]);
  if (prefs.isError && forbidden(prefs.error)) {
    return (
      <Alert tone="info" title={intl.formatMessage(m.notifyMineUnavailable)}>
        {errorMessage(intl, prefs.error)}
      </Alert>
    );
  }
  if (prefs.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.notifyMineFailed)}
        error={prefs.error}
        onRetry={() => void prefs.refetch()}
      />
    );
  }
  if (!draft || !prefs.data) {
    return <Skeleton className="h-64 w-full" />;
  }
  const { updatedAt: _, ...current } = prefs.data;
  const changed =
    canonical({ ...draft, events: patterns(events), muted: patterns(muted) }) !==
    canonical({ ...current, events: current.events ?? [], muted: current.muted ?? [] });
  // Preferences change as every change does, previewed first. Their
  // preview is sent again to apply it, since only this request carries
  // the person's grant on their own preferences.
  const save = (event: FormEvent) => {
    event.preventDefault();
    const body: Preferences = { ...draft, events: patterns(events), muted: patterns(muted) };
    void flow.preview(
      (dryRun) =>
        unwrap(
          api.PUT("/api/v1/notifications/preferences", { params: { query: { dryRun } }, body }),
        ),
      { resend: true },
    );
  };
  const test = async () => {
    setTesting(true);
    try {
      await unwrap(api.POST("/api/v1/notifications/preferences/test"));
      setFailed(null);
      toast.success(intl.formatMessage(m.notifyMineTestSent));
    } catch (error) {
      setFailed(errorMessage(intl, error));
    } finally {
      setTesting(false);
    }
  };
  return (
    <Card aria-labelledby={`${id}-title`}>
      <CardHeader>
        <CardTitle id={`${id}-title`}>{intl.formatMessage(m.notifyMine)}</CardTitle>
        <CardDescription>{intl.formatMessage(m.notifyMineHelp)}</CardDescription>
      </CardHeader>
      <CardContent>
        <Form className="flex flex-col gap-4" onSubmit={save}>
          <div className="flex items-center gap-2">
            <Switch
              id={`${id}-email`}
              checked={draft.email}
              onCheckedChange={(v) => setDraft({ ...draft, email: v })}
            />
            <Label htmlFor={`${id}-email`}>{intl.formatMessage(m.notifyMineEmail)}</Label>
          </div>
          <div className="grid gap-3 md:grid-cols-2">
            <div className="flex flex-col gap-1.5">
              <Label htmlFor={`${id}-events`}>{intl.formatMessage(m.notifyEvents)}</Label>
              <Input
                id={`${id}-events`}
                translate="no"
                placeholder="*.failed, security.*"
                value={events}
                onChange={(e) => setEvents(e.target.value)}
              />
              <p className="text-muted-foreground text-xs">
                {intl.formatMessage(m.notifyMineEventsHelp)}
              </p>
            </div>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor={`${id}-min`}>{intl.formatMessage(m.notifyMinSeverity)}</Label>
              <SeveritySelect
                id={`${id}-min`}
                value={draft.minSeverity ?? ""}
                allowEmpty={intl.formatMessage(m.notifyDefaultWarning)}
                onChange={(v) =>
                  setDraft({
                    ...draft,
                    minSeverity: (v || undefined) as Preferences["minSeverity"],
                  })
                }
              />
            </div>
            <div className="flex flex-col gap-1.5 md:col-span-2">
              <Label htmlFor={`${id}-muted`}>{intl.formatMessage(m.notifyMuted)}</Label>
              <Input id={`${id}-muted`} value={muted} onChange={(e) => setMuted(e.target.value)} />
            </div>
          </div>
          <QuietHoursFields
            value={draft.quietHours}
            onChange={(q) => setDraft({ ...draft, quietHours: q })}
          />
          <div className="flex flex-wrap gap-2">
            {/* The page has a form per part: only one being changed shows its
                preview as the primary action. */}
            <Button type="submit" variant={changed ? "default" : "outline"} busy={flow.busy}>
              {intl.formatMessage(m.notifySave)}
            </Button>
            <Button
              type="button"
              variant="outline"
              busy={testing}
              disabled={!draft.email}
              onClick={test}
            >
              {intl.formatMessage(m.notifyMineTest)}
            </Button>
          </div>
          {failed !== null ? (
            <Alert tone="danger" title={intl.formatMessage(m.notifyMineTestFailed)}>
              {failed}
            </Alert>
          ) : null}
        </Form>
      </CardContent>
      <ChangeDialog flow={flow} />
    </Card>
  );
}

/** A new notification channel, previewed before it is added. */
export function AddChannel({ onDone }: { onDone: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const flow = useChangeFlow({ onApplied: onDone });
  const id = useId();
  const types = useChannelTypes();
  const typeTitle = useChannelTypeTitle();
  const [name, setName] = useState("");
  const [type, setType] = useState("");
  // Empty leaves the channel to the panel's alerts, which the server keeps
  // up to date, rather than patterns someone on their first boot can't judge.
  const [events, setEvents] = useState("");
  const [minSeverity, setMinSeverity] = useState("warning");
  const [locale, setLocale] = useState("");
  const [quiet, setQuiet] = useState<QuietHours | undefined>(undefined);
  const chosen = (types.data?.types ?? []).find((t) => t.name === type);
  const hints: UIHints = {
    fields: Object.fromEntries(
      (chosen?.secrets ?? []).map((s) => [s, { sensitive: true, widget: "password" as const }]),
    ),
  };
  const submit = ({ spec, secrets }: { spec: unknown; secrets: Record<string, string> }) =>
    flow.preview(
      (dryRun) =>
        unwrap(
          api.POST("/api/v1/core/notification-channels", {
            params: { query: { dryRun } },
            body: {
              spec: {
                name,
                type,
                settings: spec,
                events: patterns(events).length > 0 ? patterns(events) : undefined,
                minSeverity: (minSeverity || undefined) as Schemas["ChannelSpec"]["minSeverity"],
                quietHours: quiet,
                locale: locale || undefined,
              },
              secrets: Object.fromEntries(
                Object.entries(secrets).map(([k, v]) => [`settings.${k}`, v]),
              ),
            },
          }),
        ),
      { resend: Object.keys(secrets).length > 0 },
    );
  return (
    <Card aria-labelledby={`${id}-title`}>
      <CardHeader>
        <CardTitle id={`${id}-title`}>{intl.formatMessage(m.notifyAddChannel)}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="grid gap-3 md:grid-cols-2">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-name`}>{intl.formatMessage(m.notifyChannelName)}</Label>
            <Input id={`${id}-name`} value={name} onChange={(e) => setName(e.target.value)} />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-type`}>{intl.formatMessage(m.notifyChannelType)}</Label>
            <Select value={type} onValueChange={setType}>
              <SelectTrigger id={`${id}-type`}>
                <SelectValue placeholder={intl.formatMessage(m.notifyChannelTypeChoose)} />
              </SelectTrigger>
              <SelectContent>
                {(types.data?.types ?? []).map((t) => (
                  <SelectItem key={t.name} value={t.name}>
                    {typeTitle(t.name)}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-events`}>{intl.formatMessage(m.notifyEvents)}</Label>
            <Input
              id={`${id}-events`}
              translate="no"
              placeholder="*.failed, backups.*"
              aria-describedby={`${id}-events-help`}
              value={events}
              onChange={(e) => setEvents(e.target.value)}
            />
            <p id={`${id}-events-help`} className="text-muted-foreground text-xs">
              {intl.formatMessage(m.notifyChannelEventsHelp)}
            </p>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-min`}>{intl.formatMessage(m.notifyMinSeverity)}</Label>
            <SeveritySelect
              id={`${id}-min`}
              value={minSeverity}
              allowEmpty={intl.formatMessage(m.notifyAnySeverity)}
              onChange={setMinSeverity}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor={`${id}-locale`}>{intl.formatMessage(m.notifyChannelLanguage)}</Label>
            <Select
              value={locale === "" ? "default" : locale}
              onValueChange={(v) => setLocale(v === "default" ? "" : v)}
            >
              <SelectTrigger id={`${id}-locale`}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="default">
                  {intl.formatMessage(m.notifyChannelLanguageDefault)}
                </SelectItem>
                {availableLocales(false)
                  .filter((l) => l.tag !== "en")
                  .map((l) => (
                    <SelectItem key={l.tag} value={l.tag}>
                      {l.name}
                    </SelectItem>
                  ))}
              </SelectContent>
            </Select>
          </div>
        </div>
        <QuietHoursFields value={quiet} onChange={setQuiet} />
        {chosen ? (
          <>
            <p className="text-muted-foreground text-sm">
              {channelTypeWord(intl, chosen.name, "description") ?? chosen.description}
            </p>
            <SchemaForm
              key={chosen.name}
              schema={(chosen.schema ?? { type: "object" }) as JSONSchema}
              hints={hints}
              {...channelTypeWords(intl, chosen.name)}
              submitLabel={intl.formatMessage(m.notifyPreview)}
              busy={flow.busy}
              onSubmit={submit}
            />
          </>
        ) : null}
      </CardContent>
      <ChangeDialog flow={flow} />
    </Card>
  );
}

function Channels() {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const flow = useChangeFlow();
  const typeTitle = useChannelTypeTitle();
  const [adding, setAdding] = useState(false);
  // The channels whose tests are under way, each busy until its own is done.
  const [testing, setTesting] = useState<ReadonlySet<string>>(() => new Set());
  // Why each channel's last test didn't get through, by the channel's ID,
  // which stays to fix it by.
  const [unreached, setUnreached] = useState<Record<string, string>>({});
  const channels = useQuery({
    queryKey: ["notifications", "channels"],
    queryFn: () => unwrap(api.GET("/api/v1/core/notification-channels")),
    retry: false,
  });
  useResourceUpdates(watchedKinds, [["notifications", "channels"]]);
  if (channels.isError && forbidden(channels.error)) {
    return null;
  }
  const failed = channels.isError ? (
    <ErrorState
      title={intl.formatMessage(m.notifyChannelsFailed)}
      error={channels.error}
      onRetry={() => void channels.refetch()}
    />
  ) : null;
  const test = async (id: string) => {
    setTesting((under) => new Set(under).add(id));
    let reason: string | null;
    try {
      const cs = await unwrap(
        api.POST("/api/v1/core/notification-channels/{id}/actions/test", {
          params: { path: { id } },
        }),
      );
      const out = (cs.changes?.[0]?.output ?? {}) as { notification?: Schemas["Notification"] };
      reason =
        out.notification?.state === "sent"
          ? null
          : out.notification
            ? sendingFailure(intl, out.notification)
            : "";
    } catch (error) {
      reason = errorMessage(intl, error);
    } finally {
      setTesting((under) => new Set([...under].filter((other) => other !== id)));
    }
    setUnreached(({ [id]: _, ...rest }) => (reason === null ? rest : { ...rest, [id]: reason }));
    if (reason === null) {
      toast.success(intl.formatMessage(m.notifyTestSent));
    }
  };
  const remove = (id: string) =>
    flow.preview((dryRun) =>
      unwrap(
        api.DELETE("/api/v1/core/notification-channels/{id}", {
          params: { path: { id }, query: { dryRun } },
        }),
      ),
    );
  const items = channels.data?.items ?? [];
  return (
    <section className="flex flex-col gap-3" aria-labelledby="notify-channels">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex flex-col gap-1">
          <h2 id="notify-channels" className="font-semibold text-lg">
            {intl.formatMessage(m.notifyChannels)}
          </h2>
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m.notifyChannelsHelp)}
          </p>
        </div>
        <Button variant="outline" aria-expanded={adding} onClick={() => setAdding((v) => !v)}>
          {intl.formatMessage(adding ? m.notifyCancel : m.notifyAddChannel)}
        </Button>
      </div>
      {adding ? <AddChannel onDone={() => setAdding(false)} /> : null}
      {failed ? (
        failed
      ) : channels.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : items.length === 0 ? (
        <EmptyState icon={Bell} title={intl.formatMessage(m.notifyNoChannels)} />
      ) : (
        <Table aria-labelledby="notify-channels">
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m.notifyChannelName)}</TableHead>
              <TableHead>{intl.formatMessage(m.notifyChannelType)}</TableHead>
              <TableHead>{intl.formatMessage(m.notifyEvents)}</TableHead>
              <TableHead>{intl.formatMessage(m.notifyLastSent)}</TableHead>
              <TableHead>
                <span className="sr-only">{intl.formatMessage(m.notifyActions)}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((c) => (
              <TableRow key={c.id}>
                <TableCell className="font-medium">
                  {c.spec.name}
                  {c.spec.disabled ? (
                    <Badge variant="outline" className="ms-2">
                      {intl.formatMessage(m.notifyDisabled)}
                    </Badge>
                  ) : null}
                  {c.status?.lastError ? (
                    <p className="text-danger text-xs">{sendingFailure(intl, c.status)}</p>
                  ) : null}
                </TableCell>
                <TableCell>{typeTitle(c.spec.type)}</TableCell>
                {(c.spec.events ?? []).length > 0 ? (
                  <TableCell className="font-mono text-xs" translate="no">
                    {(c.spec.events ?? []).join(", ")}
                  </TableCell>
                ) : (
                  <TableCell className="text-muted-foreground text-xs">
                    {intl.formatMessage(m.notifyChannelEventsDefault)}
                  </TableCell>
                )}
                <TableCell>
                  {c.status?.lastSent
                    ? f.relative(new Date(c.status.lastSent))
                    : intl.formatMessage(m.notifyNever)}
                </TableCell>
                <TableCell className="flex gap-2">
                  <Button
                    size="sm"
                    variant="outline"
                    busy={testing.has(c.id)}
                    onClick={() => void test(c.id)}
                  >
                    {intl.formatMessage(m.notifyTest)}
                  </Button>
                  <Button
                    aria-haspopup="dialog"
                    size="sm"
                    variant="ghost"
                    onClick={() => remove(c.id)}
                  >
                    {intl.formatMessage(m.notifyDelete)}
                  </Button>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {items
        .filter((c) => unreached[c.id] !== undefined)
        .map((c) => (
          <Alert
            key={c.id}
            tone="danger"
            title={intl.formatMessage(m.notifyTestFailed, { channel: c.spec.name })}
          >
            {unreached[c.id]}
          </Alert>
        ))}
      <ChangeDialog flow={flow} />
    </section>
  );
}

function Relay() {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const flow = useChangeFlow();
  const id = useId();
  const relays = useQuery({
    queryKey: ["notifications", "relay"],
    queryFn: () => unwrap(api.GET("/api/v1/core/mail-relays")),
    retry: false,
  });
  useResourceUpdates(watchedKinds, [["notifications", "relay"]]);
  const current = relays.data?.items?.[0];
  const [spec, setSpec] = useState<Schemas["RelaySpec"]>(() => JSON.parse(blankRelay));
  const [password, setPassword] = useState("");
  const [to, setTo] = useState("");
  const [testing, setTesting] = useState(false);
  // Why the last test email didn't get through, which stays to fix it by
  // until the relay's settings change.
  const [failed, setFailed] = useState<{ to: string; reason: string } | null>(null);
  // The form follows the relay's settings when they change, not every
  // time its status does, such as after each email sent.
  const saved = JSON.stringify(current?.spec ?? null);
  useEffect(() => {
    const next = JSON.parse(saved) as Schemas["RelaySpec"] | null;
    if (next) {
      setSpec(next);
    }
    setFailed(null);
  }, [saved]);
  if (relays.isError && forbidden(relays.error)) {
    return null;
  }
  const changed = password !== "" || JSON.stringify(spec) !== (current ? saved : blankRelay);
  const save = (event: FormEvent) => {
    event.preventDefault();
    const secrets = password !== "" ? { password } : undefined;
    const body = { ...spec, password: undefined };
    flow.preview(
      (dryRun) =>
        current
          ? unwrap(
              api.PUT("/api/v1/core/mail-relays/{id}", {
                params: { path: { id: current.id }, query: { dryRun } },
                body: {
                  spec: { ...body, password: secrets ? undefined : current.spec.password },
                  secrets,
                  revision: current.revision,
                },
              }),
            )
          : unwrap(
              api.POST("/api/v1/core/mail-relays", {
                params: { query: { dryRun } },
                body: { spec: body, secrets },
              }),
            ),
      { resend: secrets !== undefined },
    );
  };
  const test = async () => {
    if (!current) {
      return;
    }
    const address = to;
    setTesting(true);
    try {
      const cs = await unwrap(
        api.POST("/api/v1/core/mail-relays/{id}/actions/test", {
          params: { path: { id: current.id } },
          body: { to: address },
        }),
      );
      const out = (cs.changes?.[0]?.output ?? {}) as Schemas["RelayTestOutput"];
      if (out.sent) {
        setFailed(null);
        toast.success(intl.formatMessage(m.notifyRelaySent, { to: address }));
      } else {
        setFailed({
          to: address,
          reason: codedText(intl, {
            code: out.errorCode,
            message: out.error,
            params: out.errorParams,
          }),
        });
      }
    } catch (error) {
      setFailed({ to: address, reason: errorMessage(intl, error) });
    } finally {
      setTesting(false);
    }
  };
  return (
    <Card aria-labelledby={`${id}-title`}>
      <CardHeader>
        <CardTitle id={`${id}-title`}>{intl.formatMessage(m.notifyRelay)}</CardTitle>
        <CardDescription>{intl.formatMessage(m.notifyRelayHelp)}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {relays.isError ? (
          <ErrorState
            title={intl.formatMessage(m.notifyRelayFailed)}
            error={relays.error}
            onRetry={() => void relays.refetch()}
          />
        ) : relays.isPending ? (
          <Skeleton className="h-48 w-full" />
        ) : (
          <>
            {/* A test that failed says the same as the relay's status, under the test. */}
            {failed ? null : current?.status?.lastError ? (
              <Alert tone="warning" title={intl.formatMessage(m.notifyRelayLastError)}>
                {sendingFailure(intl, current.status)}
              </Alert>
            ) : current?.status?.lastSent ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m.notifyRelayLastSent, {
                  when: f.relative(new Date(current.status.lastSent)),
                })}
              </p>
            ) : null}
            <Form className="grid gap-3 md:grid-cols-2" onSubmit={save}>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor={`${id}-host`}>{intl.formatMessage(m.notifyRelayHost)}</Label>
                <Input
                  id={`${id}-host`}
                  required
                  value={spec.host}
                  onChange={(e) => setSpec({ ...spec, host: e.target.value })}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor={`${id}-port`}>{intl.formatMessage(m.notifyRelayPort)}</Label>
                <Input
                  id={`${id}-port`}
                  type="number"
                  min={1}
                  max={65535}
                  value={spec.port ?? ""}
                  onChange={(e) =>
                    setSpec({
                      ...spec,
                      port: e.target.value === "" ? undefined : Number(e.target.value),
                    })
                  }
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor={`${id}-security`}>
                  {intl.formatMessage(m.notifyRelaySecurity)}
                </Label>
                <Select
                  value={spec.security ?? "starttls"}
                  onValueChange={(v) =>
                    setSpec({ ...spec, security: v as Schemas["RelaySpec"]["security"] })
                  }
                >
                  <SelectTrigger id={`${id}-security`}>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {(["starttls", "tls", "none"] as const).map((s) => (
                      <SelectItem key={s} value={s}>
                        {intl.formatMessage(m.notifyRelaySecurityValue, { security: s })}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor={`${id}-from`}>{intl.formatMessage(m.notifyRelayFrom)}</Label>
                <Input
                  id={`${id}-from`}
                  type="email"
                  required
                  value={spec.from}
                  onChange={(e) => setSpec({ ...spec, from: e.target.value })}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor={`${id}-user`}>{intl.formatMessage(m.notifyRelayUser)}</Label>
                <Input
                  id={`${id}-user`}
                  autoComplete="off"
                  value={spec.username ?? ""}
                  onChange={(e) => setSpec({ ...spec, username: e.target.value || undefined })}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor={`${id}-password`}>
                  {intl.formatMessage(m.notifyRelayPassword)}
                </Label>
                <Input
                  id={`${id}-password`}
                  type="password"
                  autoComplete="new-password"
                  placeholder={
                    current?.spec.password ? intl.formatMessage(m.notifyRelayPasswordKept) : ""
                  }
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                />
              </div>
              <div className="flex flex-wrap items-end gap-2 md:col-span-2">
                <Button
                  type="submit"
                  variant={changed ? "default" : "outline"}
                  disabled={flow.busy}
                >
                  {intl.formatMessage(m.notifyPreview)}
                </Button>
                {current ? (
                  <>
                    <div className="flex flex-col gap-1.5">
                      <Label htmlFor={`${id}-to`}>{intl.formatMessage(m.notifyRelayTestTo)}</Label>
                      <Input
                        id={`${id}-to`}
                        type="email"
                        value={to}
                        onChange={(e) => setTo(e.target.value)}
                      />
                    </div>
                    <Button
                      type="button"
                      variant="outline"
                      busy={testing}
                      disabled={to === ""}
                      onClick={test}
                    >
                      {intl.formatMessage(m.notifyRelayTest)}
                    </Button>
                  </>
                ) : null}
              </div>
            </Form>
            {failed ? (
              <Alert
                tone="danger"
                title={intl.formatMessage(m.notifyRelayTestFailed, { to: failed.to })}
              >
                {failed.reason}
              </Alert>
            ) : null}
          </>
        )}
      </CardContent>
      <ChangeDialog flow={flow} />
    </Card>
  );
}

/** How long a delivery may take to send before the log stops checking on it. */
const sendingFor = 60_000;

/**
 * When the log should be read again for the deliveries that wait, which no
 * stream reports on: when the first is due to be sent again or to leave
 * quiet hours, and, for one being sent as the log was read, a few seconds
 * later.
 */
function firstDue(
  deliveries: readonly { state: string; createdAt: string; nextAttempt?: string }[],
  readAt: number,
): number | null {
  let first: number | null = null;
  for (const d of deliveries) {
    if (d.state !== "pending" && d.state !== "held") {
      continue;
    }
    let at: number;
    if (d.nextAttempt) {
      at = Date.parse(d.nextAttempt);
    } else if (readAt - Date.parse(d.createdAt) < sendingFor) {
      at = readAt + 5000;
    } else {
      continue;
    }
    if (!Number.isNaN(at) && (first === null || at < first)) {
      first = at;
    }
  }
  return first;
}

function Log() {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const log = useQuery({
    queryKey: ["notifications", "log"],
    queryFn: () => unwrap(api.GET("/api/v1/notifications", { params: { query: { limit: 50 } } })),
    retry: false,
  });
  useResourceUpdates(watchedKinds, [["notifications", "log"]]);
  // Events turn into notifications, some held for quiet hours, which no
  // status says; the log reads again a moment after the timeline moves.
  useTimelineUpdates(null, [["notifications", "log"]], 2000);
  const sent = log.data?.notifications ?? [];
  useRefreshAt(firstDue(sent, log.dataUpdatedAt), [["notifications", "log"]]);
  if (log.isError && !forbidden(log.error)) {
    return (
      <section className="flex flex-col gap-3" aria-labelledby="notify-log">
        <h2 id="notify-log" className="font-semibold text-lg">
          {intl.formatMessage(m.notifyLog)}
        </h2>
        <ErrorState
          title={intl.formatMessage(m.notifyLogFailed)}
          error={log.error}
          onRetry={() => void log.refetch()}
        />
      </section>
    );
  }
  if (log.isError || sent.length === 0) {
    return null;
  }
  return (
    <section className="flex flex-col gap-3" aria-labelledby="notify-log">
      <h2 id="notify-log" className="font-semibold text-lg">
        {intl.formatMessage(m.notifyLog)}
      </h2>
      <Table aria-labelledby="notify-log">
        <TableHeader>
          <TableRow>
            <TableHead>{intl.formatMessage(m.notifyLogWhen)}</TableHead>
            <TableHead>{intl.formatMessage(m.notifyLogWhat)}</TableHead>
            <TableHead>{intl.formatMessage(m.notifyLogState)}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {sent.map((n) => (
            <TableRow key={n.id}>
              <TableCell>{f.relative(new Date(n.createdAt))}</TableCell>
              <TableCell>
                {n.title}
                {n.lastError ? (
                  <p className="text-danger text-xs">{sendingFailure(intl, n)}</p>
                ) : null}
              </TableCell>
              <TableCell>
                <Badge
                  variant={
                    n.state === "failed" ? "danger" : n.state === "sent" ? "success" : "neutral"
                  }
                >
                  {intl.formatMessage(m.notifyState, { state: n.state })}
                </Badge>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </section>
  );
}

/** Notifications: what reaches you, the server's channels, the mail relay and what was sent. */
export default function NotificationSettings() {
  const intl = useIntl();
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <div className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(messages.notifyTitle)}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m.notifyDescription)}</p>
      </div>
      <MyPreferences />
      <Channels />
      <Relay />
      <Log />
      <SettingsSections page="notifications" />
    </div>
  );
}
