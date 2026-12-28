import { Link } from "@tanstack/react-router";
import { AppWindow, KeyRound, Plus } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { type Kind, type Phase, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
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
import { servedAt } from "@/lib/served";
import {
  type AppSpec,
  type AppStatus,
  type ClientSpec,
  type ClientStatus,
  kindNames,
  partsOf,
  paths,
  useOIDCProvider,
} from "./api";
import { HomeMessages } from "./catalog";
import { CopyButton, m } from "./parts";

/** A kind's resources that aren't on their way out, once the kinds have loaded. */
function useLive(kinds: readonly Kind[] | undefined, name: string) {
  const kind = kinds?.find((k) => k.name === name);
  const list = useResourceList(kind);
  return {
    items: (list.data?.items ?? []).filter((r) => !r.deletedAt),
    pending: kinds === undefined || (kind !== undefined && list.isPending),
    failed: list.isError ? { error: list.error, retry: () => void list.refetch() } : null,
  };
}

/** Why a part's list didn't load, and how to load it again. */
interface Failed {
  error: unknown;
  retry: () => void;
}

/** One of the screen's two ways of signing in to apps, with what sets one up. */
function Part({
  id,
  icon: Icon,
  title,
  lead,
  add,
  children,
}: {
  id: string;
  icon: typeof AppWindow;
  title: string;
  lead: string;
  add?: { label: string; to: string } | undefined;
  children: ReactNode;
}) {
  return (
    <Card aria-labelledby={id}>
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-2">
        <div className="flex min-w-0 flex-col gap-1">
          <CardTitle id={id} className="flex items-center gap-2">
            <Icon className="size-4" aria-hidden="true" />
            {title}
          </CardTitle>
          <p className="text-muted-foreground text-sm">{lead}</p>
        </div>
        {add ? (
          <Button asChild variant="outline" size="sm">
            <Link to={add.to}>
              <Plus aria-hidden="true" />
              {add.label}
            </Link>
          </Button>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-3">{children}</CardContent>
    </Card>
  );
}

/** The apps served with the panel's sign-in in front. */
function BehindSignIn({
  items,
  pending,
  failed,
}: {
  items: Resource[];
  pending: boolean;
  failed: Failed | null;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <Part
      id="home-sign-in-apps"
      icon={AppWindow}
      title={intl.formatMessage(m("home.signIn.apps"))}
      lead={intl.formatMessage(m("home.signIn.appsLead"))}
      add={
        allowed("home.sso_app.create")
          ? { label: intl.formatMessage(m("home.signIn.addApp")), to: `${paths.apps}/new` }
          : undefined
      }
    >
      {failed ? (
        <ErrorState
          title={intl.formatMessage(m("home.signIn.appsFailed"))}
          error={failed.error}
          onRetry={failed.retry}
        />
      ) : null}
      {pending ? <Skeleton className="h-16 w-full" /> : null}
      {!pending && !failed && items.length === 0 ? (
        <EmptyState
          title={intl.formatMessage(m("home.signIn.noApps"))}
          description={intl.formatMessage(m("home.signIn.noAppsHelp"))}
        />
      ) : null}
      {items.length > 0 ? (
        <Table aria-label={intl.formatMessage(m("home.signIn.apps"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("home.signIn.app"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.signIn.address"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.signIn.upstream"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.signIn.state"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((r) => {
              const { spec, status } = partsOf<AppSpec, AppStatus>(r);
              const url = servedAt(status);
              return (
                <TableRow key={r.id}>
                  <TableCell>
                    <Link to={paths.app(r.id)} className="font-medium hover:underline">
                      {spec.name}
                    </Link>
                  </TableCell>
                  <TableCell>
                    {url ? (
                      <a
                        href={url}
                        target="_blank"
                        rel="noreferrer noopener"
                        className="hover:underline"
                      >
                        {url}
                      </a>
                    ) : (
                      <span className="text-muted-foreground">
                        {intl.formatMessage(m("home.signIn.notYet"))}
                      </span>
                    )}
                  </TableCell>
                  <TableCell className="font-mono text-xs">{spec.upstream}</TableCell>
                  <TableCell>
                    <PhaseBadge phase={(status.phase ?? "pending") as Phase} />
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      ) : null}
    </Part>
  );
}

/** The issuer apps are set up with, for those allowed to see it. */
function Issuer() {
  const intl = useIntl();
  const provider = useOIDCProvider();
  if (provider.isPending) {
    return <Skeleton className="h-6 w-full" />;
  }
  if (provider.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.oidc.failed"))}
        error={provider.error}
        onRetry={() => void provider.refetch()}
      />
    );
  }
  return (
    <p className="flex min-w-0 flex-wrap items-center gap-2 text-sm">
      <span className="text-muted-foreground">{intl.formatMessage(m("home.oidc.issuer"))}</span>
      <span className="truncate font-mono text-xs">{provider.data.issuer}</span>
      <CopyButton text={provider.data.issuer} label={intl.formatMessage(m("home.once.copy"))} />
    </p>
  );
}

/** The apps that sign people in with Racksail through OpenID Connect. */
function WithRacksail({
  items,
  pending,
  failed,
}: {
  items: Resource[];
  pending: boolean;
  failed: Failed | null;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <Part
      id="home-sign-in-clients"
      icon={KeyRound}
      title={intl.formatMessage(m("home.signIn.clients"))}
      lead={intl.formatMessage(m("home.signIn.clientsLead"))}
      add={
        allowed("home.oidc_client.create")
          ? { label: intl.formatMessage(m("home.signIn.addClient")), to: `${paths.clients}/new` }
          : undefined
      }
    >
      {allowed("home.oidc_client.read") ? <Issuer /> : null}
      {failed ? (
        <ErrorState
          title={intl.formatMessage(m("home.signIn.clientsFailed"))}
          error={failed.error}
          onRetry={failed.retry}
        />
      ) : null}
      {pending ? <Skeleton className="h-16 w-full" /> : null}
      {!pending && !failed && items.length === 0 ? (
        <EmptyState
          title={intl.formatMessage(m("home.signIn.noClients"))}
          description={intl.formatMessage(m("home.signIn.noClientsHelp"))}
        />
      ) : null}
      {items.length > 0 ? (
        <Table aria-label={intl.formatMessage(m("home.signIn.clients"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("home.signIn.app"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.oidc.clientId"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.signIn.proof"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.signIn.state"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((r) => {
              const { spec, status } = partsOf<ClientSpec, ClientStatus>(r);
              return (
                <TableRow key={r.id}>
                  <TableCell>
                    <Link to={paths.client(r.id)} className="font-medium hover:underline">
                      {spec.name}
                    </Link>
                  </TableCell>
                  <TableCell className="font-mono text-xs">{spec.clientId}</TableCell>
                  <TableCell>
                    {intl.formatMessage(
                      spec.public ? m("home.signIn.public") : m("home.signIn.secret"),
                    )}
                  </TableCell>
                  <TableCell>
                    <PhaseBadge phase={(status.phase ?? "pending") as Phase} />
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      ) : null}
    </Part>
  );
}

/**
 * Signing in to the apps people run: those served through the edge with
 * the panel's sign-in in front, and those that sign people in with their
 * Racksail user through OpenID Connect.
 */
function SignIn() {
  const intl = useIntl();
  const kinds = useKinds();
  const apps = useLive(kinds.data, kindNames.app);
  const clients = useLive(kinds.data, kindNames.client);
  if (kinds.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("home.signIn.failed"))}
        error={kinds.error}
        headingLevel={1}
        onRetry={() => void kinds.refetch()}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("home.nav.apps"))}</h1>
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m("home.signIn.lead"))}</p>
      </header>
      <BehindSignIn items={apps.items} pending={apps.pending} failed={apps.failed} />
      <WithRacksail items={clients.items} pending={clients.pending} failed={clients.failed} />
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m("home.signIn.who"))}</p>
    </div>
  );
}

export default function SignInScreen() {
  return (
    <HomeMessages>
      <SignIn />
    </HomeMessages>
  );
}
