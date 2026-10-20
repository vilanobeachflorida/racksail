import { Link } from "@tanstack/react-router";
import { KeyRound } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import type { ResourceContext } from "@/modules/types";
import { isSQL, paths, serverOf } from "./api";
import { DatabasesMessages } from "./catalog";
import { CopyButton, m } from "./parts";

/** How a server's clients sign in. */
type SignIn = "made" | "set" | "own" | "open" | "users";

/**
 * A Valkey server others than its account could reach, a shared one or
 * one on a port, makes its clients sign in, with a password Racksail made
 * unless one is set; Memcached runs without a sign-in, as few of its
 * clients speak its SASL or authentication file; SQL servers' clients sign
 * in as their users.
 */
function signInOf(
  engine: string | undefined,
  ownAccount: boolean,
  port: number,
  password: string | undefined,
): SignIn {
  switch (engine) {
    case "valkey":
      if (ownAccount && port === 0) {
        return "own";
      }
      return password ? "set" : "made";
    case "memcached":
      return ownAccount ? "own" : "open";
    default:
      return "users";
  }
}

/**
 * How clients reach a server: where it listens, and how they sign in,
 * which for a cache depends on who else could reach it.
 */
function ServerConnect({ resource }: ResourceContext) {
  const intl = useIntl();
  const allowed = usePermission();
  const { spec, status } = serverOf(resource);
  const port = status.port || spec.port || 0;
  const ownAccount = resource.scope.level === "account";
  const rows: { label: string; value: string }[] = [];
  if (port > 0) {
    rows.push(
      { label: intl.formatMessage(m("databases.connect.host")), value: "127.0.0.1" },
      { label: intl.formatMessage(m("databases.connect.port")), value: String(port) },
    );
  }
  if (status.socket) {
    rows.push({ label: intl.formatMessage(m("databases.connect.socket")), value: status.socket });
  }
  const signIn = signInOf(spec.engine, ownAccount, port, spec.password);
  return (
    <div className="flex max-w-2xl flex-col gap-4">
      <Card aria-labelledby="server-where">
        <CardHeader>
          <CardTitle id="server-where">
            {intl.formatMessage(m("databases.connect.where"))}
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          {rows.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("databases.serverConnect.notYet"))}
            </p>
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
          {isSQL(spec.engine) && spec.remoteAccess ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("databases.connect.remote"))}
            </p>
          ) : null}
        </CardContent>
      </Card>
      {signIn === "open" ? (
        <Alert tone="warning">{intl.formatMessage(m("databases.serverConnect.open"))}</Alert>
      ) : (
        <Card aria-labelledby="server-sign-in">
          <CardHeader>
            <CardTitle id="server-sign-in" className="flex items-center gap-2">
              <KeyRound className="size-4" aria-hidden="true" />
              {intl.formatMessage(m("databases.serverConnect.signIn"))}
            </CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <p className="text-sm">
              {intl.formatMessage(m("databases.serverConnect.how"), { how: signIn })}
            </p>
            {signIn === "made" && allowed("databases.server.update") ? (
              <Button asChild variant="outline" size="sm" className="self-start">
                <Link to={`${paths.server(resource.id)}/edit`}>
                  {intl.formatMessage(m("databases.serverConnect.setPassword"))}
                </Link>
              </Button>
            ) : null}
            {signIn === "users" && allowed("databases.user.create") ? (
              <Button asChild variant="outline" size="sm" className="self-start">
                <Link to={`${paths.users}/new`}>
                  {intl.formatMessage(m("databases.connect.newUser"))}
                </Link>
              </Button>
            ) : null}
          </CardContent>
        </Card>
      )}
    </div>
  );
}

export default function ServerConnectTab(props: ResourceContext) {
  return (
    <DatabasesMessages>
      <ServerConnect {...props} />
    </DatabasesMessages>
  );
}
