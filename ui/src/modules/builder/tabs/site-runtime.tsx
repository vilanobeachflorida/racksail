import { Link } from "@tanstack/react-router";
import { Hammer } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceUpdates } from "@/app/settings/live";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import type { ResourceContext } from "@/modules/types";
import { builderKey, building, recipeStatus, recipesFor, useRecipes } from "../api";
import { shortHash } from "../editor";
import { m } from "../messages";
import { usePhaseLabel } from "../status";

/**
 * A site's runtime builds: the recipe the web module asked the builder for,
 * what is in use, and where to change its extensions, which builds the new
 * recipe and switches the site to it once it is ready.
 */
export default function SiteRuntimeTab({ resource }: ResourceContext) {
  const intl = useIntl();
  const allowed = usePermission();
  const phase = usePhaseLabel();
  const recipes = useRecipes();
  useResourceUpdates(["builder.recipe"], [builderKey]);
  if (recipes.isPending) {
    return <Skeleton className="h-32" />;
  }
  if (recipes.isError) {
    return (
      <ErrorState title={intl.formatMessage(m("builder.builds.failed"))} error={recipes.error} />
    );
  }
  const own = recipesFor(recipes.data, resource.id);
  if (own.length === 0) {
    return (
      <EmptyState
        icon={Hammer}
        title={intl.formatMessage(m("builder.site.none"))}
        description={intl.formatMessage(m("builder.site.noneHelp"))}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      {own.map((r) => (
        <Card key={r.id}>
          <CardHeader>
            <CardTitle>
              {intl.formatMessage(m("builder.recipe.name"), {
                runtime: intl.formatMessage(m(`builder.runtime.${r.spec.runtime}`)),
                version: r.spec.version,
              })}
            </CardTitle>
            <CardDescription>
              <StatusDot
                status={recipeStatus(r)}
                label={
                  building(r)
                    ? intl.formatMessage(m("builder.recipe.building"))
                    : phase(r.status?.phase)
                }
              />
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3 text-sm">
            <p>
              {(r.spec.extensions ?? []).length > 0
                ? intl.formatMessage(m("builder.site.extensions"), {
                    names: (r.spec.extensions ?? []).map((e) => e.name).join(", "),
                  })
                : intl.formatMessage(m("builder.builds.noExtensions"))}
            </p>
            {r.status?.active ? (
              <p>
                {intl.formatMessage(m("builder.site.inUse"), {
                  hash: shortHash(r.status.active.hash),
                })}
              </p>
            ) : null}
            <div className="flex flex-wrap gap-2">
              {allowed("builder.recipe.update") ? (
                <Button asChild>
                  <Link to={`/builder/recipes/${r.id}/edit`}>
                    {intl.formatMessage(m("builder.site.change"))}
                  </Link>
                </Button>
              ) : null}
              <Button asChild variant="outline">
                <Link to={`/builder/recipes/${r.id}`}>
                  {intl.formatMessage(m("builder.site.open"))}
                </Link>
              </Button>
            </div>
          </CardContent>
        </Card>
      ))}
    </div>
  );
}
