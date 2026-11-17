import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";

/*
 * What the module's screens read besides the generic operations of its
 * kinds: findings, the quarantine, scans' runs, integrity monitoring's
 * report and the engines scans look with.
 */

export type Finding = Schemas["SecurityFinding"];
export type QuarantinedFile = Schemas["SecurityQuarantinedFile"];
export type Run = Schemas["SecurityRun"];
export type IntegrityReport = Schemas["SecurityIntegrityReport"];
export type FileChange = Schemas["SecurityFileChange"];
export type Engines = Schemas["SecurityEngines"];
export type FindingState = Finding["state"];

/** Where the module's screens are. */
export const base = "/security";

const key = ["security"] as const;

/** How many rows a page of a list holds. */
export const pageSize = 100;

/** What scans found, a page at a time from the newest. */
export function useFindings(state?: FindingState) {
  const api = useApi();
  return useInfiniteQuery({
    queryKey: [...key, "findings", state ?? ""],
    initialPageParam: "",
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/v1/security/findings", {
          params: {
            query: { state, limit: pageSize, ...(pageParam ? { cursor: pageParam } : {}) },
          },
        }),
      ),
    getNextPageParam: (page) => page.next || undefined,
  });
}

/** How many findings in a state there are, counted up to a page's worth. */
export function useFindingCount(state: FindingState) {
  const api = useApi();
  return useQuery({
    queryKey: [...key, "findings", "count", state],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/security/findings", { params: { query: { state, limit: pageSize } } }),
      ).then((page) => ({ count: page.items?.length ?? 0, more: Boolean(page.next) })),
  });
}

/** What scans found in one account's files. */
export function useAccountFindings(account: string | undefined) {
  const api = useApi();
  return useQuery({
    queryKey: [...key, "findings", "account", account ?? ""],
    enabled: account !== undefined,
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/security/findings", {
          params: { query: { account: account ?? "", limit: 500 } },
        }),
      ),
  });
}

/** The quarantine's files, a page at a time from the newest. */
export function useQuarantine() {
  const api = useApi();
  return useInfiniteQuery({
    queryKey: [...key, "quarantine"],
    initialPageParam: "",
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/v1/security/quarantine", {
          params: { query: { limit: pageSize, ...(pageParam ? { cursor: pageParam } : {}) } },
        }),
      ),
    getNextPageParam: (page) => page.next || undefined,
  });
}

/** How many files the quarantine holds, counted up to a page's worth. */
export function useQuarantineCount() {
  const api = useApi();
  return useQuery({
    queryKey: [...key, "quarantine", "count"],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/security/quarantine", { params: { query: { limit: pageSize } } }),
      ).then((page) => ({ count: page.items?.length ?? 0, more: Boolean(page.next) })),
  });
}

export function useRuns() {
  const api = useApi();
  return useQuery({
    queryKey: [...key, "runs"],
    queryFn: () => unwrap(api.GET("/api/v1/security/runs", { params: { query: { limit: 20 } } })),
  });
}

export function useIntegrityReport(enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: [...key, "integrity"],
    enabled,
    queryFn: () => unwrap(api.GET("/api/v1/security/integrity/report", {})),
  });
}

export function useEngines(enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: [...key, "engines"],
    enabled,
    queryFn: () => unwrap(api.GET("/api/v1/security/engines", {})),
  });
}

/**
 * How a change is sent: as a preview, which changes nothing, or for real
 * with the key the preview's dialog made, so a retry is answered as the
 * first request was.
 */
export interface SendOptions {
  dryRun?: boolean;
  key?: string;
}

function sendParams(o: SendOptions) {
  return {
    query: o.dryRun ? { dryRun: true } : {},
    header: o.key ? { "Idempotency-Key": o.key } : {},
  };
}

export type SettableState = "open" | "ignored" | "resolved";

export function setFindingState(api: ApiClient, id: string, state: SettableState, o: SendOptions) {
  return unwrap(
    api.POST("/api/v1/security/findings/{id}/state", {
      params: { path: { id }, ...sendParams(o) },
      body: { state },
    }),
  );
}

export function quarantineFinding(api: ApiClient, id: string, o: SendOptions) {
  return unwrap(
    api.POST("/api/v1/security/findings/{id}/quarantine", {
      params: { path: { id }, ...sendParams(o) },
    }),
  );
}

export function restoreQuarantined(
  api: ApiClient,
  id: string,
  path: string | undefined,
  o: SendOptions,
) {
  return unwrap(
    api.POST("/api/v1/security/quarantine/{id}/restore", {
      params: { path: { id }, ...sendParams(o) },
      body: path ? { path } : {},
    }),
  );
}

export function purgeQuarantined(api: ApiClient, id: string, o: SendOptions) {
  return unwrap(
    api.DELETE("/api/v1/security/quarantine/{id}", {
      params: { path: { id }, ...sendParams(o) },
    }),
  );
}

export function updateSignatures(api: ApiClient, o: SendOptions) {
  return unwrap(api.POST("/api/v1/security/clamav/signatures", { params: sendParams(o) }));
}

/**
 * The module's actions on findings and quarantined files. Previews go
 * straight to the API; what is sent for real refreshes what it changes.
 */
export function useSecurityActions() {
  const api = useApi();
  const client = useQueryClient();
  const settle = () => client.invalidateQueries({ queryKey: key });
  return {
    api,
    setState: useMutation({
      mutationFn: ({ id, state, key }: { id: string; state: SettableState; key: string }) =>
        setFindingState(api, id, state, { key }),
      onSettled: settle,
    }),
    quarantine: useMutation({
      mutationFn: ({ id, key }: { id: string; key: string }) => quarantineFinding(api, id, { key }),
      onSettled: settle,
    }),
    restore: useMutation({
      mutationFn: ({ id, path, key }: { id: string; path?: string; key: string }) =>
        restoreQuarantined(api, id, path, { key }),
      onSettled: settle,
    }),
    purge: useMutation({
      mutationFn: ({ id, key }: { id: string; key: string }) => purgeQuarantined(api, id, { key }),
      onSettled: settle,
    }),
    signatures: useMutation({
      mutationFn: ({ key }: { key: string }) => updateSignatures(api, { key }),
      onSettled: settle,
    }),
  };
}
