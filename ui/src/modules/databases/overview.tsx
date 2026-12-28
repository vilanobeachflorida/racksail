import { Link } from "@tanstack/react-router";
import { AppWindow, Database, KeyRound, Plus, Server } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource } from "@/app/screens/resources/api";
import { phaseOf, type Resource } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { servedAt } from "@/lib/served";
import {
  type AdminerStatus,
  databaseOf,
  type EngineInfo,
  paths,
  serverOf,
  useDatabaseKinds,
  useEngines,
} from "./api";
import { DatabasesMessages } from "./catalog";
import { engineName, m, useChange } from "./parts";

/** The module's first screen: its servers, what needs attention, the engines and Adminer. */
function Overview() {
  const intl = useIntl();
  const allowed = usePermission();
  const kinds = useDatabaseKinds();
  const servers = useResourceList(kinds.server);
  const databases = useResourceList(kinds.database);
  const engines = useEngines(allowed("databases.server.read"));
  if (kinds.isError) {
    return (
      <ErrorState
        headingLevel={1}
        title={intl.formatMessage(m("databases.overview.loadFailed"))}
        error={kinds.error}
        onRetry={kinds.refetch}
      />
    );
  }
  const attention = (databases.data?.items ?? []).filter((d) => {
    const { status } = databaseOf(d);
    return !d.deletedAt && (status.writeLocked || status.warning);
  });
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-8">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(m("databases.overview.title"))}
          </h1>
          <p className="text-muted-foreground">
            {intl.formatMessage(m("databases.overview.description"))}
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          {allowed("databases.database.create") ? (
            <Button asChild>
              <Link to={paths.newDatabase}>
                <Plus aria-hidden="true" />
                {intl.formatMessage(m("databases.overview.newDatabase"))}
              </Link>
            </Button>
          ) : null}
          {allowed("databases.user.create") ? (
            <Button asChild variant="outline">
              <Link to={`${paths.users}/new`}>
                <KeyRound aria-hidden="true" />
                {intl.formatMessage(m("databases.overview.newUser"))}
              </Link>
            </Button>
          ) : null}
          {allowed("databases.server.create") ? (
            <Button asChild variant="outline">
              <Link to={`${paths.servers}/new`}>
                <Server aria-hidden="true" />
                {intl.formatMessage(m("databases.overview.newServer"))}
              </Link>
            </Button>
          ) : null}
        </div>
      </header>

      {attention.length > 0 ? <Attention databases={attention} /> : null}

      <section className="flex flex-col gap-3" aria-labelledby="databases-servers">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h2 id="databases-servers" className="font-semibold text-lg">
            {intl.formatMessage(m("databases.overview.servers"))}
          </h2>
          <div className="flex flex-wrap gap-4 text-sm">
            <Link to={paths.servers} className="text-primary hover:underline">
              {intl.formatMessage(m("databases.overview.allServers"))}
            </Link>
            <Link to={paths.databases} className="text-primary hover:underline">
              {intl.formatMessage(m("databases.overview.allDatabases"))}
            </Link>
            <Link to={paths.users} className="text-primary hover:underline">
              {intl.formatMessage(m("databases.overview.allUsers"))}
            </Link>
          </div>
        </div>
        {kinds.isPending || servers.isPending ? (
          <Skeleton className="h-32 w-full" />
        ) : servers.isError ? (
          <ErrorState
            title={intl.formatMessage(m("databases.overview.loadFailed"))}
            error={servers.error}
            onRetry={() => void servers.refetch()}
          />
        ) : (servers.data?.items ?? []).length === 0 ? (
          <EmptyState
            icon={Server}
            title={intl.formatMessage(m("databases.overview.noServers"))}
            description={intl.formatMessage(m("databases.overview.noServersHelp"))}
            {...(allowed("databases.server.create")
              ? {
                  action: (
                    <Button asChild variant="outline">
                      <Link to={`${paths.servers}/new`}>
                        {intl.formatMessage(m("databases.overview.newServer"))}
                      </Link>
                    </Button>
                  ),
                }
              : {})}
          />
        ) : (
          <ul className="grid gap-3 sm:grid-cols-2">
            {(servers.data?.items ?? []).map((s) => (
              <ServerCard key={s.id} server={s} engines={engines.data ?? []} />
            ))}
          </ul>
        )}
      </section>

      {allowed("databases.server.read") ? (
        <Engines
          engines={engines.data}
          pending={engines.isPending}
          error={engines.error}
          onRetry={() => void engines.refetch()}
        />
      ) : null}
      <AdminerCard />
    </div>
  );
}

/** Databases close to their quota or over it, each leading to its screen. */
function Attention({ databases }: { databases: Resource[] }) {
  const intl = useIntl();
  const format = useFormat();
  return (
    <section aria-labelledby="databases-attention" className="flex flex-col gap-3">
      <h2 id="databases-attention" className="font-semibold text-lg">
        {intl.formatMessage(m("databases.overview.attention"))}
      </h2>
      <ul className="flex flex-col gap-2">
        {databases.map((d) => {
          const { spec, status } = databaseOf(d);
          const values = {
            database: spec.name,
            percent: format.percent((status.quotaPercent ?? 0) / 100, 0),
          };
          return (
            <li key={d.id}>
              <Alert
                tone={status.writeLocked ? "danger" : "warning"}
                actions={
                  <Button asChild variant="outline" size="sm">
                    <Link to={paths.database(d.id)}>
                      {intl.formatMessage(m("databases.overview.openDatabase"))}
                    </Link>
                  </Button>
                }
              >
                {intl.formatMessage(
                  status.writeLocked
                    ? m("databases.overview.writeLocked")
                    : m("databases.overview.nearQuota"),
                  values,
                )}
              </Alert>
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/** A server at a glance: its engine, whether it runs, and what it holds. */
function ServerCard({ server, engines }: { server: Resource; engines: readonly EngineInfo[] }) {
  const intl = useIntl();
  const format = useFormat();
  const { spec, status } = serverOf(server);
  const phase = phaseOf(server);
  const suggestions = (status.slowQueries ?? []).reduce(
    (n, d) => n + (d.suggestions?.length ?? 0),
    0,
  );
  // What a server holds is known once it was first measured.
  const measured = Boolean(status.measuredAt);
  const notMeasured = intl.formatMessage(m("databases.server.notMeasured"));
  return (
    <li className="flex flex-col gap-3 rounded-lg border border-border bg-card p-4">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div className="flex min-w-0 flex-col gap-0.5">
          <Link
            to={paths.server(server.id)}
            className="break-words font-medium hover:underline focus-visible:focus-ring"
          >
            {spec.name}
          </Link>
          <span className="text-muted-foreground text-sm">
            {intl.formatMessage(m("databases.server.engineVersion"), {
              engine: engineName(intl, engines, status.engine || spec.engine),
              version: status.version || spec.version || "",
            })}
          </span>
        </div>
        <Badge variant="outline">
          {intl.formatMessage(
            server.scope?.level === "account"
              ? m("databases.server.dedicated")
              : m("databases.server.shared"),
          )}
        </Badge>
      </div>
      <StatusDot
        status={
          phase === "failed"
            ? "error"
            : phase === "pending" || phase === "applying"
              ? "pending"
              : status.running
                ? "ok"
                : "off"
        }
        label={intl.formatMessage(m("databases.server.state"), {
          state:
            phase === "failed"
              ? "failed"
              : phase === "pending" || phase === "applying"
                ? "setting_up"
                : status.running
                  ? "running"
                  : "stopped",
        })}
      />
      <dl className="grid grid-cols-2 gap-x-4 gap-y-1 text-sm">
        <dt className="text-muted-foreground">
          {intl.formatMessage(m("databases.server.databases"))}
        </dt>
        <dd>{measured ? format.number(status.databases ?? 0) : notMeasured}</dd>
        <dt className="text-muted-foreground">{intl.formatMessage(m("databases.server.size"))}</dt>
        <dd>{measured ? format.bytes(status.sizeBytes ?? 0) : notMeasured}</dd>
        <dt className="text-muted-foreground">
          {intl.formatMessage(m("databases.server.listens"))}
        </dt>
        <dd>
          {spec.port
            ? intl.formatMessage(m("databases.server.port"), { port: spec.port })
            : intl.formatMessage(m("databases.server.socketOnly"))}
        </dd>
      </dl>
      {suggestions > 0 ? (
        <p className="text-sm">
          {intl.formatMessage(m("databases.server.suggestions"), { count: suggestions })}
        </p>
      ) : null}
    </li>
  );
}

/** The engines and versions servers can run, and which are installed already. */
function Engines({
  engines,
  pending,
  error,
  onRetry,
}: {
  engines: EngineInfo[] | undefined;
  pending: boolean;
  error: unknown;
  onRetry: () => void;
}) {
  const intl = useIntl();
  return (
    <Card aria-labelledby="databases-engines">
      <CardHeader>
        <CardTitle id="databases-engines">
          {intl.formatMessage(m("databases.overview.engines"))}
        </CardTitle>
        <CardDescription>{intl.formatMessage(m("databases.overview.enginesHelp"))}</CardDescription>
      </CardHeader>
      <CardContent>
        {pending ? (
          <Skeleton className="h-24 w-full" />
        ) : error ? (
          <ErrorState
            title={intl.formatMessage(m("databases.overview.enginesFailed"))}
            error={error}
            onRetry={onRetry}
          />
        ) : (
          <ul className="flex flex-col divide-y divide-border">
            {(engines ?? []).map((e) => {
              const versions = e.versions ?? [];
              // Versions that come from elsewhere than the engine's default,
              // such as MariaDB's from its own archives, are named apart.
              const elsewhere = versions.filter((v) => v.source !== e.source);
              return (
                <li key={e.id} className="flex flex-wrap items-center justify-between gap-2 py-2">
                  <span className="flex min-w-0 flex-col">
                    <span className="font-medium">{e.title}</span>
                    <span className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("databases.engine.source"), { source: e.source })}
                    </span>
                    {elsewhere.length > 0 ? (
                      <span className="text-muted-foreground text-xs">
                        {intl.formatMessage(m("databases.engine.otherSource"), {
                          versions: intl.formatList(
                            elsewhere.map((v) => v.version),
                            { type: "conjunction" },
                          ),
                          count: elsewhere.length,
                          source: elsewhere[0]?.source ?? "",
                        })}
                      </span>
                    ) : null}
                  </span>
                  <span className="flex flex-wrap gap-1">
                    {versions.map((v) => {
                      const arches = v.architectures ?? [];
                      return (
                        <Badge key={v.version} variant={v.installed ? "accent" : "outline"}>
                          {intl.formatMessage(m("databases.engine.version"), {
                            version: v.version,
                            installed: v.installed ? "yes" : "no",
                            default: v.default ? "yes" : "no",
                            only: arches.length === 1 ? (arches[0] ?? "") : "",
                          })}
                        </Badge>
                      );
                    })}
                  </span>
                </li>
              );
            })}
          </ul>
        )}
      </CardContent>
    </Card>
  );
}

/** Adminer: whether it's set up, where it's reached, and setting it up. */
function AdminerCard() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useDatabaseKinds();
  const list = useResourceList(kinds.adminer);
  const change = useChange();
  const adminer = (list.data?.items ?? []).find((a) => !a.deletedAt);
  const status = (adminer?.status ?? {}) as AdminerStatus;
  const url = servedAt(status);
  return (
    <Card aria-labelledby="databases-adminer">
      <CardHeader>
        <CardTitle id="databases-adminer" className="flex items-center gap-2">
          <AppWindow className="size-4" aria-hidden="true" />
          {intl.formatMessage(m("databases.adminer.title"))}
        </CardTitle>
        <CardDescription>{intl.formatMessage(m("databases.adminer.description"))}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {kinds.isPending || list.isPending ? (
          <Skeleton className="h-10 w-full" />
        ) : list.isError ? (
          <ErrorState
            title={intl.formatMessage(m("databases.adminer.loadFailed"))}
            error={list.error}
            onRetry={() => void list.refetch()}
          />
        ) : adminer ? (
          <>
            <StatusDot
              status={
                phaseOf(adminer) === "ready"
                  ? "ok"
                  : phaseOf(adminer) === "failed"
                    ? "error"
                    : "pending"
              }
              label={intl.formatMessage(m("databases.adminer.phase"), { phase: phaseOf(adminer) })}
            />
            {url ? (
              <p className="text-sm">
                {intl.formatMessage(m("databases.adminer.reachedAt"), {
                  url,
                  link: (chunks) => (
                    <a
                      href={url}
                      target="_blank"
                      rel="noreferrer"
                      className="text-primary underline-offset-4 hover:underline"
                    >
                      {chunks}
                    </a>
                  ),
                })}
              </p>
            ) : null}
            {status.access ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("databases.adminer.access"), { access: status.access })}
              </p>
            ) : null}
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("databases.adminer.openHelp"))}
            </p>
          </>
        ) : (
          <EmptyState
            icon={Database}
            title={intl.formatMessage(m("databases.adminer.notSetUp"))}
            description={intl.formatMessage(m("databases.adminer.notSetUpHelp"))}
            {...(kinds.adminer && allowed("databases.adminer.create")
              ? {
                  action: (
                    <Button
                      variant="outline"
                      onClick={() => {
                        const kind = kinds.adminer;
                        if (!kind) {
                          return;
                        }
                        change.start(
                          intl.formatMessage(m("databases.adminer.setUp")),
                          intl.formatMessage(m("databases.adminer.setUpDescription")),
                          { send: (options) => createResource(api, kind, { spec: {} }, options) },
                        );
                      }}
                    >
                      {intl.formatMessage(m("databases.adminer.setUp"))}
                    </Button>
                  ),
                }
              : {})}
          />
        )}
      </CardContent>
      {change.dialog}
    </Card>
  );
}

/** The module's first screen, with its messages. */
export default function DatabasesOverview() {
  return (
    <DatabasesMessages>
      <Overview />
    </DatabasesMessages>
  );
}
