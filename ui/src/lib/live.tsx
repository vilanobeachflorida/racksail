import { type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createContext,
  type ReactNode,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { ApiError } from "./api/client";

/** One server-sent event: its type, its data decoded from JSON, and its id. */
export interface LiveEvent<T = unknown> {
  type: string;
  data: T;
  id: string;
}

/**
 * Whether a stream's events reach its subscribers. A stream "waiting" has
 * no connection until the browser can spare one, which may take a while:
 * its subscribers show what they have, and read it again every so often.
 */
export type LiveStatus = "connecting" | "open" | "retrying" | "waiting";

/**
 * Why a stream's subscribers should read their data again: the stream
 * connected again after a break ("reconnect"), the server said the client
 * fell behind ("resync"), or the stream is waiting for a connection, and
 * its events don't come ("waiting"). Only a reconnect sends what a stream
 * sends as it opens, such as the last lines of a log.
 */
export type ResetReason = "reconnect" | "resync" | "waiting";

type EventSourceFactory = (url: string) => EventSource;

/** What a subscriber hears from a stream. */
export interface LiveHandlers {
  onEvent: (event: LiveEvent) => void;
  onStatus?: (status: LiveStatus) => void;
  /**
   * Events may have been missed, for the reason given. Data kept current
   * by the stream should be read again.
   */
  onReset?: (reason: ResetReason) => void;
}

interface Subscriber extends LiveHandlers {
  types: ReadonlySet<string>;
  /** Whether an event's data is for this subscriber, of what its connection carries. */
  wants: (data: unknown) => boolean;
}

interface Stream {
  /** Where the connection goes. */
  url: string;
  source: EventSource | null;
  subscribers: Set<Subscriber>;
  /** Event types the stream listens for. */
  types: Set<string>;
  /**
   * Whether opening the stream now is a reconnect: it was open before, or
   * waited for a connection, or another connection to it closed when its
   * last subscriber left, so events may have been missed.
   */
  reconnect: boolean;
  attempt: number;
  status: LiveStatus;
  retry: ReturnType<typeof setTimeout> | null;
  /**
   * When it was last asked for without a connection, counted in requests:
   * the streams asked for last get connections when there are too few.
   */
  wanted: number;
}

export interface LiveClientOptions {
  open?: EventSourceFactory;
  /** The longest pause between attempts at a stream the server refused. */
  maxDelay?: number;
  /** How many streams may be open at once; by default, connectionLimit's. */
  maxConnections?: number;
  /** How often subscribers of a stream waiting for a connection read their data again. */
  pollInterval?: number;
}

/** The event the panel sends when a client fell behind and missed events. */
export const resyncEvent = "resync";

const resourceStream = "/api/v1/resources/stream";
const eventStream = "/api/v1/events/stream";

/** How many streams the client remembers having had a connection to. */
const rememberedStreams = 256;

/**
 * How many streams the client keeps open at once, given the protocol the
 * page was loaded over. Over HTTP/1.1 a browser opens at most six
 * connections to a server and each stream holds one, so with six open
 * every other request would wait for good; four leave two for them.
 * HTTP/2 and HTTP/3 carry any number of streams over one connection.
 */
export function connectionLimit(protocol: string): number {
  return /^h[23]/.test(protocol) ? Number.POSITIVE_INFINITY : 4;
}

/**
 * The protocol a page was loaded over, given what the browser reports and
 * the page's scheme. A browser that reports nothing, as some don't, loaded
 * a page served over TLS with HTTP/2, which the panel and the edge both
 * speak there; without TLS browsers speak only HTTP/1.1.
 */
export function pageProtocol(reported: string, scheme: string): string {
  if (reported !== "") {
    return reported;
  }
  return scheme === "https:" ? "h2" : "http/1.1";
}

/** The protocol this page was loaded over. */
function thisPageProtocol(): string {
  const entries = globalThis.performance?.getEntriesByType?.("navigation") ?? [];
  const reported = (entries[0] as PerformanceNavigationTiming | undefined)?.nextHopProtocol ?? "";
  return pageProtocol(reported, globalThis.location?.protocol ?? "");
}

const everything = () => true;

/** A field of an event's data, as text, or "" where the data has none. */
function field(data: unknown, name: string): string {
  const value = typeof data === "object" && data !== null ? Reflect.get(data, name) : undefined;
  return typeof value === "string" ? value : "";
}

/**
 * Whether a timeline event's type matches a pattern, as the panel matches
 * them: * stands for any characters but /, ? for one, and a pattern that
 * ends in .* also matches any deeper type.
 */
export function matchesEventType(pattern: string, type: string): boolean {
  if (pattern.endsWith(".*") && type.startsWith(pattern.slice(0, -1))) {
    return true;
  }
  const glob = Array.from(pattern, (c) =>
    c === "*" ? "[^/]*" : c === "?" ? "[^/]" : c.replace(/[.+^${}()|[\]\\]/g, "\\$&"),
  ).join("");
  return new RegExp(`^${glob}$`).test(type);
}

/**
 * Where a subscription's events come from and which of them it wants.
 * Notices of resources and timeline events picked only by kind or by type
 * come over their stream's one connection for all of them and are picked
 * here, so a screen of cards that each follow a few kinds holds one
 * connection rather than one a card. Patterns with the classes or escapes
 * the panel's matching also knows keep connections of their own.
 */
function route(url: string): { connection: string; wants: (data: unknown) => boolean } {
  const parsed = new URL(url, "http://panel.invalid");
  const names = [...parsed.searchParams.keys()];
  if (url.startsWith(resourceStream) && parsed.pathname === resourceStream) {
    if (names.every((name) => name === "kind")) {
      const kinds = new Set(parsed.searchParams.getAll("kind"));
      return {
        connection: resourceStream,
        wants: kinds.size === 0 ? everything : (data) => kinds.has(field(data, "kind")),
      };
    }
  }
  if (url.startsWith(eventStream) && parsed.pathname === eventStream) {
    const patterns = parsed.searchParams.getAll("type");
    if (names.every((name) => name === "type") && !patterns.some((p) => /[[\\]/.test(p))) {
      return {
        connection: eventStream,
        wants:
          patterns.length === 0
            ? everything
            : (data) => patterns.some((p) => matchesEventType(p, field(data, "type"))),
      };
    }
  }
  return { connection: url, wants: everything };
}

/**
 * Live data from the panel over server-sent events. Every stream gets one
 * connection however many components listen to it, and the connection
 * comes back by itself: the browser retries dropped connections, and when
 * the server refuses one, the client tries again with growing pauses. What
 * happened while it was away may be lost, so every reconnect, and every
 * resync event from the server, tells subscribers to read their data again.
 * A stream opened again after its last subscriber left is a reconnect too:
 * what its new subscribers kept, such as a screen's data from before it
 * was shown again, may be older than the new connection.
 *
 * Where the browser can spare fewer connections than there are streams,
 * as over HTTP/1.1, the streams asked for last get them, as what someone
 * just opened, such as a job's log, matters most. The others wait, saying
 * so, their subscribers reading their data again every so often, and
 * connect as after a break once a connection is free.
 */
export class LiveClient {
  private streams = new Map<string, Stream>();
  private readonly open: EventSourceFactory;
  private readonly maxDelay: number;
  private readonly maxConnections: number;
  private readonly pollInterval: number;
  private asked = 0;
  private poll: ReturnType<typeof setInterval> | null = null;
  /** The streams that had a connection open, the latest last. */
  private connected = new Set<string>();

  constructor(options: LiveClientOptions = {}) {
    this.open = options.open ?? ((url) => new EventSource(url, { withCredentials: true }));
    this.maxDelay = options.maxDelay ?? 30_000;
    this.maxConnections = options.maxConnections ?? connectionLimit(thisPageProtocol());
    this.pollInterval = options.pollInterval ?? 30_000;
  }

  /**
   * Listens for events of the given types at a URL until the returned
   * function is called.
   */
  subscribe(url: string, types: readonly string[], handlers: LiveHandlers): () => void {
    const { connection, wants } = route(url);
    let stream = this.streams.get(connection);
    if (!stream) {
      stream = {
        url: connection,
        source: null,
        subscribers: new Set(),
        types: new Set([resyncEvent]),
        reconnect: this.connected.has(connection),
        attempt: 0,
        status: "connecting",
        retry: null,
        wanted: 0,
      };
      this.streams.set(connection, stream);
    }
    if (!this.active(stream)) {
      stream.wanted = ++this.asked;
    }
    const subscriber: Subscriber = { ...handlers, types: new Set(types), wants };
    const { onStatus } = handlers;
    stream.subscribers.add(subscriber);
    for (const t of types) {
      if (!stream.types.has(t)) {
        stream.types.add(t);
        if (stream.source) {
          this.listen(stream, stream.source, t);
        }
      }
    }
    this.balance();
    onStatus?.(stream.status);
    return () => {
      const current = this.streams.get(connection);
      if (!current) {
        return;
      }
      current.subscribers.delete(subscriber);
      if (current.subscribers.size === 0) {
        this.disconnect(current);
        this.streams.delete(connection);
        this.balance();
      }
    };
  }

  /** Closes every connection. */
  close(): void {
    for (const stream of this.streams.values()) {
      this.disconnect(stream);
    }
    this.streams.clear();
    this.connected.clear();
    this.polling(false);
  }

  /** Remembers that a stream had a connection open, as the latest. */
  private remember(url: string) {
    this.connected.delete(url);
    this.connected.add(url);
    const oldest = this.connected.values().next().value;
    if (this.connected.size > rememberedStreams && oldest !== undefined) {
      this.connected.delete(oldest);
    }
  }

  /** Whether a stream has a connection, or is between attempts at one. */
  private active(stream: Stream): boolean {
    return stream.source !== null || stream.retry !== null;
  }

  /**
   * Gives connections to the streams asked for last, as many as may be
   * open, and has the rest wait.
   */
  private balance() {
    const ranked = [...this.streams.values()].sort((a, b) => b.wanted - a.wanted);
    const waiting = ranked.slice(this.maxConnections);
    for (const stream of waiting) {
      this.disconnect(stream);
      // What happens while it waits is missed, whether it was open before or not.
      stream.reconnect = true;
      stream.attempt = 0;
      if (stream.status !== "waiting") {
        this.setStatus(stream, "waiting");
      }
    }
    for (const stream of ranked.slice(0, this.maxConnections)) {
      if (!this.active(stream)) {
        this.connect(stream);
      }
    }
    this.polling(waiting.length > 0);
  }

  /** Has the subscribers of waiting streams read their data again every so often. */
  private polling(on: boolean) {
    if (on && !this.poll) {
      this.poll = setInterval(() => {
        for (const stream of this.streams.values()) {
          if (!this.active(stream)) {
            this.reset(stream, "waiting");
          }
        }
      }, this.pollInterval);
    } else if (!on && this.poll) {
      clearInterval(this.poll);
      this.poll = null;
    }
  }

  private disconnect(stream: Stream) {
    stream.source?.close();
    stream.source = null;
    if (stream.retry) {
      clearTimeout(stream.retry);
      stream.retry = null;
    }
  }

  private setStatus(stream: Stream, status: LiveStatus) {
    stream.status = status;
    for (const s of stream.subscribers) {
      s.onStatus?.(status);
    }
  }

  private reset(stream: Stream, reason: ResetReason) {
    for (const s of stream.subscribers) {
      s.onReset?.(reason);
    }
  }

  private connect(stream: Stream) {
    stream.source?.close();
    // A new connection can't send Last-Event-ID, so it starts from now.
    const source = this.open(stream.url);
    stream.source = source;
    this.setStatus(stream, "connecting");
    source.addEventListener("open", () => {
      if (stream.source !== source) {
        return;
      }
      stream.attempt = 0;
      this.remember(stream.url);
      this.setStatus(stream, "open");
      if (stream.reconnect) {
        this.reset(stream, "reconnect");
      }
      stream.reconnect = true;
    });
    source.addEventListener("error", () => {
      if (stream.source !== source) {
        return;
      }
      if (source.readyState === closed) {
        // The server refused the stream; the browser won't retry on its own.
        stream.source = null;
        this.setStatus(stream, "retrying");
        const delay = Math.min(this.maxDelay, 1000 * 2 ** stream.attempt);
        stream.attempt++;
        stream.retry = setTimeout(() => {
          stream.retry = null;
          if (this.streams.get(stream.url) === stream) {
            this.connect(stream);
          }
        }, delay);
      } else {
        this.setStatus(stream, "connecting");
      }
    });
    for (const type of stream.types) {
      this.listen(stream, source, type);
    }
  }

  private listen(stream: Stream, source: EventSource, type: string) {
    source.addEventListener(type, (raw) => {
      if (stream.source !== source) {
        return;
      }
      if (type === resyncEvent) {
        this.reset(stream, "resync");
        return;
      }
      const message = raw as MessageEvent<string>;
      let data: unknown = message.data;
      try {
        data = JSON.parse(message.data);
      } catch {
        // Plain text stays text.
      }
      const event: LiveEvent = { type, data, id: message.lastEventId };
      for (const s of stream.subscribers) {
        if (s.types.has(type) && s.wants(data)) {
          s.onEvent(event);
        }
      }
    });
  }
}

// EventSource.CLOSED, written out so the client also runs where there is no EventSource.
const closed = 2;

const LiveContext = createContext<LiveClient | null>(null);

/** Makes a live client available; tests give one that opens fake event sources. */
export function LiveProvider({ client, children }: { client?: LiveClient; children: ReactNode }) {
  const [own] = useState(() => client ?? new LiveClient());
  useEffect(() => () => own.close(), [own]);
  return <LiveContext value={client ?? own}>{children}</LiveContext>;
}

/** The live client of the surrounding LiveProvider. */
export function useLiveClient(): LiveClient {
  const client = useContext(LiveContext);
  if (!client) {
    throw new Error("useLiveClient needs a LiveProvider above it");
  }
  return client;
}

/**
 * Calls onEvent for every event of the given types from a stream while the
 * component is mounted, and onReset when events may have been missed, with
 * why, and returns the connection's status. A null URL listens to nothing.
 */
export function useLiveEvents<T = unknown>(
  url: string | null,
  types: readonly string[],
  onEvent: (event: LiveEvent<T>) => void,
  onReset?: (reason: ResetReason) => void,
): LiveStatus {
  const client = useLiveClient();
  const [status, setStatus] = useState<LiveStatus>("connecting");
  const handlers = useRef({ onEvent, onReset });
  useEffect(() => {
    handlers.current = { onEvent, onReset };
  });
  const typeKey = types.join("\n");
  useEffect(() => {
    if (url === null) {
      return;
    }
    return client.subscribe(url, typeKey.split("\n"), {
      onEvent: (event) => handlers.current.onEvent(event as LiveEvent<T>),
      onStatus: setStatus,
      onReset: (reason) => handlers.current.onReset?.(reason),
    });
  }, [client, url, typeKey]);
  return status;
}

export interface LiveQueryOptions<TData, TEvent, TSelected = TData> {
  queryKey: QueryKey;
  queryFn: () => Promise<TData>;
  /** Where updates to the data stream from, and which event types carry them. */
  stream: { url: string; types: readonly string[] } | null;
  /**
   * How an event changes the cached data. Return undefined to fetch the
   * data again instead, for events too broad to apply.
   */
  apply: (current: TData | undefined, event: LiveEvent<TEvent>) => TData | undefined;
  enabled?: boolean;
  /**
   * Picks what the component gets from the cached data, as in useQuery.
   * Events still update the whole cached data.
   */
  select?: (data: TData) => TSelected;
}

/**
 * A query kept current by server-sent events instead of polling: the data
 * loads once, then each event updates the cache in place. When events may
 * have been missed, after a reconnect or a resync, and every so often while
 * its stream waits for a connection, it loads again. A panel that answers
 * the load with 404 doesn't have that data at all, so its stream isn't
 * opened.
 */
export function useLiveQuery<TData, TEvent = unknown, TSelected = TData>({
  queryKey,
  queryFn,
  stream,
  apply,
  enabled = true,
  select,
}: LiveQueryOptions<TData, TEvent, TSelected>) {
  const queryClient = useQueryClient();
  const query = useQuery<TData, Error, TSelected>({
    queryKey,
    queryFn,
    enabled,
    staleTime: Number.POSITIVE_INFINITY,
    ...(select ? { select } : {}),
  });
  const missing = query.error instanceof ApiError && query.error.status === 404;
  const keyRef = useRef(queryKey);
  const applyRef = useRef(apply);
  useEffect(() => {
    keyRef.current = queryKey;
    applyRef.current = apply;
  });
  const status = useLiveEvents<TEvent>(
    enabled && stream && !missing ? stream.url : null,
    stream?.types ?? [],
    (event) => {
      const current = queryClient.getQueryData<TData>(keyRef.current);
      const next = applyRef.current(current, event);
      if (next === undefined) {
        void queryClient.invalidateQueries({ queryKey: keyRef.current });
      } else {
        queryClient.setQueryData<TData>(keyRef.current, next);
      }
    },
    () => void queryClient.invalidateQueries({ queryKey: keyRef.current }),
  );
  return useMemo(() => ({ ...query, liveStatus: status }), [query, status]);
}

/** Puts an item into a list by id, replacing an older copy or adding it at the start. */
export function upsertById<T extends { id: string }>(list: readonly T[] | undefined, item: T): T[] {
  const items = list ?? [];
  const index = items.findIndex((x) => x.id === item.id);
  if (index === -1) {
    return [item, ...items];
  }
  const next = [...items];
  next[index] = item;
  return next;
}
