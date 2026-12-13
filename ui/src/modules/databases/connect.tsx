import { Link } from "@tanstack/react-router";
import { AppWindow, CopyPlus, KeyRound } from "lucide-react";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResource, useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert, Progress } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import {
  cloneDatabase,
  databaseOf,
  isSQL,
  openInAdminer,
  paths,
  serverOf,
  useDatabaseKinds,
  userOf,
} from "./api";
import { DatabasesMessages } from "./catalog";
import { CopyButton, m, useChange } from "./parts";

/**
 * How to reach a database: where its server listens, the users who may
 * use it, opening it in Adminer, and making a copy of it.
 */
function Connect({ resource }: ResourceContext) {
  const intl = useIntl();
  const format = useFormat();
  const { spec, status } = databaseOf(resource);
  const quota = spec.quotaBytes ?? 0;
  return (
    <div className="flex flex-col gap-4">
      {status.writeLocked ? (
        <Alert tone="danger">{intl.formatMessage(m("databases.connect.writeLocked"))}</Alert>
      ) : status.warning ? (
        <Alert tone="warning">{intl.formatMessage(m("databases.connect.nearQuota"))}</Alert>
      ) : null}
      {quota > 0 ? (
        <Card aria-labelledby="database-quota">
          <CardHeader>
            <CardTitle id="database-quota">
              {intl.formatMessage(m("databases.connect.quota"))}
            </CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            <Progress
              value={Math.min(100, status.quotaPercent ?? 0)}
              tone={status.writeLocked ? "danger" : status.warning ? "warning" : "accent"}
              aria-label={intl.formatMessage(m("databases.connect.quota"))}
            />
            <p className="text-sm">
              {intl.formatMessage(m("databases.connect.quotaUse"), {
                size: format.bytes(status.sizeBytes ?? 0),
                quota: format.bytes(quota),
              })}
            </p>
          </CardContent>
        </Card>
      ) : null}
      <Where resource={resource} />
      <Users database={resource.id} />
      <Copy resource={resource} />
    </div>
  );
}

/** Where the database's server listens, as clients name it. */
function Where({ resource }: { resource: ResourceContext["resource"] }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = useDatabaseKinds();
  const { spec } = databaseOf(resource);
  const server = useResource(kinds.server, spec.server || undefined);
  const [opening, setOpening] = useState(false);
  const srv = server.data ? serverOf(server.data) : undefined;
  const port = srv?.status.port || srv?.spec.port;
  const rows: { label: string; value: string }[] = [
    { label: intl.formatMessage(m("databases.connect.name")), value: spec.name },
  ];
  if (srv) {
    rows.push({ label: intl.formatMessage(m("databases.connect.host")), value: "localhost" });
    if (port) {
      rows.push({ label: intl.formatMessage(m("databases.connect.port")), value: String(port) });
    }
    if (srv.status.socket) {
      rows.push({
        label: intl.formatMessage(m("databases.connect.socket")),
        value: srv.status.socket,
      });
    }
  }
  return (
    <Card aria-labelledby="database-where">
      <CardHeader>
        <CardTitle id="database-where">
          {intl.formatMessage(m("databases.connect.where"))}
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {server.isPending && kinds.server && spec.server ? (
          <Skeleton className="h-16 w-full" />
        ) : (
          <dl className="grid grid-cols-[auto_1fr] items-center gap-x-4 gap-y-1 text-sm">
            {rows.map((r) => (
              <div key={r.label} className="contents">
                <dt className="text-muted-foreground">{r.label}</dt>
                <dd className="flex items-center gap-1">
                  <code translate="no" className="break-all font-mono text-xs">
                    {r.value}
                  </code>
                  <CopyButton
                    text={r.value}
                    label={intl.formatMessage(m("databases.connect.copy"), { what: r.label })}
                  />
                </dd>
              </div>
            ))}
          </dl>
        )}
        {srv?.spec.remoteAccess ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("databases.connect.remote"))}
          </p>
        ) : null}
        {srv && isSQL(srv.spec.engine) && allowed("databases.database.adminer") ? (
          <Button
            className="self-start"
            busy={opening}
            onClick={() => {
              setOpening(true);
              openInAdminer(api, resource.id)
                .catch((error: unknown) => toast.error(errorMessage(intl, error)))
                .finally(() => setOpening(false));
            }}
          >
            <AppWindow aria-hidden="true" />
            {intl.formatMessage(m("databases.connect.adminer"))}
          </Button>
        ) : null}
      </CardContent>
    </Card>
  );
}

/** The users who may use the database, and how. */
function Users({ database }: { database: string }) {
  const intl = useIntl();
  const kinds = useDatabaseKinds();
  const allowed = usePermission();
  const users = useResourceList(kinds.user, { database });
  const items = (users.data?.items ?? []).filter((u) => !u.deletedAt);
  return (
    <Card aria-labelledby="database-users">
      <CardHeader>
        <CardTitle id="database-users">
          {intl.formatMessage(m("databases.connect.users"))}
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {users.isPending && kinds.user ? (
          <Skeleton className="h-10 w-full" />
        ) : items.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("databases.connect.noUsers"))}
          </p>
        ) : (
          <ul className="flex flex-col divide-y divide-border">
            {items.map((u) => {
              const { spec } = userOf(u);
              const access =
                spec.grants?.find((g) => g.database === database)?.access ?? "readonly";
              return (
                <li key={u.id} className="flex flex-wrap items-center justify-between gap-2 py-2">
                  <Link
                    to={paths.user(u.id)}
                    className="flex items-center gap-2 font-medium hover:underline"
                  >
                    <KeyRound className="size-4 text-muted-foreground" aria-hidden="true" />
                    <span translate="no">{spec.username}</span>
                  </Link>
                  <span className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("databases.access"), { access })}
                  </span>
                </li>
              );
            })}
          </ul>
        )}
        {allowed("databases.user.create") ? (
          <Button asChild variant="outline" size="sm" className="self-start">
            <Link to={`${paths.users}/new`}>
              {intl.formatMessage(m("databases.connect.newUser"))}
            </Link>
          </Button>
        ) : null}
      </CardContent>
    </Card>
  );
}

/** Makes a copy of the database, such as for staging, through the change preview. */
function Copy({ resource }: { resource: ResourceContext["resource"] }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useChange();
  const { spec } = databaseOf(resource);
  const [name, setName] = useState(`${spec.name}_copy`.slice(0, 48));
  const [grants, setGrants] = useState(true);
  const grantsId = useId();
  if (!allowed("databases.database.create")) {
    return null;
  }
  return (
    <Card aria-labelledby="database-copy">
      <CardHeader>
        <CardTitle id="database-copy">{intl.formatMessage(m("databases.copy.title"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <Form
          className="flex max-w-md flex-col gap-3"
          onSubmit={(event) => {
            event.preventDefault();
            change.start(
              intl.formatMessage(m("databases.copy.change"), { name }),
              intl.formatMessage(m("databases.copy.help")),
              {
                send: (options) =>
                  cloneDatabase(api, resource.id, { name, copyGrants: grants }, options),
              },
            );
          }}
        >
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("databases.copy.help"))}
          </p>
          <Field label={intl.formatMessage(m("databases.copy.name"))}>
            {(control) => (
              <Input
                {...control}
                value={name}
                onChange={(e) => setName(e.target.value)}
                required
                pattern="[a-z][a-z0-9_]{0,47}"
                translate="no"
              />
            )}
          </Field>
          <div className="flex items-center gap-2">
            <Checkbox
              id={grantsId}
              checked={grants}
              onCheckedChange={(checked) => setGrants(checked === true)}
            />
            <Label htmlFor={grantsId}>{intl.formatMessage(m("databases.copy.grants"))}</Label>
          </div>
          <Button type="submit" variant="outline" className="self-start">
            <CopyPlus aria-hidden="true" />
            {intl.formatMessage(m("databases.copy.submit"))}
          </Button>
        </Form>
        {change.dialog}
      </CardContent>
    </Card>
  );
}

export default function ConnectTab(props: ResourceContext) {
  return (
    <DatabasesMessages>
      <Connect {...props} />
    </DatabasesMessages>
  );
}
