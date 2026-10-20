import { Link } from "@tanstack/react-router";
import { Box, ExternalLink, Layers, Network, Plus, Settings } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { ScreenSkeleton } from "@/app/screens/catalog";
import {
  type Kind,
  kindPath,
  phaseOf,
  type Resource,
  resourcePath,
  resourceTitle,
  useKinds,
} from "@/app/screens/resources/kinds";
import { ModuleOff } from "@/app/screens/resources/layout";
import { useResourceList } from "@/app/screens/resources/queries";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Badge } from "@/design/components/ui/display";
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
import type { ResourceContext } from "../types";
import { StateBadge } from "./components";
import { ContainersScreen } from "./i18n";
import { messages as m } from "./messages";
import {
  type AppSpec,
  type AppStatus,
  accountPortRange,
  appKind,
  networkKind,
  type StackSpec,
  type StackStatus,
  stackKind,
} from "./model";

/** Who a resource belongs to, in words. */
function OwnerText({ resource }: { resource: Resource }) {
  const intl = useIntl();
  return (
    <span className="text-muted-foreground text-sm">
      {resource.scope.level === "server"
        ? intl.formatMessage(m.ownerServer)
        : intl.formatMessage(m.ownerAccount, { name: resource.scope.id ?? "" })}
    </span>
  );
}

/** A link to a published web interface, which opens apart from the panel. */
function WebLink({ url }: { url: string | undefined }) {
  const intl = useIntl();
  if (!url) {
    return (
      <span className="text-muted-foreground text-sm">
        {intl.formatMessage(m.appsNotPublished)}
      </span>
    );
  }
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

function Section({
  title,
  icon: Icon,
  children,
}: {
  title: string;
  icon: typeof Box;
  children: ReactNode;
}) {
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <Icon className="size-4 text-muted-foreground" aria-hidden="true" />
          {title}
        </CardTitle>
      </CardHeader>
      <CardContent>{children}</CardContent>
    </Card>
  );
}

/** Whose apps a table lists: everyone's the person may see, or one account's. */
interface TableProps {
  kind: Kind;
  account?: string;
}

function AppsTable({ kind, account }: TableProps) {
  const intl = useIntl();
  const list = useResourceList(kind, account ? { scope: `account:${account}` } : {});
  if (list.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (list.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.appsFailed)}
        error={list.error}
        onRetry={() => void list.refetch()}
      />
    );
  }
  const items = list.data.items;
  if (items.length === 0) {
    return (
      <EmptyState
        icon={Box}
        title={intl.formatMessage(m.appsNoApps)}
        description={intl.formatMessage(m.appsNoAppsHelp)}
        action={
          <Button asChild variant="outline">
            <Link to="/containers/install" search={account ? { owner: account } : {}}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(m.appsInstall)}
            </Link>
          </Button>
        }
      />
    );
  }
  return (
    <Table aria-label={intl.formatMessage(m.appsApps)}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m.colName)}</TableHead>
          <TableHead>{intl.formatMessage(m.colImage)}</TableHead>
          <TableHead>{intl.formatMessage(m.colState)}</TableHead>
          <TableHead>{intl.formatMessage(m.colWeb)}</TableHead>
          {account ? null : <TableHead>{intl.formatMessage(m.colOwner)}</TableHead>}
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map((r) => {
          const spec = r.spec as AppSpec;
          const status = (r.status ?? {}) as AppStatus;
          return (
            <TableRow key={r.id}>
              <TableCell>
                <Link
                  to={resourcePath(kind, r.id)}
                  className="font-medium text-primary underline-offset-4 hover:underline"
                >
                  {resourceTitle(kind, r)}
                </Link>
                {spec.description ? (
                  <p className="text-muted-foreground text-xs">{spec.description}</p>
                ) : null}
              </TableCell>
              <TableCell className="font-mono text-xs" translate="no">
                {spec.image}
              </TableCell>
              <TableCell>
                <span className="inline-flex flex-wrap items-center gap-1">
                  {status.container ? (
                    <StateBadge container={status.container} />
                  ) : (
                    <PhaseBadge phase={phaseOf(r)} />
                  )}
                  {status.update?.available ? (
                    <Badge variant="info">{intl.formatMessage(m.updateAvailable)}</Badge>
                  ) : null}
                </span>
              </TableCell>
              <TableCell>{spec.web ? <WebLink url={status.web?.url} /> : null}</TableCell>
              {account ? null : (
                <TableCell>
                  <OwnerText resource={r} />
                </TableCell>
              )}
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

function StacksTable({ kind, account }: TableProps) {
  const intl = useIntl();
  const list = useResourceList(kind, account ? { scope: `account:${account}` } : {});
  if (list.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (list.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.appsFailed)}
        error={list.error}
        onRetry={() => void list.refetch()}
      />
    );
  }
  const items = list.data.items;
  if (items.length === 0) {
    return (
      <EmptyState
        icon={Layers}
        title={intl.formatMessage(m.appsNoStacks)}
        description={intl.formatMessage(m.appsNoStacksHelp)}
        action={
          <Button asChild variant="outline">
            <Link
              to="/containers/install"
              search={account ? { source: "compose", owner: account } : { source: "compose" }}
            >
              <Plus aria-hidden="true" />
              {intl.formatMessage(m.appsAddStack)}
            </Link>
          </Button>
        }
      />
    );
  }
  return (
    <Table aria-label={intl.formatMessage(m.appsStacks)}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m.colName)}</TableHead>
          <TableHead>{intl.formatMessage(m.colServices)}</TableHead>
          <TableHead>{intl.formatMessage(m.colState)}</TableHead>
          <TableHead>{intl.formatMessage(m.colWeb)}</TableHead>
          {account ? null : <TableHead>{intl.formatMessage(m.colOwner)}</TableHead>}
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map((r) => {
          const spec = r.spec as StackSpec;
          const status = (r.status ?? {}) as StackStatus;
          const services = status.services ?? [];
          const running = services.filter((s) => s.container?.state === "running").length;
          const waiting = services.some((s) => s.update?.available);
          const urls = (status.web ?? []).map((w) => w.url).filter((u): u is string => !!u);
          return (
            <TableRow key={r.id}>
              <TableCell>
                <Link
                  to={resourcePath(kind, r.id)}
                  className="font-medium text-primary underline-offset-4 hover:underline"
                >
                  {resourceTitle(kind, r)}
                </Link>
                {spec.description ? (
                  <p className="text-muted-foreground text-xs">{spec.description}</p>
                ) : null}
              </TableCell>
              <TableCell>
                {intl.formatMessage(m.appsServicesRunning, {
                  running,
                  count: services.length,
                })}
              </TableCell>
              <TableCell>
                <span className="inline-flex flex-wrap items-center gap-1">
                  <PhaseBadge phase={phaseOf(r)} />
                  {waiting ? (
                    <Badge variant="info">{intl.formatMessage(m.updateAvailable)}</Badge>
                  ) : null}
                </span>
              </TableCell>
              <TableCell>
                {urls.length > 0 ? (
                  <ul className="flex flex-col gap-1">
                    {urls.map((u) => (
                      <li key={u}>
                        <WebLink url={u} />
                      </li>
                    ))}
                  </ul>
                ) : null}
              </TableCell>
              {account ? null : (
                <TableCell>
                  <OwnerText resource={r} />
                </TableCell>
              )}
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

function Apps() {
  const intl = useIntl();
  const states = useModuleStates();
  const kinds = useKinds();
  if (kinds.isPending) {
    return <ScreenSkeleton />;
  }
  if (kinds.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.appsFailed)}
        error={kinds.error}
        onRetry={() => void kinds.refetch()}
      />
    );
  }
  const app = kinds.data.find((k) => k.name === appKind);
  const stack = kinds.data.find((k) => k.name === stackKind);
  const network = kinds.data.find((k) => k.name === networkKind);
  if (!isOn(states, "containers") || !app || !stack) {
    return <ModuleOff module="containers" />;
  }
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{intl.formatMessage(m.appsTitle)}</h1>
          <p className="text-muted-foreground">{intl.formatMessage(m.appsDescription)}</p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button asChild>
            <Link to="/containers/install">
              <Plus aria-hidden="true" />
              {intl.formatMessage(m.appsInstall)}
            </Link>
          </Button>
          <Button asChild variant="outline">
            <Link to="/containers/install" search={{ source: "compose" }}>
              <Layers aria-hidden="true" />
              {intl.formatMessage(m.appsAddStack)}
            </Link>
          </Button>
        </div>
      </header>
      <Section title={intl.formatMessage(m.appsApps)} icon={Box}>
        <AppsTable kind={app} />
      </Section>
      <Section title={intl.formatMessage(m.appsStacks)} icon={Layers}>
        <StacksTable kind={stack} />
      </Section>
      <div className="flex flex-wrap gap-2">
        {network ? (
          <Button asChild variant="ghost">
            <Link to={kindPath(network)}>
              <Network aria-hidden="true" />
              {intl.formatMessage(m.appsNetworks)}
            </Link>
          </Button>
        ) : null}
        <Button asChild variant="ghost">
          <Link to="/settings/containers/engine">
            <Settings aria-hidden="true" />
            {intl.formatMessage(m.appsEngine)}
          </Link>
        </Button>
      </div>
    </div>
  );
}

/** An account's apps and stacks, as a tab of the account's screen. */
function AccountAppsTab({ resource }: ResourceContext) {
  const intl = useIntl();
  const kinds = useKinds();
  if (kinds.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (kinds.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.appsFailed)}
        error={kinds.error}
        onRetry={() => void kinds.refetch()}
      />
    );
  }
  const app = kinds.data.find((k) => k.name === appKind);
  const stack = kinds.data.find((k) => k.name === stackKind);
  if (!app || !stack) {
    return <ModuleOff module="containers" />;
  }
  return (
    <div className="flex flex-col gap-6">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m.accountAppsDescription, accountPortRange)}
      </p>
      <Section title={intl.formatMessage(m.appsApps)} icon={Box}>
        <AppsTable kind={app} account={resource.id} />
      </Section>
      <Section title={intl.formatMessage(m.appsStacks)} icon={Layers}>
        <StacksTable kind={stack} account={resource.id} />
      </Section>
    </div>
  );
}

export function AccountApps(props: ResourceContext) {
  return (
    <ContainersScreen>
      <AccountAppsTab {...props} />
    </ContainersScreen>
  );
}

/** /containers: the apps and compose stacks, with their state and web interfaces. */
export default function AppsScreen() {
  return (
    <ContainersScreen>
      <Apps />
    </ContainersScreen>
  );
}
