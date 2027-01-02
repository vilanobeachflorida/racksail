import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import { FakeEventSource, fakeLive, testQueryClient } from "@/test/render";
import { ApiError } from "./api/client";
import { appendLogLine, type LogLine } from "./changes";
import { eventText, messageArguments, type TimelineEvent } from "./events";
import { createFormatters, scaleBytes } from "./format";
import { shellMessages } from "./i18n";
import {
  connectionLimit,
  LiveClient,
  LiveProvider,
  matchesEventType,
  pageProtocol,
  upsertById,
  useLiveQuery,
} from "./live";
import { useOptimistic } from "./optimistic";
import { validate } from "./schema";
import { withKeys } from "./utils";

describe("formatters", () => {
  const en = createFormatters(createIntl({ locale: "en", messages: shellMessages }));
  const de = createFormatters(createIntl({ locale: "de", messages: shellMessages }));

  it("format sizes in decimal units, or binary ones for memory", () => {
    expect(en.bytes(0)).toBe("0 B");
    expect(en.bytes(512)).toBe("512 B");
    expect(en.bytes(512, { perSecond: true })).toBe("512 B/s");
    expect(en.bytes(999, { perSecond: true })).toBe("999 B/s");
    expect(en.bytes(512, { binary: true })).toBe("512 B");
    expect(de.bytes(0)).toBe("0 B");
    expect(de.bytes(512)).toBe("512 B");
    expect(en.bytes(1_500)).toBe("1.5 kB");
    expect(en.bytes(1_500_000)).toBe("1.5 MB");
    expect(en.bytes(26_000_000_000)).toBe("26 GB");
    expect(en.bytes(64 * 1024 * 1024, { binary: true })).toBe("64 MiB");
    expect(en.bytes(1536, { binary: true })).toBe("1.5 KiB");
    expect(en.bytes(2_000_000, { perSecond: true })).toBe("2 MB/s");
    expect(en.bytes(2 * 1024 * 1024, { binary: true, perSecond: true })).toBe("2 MiB/s");
    expect(de.bytes(1_500_000)).toBe("1,5 MB");
    expect(scaleBytes(1024 ** 3, 1024)).toEqual({ value: 1, exponent: 3 });
  });

  it("format numbers, shares and durations for the locale", () => {
    expect(en.number(12345.6)).toBe("12,345.6");
    expect(de.number(12345.6)).toBe("12.345,6");
    expect(en.percent(0.256)).toBe("25.6%");
    expect(en.compact(1_234_000)).toBe("1.2M");
    expect(en.duration(0)).toBe("0 sec");
    expect(en.duration(3725)).toBe("1 hr 2 min");
    expect(en.duration(90061)).toBe("1 day 1 hr");
  });

  it("format dates in the viewer's time zone and relative to now", () => {
    const now = Date.UTC(2026, 9, 15, 12, 0, 0);
    expect(en.relative(now - 5 * 60_000, now)).toBe("5 minutes ago");
    expect(en.relative(now + 86_400_000, now)).toBe("tomorrow");
    expect(en.relative(now - 2 * 3600_000, now)).toBe("2 hours ago");
    expect(en.date(now)).toMatch(/2026/);
    expect(en.dateTime(now)).toMatch(/2026/);
  });

  it("write a size under a kilobyte in B, whatever its count", () => {
    expect(en.bytes(1)).toBe("1 B");
    expect(en.bytes(54)).toBe("54 B");
    expect(en.bytes(54, { perSecond: true })).toBe("54 B/s");
    expect(en.bytes(999)).toBe("999 B");
    expect(en.bytes(1000)).toBe("1 kB");
  });
});

describe("events", () => {
  const intl = createIntl({ locale: "en", messages: shellMessages });
  const event: TimelineEvent = {
    id: "evt_1",
    type: "core.changeset.applied",
    time: "2026-10-15T12:00:00Z",
    severity: "info",
    scope: { level: "server" },
    message: "Applied the change set",
  };

  it("show in the user's language when the catalogs have their type", () => {
    expect(eventText(intl, { ...event, data: { title: "Create example.com" } })).toBe(
      "Applied: Create example.com",
    );
  });

  it("fall back to the panel's words when the type or its data is unknown", () => {
    expect(eventText(intl, event)).toBe("Applied the change set");
    expect(eventText(intl, { ...event, type: "web.site.created" })).toBe("Applied the change set");
  });

  it("know which values a message needs", () => {
    expect(
      messageArguments("{n, plural, one {# site of {owner}} other {# sites}} on {when, date}"),
    ).toEqual(["n", "owner", "when"]);
    expect(messageArguments("No values")).toEqual([]);
  });
});

describe("job logs", () => {
  const line = (seq: number): LogLine => ({
    seq,
    time: "2026-10-15T12:00:00Z",
    level: "INFO",
    message: `line ${seq}`,
  });

  it("keep each line once and only the latest", () => {
    let lines: LogLine[] = [];
    for (const seq of [1, 2, 2, 1, 3]) {
      lines = appendLogLine(lines, line(seq));
    }
    expect(lines.map((l) => l.seq)).toEqual([1, 2, 3]);
    expect(appendLogLine(lines, line(4), 2).map((l) => l.seq)).toEqual([3, 4]);
  });
});

describe("withKeys", () => {
  it("makes unique keys from content", () => {
    expect(withKeys(["a", "b", "a", "a"], (x) => x).map(([k]) => k)).toEqual([
      "a",
      "b",
      "a#2",
      "a#3",
    ]);
  });
});

describe("JSON Schema validation", () => {
  const schema = {
    $defs: { port: { type: "integer", minimum: 1, maximum: 65535 } },
    type: "object",
    additionalProperties: false,
    required: ["name", "port"],
    properties: {
      name: { type: "string", minLength: 3, maxLength: 8, pattern: "^[a-z]+$" },
      port: { $ref: "#/$defs/port" },
      email: { type: "string", format: "email" },
      tags: { type: "array", items: { type: "string" }, maxItems: 2, uniqueItems: true },
      mode: { enum: ["fast", "safe"] },
      ratio: { type: ["number", "null"], multipleOf: 0.5 },
    },
  } as const;

  it("accepts a matching value", () => {
    expect(
      validate(schema, { name: "web", port: 443, tags: ["a"], mode: "safe", ratio: null }),
    ).toEqual([]);
    expect(validate(schema, { name: "web", port: 8080, ratio: 1.5 })).toEqual([]);
  });

  it("reports every problem with its path", () => {
    const issues = validate(schema, {
      name: "Web Site!",
      port: 0,
      email: "nope",
      tags: ["a", "a", "b"],
      mode: "slow",
      ratio: 0.3,
      extra: true,
    });
    const found = issues.map((i) => `${i.path}:${i.keyword}`);
    expect(found).toEqual(
      expect.arrayContaining([
        "name:maxLength",
        "name:pattern",
        "port:minimum",
        "email:format",
        "tags:maxItems",
        "tags:uniqueItems",
        "mode:enum",
        "ratio:multipleOf",
        "extra:additionalProperties",
      ]),
    );
    expect(validate(schema, {}).map((i) => i.path)).toEqual(["name", "port"]);
    expect(validate(schema, { name: 3, port: "x" }).map((i) => i.keyword)).toEqual([
      "type",
      "type",
    ]);
  });

  it("checks values as the JSON the server gets, where undefined is left out", () => {
    // Optional properties cleared to undefined aren't sent, so they aren't
    // there to be wrong; required ones are missing, once.
    expect(
      validate(schema, {
        name: "web",
        port: 443,
        email: undefined,
        mode: undefined,
        extra: undefined,
      }),
    ).toEqual([]);
    expect(validate(schema, { name: undefined, port: 443 })).toEqual([
      { path: "name", keyword: "required", params: { field: "name" } },
    ]);
    // In a list, an undefined item and a hole are null.
    const list = { type: "array", items: { type: ["string", "null"] }, uniqueItems: true } as const;
    expect(validate(list, ["a", undefined])).toEqual([]);
    // biome-ignore lint/suspicious/noSparseArray: a list with a hole, as JSON writes it
    expect(validate(list, [, "a", null])).toEqual([
      { path: "", keyword: "uniqueItems", params: {} },
    ]);
    expect(validate({ type: "array", items: { type: "string" } }, ["a", undefined])).toEqual([
      { path: "[1]", keyword: "type", params: { expected: "string", actual: "null" } },
    ]);
  });
});

/** Names that a query loads and a stream adds to. */
function Names({ load }: { load: () => Promise<string[]> }) {
  const { data } = useLiveQuery<string[], string>({
    queryKey: ["names"],
    queryFn: load,
    stream: { url: "/api/v1/events/stream", types: ["event"] },
    apply: (current, event) => [...(current ?? []), event.data],
  });
  return <p>{(data ?? []).join(", ")}</p>;
}

describe("live data", () => {
  /** A live client that keeps at most so many streams open, and has the others read again often. */
  function limitedLive(maxConnections: number) {
    const sources: FakeEventSource[] = [];
    const live = new LiveClient({
      open: (url) => {
        const source = new FakeEventSource(url);
        sources.push(source);
        return source as unknown as EventSource;
      },
      maxConnections,
      pollInterval: 20,
    });
    return { live, sources };
  }

  function wrapper(live = fakeLive()) {
    const client = testQueryClient();
    const wrapped = ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>
        <LiveProvider client={live.live}>{children}</LiveProvider>
      </QueryClientProvider>
    );
    return { client, ...live, Wrapper: wrapped };
  }

  it("keeps a query current from server-sent events", async () => {
    const { Wrapper, sources } = wrapper();
    const { result } = renderHook(
      () =>
        useLiveQuery<{ id: string; state: string }[], { id: string; state: string }>({
          queryKey: ["jobs"],
          queryFn: async () => [{ id: "job_1", state: "running" }],
          stream: { url: "/api/v1/jobs/events", types: ["job"] },
          apply: (jobs, event) => upsertById(jobs, event.data),
        }),
      { wrapper: Wrapper },
    );
    await waitFor(() => expect(result.current.data).toHaveLength(1));
    expect(sources).toHaveLength(1);
    act(() => sources[0]?.open());
    await waitFor(() => expect(result.current.liveStatus).toBe("open"));
    act(() => sources[0]?.emit("job", { id: "job_1", state: "succeeded" }, "7"));
    act(() => sources[0]?.emit("job", { id: "job_2", state: "queued" }, "8"));
    await waitFor(() =>
      expect(result.current.data).toEqual([
        { id: "job_2", state: "queued" },
        { id: "job_1", state: "succeeded" },
      ]),
    );
  });

  it("gives the component what select picks while events update the cached data", async () => {
    const { Wrapper, sources, client } = wrapper();
    const { result } = renderHook(
      () =>
        useLiveQuery<{ id: string; state: string }[], { id: string; state: string }, number>({
          queryKey: ["jobs"],
          queryFn: async () => [{ id: "job_1", state: "running" }],
          stream: { url: "/api/v1/events/stream", types: ["job"] },
          apply: (jobs, event) => upsertById(jobs, event.data),
          select: (jobs) => jobs.filter((job) => job.state === "running").length,
        }),
      { wrapper: Wrapper },
    );
    await waitFor(() => expect(result.current.data).toBe(1));
    act(() => sources[0]?.open());
    act(() => sources[0]?.emit("job", { id: "job_2", state: "running" }));
    await waitFor(() => expect(result.current.data).toBe(2));
    expect(client.getQueryData(["jobs"])).toEqual([
      { id: "job_2", state: "running" },
      { id: "job_1", state: "running" },
    ]);
  });

  it("doesn't stream data the panel doesn't have", async () => {
    const { Wrapper, sources } = wrapper();
    const { result } = renderHook(
      () =>
        useLiveQuery<string[], string>({
          queryKey: ["missing"],
          queryFn: async () => {
            throw new ApiError(404, { type: "about:blank", code: "core.not_found", status: 404 });
          },
          stream: { url: "/api/v1/events/stream", types: ["event"] },
          apply: (names, event) => [...(names ?? []), event.data],
        }),
      { wrapper: Wrapper },
    );
    await waitFor(() => expect(result.current.isError).toBe(true));
    // The stream opened alongside the load and closed once the panel said
    // it has no such data; it isn't tried again.
    expect(sources.every((source) => source.closed)).toBe(true);
    const opened = sources.length;
    act(() => sources[0]?.fail(true));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(sources).toHaveLength(opened);
  });

  it("shares one connection per stream and reconnects when the server refuses it", async () => {
    const { live, sources } = fakeLive();
    const seen: string[] = [];
    const resets: string[] = [];
    const off1 = live.subscribe("/s", ["a"], {
      onEvent: (e) => seen.push(`1:${e.type}:${String(e.data)}`),
      onReset: (reason) => resets.push(reason),
    });
    const off2 = live.subscribe("/s", ["a", "b"], {
      onEvent: (e) => seen.push(`2:${e.type}:${String(e.data)}`),
    });
    expect(sources).toHaveLength(1);
    sources[0]?.open();
    sources[0]?.emit("a", "x", "41");
    sources[0]?.emit("b", "y", "42");
    expect(seen).toEqual(["1:a:x", "2:a:x", "2:b:y"]);
    expect(resets).toEqual([]);
    // The server refused the stream. A new connection can't say where it
    // left off, so once it's open, subscribers read their data again.
    sources[0]?.fail(true);
    await waitFor(() => expect(sources).toHaveLength(2));
    expect(sources[1]?.url).toBe("/s");
    sources[1]?.open();
    expect(resets).toEqual(["reconnect"]);
    // The server says the client fell behind.
    sources[1]?.emit("resync", { reason: "lagging" });
    expect(resets).toEqual(["reconnect", "resync"]);
    expect(seen).toHaveLength(3);
    off1();
    off2();
    expect(sources[1]?.closed).toBe(true);
  });

  it("has subscribers read again when a stream opens again after its last one left", () => {
    const { live, sources } = fakeLive();
    const resets: string[] = [];
    const follow = (who: string) =>
      live.subscribe("/s", ["a"], { onEvent: () => {}, onReset: () => resets.push(who) });
    const off1 = follow("first");
    sources[0]?.open();
    expect(resets).toEqual([]);
    // The screen goes, its connection with it, and comes back: what
    // happened in between came over no connection.
    off1();
    expect(sources[0]?.closed).toBe(true);
    follow("again");
    expect(sources).toHaveLength(2);
    expect(resets).toEqual([]);
    sources[1]?.open();
    expect(resets).toEqual(["again"]);
    // A stream never open before starts from what its subscribers load.
    live.subscribe("/t", ["a"], { onEvent: () => {}, onReset: () => resets.push("other") });
    sources[2]?.open();
    expect(resets).toEqual(["again"]);
  });

  it("reads a live query again once a screen shown again has its stream back", async () => {
    const { Wrapper, sources } = wrapper();
    let calls = 0;
    const load = async () => {
      calls++;
      return [`load ${calls}`];
    };
    const { rerender } = render(
      <Wrapper>
        <Names load={load} />
      </Wrapper>,
    );
    expect(await screen.findByText("load 1")).toBeInTheDocument();
    act(() => sources[0]?.open());
    rerender(<Wrapper>{null}</Wrapper>);
    expect(sources[0]?.closed).toBe(true);
    // Shown again, it has what it loaded, which is older than its new
    // connection, until that connection opens.
    rerender(
      <Wrapper>
        <Names load={load} />
      </Wrapper>,
    );
    expect(screen.getByText("load 1")).toBeInTheDocument();
    expect(sources).toHaveLength(2);
    act(() => sources[1]?.open());
    expect(await screen.findByText("load 2")).toBeInTheDocument();
    expect(calls).toBe(2);
  });

  it("carries what subscribers pick by kind or type over one connection a stream", () => {
    const { live, sources } = fakeLive();
    const seen: string[] = [];
    const hear = (who: string) => ({
      onEvent: (e: { data: unknown }) => seen.push(`${who}:${JSON.stringify(e.data)}`),
    });
    live.subscribe("/api/v1/resources/stream?kind=web.site", ["notice"], hear("sites"));
    live.subscribe(
      "/api/v1/resources/stream?kind=dns.zone&kind=dns.record",
      ["notice"],
      hear("dns"),
    );
    live.subscribe("/api/v1/events/stream?type=security.*", ["event"], hear("security"));
    live.subscribe("/api/v1/events/stream", ["event"], hear("timeline"));
    // Picking by owner is the panel's to do, so that stream connects apart.
    live.subscribe("/api/v1/resources/stream?scope=server", ["notice"], hear("server"));
    expect(sources.map((s) => s.url)).toEqual([
      "/api/v1/resources/stream",
      "/api/v1/events/stream",
      "/api/v1/resources/stream?scope=server",
    ]);
    for (const source of sources) {
      source.open();
    }
    sources[0]?.emit("notice", { kind: "dns.record" });
    sources[0]?.emit("notice", { kind: "mail.domain" });
    sources[1]?.emit("event", { type: "security.ban.added" });
    sources[1]?.emit("event", { type: "web.site.created" });
    expect(seen).toEqual([
      'dns:{"kind":"dns.record"}',
      'security:{"type":"security.ban.added"}',
      'timeline:{"type":"security.ban.added"}',
      'timeline:{"type":"web.site.created"}',
    ]);
  });

  it("matches event types as the panel does", () => {
    expect(matchesEventType("security.*", "security.ban.added")).toBe(true);
    expect(matchesEventType("core.safe_mode.*", "core.safe_mode.entered")).toBe(true);
    expect(matchesEventType("core.hook.disabled", "core.hook.disabled")).toBe(true);
    expect(matchesEventType("core.hook.disabled", "core.hook.enabled")).toBe(false);
    expect(matchesEventType("web.site.?", "web.site.x")).toBe(true);
    expect(matchesEventType("security.*", "securityx.ban")).toBe(false);
    expect(matchesEventType("web*", "web/site")).toBe(false);
  });

  it("keeps four streams open over HTTP/1.1, which allows six connections, and any number over HTTP/2", () => {
    expect(connectionLimit("http/1.1")).toBe(4);
    expect(connectionLimit("")).toBe(4);
    expect(connectionLimit("h2")).toBe(Number.POSITIVE_INFINITY);
    expect(connectionLimit("h3")).toBe(Number.POSITIVE_INFINITY);
  });

  it("takes a page served over TLS whose browser doesn't say how for HTTP/2, which the panel speaks there", () => {
    expect(connectionLimit(pageProtocol("", "https:"))).toBe(Number.POSITIVE_INFINITY);
    expect(connectionLimit(pageProtocol("", "http:"))).toBe(4);
    expect(pageProtocol("http/1.1", "https:")).toBe("http/1.1");
    expect(pageProtocol("h3", "https:")).toBe("h3");
  });

  it("gives the streams asked for last the connections there are and has the rest read again", async () => {
    const { live, sources } = limitedLive(2);
    const resets: string[] = [];
    const statuses: string[] = [];
    const follow = (url: string) =>
      live.subscribe(url, ["e"], {
        onEvent: () => {},
        onReset: (reason) => resets.push(`${url} ${reason}`),
        onStatus: (status) => url === "/a" && statuses.push(status),
      });
    const open = () => sources.filter((s) => !s.closed).map((s) => s.url);
    follow("/a");
    follow("/b");
    for (const source of sources) {
      source.open();
    }
    const offC = follow("/c");
    // A third stream takes the connection of the one asked for first,
    // which says it waits rather than that it's connecting.
    expect(open()).toEqual(["/b", "/c"]);
    expect(statuses.at(-1)).toBe("waiting");
    // Meanwhile its subscribers read their data again every so often.
    await waitFor(() => expect(resets.filter((r) => r === "/a waiting").length).toBeGreaterThan(1));
    expect(resets.filter((r) => r !== "/a waiting")).toEqual([]);
    // Asked for again, it gets a connection back from the one that waited least.
    follow("/a");
    expect(open()).toEqual(["/c", "/a"]);
    // Once a stream closes, the one waiting connects, and reads again once
    // it's open, as after any break.
    offC();
    expect(open()).toEqual(["/a", "/b"]);
    const before = resets.length;
    sources.at(-1)?.open();
    expect(resets.slice(before)).toEqual(["/b reconnect"]);
    live.close();
    expect(open()).toEqual([]);
  });

  it("has a stream that waits before it ever opened read again once it connects", () => {
    const { live, sources } = limitedLive(1);
    const resets: string[] = [];
    const statuses: string[] = [];
    live.subscribe("/a", ["e"], {
      onEvent: () => {},
      onReset: (reason) => resets.push(reason),
      onStatus: (status) => statuses.push(status),
    });
    // Another stream is asked for before the first one opens.
    const offB = live.subscribe("/b", ["e"], { onEvent: () => {} });
    expect(statuses.at(-1)).toBe("waiting");
    offB();
    sources.at(-1)?.open();
    // What happened while it waited didn't reach it.
    expect(statuses.at(-1)).toBe("open");
    expect(resets).toEqual(["reconnect"]);
    live.close();
  });

  it("reads a live query again while its stream waits for a connection", async () => {
    const limited = limitedLive(1);
    const { Wrapper } = wrapper(limited);
    let calls = 0;
    const { result } = renderHook(
      () =>
        useLiveQuery<number, string>({
          queryKey: ["count"],
          queryFn: async () => ++calls,
          stream: { url: "/api/v1/events/stream", types: ["event"] },
          apply: () => undefined,
        }),
      { wrapper: Wrapper },
    );
    await waitFor(() => expect(result.current.data).toBe(1));
    expect(result.current.liveStatus).toBe("connecting");
    const off = limited.live.subscribe("/api/v1/inbox/stream", ["changed"], { onEvent: () => {} });
    await waitFor(() => expect(result.current.liveStatus).toBe("waiting"));
    await waitFor(() => expect(result.current.data).toBeGreaterThan(2));
    off();
    await waitFor(() => expect(result.current.liveStatus).toBe("connecting"));
    const settled = calls;
    await new Promise((resolve) => setTimeout(resolve, 60));
    // Connected again, it no longer reads on a timer.
    expect(calls).toBe(settled);
  });

  it("reads a live query again after a reconnect", async () => {
    const { Wrapper, sources } = wrapper();
    let calls = 0;
    const { result } = renderHook(
      () =>
        useLiveQuery<string[], string>({
          queryKey: ["names"],
          queryFn: async () => {
            calls++;
            return [`load ${calls}`];
          },
          stream: { url: "/api/v1/events/stream", types: ["event"] },
          apply: (names, event) => [...(names ?? []), event.data],
        }),
      { wrapper: Wrapper },
    );
    await waitFor(() => expect(result.current.data).toEqual(["load 1"]));
    act(() => sources[0]?.open());
    act(() => sources[0]?.emit("event", "a"));
    await waitFor(() => expect(result.current.data).toEqual(["load 1", "a"]));
    // The connection dropped and the browser reconnected by itself; what
    // happened in between may be lost.
    act(() => sources[0]?.fail(false));
    act(() => sources[0]?.open());
    await waitFor(() => expect(result.current.data).toEqual(["load 2"]));
    expect(calls).toBe(2);
  });
});

/** A button that shows the new name at once, while it's saved. */
function NameChange({ save }: { save: () => Promise<string> }) {
  const optimistic = useOptimistic<string>(["name"]);
  const change = () => optimistic(() => "new", save).catch(() => {});
  return (
    <button type="button" onClick={() => void change()}>
      change
    </button>
  );
}

describe("optimistic updates", () => {
  it("show the change at once and roll it back when the server refuses", async () => {
    const client = testQueryClient();
    client.setQueryData(["name"], "old");
    let fail = true;
    const save = async () => {
      await new Promise((r) => setTimeout(r, 10));
      if (fail) {
        throw new Error("refused");
      }
      return "new";
    };
    render(
      <QueryClientProvider client={client}>
        <NameChange save={save} />
      </QueryClientProvider>,
    );
    const seen: unknown[] = [];
    const unsubscribe = client
      .getQueryCache()
      .subscribe(() => seen.push(client.getQueryData(["name"])));
    act(() => screen.getByRole("button").click());
    // The new value shows while the request runs, then the old one comes back.
    await waitFor(() => expect(seen).toContain("new"));
    await waitFor(() => expect(client.getQueryData(["name"])).toBe("old"));
    unsubscribe();
    fail = false;
    act(() => screen.getByRole("button").click());
    await waitFor(() => expect(client.getQueryData(["name"])).toBe("new"));
  });
});
