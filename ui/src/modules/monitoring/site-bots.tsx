import { Bot } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import { TimeSeries } from "@/design/components/charts/time-series";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Progress } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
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
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import { type BotRules, type Range, useMonitoringPulse, useSiteBots } from "./api";
import { MonitoringMessages } from "./catalog";
import { m } from "./ids";
import { RangePicker } from "./parts";

const loading = <Skeleton className="h-64 w-full" />;

type Action = "allow" | "limit" | "block";
type Robots = "" | "site" | "block-ai" | "block-all";
const actions: readonly Action[] = ["allow", "limit", "block"];
const classes = ["search", "ai", "other"] as const;
type BotClass = (typeof classes)[number];

const classMessages: Record<string, MessageDescriptor> = {
  human: m("monitoring.bots.class.human"),
  search: m("monitoring.bots.class.search"),
  ai: m("monitoring.bots.class.ai"),
  other: m("monitoring.bots.class.other"),
};

const classHelp: Record<BotClass, MessageDescriptor> = {
  search: m("monitoring.bots.class.search.help"),
  ai: m("monitoring.bots.class.ai.help"),
  other: m("monitoring.bots.class.other.help"),
};

const actionMessages: Record<Action, MessageDescriptor> = {
  allow: m("monitoring.bots.action.allow"),
  limit: m("monitoring.bots.action.limit"),
  block: m("monitoring.bots.action.block"),
};

const robotsMessages: Record<Exclude<Robots, "">, MessageDescriptor> = {
  site: m("monitoring.bots.robots.site"),
  "block-ai": m("monitoring.bots.robots.blockAi"),
  "block-all": m("monitoring.bots.robots.blockAll"),
};

/** The bots tab of a site: who crawls it, and what the edge does with each class of bot. */
export default function SiteBotsTab(props: ResourceContext) {
  return (
    <MonitoringMessages optional fallback={loading}>
      <Bots {...props} />
    </MonitoringMessages>
  );
}

function actionOf(rules: BotRules | undefined, c: BotClass): Action {
  const v = rules?.[c];
  return v === "limit" || v === "block" ? v : "allow";
}

function Bots({ resource }: ResourceContext) {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const labels = useKindLabels();
  useMonitoringPulse();
  const [range, setRange] = useState<Range>("7d");
  const bots = useSiteBots(resource.id, range);
  const b = bots.data;
  const [rules, setRules] = useState<Record<BotClass, Action>>({
    search: "allow",
    ai: "allow",
    other: "allow",
  });
  const [perMinute, setPerMinute] = useState("");
  const [robots, setRobots] = useState<Robots>("");
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({ onApplied: () => void bots.refetch() });

  // The controls start from what the edge does now, and again after a change.
  const current = b?.rules;
  useEffect(() => {
    setRules({
      search: actionOf(current, "search"),
      ai: actionOf(current, "ai"),
      other: actionOf(current, "other"),
    });
    setPerMinute(current?.perMinute ? String(current.perMinute) : "");
  }, [current]);

  const times = useMemo(() => (b?.series ?? []).map((p) => p.t), [b]);
  const series = useMemo(
    () =>
      (["human", "search", "ai", "other"] as const).map((c, i) => ({
        label: intl.formatMessage(classMessages[c] as MessageDescriptor),
        values: (b?.series ?? []).map((p) => p[c]),
        color: i,
      })),
    [intl, b],
  );

  if (bots.error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("monitoring.bots.failed"))}
        error={bots.error}
        onRetry={() => void bots.refetch()}
      />
    );
  }
  if (!b) {
    return loading;
  }
  const may = allowed("web.site.update");
  const limited = Object.values(rules).includes("limit");
  const review = () => {
    const body = {
      rules: {
        search: rules.search,
        ai: rules.ai,
        other: rules.other,
        ...(limited && Number(perMinute) > 0 ? { perMinute: Number(perMinute) } : {}),
      },
      ...(robots ? { robots } : {}),
      revision: b.revision,
    };
    setOpen(true);
    flow
      .preview({
        send: async (options) =>
          (await unwrap(
            api.POST("/api/v1/monitoring/sites/{id}/bots", {
              params: {
                path: { id: resource.id },
                query: options.dryRun ? { dryRun: true } : {},
                header: options.idempotencyKey ? { "Idempotency-Key": options.idempotencyKey } : {},
              },
              body,
            }),
          )) as unknown as ChangeSet,
      })
      .catch(() => {});
  };

  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="max-w-prose text-muted-foreground text-sm">
          {intl.formatMessage(m("monitoring.bots.description"))}
        </p>
        <RangePicker value={range} onChange={setRange} choices={["24h", "7d", "30d", "90d"]} />
      </div>

      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        {(b.classes ?? []).map((c) => (
          <Card key={c.class}>
            <CardContent className="flex flex-col gap-2 pt-4">
              <span className="text-muted-foreground text-sm">
                {intl.formatMessage(classMessages[c.class] as MessageDescriptor)}
              </span>
              <span className="font-semibold text-2xl tabular-nums">
                {f.percent(c.share / 100)}
              </span>
              <Progress value={c.share} aria-hidden="true" />
              <span className="text-muted-foreground text-xs">
                {intl.formatMessage(m("monitoring.bots.requests"), {
                  count: c.requests,
                  size: f.bytes(c.bytes),
                })}
              </span>
            </CardContent>
          </Card>
        ))}
      </div>

      {times.length > 0 ? (
        <Card>
          <CardContent className="pt-4">
            <TimeSeries
              title={intl.formatMessage(m("monitoring.bots.chart"))}
              times={times}
              series={series}
              format={(v) => f.compact(v)}
              area={false}
            />
          </CardContent>
        </Card>
      ) : null}

      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("monitoring.bots.controls"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="grid gap-4 md:grid-cols-3">
            {classes.map((c) => (
              <Field
                key={c}
                label={intl.formatMessage(classMessages[c] as MessageDescriptor)}
                description={intl.formatMessage(classHelp[c])}
              >
                <Select
                  value={rules[c]}
                  onValueChange={(v) => setRules((r) => ({ ...r, [c]: v as Action }))}
                  disabled={!may}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {actions.map((a) => (
                      <SelectItem key={a} value={a}>
                        {intl.formatMessage(actionMessages[a])}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </Field>
            ))}
          </div>
          <div className="grid gap-4 md:grid-cols-3">
            {limited ? (
              <Field
                label={intl.formatMessage(m("monitoring.bots.perMinute"))}
                description={intl.formatMessage(m("monitoring.bots.perMinuteHelp"))}
              >
                <Input
                  type="number"
                  min={1}
                  max={100000}
                  value={perMinute}
                  onChange={(e) => setPerMinute(e.target.value)}
                  disabled={!may}
                />
              </Field>
            ) : null}
            <Field
              label={intl.formatMessage(m("monitoring.bots.robots"))}
              description={intl.formatMessage(m("monitoring.bots.robotsNow"), {
                mode: b.robots?.mode
                  ? intl.formatMessage(
                      robotsMessages[b.robots.mode as Exclude<Robots, "">] ?? robotsMessages.site,
                    )
                  : intl.formatMessage(robotsMessages.site),
              })}
            >
              <Select
                value={robots || "keep"}
                onValueChange={(v) => setRobots(v === "keep" ? "" : (v as Robots))}
                disabled={!may}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="keep">
                    {intl.formatMessage(m("monitoring.bots.robots.keep"))}
                  </SelectItem>
                  {(Object.keys(robotsMessages) as Exclude<Robots, "">[]).map((r) => (
                    <SelectItem key={r} value={r}>
                      {intl.formatMessage(robotsMessages[r])}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          </div>
          {may ? (
            <div>
              <Button onClick={review}>{intl.formatMessage(m("monitoring.bots.review"))}</Button>
            </div>
          ) : (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("monitoring.bots.readOnly"))}
            </p>
          )}
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("monitoring.bots.top"))}</CardTitle>
        </CardHeader>
        <CardContent>
          {(b.bots ?? []).length === 0 ? (
            <EmptyState icon={Bot} title={intl.formatMessage(m("monitoring.bots.none"))} />
          ) : (
            <Table aria-label={intl.formatMessage(m("monitoring.bots.top"))}>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("monitoring.bots.name"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("monitoring.bots.classLabel"))}</TableHead>
                  <TableHead className="text-end">
                    {intl.formatMessage(m("monitoring.bots.requestsLabel"))}
                  </TableHead>
                  <TableHead className="text-end">
                    {intl.formatMessage(m("monitoring.bots.sent"))}
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(b.bots ?? []).map((bot) => (
                  <TableRow key={`${bot.class}-${bot.name}`}>
                    <TableCell className="font-medium">{bot.name}</TableCell>
                    <TableCell>
                      {intl.formatMessage(classMessages[bot.class] as MessageDescriptor)}
                    </TableCell>
                    <TableCell className="text-end tabular-nums">
                      {f.number(bot.requests)}
                    </TableCell>
                    <TableCell className="text-end tabular-nums">{f.bytes(bot.bytes)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={intl.formatMessage(m("monitoring.bots.change"))}
        flow={flow}
        kindLabel={labels.kind}
        resourceName={labels.resourceName}
      />
    </div>
  );
}
