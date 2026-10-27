import { useInfiniteQuery, useQuery } from "@tanstack/react-query";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { resourcesKey, useResourceUpdates } from "@/app/screens/resources/queries";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";

export type Zone = Schemas["DnsZone"];
export type ZoneSpec = Schemas["DnsZoneSpec"];
export type ZoneStatus = Schemas["DnsZoneStatus"];
export type ZoneKey = Schemas["DnsZoneKey"];
export type DnsRecord = Schemas["DnsRecord"];
export type RecordSpec = Schemas["DnsRecordSpec"];
export type RecordType = RecordSpec["type"];
export type Finding = Schemas["DnsFinding"];
export type LintRecord = Schemas["DnsLintRecordInput"];
export type ImportPreview = Schemas["DnsImportPreview"];
export type ImportedRecord = Schemas["DnsImportedRecord"];
export type ImportSource = Schemas["PreviewInputBody"]["source"];
export type PreviewBody = Schemas["PreviewInputBody"];
export type DelegationReport = Schemas["DnsDelegationReport"];
export type PropagationReport = Schemas["DnsPropagationReport"];
export type ZoneChange = Schemas["DnsZoneChange"];
export type Settings = Schemas["DnsSettings"];
export type SettingsSpec = Schemas["DnsSettingsSpec"];
export type TemplateRecord = Schemas["DnsTemplateRecord"];
export type Nameservers = Schemas["DnsNameservers"];
export type NameserversSpec = Schemas["DnsNameserversSpec"];
export type Secondary = Schemas["DnsSecondary"];
export type Connection = Schemas["DnsConnection"];
export type Scope = Schemas["Scope"];
export type Algorithm = NonNullable<SettingsSpec["algorithm"]>;
export type TSIGAlgorithm = NonNullable<Schemas["DnsZoneTransfers"]["algorithm"]>;
export type CatalogItem = Schemas["ListedItem"];
export type CatalogItemDetail = Schemas["ItemDetail"];

/** The module's kinds, as the panel names them. */
export const kinds = {
  zone: "dns.zone",
  record: "dns.record",
  nameservers: "dns.nameservers",
  secondary: "dns.secondary",
  connection: "dns.connection",
  settings: "dns.settings",
} as const;

/** The label other modules put on the records they keep for their resources. */
export const ownerLabel = "racksail.com/owner";

/** At most this many records or zones load into a screen, as the generic lists do. */
export const listCap = 20000;

/** Reads every page of a list, up to listCap items. */
async function allPages<T>(
  page: (cursor: string | undefined) => Promise<{ items: T[] | null; next?: string }>,
): Promise<T[]> {
  const items: T[] = [];
  let cursor: string | undefined;
  do {
    const got = await page(cursor);
    items.push(...(got.items ?? []));
    cursor = got.next;
  } while (cursor && items.length < listCap);
  return items.slice(0, listCap);
}

const pageSize = 1000;
const at = (cursor: string | undefined) => (cursor ? { cursor } : {});

export function listZones(api: ApiClient): Promise<Zone[]> {
  return allPages((cursor) =>
    unwrap(api.GET("/api/v1/dns/zones", { params: { query: { limit: pageSize, ...at(cursor) } } })),
  );
}

export function listZoneRecords(api: ApiClient, zone: string): Promise<DnsRecord[]> {
  return allPages((cursor) =>
    unwrap(
      api.GET("/api/v1/dns/records", {
        params: { query: { zone, limit: pageSize, ...at(cursor) } },
      }),
    ),
  );
}

/** Every zone the person can see, kept current as zones change. */
export function useZones() {
  const api = useApi();
  useResourceUpdates(kinds.zone);
  return useQuery({
    queryKey: [...resourcesKey(kinds.zone), "dns", "all"],
    queryFn: () => listZones(api),
  });
}

/** One zone, kept current as it changes. */
export function useZone(id: string) {
  const api = useApi();
  useResourceUpdates(kinds.zone, id);
  return useQuery({
    queryKey: [...resourcesKey(kinds.zone), "dns", "one", id],
    queryFn: () =>
      unwrap(api.GET("/api/v1/dns/zones/{id}", { params: { path: { id } } })) as Promise<Zone>,
  });
}

/** A zone's records, kept current as records change. */
export function useZoneRecords(zone: string) {
  const api = useApi();
  useResourceUpdates(kinds.record);
  return useQuery({
    queryKey: [...resourcesKey(kinds.record), "dns", "zone", zone],
    queryFn: () => listZoneRecords(api, zone),
  });
}

/** The server's DNS settings, which exist once the module first ran, or null before. */
export function useSettings() {
  const api = useApi();
  useResourceUpdates(kinds.settings);
  return useQuery({
    queryKey: [...resourcesKey(kinds.settings), "dns", "server"],
    queryFn: async (): Promise<Settings | null> => {
      const page = await unwrap(
        api.GET("/api/v1/dns/settings", { params: { query: { limit: 1 } } }),
      );
      return page.items[0] ?? null;
    },
  });
}

/** The server's name servers, which exist once they were saved, or null before. */
export function useServerNameservers() {
  const api = useApi();
  useResourceUpdates(kinds.nameservers);
  return useQuery({
    queryKey: [...resourcesKey(kinds.nameservers), "dns", "server"],
    queryFn: async (): Promise<Nameservers | null> => {
      // One being removed may still be listed beside the one after it.
      const page = await unwrap(
        api.GET("/api/v1/dns/nameservers", { params: { query: { limit: 10 } } }),
      );
      return page.items.find((s) => !s.deletedAt) ?? null;
    },
  });
}

/** The secondary name servers that copy the server's zones. */
export function useSecondaries() {
  const api = useApi();
  useResourceUpdates(kinds.secondary);
  return useQuery({
    queryKey: [...resourcesKey(kinds.secondary), "dns", "all"],
    queryFn: () =>
      allPages((cursor) =>
        unwrap(
          api.GET("/api/v1/dns/secondaries", {
            params: { query: { limit: pageSize, ...at(cursor) } },
          }),
        ),
      ),
  });
}

/** The connections to outside DNS services the person can see. */
export function useConnections() {
  const api = useApi();
  useResourceUpdates(kinds.connection);
  return useQuery({
    queryKey: [...resourcesKey(kinds.connection), "dns", "all"],
    queryFn: () =>
      allPages((cursor) =>
        unwrap(
          api.GET("/api/v1/dns/connections", {
            params: { query: { limit: pageSize, ...at(cursor) } },
          }),
        ),
      ),
  });
}

/** How many change sets a page of a zone's history asks for. */
export const historyPage = 25;

/**
 * The change sets that changed a zone or its records, newest first, a page
 * at a time. Each page looks through a share of the panel's change sets, so
 * one can come back short, or empty, and still have another after it.
 */
export function useZoneChanges(zone: string) {
  const api = useApi();
  // A new change set changes the zone's records or settings, whose notices say so.
  useResourceUpdates(kinds.zone, zone);
  useResourceUpdates(kinds.record);
  return useInfiniteQuery({
    queryKey: [...resourcesKey(kinds.zone), "dns", "changes", zone],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/v1/dns/zones/{id}/changes", {
          params: { path: { id: zone }, query: { limit: historyPage, ...at(pageParam) } },
        }),
      ),
    initialPageParam: "",
    getNextPageParam: (last) => last.next || undefined,
  });
}

/** What the linter finds in a zone's records, or in the records the editor shows. */
export async function lintZone(
  api: ApiClient,
  zone: string,
  records: LintRecord[],
  signal?: AbortSignal,
): Promise<Finding[]> {
  const body = await unwrap(
    api.POST("/api/v1/dns/zones/{id}/lint", {
      params: { path: { id: zone } },
      body: { records },
      ...(signal ? { signal } : {}),
    }),
  );
  return body.findings ?? [];
}

export function checkDelegation(api: ApiClient, zone: string): Promise<DelegationReport> {
  return unwrap(api.GET("/api/v1/dns/zones/{id}/delegation", { params: { path: { id: zone } } }));
}

export function checkPropagation(
  api: ApiClient,
  zone: string,
  name: string,
  type: RecordType,
): Promise<PropagationReport> {
  return unwrap(
    api.GET("/api/v1/dns/zones/{id}/propagation", {
      params: { path: { id: zone }, query: { name, type } },
    }),
  );
}

export function previewImport(api: ApiClient, body: PreviewBody): Promise<ImportPreview> {
  return unwrap(api.POST("/api/v1/dns/import/preview", { body }));
}

function changeParams(options: ChangeOptions) {
  return {
    query: options.dryRun ? { dryRun: true } : {},
    header: options.idempotencyKey ? { "Idempotency-Key": options.idempotencyKey } : {},
  };
}

export async function importZone(
  api: ApiClient,
  body: Schemas["ImportZoneInputBody"],
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/dns/zones/import", { params: changeParams(options), body }),
  )) as unknown as ChangeSet;
}

export async function importRecords(
  api: ApiClient,
  zone: string,
  body: Schemas["ImportRecordsInputBody"],
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/dns/zones/{id}/records/import", {
      params: { ...changeParams(options), path: { id: zone } },
      body,
    }),
  )) as unknown as ChangeSet;
}

export async function createReverseZone(
  api: ApiClient,
  body: Schemas["ReverseInputBody"],
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/dns/zones/reverse", { params: changeParams(options), body }),
  )) as unknown as ChangeSet;
}

export async function createZone(
  api: ApiClient,
  body: Schemas["DnsZoneCreateRequest"],
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/dns/zones", { params: changeParams(options), body }),
  )) as unknown as ChangeSet;
}

export async function updateZone(
  api: ApiClient,
  id: string,
  body: Schemas["DnsZoneUpdateRequest"],
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.PUT("/api/v1/dns/zones/{id}", { params: { ...changeParams(options), path: { id } }, body }),
  )) as unknown as ChangeSet;
}

export async function deleteZone(
  api: ApiClient,
  zone: Zone,
  options: ChangeOptions,
): Promise<ChangeSet> {
  const params = changeParams(options);
  return (await unwrap(
    api.DELETE("/api/v1/dns/zones/{id}", {
      params: {
        ...params,
        query: { ...params.query, revision: zone.revision },
        path: { id: zone.id },
      },
    }),
  )) as unknown as ChangeSet;
}

/** The actions a zone has, as the API names them. */
export type ZoneAction = "sign" | "roll_ksk" | "roll_zsk" | "confirm_ds" | "notify" | "sync";

export async function runZoneAction(
  api: ApiClient,
  zone: string,
  action: ZoneAction,
  options: ChangeOptions,
): Promise<ChangeSet> {
  const params = { ...changeParams(options), path: { id: zone } };
  const sent = (() => {
    switch (action) {
      case "sign":
        return api.POST("/api/v1/dns/zones/{id}/actions/sign", { params });
      case "roll_ksk":
        return api.POST("/api/v1/dns/zones/{id}/actions/roll_ksk", { params });
      case "roll_zsk":
        return api.POST("/api/v1/dns/zones/{id}/actions/roll_zsk", { params });
      case "confirm_ds":
        return api.POST("/api/v1/dns/zones/{id}/actions/confirm_ds", { params });
      case "notify":
        return api.POST("/api/v1/dns/zones/{id}/actions/notify", { params });
      case "sync":
        return api.POST("/api/v1/dns/zones/{id}/actions/sync", { params });
    }
  })();
  return (await unwrap(sent)) as unknown as ChangeSet;
}

export async function updateSettings(
  api: ApiClient,
  settings: Settings,
  spec: SettingsSpec,
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.PUT("/api/v1/dns/settings/{id}", {
      params: { ...changeParams(options), path: { id: settings.id } },
      body: { spec, revision: settings.revision },
    }),
  )) as unknown as ChangeSet;
}

export async function createSettings(
  api: ApiClient,
  spec: SettingsSpec,
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/dns/settings", { params: changeParams(options), body: { spec } }),
  )) as unknown as ChangeSet;
}

export async function saveNameservers(
  api: ApiClient,
  current: Nameservers | undefined,
  spec: NameserversSpec,
  options: ChangeOptions,
): Promise<ChangeSet> {
  if (current) {
    return (await unwrap(
      api.PUT("/api/v1/dns/nameservers/{id}", {
        params: { ...changeParams(options), path: { id: current.id } },
        body: { spec, revision: current.revision },
      }),
    )) as unknown as ChangeSet;
  }
  return (await unwrap(
    api.POST("/api/v1/dns/nameservers", { params: changeParams(options), body: { spec } }),
  )) as unknown as ChangeSet;
}

/** The DNS templates the catalogs offer, or the reason there are none. */
export function useTemplates() {
  const api = useApi();
  return useQuery({
    queryKey: ["catalog", "items", "dns-template"],
    queryFn: async () => {
      const body = await unwrap(
        api.GET("/api/v1/catalog/items", { params: { query: { kind: "dns-template" } } }),
      );
      return body.items ?? [];
    },
    retry: false,
  });
}

export function useTemplate(catalog: string, item: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["catalog", "item", catalog, item],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/catalog/items/{catalog}/{item}", { params: { path: { catalog, item } } }),
      ),
    retry: false,
  });
}

export async function installTemplate(
  api: ApiClient,
  body: Schemas["InstallInput"],
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/catalog/install", { params: changeParams(options), body }),
  )) as unknown as ChangeSet;
}

/** Where a zone's file downloads from. */
export function zoneFilePath(zone: string): string {
  return `/api/v1/dns/zones/${encodeURIComponent(zone)}/file`;
}

/** Where an item's icon is served from. */
export function templateIconPath(item: Pick<CatalogItem, "catalog" | "id">): string {
  return `/api/v1/catalog/items/${encodeURIComponent(item.catalog)}/${encodeURIComponent(item.id)}/icon`;
}

/** The accounts the person can see, for choosing who a new zone belongs to. */
export function useAccounts(enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: ["resources", "core.account", "dns", "owners"],
    queryFn: async () => {
      const page = await unwrap(
        api.GET("/api/v1/core/accounts", { params: { query: { limit: 1000 } } }),
      );
      return page.items ?? [];
    },
    enabled,
  });
}
