import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Database } from "lucide-react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { useLiveEvents } from "@/lib/live";
import { m } from "./m";

type ServerResource = Schemas["DatabasesServer"];
type DatabaseResource = Schemas["DatabasesDatabase"];

/** The first page of a kind's resources, which the card counts: the home screen loads no more. */
const page = 1000;

/** Where notices of changes to servers and databases stream from. */
const changes = "/api/v1/resources/stream?kind=databases.server&kind=databases.database";

/**
 * The databases at a glance on the home screen: how many, how big, and any
 * in trouble. It reads the two lists itself, so the home screen loads none
 * of the resource screens' code for it.
 */
export default function DatabasesCard() {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const queryClient = useQueryClient();
  // The lists are read again when a server or a database changes, or when
  // notices may have been missed.
  const reload = () => void queryClient.invalidateQueries({ queryKey: ["databases", "home"] });
  useLiveEvents(changes, ["notice"], reload, reload);
  const servers = useQuery({
    queryKey: ["databases", "home", "servers"],
    queryFn: async (): Promise<ServerResource[]> =>
      (await unwrap(api.GET("/api/v1/databases/servers", { params: { query: { limit: page } } })))
        .items ?? [],
  });
  const databases = useQuery({
    queryKey: ["databases", "home", "databases"],
    queryFn: async (): Promise<DatabaseResource[]> =>
      (await unwrap(api.GET("/api/v1/databases/databases", { params: { query: { limit: page } } })))
        .items ?? [],
  });
  const serverItems = (servers.data ?? []).filter((s) => !s.deletedAt);
  const databaseItems = (databases.data ?? []).filter((d) => !d.deletedAt);
  const stopped = serverItems.filter(
    (s) =>
      s.status?.running === false && s.status.phase !== "pending" && s.status.phase !== "applying",
  ).length;
  const locked = databaseItems.filter((d) => d.status?.writeLocked).length;
  const near = databaseItems.filter((d) => d.status?.warning && !d.status.writeLocked).length;
  const size = serverItems.reduce((n, s) => n + (s.status?.sizeBytes ?? 0), 0);
  return (
    <Card aria-labelledby="databases-card" className="h-full">
      <CardHeader>
        <CardTitle id="databases-card" className="flex items-center gap-2">
          <Database className="size-4" aria-hidden="true" />
          <Link to="/databases" className="hover:underline">
            {intl.formatMessage(m("databases.home.title"))}
          </Link>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        {servers.isPending || databases.isPending ? (
          <Skeleton className="h-12 w-full" />
        ) : servers.isError || databases.isError ? (
          <ErrorState
            title={intl.formatMessage(m("databases.home.failed"))}
            error={servers.error ?? databases.error}
            onRetry={reload}
          />
        ) : (
          <>
            <p>
              {intl.formatMessage(m("databases.home.summary"), {
                databases: databaseItems.length,
                servers: serverItems.length,
                size: format.bytes(size),
              })}
            </p>
            {stopped > 0 ? (
              <StatusDot
                status="error"
                label={intl.formatMessage(m("databases.home.stopped"), { count: stopped })}
              />
            ) : null}
            {locked > 0 ? (
              <StatusDot
                status="error"
                label={intl.formatMessage(m("databases.home.locked"), { count: locked })}
              />
            ) : null}
            {near > 0 ? (
              <StatusDot
                status="warning"
                label={intl.formatMessage(m("databases.home.near"), { count: near })}
              />
            ) : null}
            {stopped === 0 && locked === 0 && near === 0 && serverItems.length > 0 ? (
              <StatusDot status="ok" label={intl.formatMessage(m("databases.home.fine"))} />
            ) : null}
          </>
        )}
      </CardContent>
    </Card>
  );
}
