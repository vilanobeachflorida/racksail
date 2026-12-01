import { Link, useParams } from "@tanstack/react-router";
import { ExternalLink, Play, Upload } from "lucide-react";
import { useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { resourceMessages as rm } from "@/app/screens/messages";
import {
  type Kind,
  kindOfId,
  phaseOf,
  type Resource,
  resourcePath,
  resourceTitle,
  useKinds,
} from "@/app/screens/resources/kinds";
import { useResource } from "@/app/screens/resources/queries";
import { PhaseBadge, When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { AppForm } from "./app-form";
import { StateBadge, webNote } from "./components";
import ConsoleTab, { execPermission } from "./console-tab";
import {
  ActionButton,
  Fact,
  Facts,
  type WorkloadControls,
  WorkloadScreen,
  type WorkloadView,
} from "./detail";
import { ContainersScreen } from "./i18n";
import LogsTab from "./logs-tab";
import { messages as m, selectKey } from "./messages";
import {
  type AppSpec,
  type AppStatus,
  appKind,
  appRisks,
  draftFromSpec,
  networkKind,
  type Owner,
  shortDigest,
} from "./model";
import UpdatesTab from "./updates-tab";
import UsageTab from "./usage-tab";

/** An engine as statuses name it, in words: docker, podman, or podman:<user> for an account's own. */
export function engineLabel(intl: IntlShape, engine: string | undefined): string {
  if (!engine) {
    return "";
  }
  const [runtime, user] = engine.split(":");
  return user
    ? intl.formatMessage(m.engineAccount, { account: user })
    : intl.formatMessage(m.engineRuntimeName, { runtime: runtime ?? "" });
}

/** What the firewall lets through to a published port. */
export function firewall(
  intl: IntlShape,
  open: boolean | undefined,
  from: readonly string[] | null | undefined,
) {
  if (!open) {
    return intl.formatMessage(m.firewallValue, { state: "closed", from: "" });
  }
  return from?.length
    ? intl.formatMessage(m.firewallValue, {
        state: "some",
        from: intl.formatList(from, { type: "conjunction" }),
      })
    : intl.formatMessage(m.firewallValue, { state: "everyone", from: "" });
}

/** A link to a web interface, which opens apart from the panel. */
export function WebLink({ url }: { url: string }) {
  return (
    <a
      href={url}
      target="_blank"
      rel="noreferrer"
      className="inline-flex items-center gap-1 text-primary underline-offset-4 hover:underline"
    >
      <span className="truncate" translate="no">
        {url.replace(/^https?:\/\//, "")}
      </span>
      <ExternalLink className="size-3.5 shrink-0" aria-hidden="true" />
    </a>
  );
}

/** A file share's name as its own screens show it, or its ID while its kind isn't known. */
function ShareTitle({ id }: { id: string }) {
  const kinds = useKinds();
  const kind = kindOfId(kinds.data ?? [], id);
  const share = useResource(kind, id);
  return <>{kind && share.data ? resourceTitle(kind, share.data) : id}</>;
}

/** What an app is doing, what it runs and where its interface, ports, data and network are. */
function AppOverview({ resource }: { resource: Resource }) {
  const intl = useIntl();
  const format = useFormat();
  const kinds = useKinds();
  const spec = resource.spec as AppSpec;
  const status = (resource.status ?? {}) as AppStatus;
  const c = status.container;
  const risks = appRisks(spec);
  const limits = [
    ...(spec.resources?.cpus
      ? [intl.formatMessage(m.limitCPUs, { cpus: spec.resources.cpus })]
      : []),
    ...(spec.resources?.memoryMB
      ? [format.bytes(spec.resources.memoryMB * 1024 * 1024, { binary: true })]
      : []),
  ];
  const networkID = spec.network?.mode === "network" ? spec.network.network : undefined;
  const netKind = networkID ? kindOfId(kinds.data ?? [], networkID) : undefined;
  const network = useResource(netKind, networkID);
  const addresses = Object.entries(c?.addresses ?? {});
  const volumes = (spec.volumes ?? []).filter((v) => v.type !== "tmpfs");
  return (
    <>
      <Card aria-labelledby="container-title">
        <CardHeader>
          <CardTitle id="container-title">{intl.formatMessage(m.detailContainer)}</CardTitle>
        </CardHeader>
        <CardContent>
          <Facts>
            <Fact term={intl.formatMessage(m.detailState)}>
              {c ? <StateBadge container={c} /> : <PhaseBadge phase={phaseOf(resource)} />}
            </Fact>
            {c?.state === "running" && c.startedAt ? (
              <Fact term={intl.formatMessage(m.detailStarted)}>
                <When time={c.startedAt} />
              </Fact>
            ) : null}
            {c?.state === "exited" || c?.state === "dead" ? (
              <Fact term={intl.formatMessage(m.detailExitCode)}>
                {format.number(c.exitCode ?? 0)}
              </Fact>
            ) : null}
            {c?.restartCount ? (
              <Fact term={intl.formatMessage(m.detailRestarts)}>
                {format.number(c.restartCount)}
              </Fact>
            ) : null}
            {status.engine ? (
              <Fact term={intl.formatMessage(m.colEngine)}>{engineLabel(intl, status.engine)}</Fact>
            ) : null}
            <Fact term={intl.formatMessage(m.image)}>
              <span className="flex flex-col">
                <code className="break-all font-mono text-xs" translate="no">
                  {status.image?.reference || spec.image}
                </code>
                {status.image?.digest ? (
                  <code
                    className="font-mono text-muted-foreground text-xs"
                    title={status.image.digest}
                    translate="no"
                  >
                    {shortDigest(status.image.digest)}
                  </code>
                ) : null}
              </span>
            </Fact>
            <Fact term={intl.formatMessage(m.detailUpdate)}>
              {status.update?.available ? (
                <Badge variant="info">{intl.formatMessage(m.updatesAvailable)}</Badge>
              ) : status.update?.checkedAt ? (
                intl.formatMessage(m.updatesCurrent)
              ) : (
                <span className="text-muted-foreground">{intl.formatMessage(m.updatesNever)}</span>
              )}
            </Fact>
            <Fact term={intl.formatMessage(m.restart)}>
              {intl.formatMessage(m.restartName, { policy: selectKey(spec.restart ?? "") })}
            </Fact>
            <Fact term={intl.formatMessage(m.detailLimits)}>
              {limits.length > 0 ? (
                intl.formatList(limits, { type: "unit" })
              ) : (
                <span className="text-muted-foreground">
                  {intl.formatMessage(m.detailNoLimits)}
                </span>
              )}
            </Fact>
            {spec.gpu ? (
              <Fact term={intl.formatMessage(m.detailGPU)}>
                {intl.formatMessage(m.detailGPUValue)}
              </Fact>
            ) : null}
            {spec.devices?.length ? (
              <Fact term={intl.formatMessage(m.devices)}>
                <span className="font-mono text-xs" translate="no">
                  {spec.devices.join(", ")}
                </span>
              </Fact>
            ) : null}
            {risks.length > 0 ? (
              <Fact term={intl.formatMessage(m.detailCare)}>
                <ul className="flex flex-wrap gap-1">
                  {risks.map((r) => (
                    <li key={r}>
                      <Badge variant="outline">
                        {intl.formatMessage(m.detailCareName, { risk: selectKey(r) })}
                      </Badge>
                    </li>
                  ))}
                </ul>
              </Fact>
            ) : null}
          </Facts>
        </CardContent>
      </Card>

      {spec.web ? (
        <Card aria-labelledby="web-title">
          <CardHeader>
            <CardTitle id="web-title">{intl.formatMessage(m.web)}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {spec.web.publish && status.web?.note ? (
              <Alert tone="info">{webNote(intl, status.web)}</Alert>
            ) : null}
            <Facts>
              <Fact term={intl.formatMessage(m.detailWebAt)}>
                {status.web?.url ? (
                  <WebLink url={status.web.url} />
                ) : (
                  <span className="text-muted-foreground">
                    {intl.formatMessage(m.appsNotPublished)}
                  </span>
                )}
              </Fact>
              {status.web?.local ? (
                <Fact term={intl.formatMessage(m.detailOnServer)}>
                  <code className="font-mono text-xs" translate="no">
                    {status.web.local}
                  </code>
                </Fact>
              ) : null}
              {spec.web.publish ? (
                <Fact term={intl.formatMessage(m.access)}>
                  {intl.formatMessage(
                    spec.web.access === "public" ? m.accessPublic : m.accessPanel,
                  )}
                </Fact>
              ) : null}
            </Facts>
          </CardContent>
        </Card>
      ) : null}

      {spec.ports?.length ? (
        <Card aria-labelledby="ports-title">
          <CardHeader>
            <CardTitle id="ports-title">{intl.formatMessage(m.ports)}</CardTitle>
          </CardHeader>
          <CardContent>
            <Table aria-labelledby="ports-title">
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m.portHost)}</TableHead>
                  <TableHead>{intl.formatMessage(m.portContainer)}</TableHead>
                  <TableHead>{intl.formatMessage(m.protocol)}</TableHead>
                  <TableHead>{intl.formatMessage(m.detailFirewall)}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {spec.ports.map((p) => (
                  <TableRow key={`${p.host}/${p.protocol ?? "tcp"}`}>
                    <TableCell className="font-mono text-xs" translate="no">
                      {p.address ? `${p.address}:${p.host}` : p.host}
                    </TableCell>
                    <TableCell className="font-mono text-xs" translate="no">
                      {p.container}
                    </TableCell>
                    <TableCell className="uppercase" translate="no">
                      {p.protocol ?? "tcp"}
                    </TableCell>
                    <TableCell>{firewall(intl, p.open, p.from)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}

      {volumes.length > 0 ? (
        <Card aria-labelledby="volumes-title">
          <CardHeader>
            <CardTitle id="volumes-title">{intl.formatMessage(m.volumes)}</CardTitle>
          </CardHeader>
          <CardContent>
            <Table aria-labelledby="volumes-title">
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m.portContainer)}</TableHead>
                  <TableHead>{intl.formatMessage(m.detailOnServer)}</TableHead>
                  <TableHead>{intl.formatMessage(m.volumeType)}</TableHead>
                  <TableHead>{intl.formatMessage(m.detailBackups)}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {volumes.map((v) => {
                  const type = v.type ?? "data";
                  const where =
                    status.volumes?.find((s) => s.name === (type === "data" ? v.name : v.path))
                      ?.path ?? (type === "data" ? "" : (v.source ?? ""));
                  return (
                    <TableRow key={v.path}>
                      <TableCell className="font-mono text-xs" translate="no">
                        {v.path}
                        {v.readOnly ? (
                          <span className="ms-2 text-muted-foreground">
                            {intl.formatMessage(m.volumeReadOnly)}
                          </span>
                        ) : null}
                      </TableCell>
                      <TableCell className="break-all font-mono text-xs" translate="no">
                        {where || (type === "share" && v.share ? <ShareTitle id={v.share} /> : "")}
                      </TableCell>
                      <TableCell>{intl.formatMessage(m.volumeTypeName, { type })}</TableCell>
                      <TableCell>
                        {intl.formatMessage(m.detailBackupsValue, {
                          state:
                            type !== "data" ? "elsewhere" : v.excludeFromBackups ? "out" : "in",
                        })}
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}

      <Card aria-labelledby="network-title">
        <CardHeader>
          <CardTitle id="network-title">{intl.formatMessage(m.networkMode)}</CardTitle>
        </CardHeader>
        <CardContent>
          <Facts>
            <Fact term={intl.formatMessage(m.detailNetworkMode)}>
              {intl.formatMessage(m.networkModeName, { mode: spec.network?.mode ?? "bridge" })}
            </Fact>
            {networkID ? (
              <Fact term={intl.formatMessage(m.network)}>
                {netKind ? (
                  <Link
                    to={resourcePath(netKind, networkID)}
                    className="text-primary underline-offset-4 hover:underline"
                  >
                    {network.data ? resourceTitle(netKind, network.data) : networkID}
                  </Link>
                ) : (
                  <code className="font-mono text-xs">{networkID}</code>
                )}
              </Fact>
            ) : null}
            <Fact term={intl.formatMessage(m.detailAddresses)}>
              {addresses.length > 0 ? (
                <ul className="flex flex-col gap-1">
                  {addresses.map(([net, addr]) => (
                    <li key={net} className="font-mono text-xs" translate="no">
                      {addr} <span className="text-muted-foreground">({net})</span>
                    </li>
                  ))}
                </ul>
              ) : (
                <span className="text-muted-foreground">
                  {intl.formatMessage(m.detailNoAddresses)}
                </span>
              )}
            </Fact>
          </Facts>
        </CardContent>
      </Card>
    </>
  );
}

/**
 * The app's settings in its form, changed from what it has now. Cancel
 * drops the edits; once the change applies, the overview shows the app
 * with them.
 */
function AppSettings({ resource, onDone }: { resource: Resource; onDone: () => void }) {
  const intl = useIntl();
  const allowed = usePermission();
  const kinds = useKinds();
  const [round, setRound] = useState(0);
  const kind = kinds.data?.find((k) => k.name === appKind);
  const networks = kinds.data?.find((k) => k.name === networkKind);
  if (!kind) {
    return null;
  }
  if (!allowed(`${appKind}.update`) || resource.deletedAt) {
    return <Alert tone="info">{intl.formatMessage(m.settingsReadOnly)}</Alert>;
  }
  const owner: Owner =
    resource.scope.level === "server"
      ? { level: "server" }
      : { level: "account", id: resource.scope.id ?? "" };
  const done = () => {
    setRound((n) => n + 1);
    onDone();
  };
  return (
    <div className="flex max-w-3xl flex-col gap-4">
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m.appSettingsHelp)}</p>
      <AppForm
        key={round}
        kind={kind}
        networkKind={networks}
        owner={owner}
        initial={draftFromSpec(resource.spec as AppSpec)}
        existing={resource}
        onCancel={done}
        onSaved={done}
      />
    </div>
  );
}

/** The screen of an app: overview, logs, console, usage, updates and settings. */
function appView(intl: IntlShape, allowed: (p: string) => boolean) {
  return (kind: Kind, resource: Resource, { show, launch }: WorkloadControls): WorkloadView => {
    const spec = resource.spec as AppSpec;
    const status = (resource.status ?? {}) as AppStatus;
    const context = { kind: kind.name, resource };
    const url = status.web?.url;
    const waiting = Boolean(status.update?.available);
    // One action leads: starting a stopped app, an update waiting, or
    // opening its web interface.
    const primary = spec.stopped ? (
      <ActionButton
        kind={kind}
        resource={resource}
        name="start"
        icon={<Play aria-hidden="true" />}
        launch={launch}
      />
    ) : waiting ? (
      <ActionButton
        kind={kind}
        resource={resource}
        name="apply_update"
        icon={<Upload aria-hidden="true" />}
        launch={launch}
      />
    ) : url ? (
      <Button asChild>
        <a href={url} target="_blank" rel="noreferrer">
          <ExternalLink aria-hidden="true" />
          {intl.formatMessage(m.detailOpenWeb)}
        </a>
      </Button>
    ) : null;
    // The menu offers the rest, leaving out what a stopped app can't do.
    const skip = spec.stopped
      ? ["start", "stop", "restart"]
      : waiting
        ? ["start", "apply_update"]
        : ["start"];
    return {
      subtitle: (
        <div className="flex flex-col gap-0.5">
          <code className="font-mono text-sm" translate="no">
            {spec.image}
          </code>
          {spec.description ? <p>{spec.description}</p> : null}
        </div>
      ),
      badges: (
        <>
          {status.container ? (
            <StateBadge container={status.container} />
          ) : (
            <PhaseBadge phase={phaseOf(resource)} />
          )}
          {waiting ? <Badge variant="info">{intl.formatMessage(m.updateAvailable)}</Badge> : null}
        </>
      ),
      primary,
      skip,
      tabs: [
        {
          value: "overview",
          label: intl.formatMessage(rm.tabOverview),
          content: <AppOverview resource={resource} />,
        },
        { value: "logs", label: intl.formatMessage(m.tabLogs), content: <LogsTab {...context} /> },
        ...(allowed(execPermission)
          ? [
              {
                value: "console",
                label: intl.formatMessage(m.tabConsole),
                content: <ConsoleTab {...context} />,
              },
            ]
          : []),
        {
          value: "usage",
          label: intl.formatMessage(m.tabUsage),
          content: <UsageTab {...context} />,
        },
        {
          value: "updates",
          label: intl.formatMessage(m.tabUpdates),
          content: <UpdatesTab {...context} />,
        },
        {
          value: "settings",
          label: intl.formatMessage(m.tabSettings),
          content: <AppSettings resource={resource} onDone={() => show("overview")} />,
        },
      ],
    };
  };
}

function AppScreen() {
  const intl = useIntl();
  const allowed = usePermission();
  const { appId } = useParams({ strict: false }) as { appId?: string };
  return <WorkloadScreen kindName={appKind} id={appId} view={appView(intl, allowed)} />;
}

/** /containers/apps/<id>: an app, what it does and its settings. */
export default function AppDetailScreen() {
  return (
    <ContainersScreen>
      <AppScreen />
    </ContainersScreen>
  );
}
