import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { Download, MoreHorizontal, Trash2 } from "lucide-react";
import { type ReactNode, useCallback, useEffect, useRef } from "react";
import { useIntl } from "react-intl";
import { DetailTabContent, useDetailTabs, useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { ScreenSkeleton } from "@/app/screens/catalog";
import { EventTimeline } from "@/app/screens/events/list";
import { useRecordRecent } from "@/app/screens/recent";
import { isMissing } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge } from "@/design/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import { ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import {
  deleteZone,
  runZoneAction,
  useZone,
  type Zone,
  type ZoneAction,
  zoneFilePath,
} from "../api";
import { DnsScreen, m } from "../i18n";
import { isReverseZone } from "../model";
import { SigningBadge, useDnsChange, ZoneState } from "../parts";
import { DnssecTab } from "./dnssec";
import { ZoneHistory } from "./history";
import { NameserversTab } from "./nameservers";
import { PropagationTab } from "./propagation";
import { RecordsTab } from "./records";
import { TransfersTab } from "./transfers";
import { ZoneSettingsTab } from "./zone-settings";

/** The zone's own tabs, in the order they show. */
const tabs = [
  "records",
  "dnssec",
  "nameservers",
  "propagation",
  "transfers",
  "settings",
  "history",
  "events",
] as const;
type Tab = (typeof tabs)[number];

const zoneActions: readonly ZoneAction[] = [
  "sign",
  "roll_zsk",
  "roll_ksk",
  "confirm_ds",
  "notify",
  "sync",
];

/** The actions a zone offers, as it is now. */
function actionsFor(zone: Zone): ZoneAction[] {
  if (zone.spec.mode === "external") {
    return ["sync"];
  }
  const signed = zone.status?.dnssec?.signed === true;
  return zoneActions.filter((a) => {
    switch (a) {
      case "sync":
        return false;
      case "confirm_ds":
        return zone.status?.dnssec?.waiting === true;
      case "sign":
      case "roll_zsk":
      case "roll_ksk":
        return signed;
      default:
        return true;
    }
  });
}

interface ZoneSearch {
  action?: unknown;
  name?: unknown;
  type?: unknown;
}

function ZoneDetail({ initialTab }: { initialTab?: Tab }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const params = useParams({ strict: false }) as { zoneId: string; tab?: string };
  const zoneId = params.zoneId;
  const search = useSearch({ strict: false }) as ZoneSearch;
  const zone = useZone(zoneId);
  const data = zone.data;
  const change = useDnsChange();
  const moduleTabs = useDetailTabs("dns.zone");
  const path = `/dns/zones/${zoneId}`;
  // The tab is part of the path, so links and the command bar can open one;
  // templates opens the records with the templates dialog.
  const asked = params.tab ?? initialTab ?? "records";
  const templates = asked === "templates";
  const tab =
    tabs.includes(asked as Tab) || moduleTabs.some((t) => t.key === asked) ? asked : "records";
  usePageTitle(data?.spec.name);
  useShowOnScreen(data ? { kind: "dns.zone", resource: data } : null);
  useRecordRecent(
    data
      ? {
          path,
          title: data.spec.name,
          what: intl.formatMessage(m("dns.zone.what")),
        }
      : null,
  );

  const show = useCallback(
    (next: string, extra: Record<string, string> = {}) =>
      void navigate({ to: `${path}/${next}`, search: extra, replace: true }),
    [navigate, path],
  );

  const startAction = useCallback(
    (z: Zone, action: ZoneAction) => {
      change.start({
        title: intl.formatMessage(m("dns.action.title"), { action }),
        description: intl.formatMessage(m("dns.action.description"), { action }),
        send: (options) => runZoneAction(api, z.id, action, options),
      });
    },
    [api, change, intl],
  );
  const startDelete = useCallback(
    (z: Zone) => {
      change.start({
        title: intl.formatMessage(m("dns.zone.deleteTitle"), { zone: z.spec.name }),
        description: intl.formatMessage(m("dns.zone.deleteHelp"), {
          mode: z.spec.mode ?? "primary",
        }),
        confirmText: z.spec.name,
        send: (options) => deleteZone(api, z, options),
        onApplied: () => void navigate({ to: "/dns/zones" }),
      });
    },
    [api, change, intl, navigate],
  );

  // The command bar opens the screen with ?action= to run one of the
  // zone's actions, or delete it, through the same preview.
  const action = typeof search.action === "string" ? search.action : "";
  const handled = useRef("");
  useEffect(() => {
    if (!action) {
      handled.current = "";
      return;
    }
    if (!data || handled.current === action) {
      return;
    }
    handled.current = action;
    void navigate({ to: `${path}/${tab}`, replace: true });
    if (data.deletedAt) {
      return;
    }
    if (action === "delete" && allowed("dns.zone.delete")) {
      startDelete(data);
    } else if (zoneActions.includes(action as ZoneAction) && allowed(`dns.zone.${action}`)) {
      startAction(data, action as ZoneAction);
    }
  }, [action, data, allowed, navigate, path, tab, startAction, startDelete]);

  if (zone.isPending) {
    return <ScreenSkeleton />;
  }
  if (zone.isError || !data) {
    return isMissing(zone.error) ? (
      <div className="mx-auto flex max-w-xl flex-col items-start gap-4 py-12">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("dns.zone.goneTitle"))}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m("dns.zone.goneBody"))}</p>
        <Button asChild>
          <Link activeOptions={{ exact: true }} to="/dns/zones">
            {intl.formatMessage(m("dns.zone.goneBack"))}
          </Link>
        </Button>
      </div>
    ) : (
      <ErrorState
        title={intl.formatMessage(m("dns.zone.failed"))}
        error={zone.error}
        onRetry={() => void zone.refetch()}
        headingLevel={1}
      />
    );
  }

  const z = data;
  const primary = z.spec.mode !== "external";
  const deleting = Boolean(z.deletedAt);
  const phase = z.status?.phase;
  const actions = deleting ? [] : actionsFor(z).filter((a) => allowed(`dns.zone.${a}`));
  const shownTabs = tabs.filter((t) => primary || (t !== "dnssec" && t !== "transfers"));
  const panel = (value: Tab, content: ReactNode) =>
    shownTabs.includes(value) ? (
      <TabsContent value={value} className="flex flex-col gap-4">
        {content}
      </TabsContent>
    ) : null;

  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(
              m(isReverseZone(z.spec.name) ? "dns.zone.reverseWhat" : "dns.zone.what"),
            )}
          </p>
          <h1 className="break-words font-semibold text-2xl" translate="no">
            {z.spec.name}
          </h1>
          <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
            <ZoneState zone={z} />
            {primary ? (
              <SigningBadge zone={z} />
            ) : (
              <Badge variant="info">
                {intl.formatMessage(m("dns.zone.servedBy"), {
                  provider: z.status?.provider ?? "",
                })}
              </Badge>
            )}
            {z.status?.serial ? (
              <span className="text-muted-foreground text-sm">
                {intl.formatMessage(m("dns.zone.serial"), { serial: String(z.status.serial) })}
              </span>
            ) : null}
            <span className="text-muted-foreground text-sm">
              {intl.formatMessage(m("dns.zone.recordCount"), { count: z.status?.records ?? 0 })}
            </span>
          </div>
        </div>
        {deleting ? null : (
          <div className="flex flex-wrap gap-2">
            {primary ? (
              <Button variant="outline" asChild>
                <a href={zoneFilePath(z.id)} download={`${z.spec.name}.zone`}>
                  <Download aria-hidden="true" />
                  {intl.formatMessage(m("dns.zone.download"))}
                </a>
              </Button>
            ) : null}
            {actions.length > 0 ? (
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button variant="outline">
                    <MoreHorizontal aria-hidden="true" />
                    {intl.formatMessage(m("dns.zone.actions"))}
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  {actions.map((a) => (
                    <DropdownMenuItem key={a} onSelect={() => startAction(z, a)}>
                      {intl.formatMessage(m("dns.action.title"), { action: a })}
                    </DropdownMenuItem>
                  ))}
                  {allowed("dns.zone.delete") ? (
                    <>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem onSelect={() => startDelete(z)}>
                        <Trash2 aria-hidden="true" />
                        {intl.formatMessage(m("dns.zone.delete"))}
                      </DropdownMenuItem>
                    </>
                  ) : null}
                </DropdownMenuContent>
              </DropdownMenu>
            ) : allowed("dns.zone.delete") ? (
              <Button variant="outline" onClick={() => startDelete(z)}>
                <Trash2 aria-hidden="true" />
                {intl.formatMessage(m("dns.zone.delete"))}
              </Button>
            ) : null}
          </div>
        )}
      </header>

      {deleting ? <Alert tone="warning">{intl.formatMessage(m("dns.zone.deleting"))}</Alert> : null}
      {z.status?.message && (phase === "failed" || phase === "degraded") ? (
        <Alert
          tone={phase === "failed" ? "danger" : "warning"}
          title={intl.formatMessage(m("dns.zone.problem"), { phase })}
        >
          {codedText(intl, z.status)}
        </Alert>
      ) : null}
      {z.status?.dnssec?.waiting && !deleting ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("dns.dnssec.waitingTitle"))}
          actions={
            tab === "dnssec" ? null : (
              <Button size="sm" variant="outline" onClick={() => show("dnssec")}>
                {intl.formatMessage(m("dns.dnssec.showDS"))}
              </Button>
            )
          }
        >
          {intl.formatMessage(m("dns.dnssec.waitingBody"))}
        </Alert>
      ) : null}

      <Tabs value={tab} onValueChange={(v) => show(v)} className="flex flex-col">
        <TabsList aria-label={intl.formatMessage(m("dns.zone.sections"))}>
          {shownTabs.map((t) => (
            <TabsTrigger key={t} value={t}>
              {intl.formatMessage(m("dns.zone.tab"), { tab: t })}
            </TabsTrigger>
          ))}
          {moduleTabs.map((t) => (
            <TabsTrigger key={t.key} value={t.key}>
              {intl.formatMessage(t.title)}
            </TabsTrigger>
          ))}
        </TabsList>
        {panel(
          "records",
          <RecordsTab
            zone={z}
            onCheck={(name, type) => show("propagation", { name, type })}
            openTemplates={templates}
          />,
        )}
        {panel("dnssec", <DnssecTab zone={z} onAction={(a) => startAction(z, a)} />)}
        {panel("nameservers", <NameserversTab zone={z} />)}
        {panel(
          "propagation",
          <PropagationTab
            zone={z}
            {...(typeof search.name === "string" ? { name: search.name } : {})}
            {...(typeof search.type === "string" ? { type: search.type } : {})}
          />,
        )}
        {panel("transfers", <TransfersTab zone={z} onNotify={() => startAction(z, "notify")} />)}
        {panel("settings", <ZoneSettingsTab zone={z} />)}
        {panel("history", <ZoneHistory zone={z} />)}
        {panel(
          "events",
          <EventTimeline
            filters={{ subject: z.id }}
            emptyTitle={intl.formatMessage(m("dns.zone.eventsEmpty"))}
            emptyHelp={intl.formatMessage(m("dns.zone.eventsEmptyHelp"))}
          />,
        )}
        {moduleTabs.map((t) => (
          <TabsContent key={t.key} value={t.key}>
            <DetailTabContent tab={t} context={{ kind: "dns.zone", resource: z }} />
          </TabsContent>
        ))}
      </Tabs>
      {change.dialog}
    </div>
  );
}

/** A zone: its records, signing, name servers, propagation, secondaries, settings and history. */
export default function ZoneScreen() {
  return (
    <DnsScreen>
      <ZoneDetail />
    </DnsScreen>
  );
}

/** A zone, opened at its settings, where the command bar's Edit leads. */
export function ZoneEditScreen() {
  return (
    <DnsScreen>
      <ZoneDetail initialTab="settings" />
    </DnsScreen>
  );
}

// The import screen comes with a zone's, which it is so often opened from,
// so the shell names one chunk less for both.
export { default as ImportScreen } from "./import";
