import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Gauge } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useSuggestions } from "./api";
import { paths } from "./links";
import { m } from "./m";

/** The first page of comparisons, which the card counts: the home screen loads no more. */
const page = 1000;

/**
 * Performance at a glance on the home screen: how many suggestions there
 * are, how many are worth doing soon, and the changes that measured worse
 * and wait for a decision.
 */
export default function PerformanceCard() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const suggestions = useSuggestions();
  const comparisons = useQuery({
    queryKey: ["performance", "measured", "home", "comparisons"],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/performance/comparisons", { params: { query: { limit: page } } }),
        )
      ).items ?? [],
    enabled: allowed("performance.comparison.read"),
  });
  const list = suggestions.data ?? [];
  const high = list.filter((s) => s.severity === "high").length;
  const worse = (comparisons.data ?? []).filter(
    (c) => !c.deletedAt && c.status?.waiting && !c.spec.rolledBack && !c.spec.kept,
  ).length;
  return (
    <Card aria-labelledby="performance-card" className="h-full">
      <CardHeader>
        <CardTitle id="performance-card" className="flex items-center gap-2">
          <Gauge className="size-4" aria-hidden="true" />
          <Link to={paths.overview} className="hover:underline">
            {intl.formatMessage(m("performance.home.title"))}
          </Link>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        {suggestions.isPending ? (
          <Skeleton className="h-12 w-full" />
        ) : suggestions.isError || comparisons.isError ? (
          <ErrorState
            title={intl.formatMessage(m("performance.home.failed"))}
            error={suggestions.error ?? comparisons.error}
            onRetry={() => {
              void suggestions.refetch();
              if (comparisons.isError) {
                void comparisons.refetch();
              }
            }}
          />
        ) : (
          <>
            <p>
              <Link to={paths.suggestions} className="hover:underline">
                {intl.formatMessage(m("performance.home.summary"), { count: list.length })}
              </Link>
            </p>
            {high > 0 ? (
              <StatusDot
                status="warning"
                label={intl.formatMessage(m("performance.home.high"), { count: high })}
              />
            ) : null}
            {worse > 0 ? (
              <StatusDot
                status="error"
                label={intl.formatMessage(m("performance.home.worse"), { count: worse })}
              />
            ) : null}
            {high === 0 && worse === 0 ? (
              <StatusDot status="ok" label={intl.formatMessage(m("performance.home.fine"))} />
            ) : null}
          </>
        )}
      </CardContent>
    </Card>
  );
}
