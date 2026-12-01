import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { useResourceUpdates } from "@/app/settings/live";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { builderKey, building, recipeStatus, useRecipes } from "../api";
import { m } from "../messages";

/**
 * The home screen's view of builds: what is building and what failed. The
 * home screen shows a module's card as it is, so the card has its own
 * frame and title.
 */
export default function BuildsCard() {
  const intl = useIntl();
  return (
    <Card aria-labelledby="builder-card" className="h-full">
      <CardHeader>
        <CardTitle id="builder-card">{intl.formatMessage(m("builder.card.title"))}</CardTitle>
      </CardHeader>
      <CardContent>
        <Builds />
      </CardContent>
    </Card>
  );
}

function Builds() {
  const intl = useIntl();
  const recipes = useRecipes();
  useResourceUpdates(["builder.recipe"], [builderKey]);
  if (recipes.isPending) {
    return <Skeleton className="h-20" />;
  }
  if (recipes.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("builder.builds.failed"))}
        error={recipes.error}
        onRetry={() => void recipes.refetch()}
      />
    );
  }
  const all = recipes.data;
  const running = all.filter(building);
  const failed = all.filter((r) => recipeStatus(r) === "error" || recipeStatus(r) === "warning");
  return (
    <div className="flex flex-col gap-3 text-sm">
      <p>{intl.formatMessage(m("builder.card.summary"), { count: all.length })}</p>
      {running.length > 0 ? (
        <StatusDot
          status="pending"
          label={intl.formatMessage(m("builder.card.building"), { count: running.length })}
        />
      ) : null}
      {failed.length > 0 ? (
        <StatusDot
          status="error"
          label={intl.formatMessage(m("builder.card.failed"), { count: failed.length })}
        />
      ) : null}
      {running.length === 0 && failed.length === 0 && all.length > 0 ? (
        <StatusDot status="ok" label={intl.formatMessage(m("builder.card.ready"))} />
      ) : null}
      <Link to="/builder" className="text-primary underline-offset-4 hover:underline">
        {intl.formatMessage(m("builder.card.open"))}
      </Link>
    </div>
  );
}
