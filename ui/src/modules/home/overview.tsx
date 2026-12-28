import { Link } from "@tanstack/react-router";
import {
  AppWindow,
  BatteryCharging,
  Gauge,
  Globe,
  Network,
  Plus,
  Power,
  ShieldCheck,
} from "lucide-react";
import { type ReactNode, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction } from "@/app/screens/resources/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { servedAt } from "@/lib/served";
import {
  type AppSpec,
  type AppStatus,
  type ClientSpec,
  kindNames,
  type MeshSpec,
  type MeshStatus,
  type NameSpec,
  type NameStatus,
  type PeerStatus,
  partsOf,
  paths,
  type UPSSpec,
  type UPSStatus,
  usePublicAddress,
  useSensors,
  type VPNSpec,
  type VPNStatus,
  type WakeSpec,
} from "./api";
import { HomeMessages } from "./catalog";
import { m, percent, sensorValue, useChange } from "./parts";

/** Why a section's list didn't load, and how to load it again. */
interface Failed {
  error: unknown;
  retry: () => void;
}

/** The live resources of a kind, once the kinds have loaded. */
function useLive(kinds: readonly Kind[] | undefined, name: string) {
  const kind = kinds?.find((k) => k.name === name);
  const list = useResourceList(kind);
  return {
    kind,
    items: (list.data?.items ?? []).filter((r) => !r.deletedAt),
    pending: kind !== undefined && list.isPending,
    failed: list.isError ? { error: list.error, retry: () => void list.refetch() } : null,
  };
}

/** The first of a section's lists that failed, which trying again loads with the others. */
function failedOf(...lists: readonly (Failed | null)[]): Failed | null {
  const failed = lists.filter((f): f is Failed => f !== null);
  const first = failed[0];
  return first
    ? {
        error: first.error,
        retry: () => {
          for (const f of failed) {
            f.retry();
          }
        },
      }
    : null;
}

/** What a section shows when its list didn't load. */
function SectionFailed({ title, failed }: { title: string; failed: Failed | null }) {
  return failed ? <ErrorState title={title} error={failed.error} onRetry={failed.retry} /> : null;
}

/** A section of the overview: what it's about, a link to all of it, and what to set up. */
function Section({
  id,
  title,
  icon: Icon,
  to,
  add,
  children,
}: {
  id: string;
  title: string;
  icon: typeof Power;
  to: string;
  add?: { label: string; to: string } | undefined;
  children: ReactNode;
}) {
  return (
    <Card aria-labelledby={id}>
      <CardHeader className="flex flex-row items-center justify-between gap-2">
        <CardTitle id={id} className="flex items-center gap-2">
          <Icon className="size-4" aria-hidden="true" />
          <Link to={to} className="hover:underline">
            {title}
          </Link>
        </CardTitle>
        {add ? (
          <Button asChild variant="outline" size="sm">
            <Link to={add.to}>
              <Plus aria-hidden="true" />
              {add.label}
            </Link>
          </Button>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">{children}</CardContent>
    </Card>
  );
}

/** The UPSes, whether the power is on and how long the battery lasts. */
function PowerSection({
  items,
  pending,
  failed,
}: {
  items: Resource[];
  pending: boolean;
  failed: Failed | null;
}) {
  const intl = useIntl();
  const format = useFormat();
  const allowed = usePermission();
  return (
    <Section
      id="home-power"
      title={intl.formatMessage(m("home.overview.power"))}
      icon={BatteryCharging}
      to={paths.ups}
      add={
        allowed("home.ups.create")
          ? { label: intl.formatMessage(m("home.overview.addUps")), to: `${paths.ups}/new` }
          : undefined
      }
    >
      <SectionFailed title={intl.formatMessage(m("home.overview.powerFailed"))} failed={failed} />
      {pending ? <Skeleton className="h-10 w-full" /> : null}
      {!pending && !failed && items.length === 0 ? (
        <p className="text-muted-foreground">{intl.formatMessage(m("home.overview.noUps"))}</p>
      ) : null}
      {items.map((r) => {
        const { spec, status } = partsOf<UPSSpec, UPSStatus>(r);
        const charge = status.charge === undefined ? "" : percent(intl, status.charge);
        const runtime = status.runtime === undefined ? "" : format.duration(status.runtime);
        return (
          <div key={r.id} className="flex flex-wrap items-center justify-between gap-2">
            <Link to={paths.upsOne(r.id)} className="font-medium hover:underline">
              {spec.name}
            </Link>
            <StatusDot
              status={
                !status.reachable && status.checkedAt
                  ? "error"
                  : status.onBattery
                    ? "warning"
                    : status.checkedAt
                      ? "ok"
                      : "pending"
              }
              label={
                !status.reachable && status.checkedAt
                  ? intl.formatMessage(m("home.ups.unreachable"))
                  : status.onBattery
                    ? intl.formatMessage(m("home.ups.onBattery"), { charge, runtime })
                    : status.checkedAt
                      ? intl.formatMessage(m("home.ups.online"), { charge })
                      : intl.formatMessage(m("home.ups.waiting"))
              }
            />
          </div>
        );
      })}
    </Section>
  );
}

/** The VPNs and the mesh network: how many peers and devices are connected. */
function NetworkSection({
  vpns,
  peers,
  meshes,
  pending,
  failed,
}: {
  vpns: Resource[];
  peers: Resource[];
  meshes: Resource[];
  pending: boolean;
  failed: Failed | null;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <Section
      id="home-remote"
      title={intl.formatMessage(m("home.overview.remote"))}
      icon={ShieldCheck}
      to={paths.vpns}
      add={
        allowed("home.vpn.create") && vpns.length === 0
          ? { label: intl.formatMessage(m("home.overview.addVpn")), to: `${paths.vpns}/new` }
          : undefined
      }
    >
      <SectionFailed title={intl.formatMessage(m("home.overview.remoteFailed"))} failed={failed} />
      {pending ? <Skeleton className="h-10 w-full" /> : null}
      {!pending && !failed && vpns.length === 0 && meshes.length === 0 ? (
        <p className="text-muted-foreground">{intl.formatMessage(m("home.overview.noRemote"))}</p>
      ) : null}
      {vpns.map((r) => {
        const { spec, status } = partsOf<VPNSpec, VPNStatus>(r);
        const mine = peers.filter((p) => (p.spec as { vpn?: string }).vpn === r.id);
        const connected = mine.filter((p) => partsOf<unknown, PeerStatus>(p).status.connected);
        return (
          <div key={r.id} className="flex flex-wrap items-center justify-between gap-2">
            <Link to={paths.vpn(r.id)} className="font-medium hover:underline">
              {intl.formatMessage(m("home.overview.vpn"), { name: spec.interface })}
            </Link>
            <StatusDot
              status={status.up ? "ok" : status.phase === "pending" ? "pending" : "error"}
              label={intl.formatMessage(m("home.overview.peers"), {
                peers: mine.length,
                connected: connected.length,
              })}
            />
          </div>
        );
      })}
      {meshes.map((r) => {
        const { spec, status } = partsOf<MeshSpec, MeshStatus>(r);
        return (
          <div key={r.id} className="flex flex-wrap items-center justify-between gap-2">
            <Link to={paths.mesh(r.id)} className="font-medium hover:underline">
              {intl.formatMessage(m("home.overview.mesh"), { host: spec.host })}
            </Link>
            <StatusDot
              status={
                status.phase === "ready" ? "ok" : status.phase === "pending" ? "pending" : "warning"
              }
              label={intl.formatMessage(m("home.overview.devices"), {
                devices: status.nodes ?? 0,
                online: status.online ?? 0,
              })}
            />
          </div>
        );
      })}
    </Section>
  );
}

/**
 * The dynamic DNS names and the address the internet sees, which the panel
 * finds by asking an outside echo service: it does once a name is kept
 * current, or when the person asks, never just because the page opened.
 */
function NamesSection({
  items,
  pending,
  failed,
}: {
  items: Resource[];
  pending: boolean;
  failed: Failed | null;
}) {
  const intl = useIntl();
  const format = useFormat();
  const allowed = usePermission();
  const [asked, setAsked] = useState(false);
  const mayRead = allowed("home.dynamic_dns.read");
  const address = usePublicAddress(mayRead && (asked || items.length > 0));
  const v4 = address.data?.ipv4;
  return (
    <Section
      id="home-names"
      title={intl.formatMessage(m("home.overview.names"))}
      icon={Globe}
      to={paths.dns}
      add={
        allowed("home.dynamic_dns.create")
          ? { label: intl.formatMessage(m("home.overview.addName")), to: `${paths.dns}/new` }
          : undefined
      }
    >
      {v4?.address ? (
        <p>
          {intl.formatMessage(
            v4.carrierNat ? m("home.overview.addressCgnat") : m("home.overview.address"),
            { address: v4.address },
          )}
        </p>
      ) : null}
      {asked && (address.isError || (v4 && !v4.address)) ? (
        <p className="text-muted-foreground">
          {intl.formatMessage(m("home.overview.noAddress"), {
            reason: address.isError
              ? errorMessage(intl, address.error)
              : (v4?.error ?? intl.formatMessage(m("home.address.none"))),
          })}
        </p>
      ) : null}
      <SectionFailed title={intl.formatMessage(m("home.overview.namesFailed"))} failed={failed} />
      {pending ? <Skeleton className="h-10 w-full" /> : null}
      {!pending && !failed && items.length === 0 ? (
        <p className="text-muted-foreground">{intl.formatMessage(m("home.overview.noNames"))}</p>
      ) : null}
      {mayRead && !pending && !failed && items.length === 0 && !v4?.address ? (
        <Button
          variant="link"
          size="sm"
          className="self-start"
          busy={address.isFetching}
          onClick={() => (asked ? void address.refetch() : setAsked(true))}
        >
          {intl.formatMessage(m("home.overview.findAddress"))}
        </Button>
      ) : null}
      {items.map((r) => {
        const { spec, status } = partsOf<NameSpec, NameStatus>(r);
        const at = intl.formatList(
          [status.ipv4, status.ipv6].filter((a): a is string => Boolean(a)),
          { type: "unit" },
        );
        return (
          <div key={r.id} className="flex flex-wrap items-center justify-between gap-2">
            <Link to={paths.name(r.id)} className="font-medium hover:underline">
              {spec.name}
            </Link>
            <StatusDot
              status={
                status.phase === "ready" ? "ok" : status.phase === "pending" ? "pending" : "warning"
              }
              label={
                status.phase === "ready" && at
                  ? intl.formatMessage(m("home.overview.pointsAt"), {
                      address: at,
                      when: status.changedAt ? format.relative(new Date(status.changedAt)) : "",
                    })
                  : status.message
                    ? codedText(intl, status)
                    : intl.formatMessage(m("home.overview.checking"))
              }
            />
          </div>
        );
      })}
    </Section>
  );
}

/** The hottest temperature and the sensors past their limits. */
function SensorsSection() {
  const intl = useIntl();
  const allowed = usePermission();
  const sensors = useSensors(allowed("home.sensors.read"));
  const view = sensors.data;
  const hottest = (view?.readings ?? [])
    .filter((r) => r.type === "temperature")
    .sort((a, b) => b.value - a.value)[0];
  return (
    <Section
      id="home-sensors"
      title={intl.formatMessage(m("home.overview.sensors"))}
      icon={Gauge}
      to={paths.sensorReadings}
    >
      <SectionFailed
        title={intl.formatMessage(m("home.overview.sensorsFailed"))}
        failed={
          sensors.isError ? { error: sensors.error, retry: () => void sensors.refetch() } : null
        }
      />
      {sensors.isPending && sensors.fetchStatus !== "idle" ? (
        <Skeleton className="h-10 w-full" />
      ) : null}
      {view && !view.setUp ? (
        <p className="text-muted-foreground">{intl.formatMessage(m("home.overview.noSensors"))}</p>
      ) : null}
      {view?.setUp && hottest ? (
        <p>
          {intl.formatMessage(m("home.overview.hottest"), {
            sensor: hottest.label,
            value: sensorValue(intl, hottest.type, hottest.value),
          })}
        </p>
      ) : null}
      {(view?.alerting ?? []).map((a) => (
        <StatusDot
          key={`${a.chip}/${a.label}`}
          status="warning"
          label={intl.formatMessage(m("home.sensors.past"), {
            sensor: a.label,
            value: sensorValue(intl, a.type, a.value),
            limit: sensorValue(intl, a.type, a.limit),
          })}
        />
      ))}
      {view?.setUp && (view.alerting ?? []).length === 0 && hottest ? (
        <StatusDot status="ok" label={intl.formatMessage(m("home.overview.sensorsFine"))} />
      ) : null}
    </Section>
  );
}

/** The machines to wake, each with its button. */
function WakeSection({
  kind,
  items,
  pending,
  failed,
}: {
  kind: Kind | undefined;
  items: Resource[];
  pending: boolean;
  failed: Failed | null;
}) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useChange();
  return (
    <Section
      id="home-wake"
      title={intl.formatMessage(m("home.overview.wake"))}
      icon={Power}
      to={paths.wake}
      add={
        allowed("home.wake_device.create")
          ? { label: intl.formatMessage(m("home.overview.addWake")), to: `${paths.wake}/new` }
          : undefined
      }
    >
      <SectionFailed title={intl.formatMessage(m("home.overview.wakeFailed"))} failed={failed} />
      {pending ? <Skeleton className="h-10 w-full" /> : null}
      {!pending && !failed && items.length === 0 ? (
        <p className="text-muted-foreground">{intl.formatMessage(m("home.overview.noWake"))}</p>
      ) : null}
      {items.map((r) => {
        const { spec } = partsOf<WakeSpec, unknown>(r);
        return (
          <div key={r.id} className="flex flex-wrap items-center justify-between gap-2">
            <Link to={paths.wakeOne(r.id)} className="font-medium hover:underline">
              {spec.name}
            </Link>
            {kind && allowed("home.wake_device.wake") ? (
              <Button
                aria-haspopup="dialog"
                variant="outline"
                size="sm"
                onClick={() =>
                  change.start(
                    intl.formatMessage(m("home.wake.title"), { name: spec.name }),
                    undefined,
                    { send: (options) => runAction(api, kind, r.id, "wake", undefined, options) },
                  )
                }
              >
                <Power aria-hidden="true" />
                {intl.formatMessage(m("home.wake.button"))}
              </Button>
            ) : null}
          </div>
        );
      })}
      {change.dialog}
    </Section>
  );
}

/** The apps behind sign-in and those that sign in with Racksail. */
function AppsSection({
  apps,
  clients,
  pending,
  failed,
}: {
  apps: Resource[];
  clients: Resource[];
  pending: boolean;
  failed: Failed | null;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <Section
      id="home-apps"
      title={intl.formatMessage(m("home.overview.apps"))}
      icon={AppWindow}
      to={paths.signIn}
      add={
        allowed("home.sso_app.create")
          ? { label: intl.formatMessage(m("home.overview.addApp")), to: `${paths.apps}/new` }
          : undefined
      }
    >
      <SectionFailed title={intl.formatMessage(m("home.overview.appsFailed"))} failed={failed} />
      {pending ? <Skeleton className="h-10 w-full" /> : null}
      {!pending && !failed && apps.length === 0 && clients.length === 0 ? (
        <p className="text-muted-foreground">{intl.formatMessage(m("home.overview.noApps"))}</p>
      ) : null}
      {apps.map((r) => {
        const { spec, status } = partsOf<AppSpec, AppStatus>(r);
        return (
          <div key={r.id} className="flex flex-wrap items-center justify-between gap-2">
            <Link to={paths.app(r.id)} className="font-medium hover:underline">
              {spec.name}
            </Link>
            <span className="text-muted-foreground">{servedAt(status) ?? ""}</span>
          </div>
        );
      })}
      {clients.map((r) => {
        const { spec } = partsOf<ClientSpec, unknown>(r);
        return (
          <div key={r.id} className="flex flex-wrap items-center justify-between gap-2">
            <Link to={paths.client(r.id)} className="font-medium hover:underline">
              {spec.name}
            </Link>
            <span className="text-muted-foreground">
              {intl.formatMessage(m("home.overview.signsIn"))}
            </span>
          </div>
        );
      })}
    </Section>
  );
}

/** The module's first screen: each feature at a glance, with what to set up next. */
function Overview() {
  const intl = useIntl();
  const kinds = useKinds();
  const ups = useLive(kinds.data, kindNames.ups);
  const vpns = useLive(kinds.data, kindNames.vpn);
  const peers = useLive(kinds.data, kindNames.peer);
  const meshes = useLive(kinds.data, kindNames.mesh);
  const names = useLive(kinds.data, kindNames.dns);
  const wake = useLive(kinds.data, kindNames.wake);
  const apps = useLive(kinds.data, kindNames.app);
  const clients = useLive(kinds.data, kindNames.client);
  if (kinds.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.overview.failed"))}
        error={kinds.error}
        headingLevel={1}
        onRetry={() => void kinds.refetch()}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("home.name"))}</h1>
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("home.overview.lead"))}
        </p>
      </header>
      <div className="grid gap-4 lg:grid-cols-2">
        <PowerSection
          items={ups.items}
          pending={kinds.isPending || ups.pending}
          failed={ups.failed}
        />
        <NetworkSection
          vpns={vpns.items}
          peers={peers.items}
          meshes={meshes.items}
          pending={kinds.isPending || vpns.pending || meshes.pending}
          failed={failedOf(vpns.failed, peers.failed, meshes.failed)}
        />
        <NamesSection
          items={names.items}
          pending={kinds.isPending || names.pending}
          failed={names.failed}
        />
        <SensorsSection />
        <WakeSection
          kind={wake.kind}
          items={wake.items}
          pending={kinds.isPending || wake.pending}
          failed={wake.failed}
        />
        <AppsSection
          apps={apps.items}
          clients={clients.items}
          pending={kinds.isPending || apps.pending || clients.pending}
          failed={failedOf(apps.failed, clients.failed)}
        />
      </div>
      <p className="text-muted-foreground text-sm">
        <Network className="me-1 inline size-4" aria-hidden="true" />
        {intl.formatMessage(m("home.overview.meshHint"))}{" "}
        <Link to={paths.meshes} className="underline">
          {intl.formatMessage(m("home.overview.meshLink"))}
        </Link>
      </p>
    </div>
  );
}

export default function HomeOverview() {
  return (
    <HomeMessages>
      <Overview />
    </HomeMessages>
  );
}
