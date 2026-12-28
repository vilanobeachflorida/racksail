import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { type Notice, resourceStream } from "@/app/screens/resources/queries";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { useLiveEvents } from "@/lib/live";

export type ListedItem = Schemas["ListedItem"];
export type Item = Schemas["MarketplaceItem"];
export type Installation = Schemas["MarketplaceInstallation"];
export type Made = Schemas["MarketplaceMade"];
export type Fit = Schemas["MarketplaceFit"];
export type FitCheck = Schemas["MarketplaceFitCheck"];
export type AddonInfo = Schemas["MarketplaceAddonInfo"];
export type ThemePreview = Schemas["MarketplaceThemePreview"];
export type Permissions = Schemas["Permissions"];
export type DataScope = Schemas["DataScope"];
export type Catalog = Schemas["CoreCatalog"];
export type HealthResult = Schemas["HealthResult"];

/** Where an item goes: into an account, or onto the server. */
export type Place = "account" | "server";

/** The kinds of item catalogs offer, in the order the marketplace lists them. */
export const itemKinds = [
  "app",
  "stack",
  "runtime",
  "service",
  "dns-template",
  "automation",
  "tuning-preset",
  "model",
  "theme",
  "addon",
] as const;
export type ItemKind = (typeof itemKinds)[number];

/** A value a recipe asks for when it is installed, as its recipe describes it. */
export interface RecipeInput {
  name: string;
  type:
    | "string"
    | "text"
    | "integer"
    | "boolean"
    | "select"
    | "domain"
    | "email"
    | "password"
    | "secret"
    | "resource";
  label: string;
  description?: string;
  default?: unknown;
  required?: boolean;
  options?: { value: string; label: string }[];
  /** For a resource input, the kind of resource it takes. */
  kind?: string;
  pattern?: string;
  min?: number;
  max?: number;
}

/** A file a recipe downloads, checked against its checksum and maybe a signature. */
export interface RecipeDownload {
  url: string;
  sha256: string;
  size: number;
  signature?: { type: string; url: string; key?: string };
}

/** What the marketplace reads of a recipe, as recipe.schema.json describes it. */
export interface Recipe {
  description?: string;
  homepage?: string;
  source?: string;
  inputs?: RecipeInput[];
  downloads?: RecipeDownload[];
  resources?: { spec?: unknown }[];
  health?: { type: string; target: string; expect?: string; timeoutSeconds?: number }[];
  upgrade?: { strategy?: string; notes?: string };
  uninstall?: { keepData?: boolean; notes?: string };
}

/** The recipe of an item, as its description carries it. */
export function recipeOf(item: Pick<Item, "recipe">): Recipe {
  return (item.recipe ?? {}) as Recipe;
}

/**
 * Whether something a recipe makes is served at the host name an input
 * gives. When that is left empty, the server gives it an address itself.
 */
export function servesAt(recipe: Recipe, input: string): boolean {
  const names = (value: unknown): boolean =>
    typeof value === "object" &&
    value !== null &&
    Object.entries(value).some(
      ([key, v]) => (key === "host" && v === `\${inputs.${input}}`) || names(v),
    );
  return names((recipe.resources ?? []).map((r) => r.spec));
}

const base = "/marketplace";

/** Where the module's screens are. */
export const paths = {
  browse: base,
  item: (catalog: string, item: string) =>
    `${base}/items/${encodeURIComponent(catalog)}/${encodeURIComponent(item)}`,
  install: (catalog: string, item: string) => `${paths.item(catalog, item)}/install`,
  installed: `${base}/installed`,
  installation: (id: string) => `${base}/installed/${encodeURIComponent(id)}`,
  catalogs: `${base}/catalogs`,
};

/** Where an item's icon is served, checked against its catalog's signed index. */
export function iconURL(catalog: string, item: string): string {
  return `/api/v1/catalog/items/${encodeURIComponent(catalog)}/${encodeURIComponent(item)}/icon`;
}

/** The queries of the module start with this. */
export const marketplaceKey = ["marketplace"] as const;

/** How long notices settle before what they touched loads again. */
const settle = 250;

/**
 * Loads the queries under key again when resources of the given kinds
 * change, after a moment so a burst of writes loads once.
 */
function useReloadOn(kinds: readonly string[], key: QueryKey) {
  const queryClient = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(
    () => () => {
      if (timer.current) {
        clearTimeout(timer.current);
      }
    },
    [],
  );
  const reload = () => {
    if (timer.current) {
      return;
    }
    timer.current = setTimeout(() => {
      timer.current = null;
      void queryClient.invalidateQueries({ queryKey: key });
    }, settle);
  };
  useLiveEvents<Notice>(
    resourceStream,
    ["notice"],
    (event) => {
      if (kinds.includes(event.data.kind)) {
        reload();
      }
    },
    reload,
  );
}

const installationKinds = ["core.installation", "core.server_installation"] as const;
const madeKinds = ["core.addon", "core.account_addon", "core.theme"] as const;

/** What every catalog that is on offers, broken and unmaintained items too when hidden is set. */
export function useItems(hidden = false) {
  const api = useApi();
  useReloadOn(["core.catalog"], [...marketplaceKey, "items"]);
  return useQuery({
    queryKey: [...marketplaceKey, "items", hidden],
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/catalog/items", { params: { query: { hidden } } }))).items ??
      [],
  });
}

/** An item as the marketplace describes it before it is installed, with its fit checked for place. */
export function useItem(catalog: string, item: string, place?: Place, enabled = true) {
  const api = useApi();
  useReloadOn(["core.catalog", ...installationKinds], [...marketplaceKey, "item", catalog, item]);
  return useQuery({
    queryKey: [...marketplaceKey, "item", catalog, item, place ?? ""],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/marketplace/items/{catalog}/{item}", {
          params: { path: { catalog, item }, query: place ? { place } : {} },
        }),
      ),
    enabled,
  });
}

/** What is installed that the person may see, of an account or an item when asked. */
export function useInstallations(query: { account?: string; item?: string } = {}) {
  const api = useApi();
  useReloadOn(
    ["core.catalog", ...installationKinds, ...madeKinds],
    [...marketplaceKey, "installations"],
  );
  return useQuery({
    queryKey: [...marketplaceKey, "installations", query],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/marketplace/installations", {
            params: {
              query: {
                ...(query.account ? { account: query.account } : {}),
                ...(query.item ? { item: query.item } : {}),
              },
            },
          }),
        )
      ).installations ?? [],
  });
}

/** One installation, with what its catalog says of it now. */
export function useInstallation(id: string) {
  const api = useApi();
  useReloadOn(
    ["core.catalog", ...installationKinds, ...madeKinds],
    [...marketplaceKey, "installations"],
  );
  return useQuery({
    queryKey: [...marketplaceKey, "installations", "one", id],
    queryFn: () =>
      unwrap(api.GET("/api/v1/marketplace/installations/{id}", { params: { path: { id } } })),
  });
}

/** The catalogs the panel offers items from, when the person may see them. */
export function useCatalogs(enabled = true) {
  const api = useApi();
  useReloadOn(["core.catalog"], [...marketplaceKey, "catalogs"]);
  return useQuery({
    queryKey: [...marketplaceKey, "catalogs"],
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/core/catalogs", { params: { query: { limit: 1000 } } })))
        .items ?? [],
    enabled,
  });
}

/** The accounts the person may install into, by ID, with their names. */
export function useAccounts(enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [...marketplaceKey, "accounts"],
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/core/accounts", { params: { query: { limit: 1000 } } })))
        .items ?? [],
    enabled,
  });
}

/** How a change is sent: as a dry run that returns its preview, or applied. */
export interface Send {
  dryRun?: boolean;
  idempotencyKey?: string;
}

function headers(send: Send) {
  return send.idempotencyKey ? { "Idempotency-Key": send.idempotencyKey } : {};
}

/** Installs an item that isn't an add-on, through the catalog's own operation. */
export function installItem(
  api: ApiClient,
  body: {
    catalog: string;
    item: string;
    scope: { level: Place; id?: string };
    inputs: Record<string, unknown>;
    acceptLicense?: boolean;
  },
  send: Send,
): Promise<ChangeSet> {
  return unwrap(
    api.POST("/api/v1/catalog/install", {
      params: { query: { dryRun: send.dryRun ?? false }, header: headers(send) },
      body,
    }),
  ) as Promise<ChangeSet>;
}

/** Installs an add-on with the permissions approved for it. */
export function installAddon(
  api: ApiClient,
  body: {
    catalog: string;
    item: string;
    scope: { level: Place; id?: string };
    approved: Permissions;
    acceptLicense?: boolean;
  },
  send: Send,
): Promise<ChangeSet> {
  return unwrap(
    api.POST("/api/v1/marketplace/addons", {
      params: { query: { dryRun: send.dryRun ?? false }, header: headers(send) },
      body,
    }),
  ) as Promise<ChangeSet>;
}

/** Moves an installation to the version its catalog offers now. */
export function upgradeItem(
  api: ApiClient,
  id: string,
  body: { acceptLicense?: boolean },
  send: Send,
): Promise<ChangeSet> {
  return unwrap(
    api.POST("/api/v1/catalog/installations/{id}/upgrade", {
      params: { path: { id }, query: { dryRun: send.dryRun ?? false }, header: headers(send) },
      body,
    }),
  ) as Promise<ChangeSet>;
}

/** Moves an add-on to the version its catalog offers now, with what it asks for approved. */
export function upgradeAddon(
  api: ApiClient,
  id: string,
  body: { approved?: Permissions; acceptLicense?: boolean },
  send: Send,
): Promise<ChangeSet> {
  return unwrap(
    api.POST("/api/v1/marketplace/addons/{id}/upgrade", {
      params: { path: { id }, query: { dryRun: send.dryRun ?? false }, header: headers(send) },
      body,
    }),
  ) as Promise<ChangeSet>;
}

/** Removes what an installation made, keeping what holds data when keepData is set. */
export function uninstallItem(
  api: ApiClient,
  id: string,
  keepData: boolean,
  send: Send,
): Promise<ChangeSet> {
  return unwrap(
    api.POST("/api/v1/catalog/installations/{id}/uninstall", {
      params: { path: { id }, query: { dryRun: send.dryRun ?? false }, header: headers(send) },
      body: { keepData },
    }),
  ) as Promise<ChangeSet>;
}

/** Whether an installed item needs someone: it doesn't work, or its catalog flags it. */
export function needsAttention(i: Installation): boolean {
  return (
    i.phase === "degraded" || i.phase === "failed" || Boolean(i.broken) || Boolean(i.unmaintained)
  );
}

/** The ID of the installation an install's change set creates, its first change. */
export function installationOf(cs: ChangeSet): string | undefined {
  return cs.changes?.find((c) => c.op === "create" && c.kind.endsWith("installation"))?.id;
}
