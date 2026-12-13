import { useQuery } from "@tanstack/react-query";
import { useNavigate, useSearch } from "@tanstack/react-router";
import { FileText, Globe, Radio, Search } from "lucide-react";
import { type FormEvent, useEffect, useId, useMemo, useState } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { resourceTitle } from "@/app/screens/resources/kinds";
import { isForbidden, useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Switch } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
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
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { useLiveEvents } from "@/lib/live";
import { withKeys } from "@/lib/utils";
import {
  type AccessFilter,
  type LogFilter,
  type LogLine,
  logStreamURL,
  type Range,
  rangeBounds,
  readLogs,
  useAccessLog,
  useKind,
} from "./api";
import { m } from "./ids";
import { Gate, MonitoringScreen, RangePicker, ScreenHeader, useMilliseconds } from "./parts";

type Level = NonNullable<LogFilter["level"]>;
const levels: readonly Level[] = ["error", "warning", "notice", "info", "debug"];

const levelMessages: Record<Level, MessageDescriptor> = {
  emergency: m("monitoring.logs.level.emergency"),
  alert: m("monitoring.logs.level.alert"),
  critical: m("monitoring.logs.level.critical"),
  error: m("monitoring.logs.level.error"),
  warning: m("monitoring.logs.level.warning"),
  notice: m("monitoring.logs.level.notice"),
  info: m("monitoring.logs.level.info"),
  debug: m("monitoring.logs.level.debug"),
};

const levelVariants: Record<Level, "neutral" | "info" | "warning" | "danger" | "outline"> = {
  emergency: "danger",
  alert: "danger",
  critical: "danger",
  error: "danger",
  warning: "warning",
  notice: "info",
  info: "neutral",
  debug: "outline",
};

/** At most this many lines stay on screen while following a journal. */
const maxLines = 2000;

/** The journal a search reads: the server's own, or an account's namespace. */
const server = "server";

/** Searches a journal and follows it live. */
function Journal() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const mayServer = allowed("monitoring.server.read");
  const { kind: accountKind } = useKind("core.account");
  const accounts = useResourceList(accountKind);
  const [whose, setWhose] = useState<string>(mayServer ? server : "");
  const [units, setUnits] = useState("");
  const [level, setLevel] = useState<Level | "all">("all");
  const [grep, setGrep] = useState("");
  const [range, setRange] = useState<Range>("24h");
  const [filter, setFilter] = useState<LogFilter | null>(null);
  const [follow, setFollow] = useState(false);
  const followId = useId();
  const [live, setLive] = useState<LogLine[]>([]);
  const [older, setOlder] = useState<LogLine[]>([]);
  const [loadingOlder, setLoadingOlder] = useState(false);
  const accountItems = (accounts.data?.items ?? []).filter((a) => !a.deletedAt);

  useEffect(() => {
    if (!whose && accountItems[0]) {
      setWhose(accountItems[0].id);
    }
  }, [whose, accountItems]);

  const search = useQuery({
    // Not under the module's key: a search shows what was there when it
    // ran, and following adds what comes, so new pulses don't run it again.
    queryKey: ["monitoring-logs", JSON.stringify(filter)],
    queryFn: () => readLogs(api, filter as LogFilter),
    enabled: filter !== null,
    staleTime: Number.POSITIVE_INFINITY,
  });

  useLiveEvents<LogLine>(follow && filter ? logStreamURL(filter) : null, ["line"], (event) => {
    setLive((lines) => [event.data, ...lines].slice(0, maxLines));
  });

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!whose) {
      return;
    }
    setLive([]);
    setOlder([]);
    setFilter({
      ...(whose === server ? {} : { account: whose }),
      units: units
        .split(",")
        .map((u) => u.trim())
        .filter(Boolean),
      ...(level === "all" ? {} : { level }),
      ...(grep.trim() ? { grep: grep.trim() } : {}),
      since: rangeBounds(range).from,
    });
  };

  const lines = useMemo(
    () => [...live, ...(search.data?.lines ?? []), ...older],
    [live, search.data, older],
  );

  const loadOlder = async () => {
    const last = lines[lines.length - 1];
    if (!filter || !last) {
      return;
    }
    setLoadingOlder(true);
    try {
      const page = await readLogs(api, { ...filter, until: last.time });
      setOlder((o) => [...o, ...(page.lines ?? []).filter((l) => l.cursor !== last.cursor)]);
    } finally {
      setLoadingOlder(false);
    }
  };

  const whoseName = (id: string) => {
    const a = accountItems.find((x) => x.id === id);
    return a ? resourceTitle(accountKind, a) : id;
  };

  return (
    <div className="flex flex-col gap-4">
      {accounts.isError && !isForbidden(accounts.error) ? (
        <ErrorState
          title={intl.formatMessage(m("monitoring.logs.accountsFailed"))}
          error={accounts.error}
          onRetry={() => void accounts.refetch()}
        />
      ) : null}
      <Form onSubmit={submit} className="grid gap-3 md:grid-cols-2 lg:grid-cols-3">
        <Field label={intl.formatMessage(m("monitoring.logs.whose"))}>
          <Select value={whose} onValueChange={setWhose}>
            <SelectTrigger>
              <SelectValue
                placeholder={intl.formatMessage(m("monitoring.logs.whosePlaceholder"))}
              />
            </SelectTrigger>
            <SelectContent>
              {mayServer ? (
                <SelectItem value={server}>
                  {intl.formatMessage(m("monitoring.logs.server"))}
                </SelectItem>
              ) : null}
              {accountItems.map((a) => (
                <SelectItem key={a.id} value={a.id}>
                  {intl.formatMessage(m("monitoring.logs.account"), { name: whoseName(a.id) })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
        <Field
          label={intl.formatMessage(m("monitoring.logs.units"))}
          description={intl.formatMessage(m("monitoring.logs.unitsHelp"))}
        >
          <Input
            value={units}
            onChange={(e) => setUnits(e.target.value)}
            translate="no"
            placeholder="ssh.service"
          />
        </Field>
        <Field label={intl.formatMessage(m("monitoring.logs.levelLabel"))}>
          <Select value={level} onValueChange={(v) => setLevel(v as Level | "all")}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">
                {intl.formatMessage(m("monitoring.logs.levelAll"))}
              </SelectItem>
              {levels.map((l) => (
                <SelectItem key={l} value={l}>
                  {intl.formatMessage(m("monitoring.logs.levelAtLeast"), {
                    level: intl.formatMessage(levelMessages[l]),
                  })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
        <Field label={intl.formatMessage(m("monitoring.logs.grep"))}>
          <Input value={grep} onChange={(e) => setGrep(e.target.value)} maxLength={256} />
        </Field>
        <Field label={intl.formatMessage(m("monitoring.logs.since"))}>
          <RangePicker value={range} onChange={setRange} choices={["1h", "24h", "7d", "30d"]} />
        </Field>
        <div className="flex items-end gap-3">
          <Button type="submit" disabled={!whose}>
            <Search aria-hidden="true" />
            {intl.formatMessage(m("monitoring.logs.search"))}
          </Button>
          <div className="flex items-center gap-2">
            <Switch id={followId} checked={follow} onCheckedChange={setFollow} disabled={!filter} />
            <Label htmlFor={followId} className="flex items-center gap-2">
              <Radio className="size-4 text-muted-foreground" aria-hidden="true" />
              {intl.formatMessage(m("monitoring.logs.follow"))}
            </Label>
          </div>
        </div>
      </Form>

      {filter === null ? (
        <EmptyState
          icon={FileText}
          title={intl.formatMessage(m("monitoring.logs.start"))}
          description={intl.formatMessage(m("monitoring.logs.startHelp"))}
        />
      ) : search.error ? (
        <ErrorState
          title={intl.formatMessage(m("monitoring.logs.failed"))}
          error={search.error}
          onRetry={() => void search.refetch()}
        />
      ) : search.isPending ? (
        <Skeleton className="h-64 w-full" />
      ) : lines.length === 0 ? (
        <EmptyState icon={FileText} title={intl.formatMessage(m("monitoring.logs.empty"))} />
      ) : (
        <>
          <Table aria-label={intl.formatMessage(m("monitoring.logs.journal"))}>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("monitoring.logs.time"))}</TableHead>
                <TableHead>{intl.formatMessage(m("monitoring.logs.levelLabel"))}</TableHead>
                <TableHead>{intl.formatMessage(m("monitoring.logs.source"))}</TableHead>
                <TableHead>{intl.formatMessage(m("monitoring.logs.message"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {lines.map((l) => (
                <TableRow key={l.cursor}>
                  <TableCell className="whitespace-nowrap text-muted-foreground text-xs tabular-nums">
                    <time dateTime={l.time}>{f.dateTime(new Date(l.time))}</time>
                  </TableCell>
                  <TableCell>
                    <Badge variant={levelVariants[l.level]}>
                      {intl.formatMessage(levelMessages[l.level])}
                    </Badge>
                  </TableCell>
                  <TableCell className="font-mono text-xs">{l.identifier || l.unit}</TableCell>
                  <TableCell className="whitespace-pre-wrap break-all font-mono text-xs">
                    {l.message}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
          <div>
            <Button variant="outline" onClick={() => void loadOlder()} busy={loadingOlder}>
              {intl.formatMessage(m("monitoring.logs.older"))}
            </Button>
          </div>
        </>
      )}
    </div>
  );
}

const statusClasses = [0, 2, 3, 4, 5] as const;

/** Searches the compressed daily files of a site's access log. */
function AccessLog() {
  const intl = useIntl();
  const f = useFormat();
  const ms = useMilliseconds();
  const { kind: siteKind } = useKind("web.site");
  const sites = useResourceList(siteKind);
  const siteItems = (sites.data?.items ?? []).filter((s) => !s.deletedAt);
  const [site, setSite] = useState("");
  const [grep, setGrep] = useState("");
  const [status, setStatus] = useState<number>(0);
  const [range, setRange] = useState<Range>("24h");
  const [filter, setFilter] = useState<AccessFilter>({ range: "24h" });
  const chosen = site || siteItems[0]?.id || "";
  const access = useAccessLog(chosen, filter, chosen !== "");

  if (!siteKind) {
    return <EmptyState icon={Globe} title={intl.formatMessage(m("monitoring.access.noWeb"))} />;
  }
  if (sites.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (siteItems.length === 0) {
    return <EmptyState icon={Globe} title={intl.formatMessage(m("monitoring.access.noSites"))} />;
  }
  const entries = access.data?.entries ?? [];
  const days = access.data?.days ?? [];
  return (
    <div className="flex flex-col gap-4">
      <Form
        className="grid gap-3 md:grid-cols-2 lg:grid-cols-4"
        onSubmit={(e) => {
          e.preventDefault();
          setFilter({
            range,
            ...(grep.trim() ? { grep: grep.trim() } : {}),
            ...(status ? { status } : {}),
          });
        }}
      >
        <Field label={intl.formatMessage(m("monitoring.access.site"))}>
          <Select value={chosen} onValueChange={setSite}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {siteItems.map((s) => (
                <SelectItem key={s.id} value={s.id}>
                  {resourceTitle(siteKind, s)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
        <Field label={intl.formatMessage(m("monitoring.access.grep"))}>
          <Input value={grep} onChange={(e) => setGrep(e.target.value)} maxLength={256} />
        </Field>
        <Field label={intl.formatMessage(m("monitoring.access.status"))}>
          <Select value={String(status)} onValueChange={(v) => setStatus(Number(v))}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {statusClasses.map((c) => (
                <SelectItem key={c} value={String(c)}>
                  {c === 0
                    ? intl.formatMessage(m("monitoring.access.statusAll"))
                    : intl.formatMessage(m("monitoring.access.statusClass"), { class: c })}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
        <Field label={intl.formatMessage(m("monitoring.logs.since"))}>
          <RangePicker
            value={range}
            onChange={setRange}
            choices={["1h", "24h", "7d", "30d", "90d"]}
          />
        </Field>
        <div className="flex items-end">
          <Button type="submit">
            <Search aria-hidden="true" />
            {intl.formatMessage(m("monitoring.logs.search"))}
          </Button>
        </div>
      </Form>
      {days.length > 0 ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("monitoring.access.kept"), {
            days: days.length,
            first: f.date(new Date(`${days[0]?.day}T00:00:00Z`)),
            size: f.bytes(days.reduce((sum, d) => sum + d.size, 0)),
          })}
        </p>
      ) : null}
      {access.error ? (
        <ErrorState
          title={intl.formatMessage(m("monitoring.access.failed"))}
          error={access.error}
          onRetry={() => void access.refetch()}
        />
      ) : access.isPending ? (
        <Skeleton className="h-64 w-full" />
      ) : entries.length === 0 ? (
        <EmptyState icon={Globe} title={intl.formatMessage(m("monitoring.access.empty"))} />
      ) : (
        <Table aria-label={intl.formatMessage(m("monitoring.access.title"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("monitoring.logs.time"))}</TableHead>
              <TableHead>{intl.formatMessage(m("monitoring.access.request"))}</TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("monitoring.access.status"))}
              </TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("monitoring.access.size"))}
              </TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("monitoring.access.duration"))}
              </TableHead>
              <TableHead>{intl.formatMessage(m("monitoring.access.client"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {withKeys(entries, (e) => `${e.time}|${e.ip}|${e.method}|${e.path}`).map(([key, e]) => (
              <TableRow key={key}>
                <TableCell className="whitespace-nowrap text-muted-foreground text-xs tabular-nums">
                  <time dateTime={e.time}>{f.dateTime(new Date(e.time))}</time>
                </TableCell>
                <TableCell className="break-all font-mono text-xs">
                  {e.method} {e.host}
                  {e.path}
                </TableCell>
                <TableCell className="text-end">
                  <Badge
                    variant={e.status >= 500 ? "danger" : e.status >= 400 ? "warning" : "neutral"}
                  >
                    {e.status}
                  </Badge>
                </TableCell>
                <TableCell className="text-end text-xs tabular-nums">{f.bytes(e.bytes)}</TableCell>
                <TableCell className="text-end text-xs tabular-nums">{ms(e.durationMs)}</TableCell>
                <TableCell className="text-xs">
                  <span className="flex flex-col">
                    <span className="font-mono">{e.ip}</span>
                    {e.bot && e.bot !== "human" ? (
                      <span className="text-muted-foreground">
                        {intl.formatMessage(m("monitoring.access.bot"), { class: e.bot })}
                      </span>
                    ) : null}
                  </span>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </div>
  );
}

function Logs() {
  const intl = useIntl();
  const navigate = useNavigate();
  const search = useSearch({ strict: false }) as { tab?: string };
  const tab = search.tab === "access" ? "access" : "journal";
  return (
    <Gate pending={false} error={null} failed="">
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("monitoring.logs.title"))}
          description={intl.formatMessage(m("monitoring.logs.description"))}
        />
        <Tabs
          value={tab}
          onValueChange={(t) =>
            void navigate({ to: "/monitoring/logs", search: { tab: t }, replace: true })
          }
        >
          <TabsList>
            <TabsTrigger value="journal">
              {intl.formatMessage(m("monitoring.logs.journal"))}
            </TabsTrigger>
            <TabsTrigger value="access">
              {intl.formatMessage(m("monitoring.access.title"))}
            </TabsTrigger>
          </TabsList>
          <TabsContent value="journal" className="pt-4">
            <Journal />
          </TabsContent>
          <TabsContent value="access" className="pt-4">
            <AccessLog />
          </TabsContent>
        </Tabs>
      </div>
    </Gate>
  );
}

export default function LogsScreen() {
  return (
    <MonitoringScreen>
      <Logs />
    </MonitoringScreen>
  );
}
