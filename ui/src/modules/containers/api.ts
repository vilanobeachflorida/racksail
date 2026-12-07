import { useQuery } from "@tanstack/react-query";
import { type ApiClient, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type {
  ComposeSummary,
  ContainerUse,
  EngineView,
  ImageView,
  ImportedApp,
  LogLine,
  Owner,
  UpdateCheck,
} from "./model";
import { scopeOf } from "./model";

/** Apps and stacks share their operations, under their own paths. */
export type Workload = "apps" | "stacks";

/** The plural path of a workload's kind. */
export function workloadOf(kind: string): Workload {
  return kind === "containers.stack" ? "stacks" : "apps";
}

export async function getLogs(
  api: ApiClient,
  workload: Workload,
  id: string,
  query: { service?: string; tail?: number } = {},
): Promise<LogLine[]> {
  const params = { params: { path: { id }, query } };
  const body =
    workload === "apps"
      ? await unwrap(api.GET("/api/v1/containers/apps/{id}/logs", params))
      : await unwrap(api.GET("/api/v1/containers/stacks/{id}/logs", params));
  return body.lines ?? [];
}

export async function getStats(
  api: ApiClient,
  workload: Workload,
  id: string,
): Promise<ContainerUse[]> {
  const params = { params: { path: { id } } };
  const body =
    workload === "apps"
      ? await unwrap(api.GET("/api/v1/containers/apps/{id}/stats", params))
      : await unwrap(api.GET("/api/v1/containers/stacks/{id}/stats", params));
  return body.containers ?? [];
}

/** What the last check, or one now, found of an app's or a stack's images. */
export interface Updates {
  updates: UpdateCheck[];
  /** Whether an update takes a snapshot of the data first, as while the Backups module is on. */
  snapshots: boolean;
}

export async function getUpdates(
  api: ApiClient,
  workload: Workload,
  id: string,
  check: boolean,
): Promise<Updates> {
  const params = { params: { path: { id }, query: check ? { check: true } : {} } };
  const body =
    workload === "apps"
      ? await unwrap(api.GET("/api/v1/containers/apps/{id}/updates", params))
      : await unwrap(api.GET("/api/v1/containers/stacks/{id}/updates", params));
  return { updates: body.updates ?? [], snapshots: body.snapshots };
}

export function parseCompose(
  api: ApiClient,
  request: {
    compose: string;
    env?: Record<string, string>;
    secretNames?: string[];
    owner: Owner;
  },
): Promise<ComposeSummary> {
  return unwrap(
    api.POST("/api/v1/containers/compose/parse", {
      body: {
        compose: request.compose,
        ...(request.env ? { env: request.env } : {}),
        ...(request.secretNames?.length ? { secretNames: request.secretNames } : {}),
        scope: scopeOf(request.owner) as { level: "server" | "account"; id?: string },
      },
    }),
  );
}

export function importTemplate(
  api: ApiClient,
  template: string,
  owner: Owner,
): Promise<ImportedApp> {
  return unwrap(
    api.POST("/api/v1/containers/templates/unraid", {
      body: {
        template,
        scope: scopeOf(owner) as { level: "server" | "account"; id?: string },
      },
    }),
  );
}

/** The images an engine keeps: the server's, or an account's rootless Podman's. */
export async function listImages(
  api: ApiClient,
  account?: string,
): Promise<{ engine: string; running: boolean; images: ImageView[] }> {
  const body = await unwrap(
    api.GET("/api/v1/containers/images", {
      params: { query: account ? { account } : {} },
    }),
  );
  return { engine: body.engine, running: body.running, images: body.images ?? [] };
}

export async function listEngines(api: ApiClient): Promise<EngineView[]> {
  const body = await unwrap(api.GET("/api/v1/containers/runtimes"));
  return body.engines ?? [];
}

export const containersKey = ["containers"] as const;

/** The engines the person may see, which change rarely. */
export function useEngines() {
  const api = useApi();
  return useQuery({
    queryKey: [...containersKey, "engines"],
    queryFn: () => listEngines(api),
    staleTime: 30_000,
  });
}

/** Where a workload's output streams from, as Server-Sent Events. */
export function logStreamURL(
  workload: Workload,
  id: string,
  service: string,
  tail: number,
): string {
  const query = new URLSearchParams({ tail: String(tail) });
  if (service) {
    query.set("service", service);
  }
  return `/api/v1/containers/${workload}/${encodeURIComponent(id)}/logs/stream?${query}`;
}

/** Where what a workload's containers use streams from, as Server-Sent Events. */
export function statsStreamURL(workload: Workload, id: string): string {
  return `/api/v1/containers/${workload}/${encodeURIComponent(id)}/stats/stream`;
}

/** Who may open a shell in a container. */
export const execPermission = "containers.app.exec";

/** Where a shell in a workload's container opens, over a WebSocket. */
export function execURL(
  workload: Workload,
  id: string,
  options: { service?: string; shell: string; user?: string; cols: number; rows: number },
): string {
  const query = new URLSearchParams({
    shell: options.shell,
    cols: String(options.cols),
    rows: String(options.rows),
  });
  if (options.service) {
    query.set("service", options.service);
  }
  if (options.user) {
    query.set("user", options.user);
  }
  return `/api/v1/containers/${workload}/${encodeURIComponent(id)}/exec?${query}`;
}
