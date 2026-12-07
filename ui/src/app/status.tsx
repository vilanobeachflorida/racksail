import { useQuery } from "@tanstack/react-query";
import { CircleAlert, CircleCheck } from "lucide-react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { type ApiClient, ApiError, type Schemas, toProblem, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { messages } from "./messages";

type HealthReport = Schemas["HealthReport"];

function isHealthReport(body: unknown): body is HealthReport {
  return (
    typeof body === "object" &&
    body !== null &&
    "status" in body &&
    (body.status === "ok" || body.status === "degraded")
  );
}

/**
 * Asks the panel for its health. A failing check makes the panel answer 503
 * with the report, which is an answer to show rather than an error.
 */
export async function fetchHealth(api: ApiClient): Promise<HealthReport> {
  const { data, error, response } = await api.GET("/api/v1/health");
  if (data) {
    return data;
  }
  if (isHealthReport(error)) {
    return error;
  }
  throw new ApiError(response.status, toProblem(response.status, error));
}

/**
 * The checks that fail, each by its name with why, and how many pass:
 * a list of every check that works would fill the home screen with names
 * that say nothing more.
 */
function HealthChecks({ checks }: { checks: readonly Schemas["Check"][] }) {
  const intl = useIntl();
  const failing = checks.filter((check) => check.status !== "ok");
  const passing = checks.length - failing.length;
  if (checks.length === 0) {
    return null;
  }
  return (
    <>
      {failing.length > 0 ? (
        <ul
          aria-label={intl.formatMessage(messages.statusChecks)}
          className="flex flex-col gap-1 text-danger"
        >
          {failing.map((check) => (
            <li key={check.name}>
              {intl.formatMessage(messages.statusCheckFailing, {
                name: check.name,
                message: check.message ?? "",
              })}
            </li>
          ))}
        </ul>
      ) : null}
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(
          failing.length > 0 ? messages.statusOthersPass : messages.statusAllPass,
          { count: passing },
        )}
      </p>
    </>
  );
}

/** The home card that says whether the panel is working, and its version. */
export function PanelStatus() {
  const intl = useIntl();
  const api = useApi();
  const health = useQuery({ queryKey: ["health"], queryFn: () => fetchHealth(api) });
  const version = useQuery({
    queryKey: ["version"],
    queryFn: () => unwrap(api.GET("/api/v1/version")),
    staleTime: Number.POSITIVE_INFINITY,
  });

  return (
    <Card aria-labelledby="panel-status-title" aria-busy={health.isPending || version.isPending}>
      <CardHeader>
        <CardTitle id="panel-status-title">{intl.formatMessage(messages.statusTitle)}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {health.isPending ? (
          <Skeleton className="h-5 w-48" />
        ) : health.isError ? (
          <p className="flex items-start gap-2 text-danger">
            <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
            {intl.formatMessage(messages.statusUnreachable)}
          </p>
        ) : (
          <>
            <p className="flex items-center gap-2 font-medium">
              {health.data.status === "ok" ? (
                <CircleCheck className="size-4 shrink-0 text-success" aria-hidden="true" />
              ) : (
                <CircleAlert className="size-4 shrink-0 text-warning" aria-hidden="true" />
              )}
              {intl.formatMessage(
                health.data.status === "ok" ? messages.statusOk : messages.statusDegraded,
              )}
            </p>
            <HealthChecks checks={health.data.checks ?? []} />
          </>
        )}
        {version.isPending ? (
          <Skeleton className="h-4 w-36" />
        ) : version.isSuccess ? (
          <div className="flex flex-col gap-0.5 text-muted-foreground">
            <p>
              {intl.formatMessage(messages.statusVersion, {
                version: version.data.version,
                channel: version.data.channel,
              })}
            </p>
            <p className="font-mono text-xs">
              {intl.formatMessage(messages.statusBuild, {
                goVersion: version.data.goVersion,
                os: version.data.os,
                arch: version.data.arch,
              })}
            </p>
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}
