import { useQuery } from "@tanstack/react-query";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import type { RecipeSpec } from "./editor";

export type Recipe = Schemas["BuilderRecipe"];
export type Cache = Schemas["BuilderCache"];
export type CacheSpec = Schemas["BuilderCacheSpec"];
export type Bundle = Schemas["BuilderBundleInfo"];

/** Every query of the builder's screens starts with this, so a change reloads them all. */
export const builderKey = ["builder"] as const;

/** Sends a change: its preview when dryRun is true, applied otherwise. */
export type ChangeRequest = (dryRun: boolean) => Promise<ChangeSet>;

const change = (dryRun: boolean) => ({ query: { dryRun } });

/** An answer that is a change set, as the panel's own type for it. */
const asChange = (answer: Promise<unknown>) => answer as Promise<ChangeSet>;

/** Every recipe the person can see. */
export function useRecipes() {
  const api = useApi();
  return useQuery({
    queryKey: [...builderKey, "recipes"],
    queryFn: async () => {
      const out: Recipe[] = [];
      let cursor: string | undefined;
      do {
        const page = await unwrap(
          api.GET("/api/v1/builder/recipes", {
            params: { query: { limit: 1000, ...(cursor ? { cursor } : {}) } },
          }),
        );
        out.push(...(page.items ?? []));
        cursor = page.next || undefined;
      } while (cursor && out.length < 5000);
      return out;
    },
  });
}

export function useRecipe(id: string | undefined) {
  const api = useApi();
  return useQuery({
    queryKey: [...builderKey, "recipe", id],
    queryFn: () =>
      unwrap(api.GET("/api/v1/builder/recipes/{id}", { params: { path: { id: id ?? "" } } })),
    enabled: id !== undefined,
  });
}

/** What can be built, for the form; static while the panel runs. */
export function useOffers(account?: string) {
  const api = useApi();
  return useQuery({
    queryKey: [...builderKey, "offers", account ?? ""],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/builder/offers", { params: { query: account ? { account } : {} } }),
        )
      ).runtimes ?? [],
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** The cache's settings, or null while it has none of its own. */
export function useCache() {
  const api = useApi();
  return useQuery({
    queryKey: [...builderKey, "cache"],
    queryFn: async (): Promise<Cache | null> => {
      const page = await unwrap(
        api.GET("/api/v1/builder/caches", { params: { query: { limit: 1 } } }),
      );
      return page.items?.[0] ?? null;
    },
  });
}

/** The build of a recipe hash. */
export function useBundle(hash: string | undefined) {
  const api = useApi();
  return useQuery({
    queryKey: [...builderKey, "bundle", hash],
    queryFn: () =>
      unwrap(api.GET("/api/v1/builder/bundles/{hash}", { params: { path: { hash: hash ?? "" } } })),
    enabled: hash !== undefined && hash !== "",
  });
}

export const createRecipe =
  (api: ApiClient, spec: RecipeSpec, id?: string): ChangeRequest =>
  (dryRun) =>
    asChange(
      unwrap(
        api.POST("/api/v1/builder/recipes", {
          params: change(dryRun),
          body: { spec, ...(id ? { id } : {}) },
        }),
      ),
    );

export const updateRecipe =
  (api: ApiClient, recipe: Recipe, spec: RecipeSpec): ChangeRequest =>
  (dryRun) =>
    asChange(
      unwrap(
        api.PUT("/api/v1/builder/recipes/{id}", {
          params: { path: { id: recipe.id }, ...change(dryRun) },
          body: { spec, revision: recipe.revision },
        }),
      ),
    );

export const deleteRecipe =
  (api: ApiClient, id: string): ChangeRequest =>
  (dryRun) =>
    asChange(
      unwrap(
        api.DELETE("/api/v1/builder/recipes/{id}", { params: { path: { id }, ...change(dryRun) } }),
      ),
    );

export const rebuildRecipe =
  (api: ApiClient, id: string): ChangeRequest =>
  (dryRun) =>
    asChange(
      unwrap(
        api.POST("/api/v1/builder/recipes/{id}/actions/rebuild", {
          params: { path: { id }, ...change(dryRun) },
          body: {},
        }),
      ),
    );

export const rollbackRecipe =
  (api: ApiClient, id: string): ChangeRequest =>
  (dryRun) =>
    asChange(
      unwrap(
        api.POST("/api/v1/builder/recipes/{id}/actions/rollback", {
          params: { path: { id }, ...change(dryRun) },
        }),
      ),
    );

export const saveCache =
  (api: ApiClient, cache: Cache | null, spec: CacheSpec): ChangeRequest =>
  (dryRun) =>
    asChange(
      cache
        ? unwrap(
            api.PUT("/api/v1/builder/caches/{id}", {
              params: { path: { id: cache.id }, ...change(dryRun) },
              body: { spec, revision: cache.revision },
            }),
          )
        : unwrap(api.POST("/api/v1/builder/caches", { params: change(dryRun), body: { spec } })),
    );

export const cleanCache =
  (api: ApiClient, id: string, all: boolean): ChangeRequest =>
  (dryRun) =>
    asChange(
      unwrap(
        api.POST("/api/v1/builder/caches/{id}/actions/clean", {
          params: { path: { id }, ...change(dryRun) },
          body: { all },
        }),
      ),
    );

/** The resource of another module a recipe was made for, such as a site, if any. */
export const ownerOf = (r: Pick<Recipe, "labels">): string | undefined =>
  r.labels?.["racksail.com/owner"] || undefined;

/** The recipes made for a resource of another module, such as a site's PHP. */
export function recipesFor(recipes: readonly Recipe[], owner: string): Recipe[] {
  return recipes.filter((r) => ownerOf(r) === owner);
}

/** How a recipe's state shows as a status dot. */
export function recipeStatus(r: Recipe): "ok" | "warning" | "error" | "pending" | "unknown" {
  switch (r.status?.phase) {
    case "ready":
      return "ok";
    case "degraded":
      return "warning";
    case "failed":
      return "error";
    case "pending":
    case "applying":
    case "deleting":
      return "pending";
  }
  return "unknown";
}

/** Whether a recipe's latest build is still to come or going. */
export const building = (r: Recipe) =>
  r.status?.build?.state === "queued" ||
  r.status?.build?.state === "waiting" ||
  r.status?.build?.state === "running";
