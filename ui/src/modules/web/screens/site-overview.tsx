import { Link } from "@tanstack/react-router";
import { Copy, Play } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction } from "@/app/screens/resources/api";
import type { Kind } from "@/app/screens/resources/kinds";
import { ChangeDialog, useChangeFlow } from "@/app/settings/change-flow";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Skeleton } from "@/design/components/ui/skeleton";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import {
  cpuShare,
  requestRate,
  type Site,
  type SiteUsage,
  useLiveSiteUsage,
  usePresets,
  useSites,
} from "../api";
import { m } from "../messages";
import { Fact, Section, UptimeStrip } from "../parts";
import { Meter } from "./meter";

/** How the site is doing now, what it runs on, its scheduled jobs and its staging copy. */
export function Overview({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const format = useFormat();
  const st = site.status;
  const runtime = st?.runtime;
  return (
    <div className="flex flex-col gap-8">
      {st?.legacy && runtime ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("web.overview.legacyTitle"), {
            runtime: runtime.name,
            version: runtime.version,
          })}
        >
          {intl.formatMessage(m("web.overview.legacy"), { eol: runtime.eol ?? "" })}
        </Alert>
      ) : null}
      {site.spec.suspended ? (
        <Alert tone="warning" title={intl.formatMessage(m("web.overview.suspendedTitle"))}>
          {site.spec.suspended.reason || intl.formatMessage(m("web.overview.suspended"))}
        </Alert>
      ) : null}

      <Usage site={site} />

      <Section
        title={intl.formatMessage(m("web.overview.uptime"))}
        description={intl.formatMessage(m("web.overview.uptimeHelp"))}
      >
        <UptimeStrip site={site} />
      </Section>

      <Jobs site={site} kind={kind} />

      <Section title={intl.formatMessage(m("web.overview.about"))}>
        <dl className="grid gap-4 sm:grid-cols-3">
          <Fact label={intl.formatMessage(m("web.overview.temporary"))}>
            {st?.url ? (
              <a
                href={st.url}
                target="_blank"
                rel="noreferrer"
                className="break-all text-primary hover:underline"
              >
                {st.url.replace(/^https:\/\//, "")}
              </a>
            ) : (
              format.none
            )}
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.runtime"))}>
            {runtime
              ? intl.formatMessage(m("web.overview.runtimeValue"), {
                  runtime: intl.formatMessage(m("web.stack.name"), { stack: runtime.name }),
                  version: runtime.version,
                  // Until the runtime is installed, only its line is known.
                  installed: runtime.patch ? "yes" : "no",
                  patch: runtime.patch ?? "",
                })
              : intl.formatMessage(m("web.overview.noRuntime"))}
            {runtime?.recipe ? (
              <span className="block text-muted-foreground text-xs">
                {intl.formatMessage(m("web.overview.runtimeBuild"), {
                  state: !runtime.active
                    ? "first"
                    : runtime.active !== runtime.build
                      ? "next"
                      : "current",
                })}
              </span>
            ) : null}
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.release"))}>
            {st?.release ?? intl.formatMessage(m("web.overview.inPlace"))}
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.framework"))}>
            {st?.framework || st?.detected
              ? intl.formatMessage(m("web.framework.name"), {
                  framework: st?.framework || st?.detected || "",
                })
              : intl.formatMessage(m("web.overview.noFramework"))}
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.directory"))}>
            <span className="break-all font-mono text-xs">{st?.dir ?? format.none}</span>
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.database"))}>
            {st?.database
              ? `${st.database.database ?? ""} (${st.database.engine ?? ""})`
              : intl.formatMessage(m("web.overview.noDatabase"))}
          </Fact>
        </dl>
      </Section>

      <Staging site={site} kind={kind} />
    </div>
  );
}

/** The limit that applies to a site: its own, or else its account's. */
function limitOf(own: number | undefined, account: number | undefined): number | undefined {
  return own && own > 0 ? own : account && account > 0 ? account : undefined;
}

/** What the site uses now, with how it went over the last minutes. */
function Usage({ site }: { site: Site }) {
  const intl = useIntl();
  const format = useFormat();
  const usage = useLiveSiteUsage(site.id);
  const u = usage.latest;
  const samples = usage.samples;
  const before = samples.length > 1 ? samples[samples.length - 2] : undefined;
  const cpu = cpuShare(before, u);
  const rate = requestRate(before, u);
  const memoryLimit = u ? limitOf(u.memoryLimitBytes, u.accountMemoryMax) : undefined;
  const cpuLimit = u ? limitOf(u.cpuLimitPercent, u.accountCpuPercent) : undefined;
  const pairs = samples.slice(1).map((s, i) => [samples[i], s] as [SiteUsage, SiteUsage]);
  return (
    <Section
      title={intl.formatMessage(m("web.overview.now"))}
      description={intl.formatMessage(m("web.overview.nowHelp"))}
    >
      {usage.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : !u ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("web.overview.noUsage"))}
        </p>
      ) : (
        <>
          <dl className="grid grid-cols-2 gap-3 lg:grid-cols-4">
            <Meter
              label={intl.formatMessage(m("web.overview.memory"))}
              value={format.bytes(u.memoryBytes, { binary: true })}
              detail={
                memoryLimit
                  ? intl.formatMessage(m("web.overview.of"), {
                      limit: format.bytes(memoryLimit, { binary: true }),
                    })
                  : intl.formatMessage(m("web.overview.noLimit"))
              }
              values={samples.map((s) => s.memoryBytes)}
              chartLabel={intl.formatMessage(m("web.overview.memoryChart"), {
                now: format.bytes(u.memoryBytes, { binary: true }),
              })}
            />
            <Meter
              label={intl.formatMessage(m("web.overview.cpu"))}
              value={cpu === undefined ? format.none : format.percent(cpu)}
              detail={
                cpuLimit
                  ? intl.formatMessage(m("web.overview.of"), {
                      limit: format.percent(cpuLimit / 100, 0),
                    })
                  : intl.formatMessage(m("web.overview.cpuHelp"))
              }
              values={pairs.map(([a, b]) => cpuShare(a, b) ?? null)}
              series={1}
              chartLabel={intl.formatMessage(m("web.overview.cpuChart"), {
                now: cpu === undefined ? format.none : format.percent(cpu),
              })}
            />
            <Meter
              label={intl.formatMessage(m("web.overview.requests"))}
              value={
                rate === undefined
                  ? format.compact(u.requests)
                  : intl.formatMessage(m("web.overview.perMinute"), {
                      rate: format.number(rate, { maximumFractionDigits: 1 }),
                    })
              }
              detail={
                u.lastRequest
                  ? intl.formatMessage(m("web.overview.lastRequest"), {
                      when: format.relative(new Date(u.lastRequest)),
                    })
                  : intl.formatMessage(m("web.overview.noRequests"))
              }
              values={pairs.map(([a, b]) => requestRate(a, b) ?? null)}
              series={2}
              chartLabel={intl.formatMessage(m("web.overview.requestsChart"), {
                total: format.compact(u.requests),
              })}
            />
            <Meter
              label={intl.formatMessage(m("web.overview.running"))}
              value={
                u.units === 0
                  ? intl.formatMessage(m("web.overview.nothingRuns"))
                  : intl.formatMessage(m("web.overview.units"), {
                      running: u.running,
                      sleeping: u.sleeping,
                      units: u.units,
                    })
              }
              detail={intl.formatMessage(m("web.overview.disk"), {
                size: format.bytes(u.diskBytes),
              })}
            />
          </dl>
          {site.spec.alwaysOn || u.units === 0 ? null : (
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("web.overview.sleeps"), {
                minutes: site.spec.idleMinutes || 15,
              })}
            </p>
          )}
        </>
      )}
    </Section>
  );
}

const jobTimer = /-job-([a-z][a-z0-9-]*)\.timer$/;

/** The site's scheduled jobs as they run, its own and its framework's, with running one now. */
function Jobs({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const presets = usePresets();
  const flow = useChangeFlow();
  const preset = presets.data?.presets?.find((p) => p.id === (site.status?.framework ?? ""));
  const names = (site.status?.units ?? [])
    .map((u) => jobTimer.exec(u)?.[1])
    .filter((n): n is string => Boolean(n));
  if (names.length === 0) {
    return null;
  }
  const when = (name: string) =>
    site.spec.schedules?.find((j) => j.name === name)?.when ??
    preset?.schedules?.find((j) => j.name === name)?.when ??
    "";
  const mayRun = allowed(`${kind.name}.run_schedule`) && !site.spec.suspended;
  return (
    <Section
      title={intl.formatMessage(m("web.jobs.title"))}
      description={intl.formatMessage(m("web.jobs.help"))}
    >
      <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
        {names.map((name) => (
          <li key={name} className="flex flex-wrap items-center gap-3 p-3">
            <span className="flex min-w-0 flex-1 flex-col gap-0.5">
              <span className="font-medium text-sm">{name}</span>
              <span className="font-mono text-muted-foreground text-xs">{when(name)}</span>
            </span>
            {mayRun ? (
              <Button
                aria-haspopup="dialog"
                variant="outline"
                size="sm"
                busy={flow.busy}
                onClick={() =>
                  void flow.preview((dryRun) =>
                    runAction(api, kind, site.id, "run_schedule", { name }, { dryRun }),
                  )
                }
              >
                <Play aria-hidden="true" />
                {intl.formatMessage(m("web.jobs.run"), { name })}
              </Button>
            ) : null}
          </li>
        ))}
      </ul>
      <ChangeDialog flow={flow} />
    </Section>
  );
}

/** The site's staging copy, or making one. */
function Staging({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const { sites } = useSites();
  const flow = useChangeFlow();
  const [database, setDatabase] = useState(true);
  const prod = site.spec.staging?.of
    ? sites.find((s) => s.id === site.spec.staging?.of)
    : undefined;
  if (site.spec.staging?.of) {
    return (
      <Section
        title={intl.formatMessage(m("web.staging.title"))}
        description={intl.formatMessage(m("web.staging.isCopy"))}
      >
        {prod ? (
          <Link to={`/web/sites/${prod.id}`} className="w-fit text-primary text-sm hover:underline">
            {intl.formatMessage(m("web.staging.openProduction"), { name: prod.spec.name })}
          </Link>
        ) : null}
      </Section>
    );
  }
  const copies = sites.filter((s) => s.spec.staging?.of === site.id && !s.deletedAt);
  return (
    <Section
      title={intl.formatMessage(m("web.staging.title"))}
      description={intl.formatMessage(m("web.staging.help"))}
    >
      {copies.length > 0 ? (
        <ul className="flex flex-col gap-2">
          {copies.map((c) => (
            <li key={c.id}>
              <Link
                to={`/web/sites/${c.id}`}
                className="flex items-center gap-2 text-primary text-sm hover:underline"
              >
                <Copy className="size-4" aria-hidden="true" />
                {c.spec.name}
                {c.status?.url ? (
                  <span className="text-muted-foreground">
                    {c.status.url.replace(/^https:\/\//, "")}
                  </span>
                ) : null}
              </Link>
            </li>
          ))}
        </ul>
      ) : allowed(`${kind.name}.create`) ? (
        <div className="flex flex-wrap items-center gap-4">
          {site.spec.database ? (
            <div className="flex items-center gap-2">
              <Checkbox
                id="staging-db"
                checked={database}
                onCheckedChange={(v) => setDatabase(v === true)}
              />
              <Label htmlFor="staging-db">{intl.formatMessage(m("web.staging.database"))}</Label>
            </div>
          ) : null}
          <Button
            aria-haspopup="dialog"
            variant="outline"
            busy={flow.busy}
            onClick={() =>
              void flow.preview((dryRun) =>
                unwrap(
                  api.POST("/api/v1/web/sites/{id}/staging", {
                    params: { path: { id: site.id }, query: { dryRun } },
                    body: { database: Boolean(site.spec.database) && database },
                  }),
                ),
              )
            }
          >
            {intl.formatMessage(m("web.staging.make"))}
          </Button>
        </div>
      ) : null}
      <ChangeDialog flow={flow} />
    </Section>
  );
}
