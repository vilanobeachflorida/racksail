import { Link } from "@tanstack/react-router";
import { Copy } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import type { Kind } from "@/app/screens/resources/kinds";
import { ChangeDialog, useChangeFlow } from "@/app/settings/change-flow";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Skeleton } from "@/design/components/ui/skeleton";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { type Site, useSites, useSiteUsage } from "../api";
import { m } from "../messages";
import { Fact, Section, UptimeStrip } from "../parts";

/** How the site is doing now, what it runs on, and its staging copy. */
export function Overview({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const format = useFormat();
  const usage = useSiteUsage(site.id);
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

      <Section title={intl.formatMessage(m("web.overview.now"))}>
        {usage.isPending ? (
          <Skeleton className="h-20 w-full" />
        ) : usage.data ? (
          <dl className="grid grid-cols-2 gap-4 sm:grid-cols-4">
            <Card>
              <CardContent className="flex flex-col gap-1 p-4">
                <dt className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("web.overview.memory"))}
                </dt>
                <dd className="font-semibold text-lg">{format.bytes(usage.data.memoryBytes)}</dd>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="flex flex-col gap-1 p-4">
                <dt className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("web.overview.requests"))}
                </dt>
                <dd className="font-semibold text-lg">{format.compact(usage.data.requests)}</dd>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="flex flex-col gap-1 p-4">
                <dt className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("web.overview.running"))}
                </dt>
                <dd className="font-semibold text-lg">
                  {usage.data.units === 0
                    ? intl.formatMessage(m("web.overview.nothingRuns"))
                    : intl.formatMessage(m("web.overview.units"), {
                        running: usage.data.running,
                        units: usage.data.units,
                      })}
                </dd>
              </CardContent>
            </Card>
            <Card>
              <CardContent className="flex flex-col gap-1 p-4">
                <dt className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("web.overview.disk"))}
                </dt>
                <dd className="font-semibold text-lg">{format.bytes(usage.data.diskBytes)}</dd>
              </CardContent>
            </Card>
          </dl>
        ) : (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("web.overview.noUsage"))}
          </p>
        )}
        {usage.data?.lastRequest ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("web.overview.lastRequest"), {
              when: format.relative(new Date(usage.data.lastRequest)),
            })}
          </p>
        ) : null}
      </Section>

      <Section
        title={intl.formatMessage(m("web.overview.uptime"))}
        description={intl.formatMessage(m("web.overview.uptimeHelp"))}
      >
        <UptimeStrip site={site} />
      </Section>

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
              "—"
            )}
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.runtime"))}>
            {runtime
              ? intl.formatMessage(m("web.overview.runtimeValue"), {
                  runtime: runtime.name,
                  version: runtime.version,
                  patch: runtime.patch ?? "",
                })
              : intl.formatMessage(m("web.overview.noRuntime"))}
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.release"))}>
            {st?.release ?? intl.formatMessage(m("web.overview.inPlace"))}
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.framework"))}>
            {st?.framework || st?.detected || intl.formatMessage(m("web.overview.noFramework"))}
          </Fact>
          <Fact label={intl.formatMessage(m("web.overview.directory"))}>
            <span className="break-all font-mono text-xs">{st?.dir ?? "—"}</span>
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
