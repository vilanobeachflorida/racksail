import { Link } from "@tanstack/react-router";
import { Hammer } from "lucide-react";
import { useIntl } from "react-intl";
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
import { useApi } from "@/lib/api/context";
import type { ResourceContext } from "@/modules/types";
import {
  builderKey,
  building,
  createRecipe,
  recipeStatus,
  recipesFor,
  useBundle,
  useRecipes,
} from "../api";
import { withBuilderMessages } from "../catalog";
import { ChangeDialog, useChange } from "../change";
import { shortHash } from "../editor";
import { m } from "../messages";
import { usePhaseLabel } from "../status";

/**
 * A build no recipe here makes: what the registry has of it, with a way
 * to make the recipe that installs it, after a preview.
 */
function OrphanBuild({ hash }: { hash: string }) {
  const intl = useIntl();
  const api = useApi();
  const bundle = useBundle(hash);
  const change = useChange();
  const recipe = bundle.data?.registry?.recipe;
  const reason = bundle.data?.registry?.reason;
  let description = intl.formatMessage(m("builder.site.orphanHelp"), {
    hash: shortHash(hash),
  });
  if (recipe) {
    description = intl.formatMessage(m("builder.site.registry"), {
      hash: shortHash(hash),
      name: intl.formatMessage(m("builder.recipe.name"), {
        runtime: intl.formatMessage(m(`builder.runtime.${recipe.runtime}`)),
        version: recipe.version,
      }),
      extensions: intl.formatList(
        (recipe.extensions ?? []).map((e) => e.name),
        { type: "conjunction" },
      ),
      count: (recipe.extensions ?? []).length,
    });
  } else if (reason) {
    description = intl.formatMessage(m("builder.site.registryReason"), {
      hash: shortHash(hash),
      reason,
    });
  }
  return (
    <>
      <EmptyState
        icon={Hammer}
        title={intl.formatMessage(m("builder.site.orphan"))}
        description={description}
        action={
          recipe ? (
            <Button
              aria-haspopup="dialog"
              disabled={change.busy}
              onClick={() => void change.preview(createRecipe(api, recipe))}
            >
              {intl.formatMessage(m("builder.site.registryMake"))}
            </Button>
          ) : undefined
        }
      />
      <ChangeDialog change={change} />
    </>
  );
}

/** The recipe hash of the build a site's runtime names, if any. */
export function siteBuild(resource: ResourceContext["resource"]): string | undefined {
  const spec = resource.spec as { runtime?: { build?: unknown } } | undefined;
  const build = spec?.runtime?.build;
  return typeof build === "string" && build !== "" ? build : undefined;
}

/**
 * A site's runtime builds: the recipe whose build the site names in its
 * runtime settings, or that its module asked the builder for, what is in
 * use and how its latest build went.
 */
function SiteRuntimeTab({ resource }: ResourceContext) {
  const intl = useIntl();
  const phase = usePhaseLabel();
  const recipes = useRecipes();
  useResourceUpdates(["builder.recipe"], [builderKey]);
  if (recipes.isPending) {
    return <Skeleton className="h-32" />;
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
  const build = siteBuild(resource);
  const own = recipesFor(recipes.data, resource.id);
  const named = build
    ? recipes.data.filter(
        (r) =>
          !own.includes(r) &&
          (r.status?.hash === build ||
            r.status?.active?.hash === build ||
            r.status?.previous?.hash === build),
      )
    : [];
  const shown = [...own, ...named];
  if (shown.length === 0) {
    return build ? (
      <OrphanBuild hash={build} />
    ) : (
      <EmptyState
        icon={Hammer}
        title={intl.formatMessage(m("builder.site.none"))}
        description={intl.formatMessage(m("builder.site.noneHelp"))}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      {shown.map((r) => (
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
                    names: intl.formatList(
                      (r.spec.extensions ?? []).map((e) => e.name),
                      { type: "conjunction" },
                    ),
                  })
                : intl.formatMessage(m("builder.builds.noExtensions"))}
            </p>
            {own.includes(r) ? (
              <>
                {r.status?.active ? (
                  <p>
                    {intl.formatMessage(m("builder.site.inUse"), {
                      hash: shortHash(r.status.active.hash),
                    })}
                  </p>
                ) : null}
                {r.status?.switchFailed ? (
                  <p>
                    {intl.formatMessage(m("builder.site.switchFailed"), {
                      message: r.status.switchFailed.message,
                    })}
                  </p>
                ) : null}
                <p className="text-muted-foreground">
                  {intl.formatMessage(m("builder.site.extensionsHere"))}
                </p>
              </>
            ) : (
              <>
                <p>
                  {intl.formatMessage(m("builder.site.inUse"), {
                    hash: shortHash(build ?? ""),
                  })}
                </p>
                <p className="text-muted-foreground">
                  {r.status?.hash === build
                    ? intl.formatMessage(m("builder.site.named"))
                    : intl.formatMessage(m("builder.site.newer"), {
                        hash: shortHash(r.status?.hash ?? ""),
                      })}
                </p>
              </>
            )}
            <div className="flex flex-wrap gap-2">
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

export default withBuilderMessages(SiteRuntimeTab);
