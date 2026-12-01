import { Link, useNavigate, useParams, useRouterState, useSearch } from "@tanstack/react-router";
import { ArrowLeft, ExternalLink, MoreHorizontal, Rocket } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { DetailTabContent, useDetailTabs, useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { codedText } from "@/lib/coded";
import { asResource, deploys, mainDomain, type Site, useSite } from "../api";
import { m } from "../messages";
import { SiteState, StackBadge, withScreenMessages } from "../parts";
import { Deploys } from "./site-deploys";
import { Domains } from "./site-domains";
import { Logs } from "./site-logs";
import { Overview } from "./site-overview";
import { Settings } from "./site-settings";
import { ToolRunner, toolsOf } from "./tools";

const tabs = ["overview", "deploys", "logs", "domains", "settings"] as const;

/** A site's own screen: how it is doing, its deploys, logs, domains and settings. */
function SiteScreen() {
  const intl = useIntl();
  const navigate = useNavigate();
  const allowed = usePermission();
  const { siteId } = useParams({ strict: false }) as { siteId: string };
  const search = useSearch({ strict: false }) as { tab?: string };
  const last = useRouterState({ select: (s) => s.location.pathname.split("/").pop() ?? "" });
  const { kind, site, isPending, isError, error, refetch } = useSite(siteId);
  const changes = useResourceChanges();
  const [toolsOpen, setToolsOpen] = useState(false);
  const moduleTabs = useDetailTabs(kind?.name);
  useShowOnScreen(kind && site ? { kind: kind.name, resource: asResource(site) } : null);

  if (isPending || !kind) {
    return (
      <div className="mx-auto flex max-w-5xl flex-col gap-4">
        <Skeleton className="h-10 w-64" />
        <Skeleton className="h-48 w-full" />
      </div>
    );
  }
  if (isError || !site) {
    return (
      <ErrorState
        className="mx-auto max-w-5xl"
        title={intl.formatMessage(m("web.site.failed"))}
        error={error}
        headingLevel={1}
        onRetry={() => void refetch()}
      />
    );
  }
  const own = moduleTabs.map((t) => t.key);
  // The site's own tabs have paths of their own; other modules' tabs are
  // named in the query.
  const tab: string = (tabs as readonly string[]).includes(last)
    ? last
    : typeof search.tab === "string" && own.includes(search.tab)
      ? search.tab
      : "overview";
  const open = (t: string) =>
    void navigate(
      (tabs as readonly string[]).includes(t)
        ? {
            to: t === "overview" ? `/web/sites/${siteId}` : `/web/sites/${siteId}/${t}`,
            replace: true,
          }
        : { to: `/web/sites/${siteId}`, search: { tab: t }, replace: true },
    );
  const action = (name: string) => kind.actions?.find((a) => a.name === name);
  const launch = (name: string) => {
    const a = action(name);
    if (a) {
      changes.launch({ kind, resources: [asResource(site)], action: a });
    }
  };
  const may = (name: string) => allowed(`${kind.name}.${name}`);
  const domain = mainDomain(site.spec);
  const address =
    domain && site.status?.domains?.some((d) => d.name === domain && d.verified)
      ? `https://${domain}`
      : site.status?.url;
  const deleting = Boolean(site.deletedAt);

  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <header className="flex flex-col gap-3">
        <Link
          activeOptions={{ exact: true }}
          to="/web"
          className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
        >
          <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
          {intl.formatMessage(m("web.site.back"))}
        </Link>
        <div className="flex flex-wrap items-start justify-between gap-4">
          <div className="flex min-w-0 flex-col gap-1">
            <div className="flex flex-wrap items-center gap-3">
              <h1 className="truncate font-semibold text-2xl">{site.spec.name}</h1>
              <SiteState site={site} />
            </div>
            <div className="flex flex-wrap items-center gap-2 text-muted-foreground text-sm">
              {address ? (
                <a
                  href={address}
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex items-center gap-1 hover:text-foreground"
                >
                  {address.replace(/^https:\/\//, "")}
                  <ExternalLink className="size-3" aria-hidden="true" />
                  <span className="sr-only">{intl.formatMessage(m("web.site.opensNewTab"))}</span>
                </a>
              ) : null}
              <StackBadge
                stack={site.spec.stack ?? "static"}
                {...(site.spec.framework ? { framework: site.spec.framework } : {})}
              />
            </div>
          </div>
          {deleting ? null : (
            <div className="flex items-center gap-2">
              {deploys(site.spec) && may("deploy") ? (
                <Button aria-haspopup="dialog" onClick={() => launch("deploy")}>
                  <Rocket aria-hidden="true" />
                  {intl.formatMessage(m("web.site.deploy"))}
                </Button>
              ) : address ? (
                <Button asChild>
                  <a href={address} target="_blank" rel="noreferrer">
                    <ExternalLink aria-hidden="true" />
                    {intl.formatMessage(m("web.site.open"))}
                  </a>
                </Button>
              ) : null}
              <SiteMenu
                site={site}
                may={may}
                launch={launch}
                onTools={() => setToolsOpen(true)}
                onSettings={() => void navigate({ to: `/web/sites/${site.id}/edit` })}
                onDelete={() =>
                  changes.launch({
                    kind,
                    resources: [asResource(site)],
                    onApplied: () => void navigate({ to: "/web" }),
                  })
                }
              />
            </div>
          )}
        </div>
        {site.status?.phase === "degraded" || site.status?.phase === "failed" ? (
          site.status.message ? (
            <Alert
              tone={site.status.phase === "failed" ? "danger" : "warning"}
              title={intl.formatMessage(m("web.site.trouble"))}
            >
              {codedText(intl, site.status)}
            </Alert>
          ) : null
        ) : null}
      </header>

      <Tabs value={tab} onValueChange={open}>
        <TabsList className="flex-wrap">
          {tabs.map((t) => (
            <TabsTrigger key={t} value={t}>
              {intl.formatMessage(m("web.site.tab"), { tab: t })}
            </TabsTrigger>
          ))}
          {moduleTabs.map((t) => (
            <TabsTrigger key={t.key} value={t.key}>
              {intl.formatMessage(t.title)}
            </TabsTrigger>
          ))}
        </TabsList>
        <TabsContent value="overview" className="pt-4">
          <Overview site={site} kind={kind} />
        </TabsContent>
        <TabsContent value="deploys" className="pt-4">
          <Deploys site={site} kind={kind} />
        </TabsContent>
        <TabsContent value="logs" className="pt-4">
          <Logs site={site} />
        </TabsContent>
        <TabsContent value="domains" className="pt-4">
          <Domains site={site} kind={kind} />
        </TabsContent>
        <TabsContent value="settings" className="pt-4">
          <Settings site={site} kind={kind} />
        </TabsContent>
        {moduleTabs.map((t) => (
          <TabsContent key={t.key} value={t.key} className="pt-4">
            <DetailTabContent tab={t} context={{ kind: kind.name, resource: asResource(site) }} />
          </TabsContent>
        ))}
      </Tabs>
      {changes.dialog}
      {toolsOpen ? (
        <ToolRunner site={site} kind={kind} open={toolsOpen} onOpenChange={setToolsOpen} />
      ) : null}
    </div>
  );
}

/** What else can be done with a site, out of the way of its one main action. */
function SiteMenu({
  site,
  may,
  launch,
  onTools,
  onSettings,
  onDelete,
}: {
  site: Site;
  may: (action: string) => boolean;
  launch: (action: string) => void;
  onTools: () => void;
  onSettings: () => void;
  onDelete: () => void;
}) {
  const intl = useIntl();
  const staging = Boolean(site.spec.staging?.of);
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="outline" size="icon" aria-label={intl.formatMessage(m("web.site.more"))}>
          <MoreHorizontal aria-hidden="true" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {may("restart") ? (
          <DropdownMenuItem onSelect={() => launch("restart")}>
            {intl.formatMessage(m("web.site.restart"))}
          </DropdownMenuItem>
        ) : null}
        {may("purge_cache") ? (
          <DropdownMenuItem onSelect={() => launch("purge_cache")}>
            {intl.formatMessage(m("web.site.purge"))}
          </DropdownMenuItem>
        ) : null}
        {may("run") && toolsOf(site).length > 0 && !site.spec.suspended ? (
          <DropdownMenuItem onSelect={onTools}>
            {intl.formatMessage(m("web.site.tools"))}
          </DropdownMenuItem>
        ) : null}
        {staging && may("push") ? (
          <DropdownMenuItem onSelect={() => launch("push")}>
            {intl.formatMessage(m("web.site.push"))}
          </DropdownMenuItem>
        ) : null}
        {staging && may("refresh") ? (
          <DropdownMenuItem onSelect={() => launch("refresh")}>
            {intl.formatMessage(m("web.site.refresh"))}
          </DropdownMenuItem>
        ) : null}
        {site.spec.suspended
          ? may("unsuspend") && (
              <DropdownMenuItem onSelect={() => launch("unsuspend")}>
                {intl.formatMessage(m("web.site.unsuspend"))}
              </DropdownMenuItem>
            )
          : may("suspend") && (
              <DropdownMenuItem onSelect={() => launch("suspend")}>
                {intl.formatMessage(m("web.site.suspend"))}
              </DropdownMenuItem>
            )}
        {may("update") ? (
          <DropdownMenuItem onSelect={onSettings}>
            {intl.formatMessage(m("web.site.allSettings"))}
          </DropdownMenuItem>
        ) : null}
        {may("delete") ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem className="text-danger" onSelect={onDelete}>
              {intl.formatMessage(m("web.site.delete"))}
            </DropdownMenuItem>
          </>
        ) : null}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

export default withScreenMessages(SiteScreen);
