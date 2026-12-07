import { createServer, type IncomingMessage, type Server } from "node:http";

/*
 * A model provider that follows a script: it speaks the chat completions
 * API the assistant connects to, streaming each answer as such providers
 * do, and answers each round of a conversation with the next step of its
 * script, so a journey knows what the model asks for.
 */

/** A message of a conversation, as the panel sends it. */
export interface ChatMessage {
  role: "system" | "user" | "assistant" | "tool";
  content?: string | null;
  tool_call_id?: string;
  tool_calls?: { id: string; function: { name: string; arguments: string } }[];
}

/** What the panel asks the provider. */
export interface ChatRequest {
  model: string;
  messages: ChatMessage[];
  tools?: { function: { name: string } }[];
  stream?: boolean;
}

/** One answer: text, tool calls, or both. */
export interface Reply {
  text?: string;
  toolCalls?: { name: string; arguments: unknown }[];
}

/** A step of a script, which may look at what the panel sent. */
export type Step = Reply | ((request: ChatRequest) => Reply);

/** The step of the script a request is at: how many answers came since the person last wrote. */
export function round(messages: ChatMessage[]): number {
  let n = 0;
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m?.role === "user") {
      break;
    }
    if (m?.role === "assistant") {
      n++;
    }
  }
  return n;
}

/** The names of the tools a request offers the model. */
export function offered(request: ChatRequest): string[] {
  return (request.tools ?? []).map((t) => t.function.name);
}

/**
 * The chunks a reply streams as, in the server-sent events of the chat
 * completions API. Its tool calls are numbered from first, as a provider
 * numbers each call of a conversation apart from the others.
 */
export function chunks(model: string, reply: Reply, first = 1, id = "chatcmpl-scripted"): string[] {
  const base = { id, object: "chat.completion.chunk", created: Math.floor(Date.now() / 1000), model };
  const events: unknown[] = [{ ...base, choices: [{ index: 0, delta: { role: "assistant", content: "" }, finish_reason: null }] }];
  // Text comes a few words at a time, as a model writes it.
  for (const piece of (reply.text ?? "").match(/\S+\s*/g) ?? []) {
    events.push({ ...base, choices: [{ index: 0, delta: { content: piece }, finish_reason: null }] });
  }
  (reply.toolCalls ?? []).forEach((call, index) => {
    events.push({
      ...base,
      choices: [
        {
          index: 0,
          delta: {
            tool_calls: [
              {
                index,
                id: `call_${first + index}`,
                type: "function",
                function: { name: call.name, arguments: JSON.stringify(call.arguments) },
              },
            ],
          },
          finish_reason: null,
        },
      ],
    });
  });
  const finish = reply.toolCalls?.length ? "tool_calls" : "stop";
  events.push({
    ...base,
    choices: [{ index: 0, delta: {}, finish_reason: finish }],
    usage: { prompt_tokens: 120, completion_tokens: 24, total_tokens: 144 },
  });
  return [...events.map((e) => `data: ${JSON.stringify(e)}\n\n`), "data: [DONE]\n\n"];
}

async function body(req: IncomingMessage): Promise<string> {
  const parts: Buffer[] = [];
  for await (const part of req) {
    parts.push(part as Buffer);
  }
  return Buffer.concat(parts).toString("utf8");
}

/** The scripted provider, listening on a loopback port of its own. */
export interface ScriptedProvider {
  /** The address the panel is given, ending in /v1. */
  baseURL: string;
  /** What the panel asked, in order. */
  requests: ChatRequest[];
  close: () => Promise<void>;
}

/** Starts a provider that answers every round with the script's next step. */
export async function scriptedProvider(script: Step[], models = ["scripted-model"]): Promise<ScriptedProvider> {
  const requests: ChatRequest[] = [];
  // How many tool calls it has made, so no two share an ID: the panel
  // matches each result to its call by the ID.
  let calls = 0;
  const server: Server = createServer(async (req, res) => {
    const path = new URL(req.url ?? "/", "http://provider").pathname;
    if (req.method === "GET" && path === "/v1/models") {
      res.writeHead(200, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ object: "list", data: models.map((id) => ({ id, object: "model", owned_by: "journeys" })) }));
      return;
    }
    if (req.method !== "POST" || path !== "/v1/chat/completions") {
      res.writeHead(404, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ error: { message: `no ${req.method} ${path} here` } }));
      return;
    }
    let request: ChatRequest;
    try {
      request = JSON.parse(await body(req)) as ChatRequest;
    } catch {
      res.writeHead(400, { "Content-Type": "application/json" });
      res.end(JSON.stringify({ error: { message: "the request isn't JSON" } }));
      return;
    }
    requests.push(request);
    const step = script[Math.min(round(request.messages), script.length - 1)];
    const reply = typeof step === "function" ? step(request) : (step ?? { text: "" });
    res.writeHead(200, { "Content-Type": "text/event-stream", "Cache-Control": "no-cache", Connection: "keep-alive" });
    for (const chunk of chunks(request.model, reply, calls + 1)) {
      res.write(chunk);
    }
    calls += reply.toolCalls?.length ?? 0;
    res.end();
  });
  await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
  const address = server.address();
  const port = typeof address === "object" && address ? address.port : 0;
  return {
    baseURL: `http://127.0.0.1:${port}/v1`,
    requests,
    close: () =>
      new Promise((resolve) => {
        server.closeAllConnections();
        server.close(() => resolve());
      }),
  };
}
