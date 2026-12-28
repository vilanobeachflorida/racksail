import { useParams } from "@tanstack/react-router";
import { Play, Upload } from "lucide-react";
import { type IntlShape, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { resourceMessages as rm } from "@/app/screens/messages";
import { type Kind, phaseOf, type Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { servedAt } from "@/lib/served";
import { execPermission } from "./api";
import { engineLabel, firewall, StateBadge, WarningList, WebLink, webNote } from "./components";
import {
  ActionButton,
  Fact,
  Facts,
  type WorkloadControls,
  WorkloadScreen,
  type WorkloadView,
} from "./detail";
import { ContainersScreen } from "./i18n";
import { ComposeTab, ConsoleTab } from "./lazy-tabs";
import LogsTab from "./logs-tab";
import { messages as m } from "./messages";
import {
  type StackSpec,
  type StackStatus,
  shortDigest,
  stackKind,
  stoppingContainer,
} from "./model";
import { StackSettings } from "./stack-settings";
import UpdatesTab from "./updates-tab";
import UsageTab from "./usage-tab";

/** What a stack's services are doing, where their interfaces are, and where its data lives. */
function StackOverview({ resource }: { resource: Resource }) {
  const intl = useIntl();
  const spec = resource.spec as StackSpec;
  const status = (resource.status ?? {}) as StackStatus;
  const services = status.services ?? [];
  const web = spec.web ?? [];
  const openings = spec.openings ?? [];
  return (
    <>
      <Card aria-labelledby="services-title">
        <CardHeader>
          <CardTitle id="services-title">{intl.formatMessage(m.composeServices)}</CardTitle>
        </CardHeader>
        <CardContent>
          {services.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m.detailNoServices)}
            </p>
          ) : (
            <Table aria-labelledby="services-title">
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m.colService)}</TableHead>
                  <TableHead>{intl.formatMessage(m.colImage)}</TableHead>
                  <TableHead>{intl.formatMessage(m.colState)}</TableHead>
                  <TableHead>{intl.formatMessage(m.colPorts)}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {services.map((s) => (
                  <TableRow key={s.name}>
                    <TableCell className="font-medium" translate="no">
                      {s.name}
                    </TableCell>
                    <TableCell>
                      <span className="flex flex-col">
                        <code className="break-all font-mono text-xs" translate="no">
                          {s.image?.reference ?? ""}
                        </code>
                        {s.image?.digest ? (
                          <code
                            className="font-mono text-muted-foreground text-xs"
                            title={s.image.digest}
                            translate="no"
                          >
                            {shortDigest(s.image.digest)}
                          </code>
                        ) : null}
                      </span>
                    </TableCell>
                    <TableCell>
                      <span className="inline-flex flex-wrap gap-1">
                        <StateBadge
                          container={s.container}
                          stopping={!!s.container && stoppingContainer(status) === s.container.name}
                        />
                        {s.update?.available ? (
                          <Badge variant="info">{intl.formatMessage(m.updateAvailable)}</Badge>
                        ) : null}
                      </span>
                    </TableCell>
                    <TableCell className="font-mono text-xs" translate="no">
                      {(s.container?.ports ?? [])
                        .map(
                          (p) =>
                            `${p.hostIp ? `${p.hostIp}:` : ""}${p.hostPort}:${p.containerPort}/${p.protocol}`,
                        )
                        .join(", ")}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      {web.length > 0 ? (
        <Card aria-labelledby="web-title">
          <CardHeader>
            <CardTitle id="web-title">{intl.formatMessage(m.composeWeb)}</CardTitle>
          </CardHeader>
          <CardContent>
            <Table aria-labelledby="web-title">
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m.colService)}</TableHead>
                  <TableHead>{intl.formatMessage(m.detailWebAt)}</TableHead>
                  <TableHead>{intl.formatMessage(m.access)}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {web.map((w, i) => {
                  const state = status.web?.[i];
                  const url = servedAt(state);
                  return (
                    <TableRow key={`${w.service}:${w.port}`}>
                      <TableCell translate="no">{`${w.service}:${w.port}`}</TableCell>
                      <TableCell>
                        {url ? (
                          <WebLink url={url} />
                        ) : (
                          <span className="text-muted-foreground text-sm">
                            {(w.publish ? webNote(intl, state) : undefined) ??
                              intl.formatMessage(m.appsNotPublished)}
                          </span>
                        )}
                      </TableCell>
                      <TableCell>
                        {w.publish
                          ? intl.formatMessage(
                              w.access === "public" ? m.accessPublic : m.accessPanel,
                            )
                          : null}
                      </TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}

      {openings.length > 0 ? (
        <Card aria-labelledby="openings-title">
          <CardHeader>
            <CardTitle id="openings-title">{intl.formatMessage(m.composeOpenings)}</CardTitle>
          </CardHeader>
          <CardContent>
            <Table aria-labelledby="openings-title">
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m.portHost)}</TableHead>
                  <TableHead>{intl.formatMessage(m.protocol)}</TableHead>
                  <TableHead>{intl.formatMessage(m.detailFirewall)}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {openings.map((o) => (
                  <TableRow key={`${o.port}/${o.protocol ?? "tcp"}`}>
                    <TableCell className="font-mono text-xs" translate="no">
                      {o.port}
                    </TableCell>
                    <TableCell className="uppercase" translate="no">
                      {o.protocol ?? "tcp"}
                    </TableCell>
                    <TableCell>{firewall(intl, true, o.from)}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}

      <Card aria-labelledby="data-title">
        <CardHeader>
          <CardTitle id="data-title">{intl.formatMessage(m.detailData)}</CardTitle>
        </CardHeader>
        <CardContent>
          <Facts>
            {status.engine ? (
              <Fact term={intl.formatMessage(m.colEngine)}>{engineLabel(intl, status.engine)}</Fact>
            ) : null}
            {spec.dataDir ? (
              <Fact term={intl.formatMessage(m.detailDataDir)}>
                <code className="break-all font-mono text-xs" translate="no">
                  {spec.dataDir}
                </code>
              </Fact>
            ) : null}
            {status.volumes?.length ? (
              <Fact term={intl.formatMessage(m.volumes)}>
                <ul className="flex flex-col gap-1">
                  {status.volumes.map((v) => (
                    <li key={v.name} className="font-mono text-xs" translate="no">
                      {v.name} <span className="text-muted-foreground">{v.path}</span>
                    </li>
                  ))}
                </ul>
              </Fact>
            ) : null}
            {status.networks?.length ? (
              <Fact term={intl.formatMessage(m.detailNetworks)}>
                <span className="font-mono text-xs" translate="no">
                  {status.networks.join(", ")}
                </span>
              </Fact>
            ) : null}
          </Facts>
        </CardContent>
      </Card>

      <WarningList title={intl.formatMessage(m.composeWarnings)} warnings={status.warnings} />
    </>
  );
}

/** The screen of a stack: overview, compose file, logs, console, usage, updates and settings. */
function stackView(intl: IntlShape, allowed: (p: string) => boolean) {
  return (kind: Kind, resource: Resource, { show, launch }: WorkloadControls): WorkloadView => {
    const spec = resource.spec as StackSpec;
    const status = (resource.status ?? {}) as StackStatus;
    const context = { kind: kind.name, resource };
    const services = status.services ?? [];
    const running = services.filter((s) => s.container?.state === "running").length;
    const waiting = services.some((s) => s.update?.available);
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
    ) : null;
    const skip = spec.stopped
      ? ["start", "stop", "restart"]
      : waiting
        ? ["start", "apply_update"]
        : ["start"];
    return {
      ...(spec.description ? { subtitle: spec.description } : {}),
      badges: (
        <>
          <PhaseBadge phase={phaseOf(resource)} />
          {services.length > 0 ? (
            <span className="text-sm">
              {intl.formatMessage(m.appsServicesRunning, { running, count: services.length })}
            </span>
          ) : null}
          {waiting ? <Badge variant="info">{intl.formatMessage(m.updateAvailable)}</Badge> : null}
        </>
      ),
      primary,
      skip,
      tabs: [
        {
          value: "overview",
          label: intl.formatMessage(rm.tabOverview),
          content: <StackOverview resource={resource} />,
        },
        {
          value: "compose",
          label: intl.formatMessage(m.tabCompose),
          content: <ComposeTab {...context} />,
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
          content: (
            <StackSettings kind={kind} resource={resource} onDone={() => show("overview")} />
          ),
        },
      ],
    };
  };
}

function StackScreen() {
  const intl = useIntl();
  const allowed = usePermission();
  const { stackId } = useParams({ strict: false }) as { stackId?: string };
  return <WorkloadScreen kindName={stackKind} id={stackId} view={stackView(intl, allowed)} />;
}

/** /containers/stacks/<id>: a compose stack, its services and its compose file. */
export default function StackDetailScreen() {
  return (
    <ContainersScreen>
      <StackScreen />
    </ContainersScreen>
  );
}
