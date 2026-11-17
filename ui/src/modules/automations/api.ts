import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useCallback, useEffect, useMemo, useRef } from "react";
import { usePermission } from "@/app/modules";
import { type ChangeOptions, listResources } from "@/app/screens/resources/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResource, useResourceList } from "@/app/screens/resources/queries";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { streams } from "@/lib/api/operations";
import type { ChangeSet, ResourceChange } from "@/lib/changes";
import { useLiveEvents } from "@/lib/live";
import { kindNames } from "./kinds";

export { kindNames } from "./kinds";
export { paths } from "./paths";

export type WorkflowSpec = Schemas["AutomationsWorkflowSpec"];
export type WorkflowStatus = Schemas["AutomationsWorkflowStatus"];
export type Trigger = Schemas["AutomationsTrigger"];
export type TriggerType = Trigger["type"];
export type Step = Schemas["AutomationsStep"];
export type StepType = Step["type"];
export type WorkflowInput = Schemas["AutomationsInput"];
export type Recipient = Schemas["AutomationsRecipient"];
export type Run = Schemas["AutomationsRun"];
export type RunState = Run["state"];
export type RunSummary = Schemas["AutomationsRunSummary"];
export type Overview = Schemas["AutomationsOverview"];
export type StepRecord = Schemas["AutomationsStepRecord"];
export type ListedItem = Schemas["ListedItem"];

/** A workflow, with its typed settings and status. */
export interface Workflow {
  id: string;
  revision: number;
  createdAt: string;
  updatedAt?: string;
  deletedAt?: string;
  scope?: Resource["scope"];
  spec: WorkflowSpec;
  status?: WorkflowStatus;
}

/** A workflow as the generic screens and changes see it. */
export function asResource(w: Workflow): Resource {
  return w as unknown as Resource;
}

/** The workflow kind, once the panel has described it. */
export function useWorkflowKind(): {
  kind?: Kind;
  isPending: boolean;
  error: unknown;
  refetch: () => void;
} {
  const kinds = useKinds();
  return useMemo(() => {
    const kind = kinds.data?.find((k) => k.name === kindNames.workflow);
    return {
      ...(kind ? { kind } : {}),
      isPending: kinds.isPending,
      error: kinds.error,
      refetch: () => void kinds.refetch(),
    };
  }, [kinds.data, kinds.isPending, kinds.error, kinds.refetch]);
}

/** The workflows the person can see, by name, kept current. */
export function useWorkflows() {
  const { kind, isPending } = useWorkflowKind();
  const list = useResourceList(kind);
  const workflows = useMemo(
    () =>
      ((list.data?.items ?? []) as unknown as Workflow[])
        .filter((w) => !w.deletedAt)
        .sort((a, b) => a.spec.name.localeCompare(b.spec.name)),
    [list.data],
  );
  return { kind, ...list, isPending: list.isPending || isPending, workflows };
}

/** One workflow, kept current. */
export function useWorkflow(id: string | undefined) {
  const { kind, isPending } = useWorkflowKind();
  const one = useResource(kind, id);
  return {
    kind,
    ...one,
    isPending: one.isPending || isPending,
    workflow: one.data as unknown as Workflow | undefined,
  };
}

const runsKey = ["automations", "runs"] as const;

/** How long events settle before runs load again; a run's steps can end in a burst. */
const settle = 250;

/**
 * Loads runs again when the timeline says one started, waits for someone
 * or ended, and when a workflow changes. Runs aren't resources, so the
 * resource stream doesn't carry them; the event timeline does.
 */
function useRunUpdates() {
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
  const reload = useCallback(() => {
    if (timer.current) {
      return;
    }
    timer.current = setTimeout(() => {
      timer.current = null;
      void queryClient.invalidateQueries({ queryKey: runsKey });
    }, settle);
  }, [queryClient]);
  useLiveEvents<{ type?: string; kind?: string }>(
    streams.events,
    ["event"],
    (event) => {
      if (event.data.type?.startsWith("automations.") || event.data.kind === kindNames.workflow) {
        reload();
      }
    },
    reload,
  );
}

/** Runs, newest first: of one workflow, or of all the person may read. */
export function useRuns(query: { workflow?: string; state?: RunState; limit?: number } = {}) {
  const api = useApi();
  useRunUpdates();
  return useQuery({
    queryKey: [...runsKey, "list", query.workflow ?? "", query.state ?? "", query.limit ?? 0],
    queryFn: async (): Promise<RunSummary[]> => {
      const body = await unwrap(
        api.GET("/api/v1/automations/runs", {
          params: {
            query: {
              ...(query.workflow ? { workflow: query.workflow } : {}),
              ...(query.state ? { state: query.state } : {}),
              ...(query.limit ? { limit: query.limit } : {}),
            },
          },
        }),
      );
      return body.runs ?? [];
    },
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** How many workflows' newest runs one request reads, which the list screen shows. */
const latestLimit = 200;

/**
 * The newest run of each workflow the person may read, by workflow, and
 * whether that is every workflow's: past the first page, a workflow
 * missing from it may have run all the same.
 */
export function useLatestRuns() {
  const api = useApi();
  useRunUpdates();
  return useQuery({
    queryKey: [...runsKey, "latest"],
    queryFn: async (): Promise<{ runs: Map<string, RunSummary>; complete: boolean }> => {
      const body = await unwrap(
        api.GET("/api/v1/automations/runs", {
          params: { query: { latest: true, limit: latestLimit } },
        }),
      );
      return {
        runs: new Map((body.runs ?? []).map((r) => [r.workflow, r])),
        complete: !body.next,
      };
    },
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/**
 * What waits for approval and what failed in the last day, counted over
 * every run of the workflows the person may read, with the newest run.
 */
export function useOverview() {
  const api = useApi();
  useRunUpdates();
  return useQuery({
    queryKey: [...runsKey, "overview"],
    queryFn: () => unwrap(api.GET("/api/v1/automations/overview")),
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** Runs of every workflow the person may read, newest first, a page at a time. */
export function useRunPages(query: { state?: RunState; limit?: number } = {}) {
  const api = useApi();
  useRunUpdates();
  return useInfiniteQuery({
    queryKey: [...runsKey, "pages", query.state ?? "", query.limit ?? 0],
    queryFn: ({ pageParam }) =>
      unwrap(
        api.GET("/api/v1/automations/runs", {
          params: {
            query: {
              ...(query.state ? { state: query.state } : {}),
              ...(query.limit ? { limit: query.limit } : {}),
              ...(pageParam ? { cursor: pageParam } : {}),
            },
          },
        }),
      ),
    initialPageParam: "",
    getNextPageParam: (last) => last.next || undefined,
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** One run with its steps' logs and results, kept current. */
export function useRun(id: string) {
  const api = useApi();
  useRunUpdates();
  return useQuery({
    queryKey: [...runsKey, "one", id],
    queryFn: () =>
      unwrap(api.GET("/api/v1/automations/runs/{run}", { params: { path: { run: id } } })),
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** A workflow as a YAML file someone can keep, share or import elsewhere. */
export function exportWorkflow(api: ApiClient, id: string): Promise<Schemas["AutomationsExport"]> {
  return unwrap(api.GET("/api/v1/automations/workflows/{id}/export", { params: { path: { id } } }));
}

/**
 * Gives a webhook trigger a new signed address: previewed as a dry run, or
 * applied, when the answer holds the address, shown this once.
 */
export function makeWebhookAddress(
  api: ApiClient,
  workflow: string,
  trigger: string,
  dryRun: boolean,
): Promise<Schemas["AutomationsWebhookAddress"]> {
  return unwrap(
    api.POST("/api/v1/automations/workflows/{id}/webhooks/{trigger}/address", {
      params: { path: { id: workflow, trigger }, ...(dryRun ? { query: { dryRun: true } } : {}) },
    }),
  );
}

/** Brings a workflow in from YAML: previewed as a dry run, or applied. */
export async function importWorkflow(
  api: ApiClient,
  body: Schemas["AutomationsImportInput"],
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/automations/import", {
      params: {
        ...(options.dryRun ? { query: { dryRun: true } } : {}),
        ...(options.idempotencyKey
          ? { header: { "Idempotency-Key": options.idempotencyKey } }
          : {}),
      },
      body,
    }),
  )) as ChangeSet;
}

/** The workflow templates the catalogs that are on offer, which the marketplace installs. */
export function useTemplates(enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: ["automations", "templates"],
    queryFn: async (): Promise<ListedItem[]> =>
      ((await unwrap(api.GET("/api/v1/catalog/items", { params: { query: {} } }))).items ?? [])
        .filter((item) => item.kind === "automation" && !item.broken)
        .sort((a, b) => a.name.localeCompare(b.name)),
    enabled,
    staleTime: 5 * 60_000,
  });
}

/** Where the marketplace shows a catalog item, which installs it. */
export function templatePath(item: Pick<ListedItem, "catalog" | "id">): string {
  return `/marketplace/items/${encodeURIComponent(item.catalog)}/${encodeURIComponent(item.id)}`;
}

/** The run a finished run action started, from what it returned. */
export function startedRun(change: Pick<ResourceChange, "output">): string | undefined {
  const run = (change.output as { run?: unknown } | undefined)?.run;
  return typeof run === "string" && run !== "" ? run : undefined;
}

/** The accounts the person may see, which workflows can belong to. */
export function useAccounts() {
  const api = useApi();
  const kinds = useKinds();
  const account = kinds.data?.find((k) => k.name === "core.account");
  return useQuery({
    queryKey: ["resources", "core.account", "owners"],
    queryFn: async () =>
      account ? (await listResources(api, account, { limit: 1000 })).items : [],
    enabled: kinds.isSuccess,
  });
}

/**
 * Whom new workflows can belong to: the accounts the person sees, and the
 * one account that is theirs when they make things only for it.
 */
export function useOwners(): { accounts: Resource[]; only: string } {
  const allowed = usePermission();
  const accounts = useAccounts();
  return useMemo(() => {
    const list = accounts.data ?? [];
    const only = !allowed("core.account.create") && list.length === 1 ? (list[0]?.id ?? "") : "";
    return { accounts: list, only };
  }, [accounts.data, allowed]);
}

/** An account's name, for lists of owners. */
export function accountName(account: Resource | undefined, id = ""): string {
  const name = (account?.spec as { name?: unknown } | undefined)?.name;
  return typeof name === "string" && name !== "" ? name : (account?.id ?? id);
}

/** The scope of something new that belongs to an account, or to the server. */
export function ownerScope(account: string): NonNullable<Resource["scope"]> {
  return (account ? { level: "account", id: account } : { level: "server" }) as NonNullable<
    Resource["scope"]
  >;
}
