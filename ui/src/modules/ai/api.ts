import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { newIdempotencyKey } from "@/app/screens/changes/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { readEvents } from "./stream";

/*
 * What the dock and the module's screens read from the panel besides the
 * generic operations of its kinds: the assistant's status, conversations
 * and what is written in them as it is written, approvals, usage,
 * diagnoses, the documentation and the progress of model downloads.
 */

export type Status = Schemas["AiStatus"];
export type ModelChoice = Schemas["AiModelChoice"];
export type Conversation = Schemas["AiConversation"];
export type ConversationDetail = Schemas["AiConversationDetail"];
export type Message = Schemas["AiMessage"];
export type Card = Schemas["AiCard"];
export type ToolCall = Schemas["AiToolCall"];
export type ToolResult = Schemas["AiToolResult"];
export type PageContext = Schemas["AiPageContext"];
export type StreamEvent = Schemas["AiStreamEvent"];
export type StreamError = Schemas["AiStreamError"];
export type Report = Schemas["AiReport"];
export type Finding = Schemas["AiFinding"];
export type DocHit = Schemas["AiDocHit"];
export type UsageReport = Schemas["AiUsageReport"];
export type UsageRow = Schemas["AiUsageRow"];
export type Progress = Schemas["AiProgress"];
export type ProviderSpec = Schemas["AiProviderSpec"];
export type ProviderStatus = Schemas["AiProviderStatus"];
export type ModelSpec = Schemas["AiModelSpec"];
export type ModelStatus = Schemas["AiModelStatus"];
export type LocalSpec = Schemas["AiLocalSpec"];
export type LocalStatus = Schemas["AiLocalStatus"];
export type AccessSpec = Schemas["AiAccessSpec"];
export type AccessStatus = Schemas["AiAccessStatus"];
export type TerminalSpec = Schemas["AiTerminalSpec"];
export type TerminalStatus = Schemas["AiTerminalStatus"];
/** The person's assistant terminal, as the assistant's status names it. */
export type OwnTerminal = Schemas["AiOwnTerminal"];
/** Whether a terminal's program starts a new conversation or goes on with the last. */
export type TerminalStart = NonNullable<Schemas["AiNewTerminalSession"]["start"]>;
export type Mode = Conversation["mode"];
export type Job = NonNullable<Schemas["AiNewMessage"]["job"]>;
export type Check = Report["check"];
export type SizeClass = ModelSpec["size"];

/** The module's kinds. */
export const kindNames = {
  provider: "ai.provider",
  model: "ai.model",
  local: "ai.local",
  access: "ai.access",
  terminal: "ai.terminal",
} as const;

/** Where the module's screens are. */
export const base = "/ai";

/** The permission modes, from the most careful. */
export const modes: readonly Mode[] = ["ask", "auto", "read-only"];

/** The diagnoses the assistant runs, and whether each needs something to look at. */
export const checks: readonly { check: Check; target: "site" | "domain" | "none" }[] = [
  { check: "site-down", target: "site" },
  { check: "site-slow", target: "site" },
  { check: "mail-delivery", target: "domain" },
  { check: "dns", target: "domain" },
  { check: "certificates", target: "none" },
  { check: "disk", target: "none" },
  { check: "migration", target: "none" },
];

/** A resource with its spec and status read as its kind's schemas say. */
export interface Typed<Spec, State> {
  resource: Resource;
  id: string;
  spec: Spec;
  status: State | undefined;
}

function typed<Spec, State>(resource: Resource): Typed<Spec, State> {
  return {
    resource,
    id: resource.id,
    spec: resource.spec as Spec,
    status: (resource.status ?? undefined) as State | undefined,
  };
}

export type Provider = Typed<ProviderSpec, ProviderStatus>;
export type Model = Typed<ModelSpec, ModelStatus>;
export type Local = Typed<LocalSpec, LocalStatus>;
export type Access = Typed<AccessSpec, AccessStatus>;
export type AssistantTerminal = Typed<TerminalSpec, TerminalStatus>;

/** One of the panel's kinds by its name, once the kinds have loaded. */
export function useKind(name: string): {
  kind: Kind | undefined;
  pending: boolean;
  error: unknown;
} {
  const all = useKinds();
  return {
    kind: all.data?.find((k) => k.name === name),
    pending: all.isPending,
    error: all.error,
  };
}

/** Every resource of one of the module's kinds the person may see, kept current. */
export function useTyped<Spec, State>(name: string) {
  const { kind, pending, error } = useKind(name);
  const list = useResourceList(kind, {});
  const items = useMemo(
    () => (list.data?.items ?? []).filter((r) => !r.deletedAt).map((r) => typed<Spec, State>(r)),
    [list.data],
  );
  return {
    kind,
    items,
    pending: pending || (kind !== undefined && list.isPending),
    error: error ?? list.error,
    refetch: () => list.refetch(),
  };
}

export const statusKey = ["ai", "status"] as const;
export const conversationsKey = ["ai", "conversations"] as const;
export const conversationKey = (id: string) => ["ai", "conversation", id] as const;

/**
 * The models the person may use, their default permission mode and their
 * account's usage: the account given, for one of the people of several
 * accounts, or else the one the panel picks for them.
 */
export function useStatus(enabled = true, account?: string) {
  const api = useApi();
  return useQuery({
    queryKey: account ? [...statusKey, account] : statusKey,
    queryFn: () =>
      unwrap(api.GET("/api/v1/ai/status", { params: { query: account ? { account } : {} } })),
    enabled,
    staleTime: 30_000,
  });
}

/** The person's conversations, the latest first. */
export function useConversations(enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: conversationsKey,
    queryFn: async () => (await unwrap(api.GET("/api/v1/ai/conversations"))).items ?? [],
    enabled,
  });
}

/** One of the person's conversations with its messages. */
export function useConversation(id: string | null) {
  const api = useApi();
  return useQuery({
    queryKey: conversationKey(id ?? ""),
    queryFn: () =>
      unwrap(api.GET("/api/v1/ai/conversations/{id}", { params: { path: { id: id ?? "" } } })),
    enabled: id !== null,
  });
}

/** Keys each request so a retried one isn't done twice. */
const keyed = () => ({ header: { "Idempotency-Key": newIdempotencyKey() } });

/** Starts a conversation, in the account given, for one of the people of several accounts. */
export function createConversation(api: ApiClient, mode?: Mode, account?: string) {
  return unwrap(
    api.POST("/api/v1/ai/conversations", {
      params: keyed(),
      body: { ...(mode ? { mode } : {}), ...(account ? { account } : {}) },
    }),
  );
}

export function updateConversation(
  api: ApiClient,
  id: string,
  body: Schemas["AiConversationUpdate"],
) {
  return unwrap(
    api.PATCH("/api/v1/ai/conversations/{id}", { params: { path: { id }, ...keyed() }, body }),
  );
}

export function deleteConversation(api: ApiClient, id: string) {
  return unwrap(
    api.DELETE("/api/v1/ai/conversations/{id}", { params: { path: { id }, ...keyed() } }),
  );
}

export function deleteConversations(api: ApiClient) {
  return unwrap(api.DELETE("/api/v1/ai/conversations", { params: keyed() }));
}

export function sendMessage(api: ApiClient, id: string, body: Schemas["AiNewMessage"]) {
  return unwrap(
    api.POST("/api/v1/ai/conversations/{id}/messages", {
      params: { path: { id }, ...keyed() },
      body,
    }),
  );
}

export function decide(api: ApiClient, id: string, call: string, approve: boolean) {
  return unwrap(
    api.POST("/api/v1/ai/conversations/{id}/approvals/{call}", {
      params: { path: { id, call }, ...keyed() },
      body: { approve },
    }),
  );
}

/** Runs a shell command the person approved, which the panel asks them to confirm it's them for. */
export function runShell(api: ApiClient, id: string, call: string) {
  return unwrap(
    api.POST("/api/v1/ai/conversations/{id}/shell/{call}", {
      params: { path: { id, call }, ...keyed() },
    }),
  );
}

export function stopAnswer(api: ApiClient, id: string) {
  return unwrap(
    api.POST("/api/v1/ai/conversations/{id}/stop", { params: { path: { id }, ...keyed() } }),
  );
}

/** Asks for a ticket to the person's assistant terminal; its size follows once it shows. */
export function openTerminal(api: ApiClient, start: TerminalStart) {
  return unwrap(api.POST("/api/v1/ai/terminal-sessions", { body: { start, cols: 80, rows: 24 } }));
}

export function searchDocs(api: ApiClient, q: string, limit = 5) {
  return unwrap(api.GET("/api/v1/ai/docs", { params: { query: { q, limit } } })).then(
    (answer) => answer.items ?? [],
  );
}

export function diagnose(api: ApiClient, check: Check, target?: string) {
  return unwrap(
    api.GET("/api/v1/ai/diagnostics/{check}", {
      params: { path: { check }, query: target ? { target } : {} },
    }),
  );
}

/**
 * Follows what the assistant writes in a conversation after an event, until
 * the answer ends or the signal aborts; it resolves with the last event's ID.
 */
export async function follow(
  api: ApiClient,
  id: string,
  after: number,
  onEvent: (event: StreamEvent, eventId: number) => void,
  signal: AbortSignal,
): Promise<number> {
  const { data, response } = await api.GET("/api/v1/ai/conversations/{id}/stream", {
    params: { path: { id }, header: { "Last-Event-ID": String(after) } },
    parseAs: "stream",
    signal,
  });
  if (!response.ok || !data) {
    throw new Error(`${response.status}`);
  }
  let last = after;
  await readEvents(
    data as ReadableStream<Uint8Array>,
    (event) => {
      const n = Number(event.id);
      if (Number.isFinite(n) && n > 0) {
        last = n;
      }
      try {
        onEvent(JSON.parse(event.data) as StreamEvent, last);
      } catch {
        // An event that isn't JSON is left out; the next carries on.
      }
    },
    signal,
  );
  return last;
}
