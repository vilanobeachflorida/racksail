import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { type Schemas, unwrap } from "@/lib/api/client";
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

export function useFindings(state?: FindingState) {
  const api = useApi();
  return useQuery({
    queryKey: [...key, "findings", state ?? ""],
    queryFn: () =>
      unwrap(api.GET("/api/v1/security/findings", { params: { query: { state, limit: 500 } } })),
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

export function useQuarantine() {
  const api = useApi();
  return useQuery({
    queryKey: [...key, "quarantine"],
    queryFn: () => unwrap(api.GET("/api/v1/security/quarantine", {})),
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

/** The module's actions on findings and quarantined files, refreshing what they change. */
export function useSecurityActions() {
  const api = useApi();
  const client = useQueryClient();
  const settle = () => client.invalidateQueries({ queryKey: key });
  return {
    setState: useMutation({
      mutationFn: ({ id, state }: { id: string; state: "open" | "ignored" | "resolved" }) =>
        unwrap(
          api.POST("/api/v1/security/findings/{id}/state", {
            params: { path: { id } },
            body: { state },
          }),
        ),
      onSettled: settle,
    }),
    quarantine: useMutation({
      mutationFn: (id: string) =>
        unwrap(api.POST("/api/v1/security/findings/{id}/quarantine", { params: { path: { id } } })),
      onSettled: settle,
    }),
    restore: useMutation({
      mutationFn: ({ id, path }: { id: string; path?: string }) =>
        unwrap(
          api.POST("/api/v1/security/quarantine/{id}/restore", {
            params: { path: { id } },
            body: path ? { path } : {},
          }),
        ),
      onSettled: settle,
    }),
    purge: useMutation({
      mutationFn: (id: string) =>
        unwrap(api.DELETE("/api/v1/security/quarantine/{id}", { params: { path: { id } } })),
      onSettled: settle,
    }),
    signatures: useMutation({
      mutationFn: () => unwrap(api.POST("/api/v1/security/clamav/signatures", {})),
      onSettled: settle,
    }),
  };
}
