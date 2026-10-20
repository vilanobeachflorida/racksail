import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { usePageTitle } from "@/app/page-title";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { ownerOf, updateRecipe, useOffers, useRecipe } from "../api";
import { withBuilderMessages } from "../catalog";
import { ChangeDialog, useChange } from "../change";
import { type Draft, draftOf, sameBuild, specOf } from "../editor";
import { RecipeForm } from "../form";
import { m } from "../messages";
import { useOwnerPath } from "../owner";

/**
 * A recipe's build settings, changed: the preview says what the new build
 * downloads or compiles, and the recipe switches to it once it is ready,
 * restarting what runs on it.
 */
function EditBuildScreen() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const { recipeId } = useParams({ strict: false }) as { recipeId: string };
  const recipe = useRecipe(recipeId);
  const account = recipe.data?.scope.level === "account" ? recipe.data.scope.id : undefined;
  const offers = useOffers(account);
  const [draft, setDraft] = useState<Draft | null>(null);
  const change = useChange({
    onApplied: () => void navigate({ to: `/builder/recipes/${recipeId}` }),
  });
  usePageTitle(intl.formatMessage(m("builder.edit.title")));
  useEffect(() => {
    if (recipe.data && draft === null) {
      setDraft(draftOf(recipe.data.spec));
    }
  }, [recipe.data, draft]);
  const failed = recipe.error ?? offers.error;
  const owner = recipe.data ? ownerOf(recipe.data) : undefined;
  const ownerPath = useOwnerPath(owner);
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("builder.edit.title"))}</h1>
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("builder.edit.intro"))}
        </p>
      </header>
      {failed ? (
        <ErrorState
          title={intl.formatMessage(m("builder.recipe.failed"))}
          error={failed}
          onRetry={() => {
            void recipe.refetch();
            void offers.refetch();
          }}
        />
      ) : owner ? (
        <Alert tone="info" title={intl.formatMessage(m("builder.recipe.owned"), { owner })}>
          <p>{intl.formatMessage(m("builder.edit.owned"))}</p>
          {ownerPath ? (
            <Link to={ownerPath} className="text-primary underline-offset-4 hover:underline">
              {intl.formatMessage(m("builder.recipe.ownerLink"), { owner })}
            </Link>
          ) : null}
        </Alert>
      ) : !recipe.data || !offers.data || !draft ? (
        <div className="flex flex-col gap-3" aria-busy="true">
          <Skeleton className="h-32" />
          <Skeleton className="h-64" />
        </div>
      ) : (
        <>
          {(recipe.data.spec.restart ?? []).length > 0 ? (
            <Alert tone="info">
              {intl.formatMessage(m("builder.edit.restarts"), {
                units: intl.formatList(recipe.data.spec.restart ?? [], { type: "conjunction" }),
              })}
            </Alert>
          ) : null}
          <RecipeForm
            offers={offers.data}
            draft={draft}
            onChange={setDraft}
            lockRuntime
            busy={change.busy}
            submitLabel={intl.formatMessage(m("builder.edit.preview"))}
            onSubmit={() => {
              const current = recipe.data;
              const spec = specOf(draft, current.spec);
              if (sameBuild(spec, current.spec)) {
                void navigate({ to: `/builder/recipes/${recipeId}` });
                return;
              }
              void change.preview(updateRecipe(api, current, spec));
            }}
          />
        </>
      )}
      <ChangeDialog change={change} />
    </div>
  );
}

export default withBuilderMessages(EditBuildScreen);
