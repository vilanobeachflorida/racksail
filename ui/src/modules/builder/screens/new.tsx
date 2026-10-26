import { useNavigate } from "@tanstack/react-router";
import { useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { createRecipe, useOffers } from "../api";
import { withBuilderMessages } from "../catalog";
import { ChangeDialog, useChange } from "../change";
import { type Draft, newDraft, specOf } from "../editor";
import { RecipeForm } from "../form";
import { m } from "../messages";

/** The id of the recipe a change set created, to go to once it is applied. */
function created(cs: ChangeSet): string | undefined {
  return cs.changes?.find((c) => c.kind === "builder.recipe" && c.op === "create")?.id;
}

/** A new build recipe. */
function NewBuildScreen() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const offers = useOffers();
  const [draft, setDraft] = useState<Draft | null>(null);
  const change = useChange({
    onApplied: (cs) => {
      const id = created(cs);
      void navigate({ to: id ? `/builder/recipes/${id}` : "/builder" });
    },
  });
  useEffect(() => {
    if (offers.data && draft === null) {
      setDraft(newDraft(offers.data));
    }
  }, [offers.data, draft]);
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("builder.new.title"))}</h1>
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("builder.new.intro"))}
        </p>
      </header>
      {offers.isError ? (
        <ErrorState
          title={intl.formatMessage(m("builder.offers.failed"))}
          error={offers.error}
          onRetry={() => void offers.refetch()}
        />
      ) : !offers.data || !draft ? (
        <div className="flex flex-col gap-3" aria-busy="true">
          <Skeleton className="h-32" />
          <Skeleton className="h-64" />
        </div>
      ) : (
        <RecipeForm
          offers={offers.data}
          draft={draft}
          onChange={setDraft}
          busy={change.busy}
          submitLabel={intl.formatMessage(m("builder.new.preview"))}
          onSubmit={() => void change.preview(createRecipe(api, specOf(draft)))}
        />
      )}
      <ChangeDialog change={change} />
    </div>
  );
}

export default withBuilderMessages(NewBuildScreen);
