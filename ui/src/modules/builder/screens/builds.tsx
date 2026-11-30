import { Link } from "@tanstack/react-router";
import { Hammer, Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { useResourceUpdates } from "@/app/settings/live";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { builderKey, building, type Recipe, recipeStatus, useRecipes } from "../api";
import { withBuilderMessages } from "../catalog";
import { shortHash } from "../editor";
import { m } from "../messages";
import { usePhaseLabel } from "../status";

/** Every build recipe, with the state of its build. */
function BuildsScreen() {
  const intl = useIntl();
  const recipes = useRecipes();
  useResourceUpdates(["builder.recipe"], [builderKey]);
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(m("builder.builds.title"))}
          </h1>
          <p className="max-w-2xl text-muted-foreground text-sm">
            {intl.formatMessage(m("builder.builds.intro"))}
          </p>
        </div>
        {/* With no builds, starting one is the empty list's one step. */}
        {recipes.isError || (recipes.data?.length ?? 0) > 0 ? (
          <Button asChild>
            <Link to="/builder/new">
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("builder.builds.new"))}
            </Link>
          </Button>
        ) : null}
      </header>
      {recipes.isPending ? (
        <div className="flex flex-col gap-2" aria-busy="true">
          <Skeleton className="h-10" />
          <Skeleton className="h-10" />
          <Skeleton className="h-10" />
        </div>
      ) : recipes.isError ? (
        <ErrorState
          title={intl.formatMessage(m("builder.builds.failed"))}
          error={recipes.error}
          onRetry={() => void recipes.refetch()}
        />
      ) : recipes.data.length === 0 ? (
        <EmptyState
          icon={Hammer}
          title={intl.formatMessage(m("builder.builds.empty"))}
          description={intl.formatMessage(m("builder.builds.emptyHelp"))}
          action={
            <Button asChild>
              <Link to="/builder/new">{intl.formatMessage(m("builder.builds.new"))}</Link>
            </Button>
          }
        />
      ) : (
        <RecipeTable recipes={recipes.data} />
      )}
    </div>
  );
}

function RecipeTable({ recipes }: { recipes: Recipe[] }) {
  const intl = useIntl();
  const f = useFormat();
  const phase = usePhaseLabel();
  return (
    <Table aria-label={intl.formatMessage(m("builder.builds.title"))}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("builder.builds.recipe"))}</TableHead>
          <TableHead>{intl.formatMessage(m("builder.builds.extensions"))}</TableHead>
          <TableHead>{intl.formatMessage(m("builder.builds.hash"))}</TableHead>
          <TableHead>{intl.formatMessage(m("builder.builds.state"))}</TableHead>
          <TableHead>{intl.formatMessage(m("builder.builds.inUse"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {recipes.map((r) => {
          const extensions = r.spec.extensions ?? [];
          return (
            <TableRow key={r.id}>
              <TableCell>
                <Link
                  to={`/builder/recipes/${r.id}`}
                  className="font-medium text-primary underline-offset-4 hover:underline"
                >
                  {intl.formatMessage(m("builder.recipe.name"), {
                    runtime: intl.formatMessage(m(`builder.runtime.${r.spec.runtime}`)),
                    version: r.spec.version,
                  })}
                </Link>
                {r.status?.endOfLife ? (
                  <Badge variant="warning" className="ms-2">
                    {intl.formatMessage(m("builder.recipe.eol"))}
                  </Badge>
                ) : null}
                {r.labels?.["racksail.com/owner"] ? (
                  <p className="text-muted-foreground text-xs">
                    {intl.formatMessage(m("builder.builds.for"), {
                      owner: r.labels["racksail.com/owner"],
                    })}
                  </p>
                ) : null}
              </TableCell>
              <TableCell className="max-w-72 truncate">
                <span translate="no" className="font-mono text-xs">
                  {extensions.length > 0
                    ? extensions
                        .map((e) => (e.version ? `${e.name} ${e.version}` : e.name))
                        .join(", ")
                    : intl.formatMessage(m("builder.builds.noExtensions"))}
                </span>
              </TableCell>
              <TableCell>
                <code className="font-mono text-xs" translate="no">
                  {shortHash(r.status?.hash)}
                </code>
              </TableCell>
              <TableCell>
                <StatusDot
                  status={recipeStatus(r)}
                  label={
                    building(r)
                      ? intl.formatMessage(m("builder.recipe.building"))
                      : phase(r.status?.phase)
                  }
                />
              </TableCell>
              <TableCell>
                {r.status?.active?.since
                  ? intl.formatMessage(m("builder.builds.since"), {
                      when: f.relative(new Date(r.status.active.since)),
                    })
                  : intl.formatMessage(m("builder.builds.notYet"))}
              </TableCell>
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

export default withBuilderMessages(BuildsScreen);
