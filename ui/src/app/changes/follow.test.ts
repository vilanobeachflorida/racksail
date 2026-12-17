import { QueryClient, type QueryKey } from "@tanstack/react-query";
import { createIntl } from "react-intl";
import { describe, expect, it, vi } from "vitest";
import type { ChangeSet } from "@/lib/changes";
import { shellMessages } from "@/lib/i18n";
import { LiveClient } from "@/lib/live";
import { FakeEventSource, fakeApi, json } from "@/test/render";
import { changeSet } from "@/test/resources";
import { addonEntriesKey } from "../addons";
import type { ShellState } from "../shell-state";
import { track } from "./follow";
import type { Followed, TrackerHost } from "./tracker";

/** A tracker's host that answers for one change set, and the queries it read again. */
function hostOf(answer: () => ChangeSet, live = new LiveClient()) {
  const queryClient = new QueryClient();
  const invalidated: QueryKey[] = [];
  vi.spyOn(queryClient, "invalidateQueries").mockImplementation(async (filters) => {
    invalidated.push(filters?.queryKey ?? []);
  });
  const fetched = vi.fn(() => json(answer()));
  const host: TrackerHost = {
    api: fakeApi({ [`GET /api/v1/changesets/${answer().id}`]: fetched }),
    live,
    queryClient,
    followed: new Map<string, Followed>(),
    current: () => ({
      intl: createIntl({ locale: "en", messages: shellMessages }),
      shell: { showJob: () => {} } as unknown as ShellState,
      allowed: () => true,
    }),
    setLast: () => {},
    confirm: () => {},
    guard: (run) => run(),
    track: () => {},
    undo: async () => {},
  };
  return { host, invalidated, fetched };
}

/** Follows a change set that is done already, and returns the queries it read again. */
async function finished(cs: ChangeSet): Promise<QueryKey[]> {
  const { host, invalidated, fetched } = hostOf(() => cs);
  track(host, cs, { quiet: true });
  await vi.waitFor(() => expect(fetched).toHaveBeenCalled());
  return invalidated;
}

const applied = (kind: string) =>
  changeSet({
    state: "applied",
    dryRun: false,
    changes: [
      {
        op: "update",
        kind,
        id: "addon_01jq0000000000000000000001",
        scope: { level: "server" },
        source: { type: "request" },
      },
    ],
  });

describe("following a change to the end", () => {
  it("reads again what any change makes out of date", async () => {
    const keys = await finished(applied("core.webhook"));
    expect(keys).toEqual([["resources"], ["changesets"]]);
  });

  it("reads add-ons' kinds and entries again once an add-on changed", async () => {
    const keys = await finished(applied("core.addon"));
    expect(keys).toContainEqual(["kinds"]);
    expect(keys).toContainEqual([...addonEntriesKey]);
  });

  it("reads add-ons' entries again once an account's add-on changed", async () => {
    const keys = await finished(applied("core.account_addon"));
    expect(keys).toContainEqual([...addonEntriesKey]);
    expect(keys).not.toContainEqual(["kinds"]);
  });
});

describe("following a change while its job's stream waits for a connection", () => {
  it("asks the change set whether it ended, as the stream says nothing meanwhile", async () => {
    const sources: FakeEventSource[] = [];
    const live = new LiveClient({
      open: (url) => {
        const source = new FakeEventSource(url);
        sources.push(source);
        return source as unknown as EventSource;
      },
      maxConnections: 1,
      pollInterval: 20,
    });
    const applying = changeSet({ state: "applying", dryRun: false, job: "job_1" });
    let now = applying;
    const { host, invalidated, fetched } = hostOf(() => now, live);
    track(host, applying, { quiet: true });
    expect(sources.map((s) => s.url)).toEqual(["/api/v1/jobs/job_1/stream"]);
    // A stream asked for since takes the one connection there is.
    live.subscribe("/api/v1/other/stream", ["changed"], { onEvent: () => {} });
    await vi.waitFor(() => expect(fetched.mock.calls.length).toBeGreaterThan(1));
    expect(invalidated).toEqual([]);
    expect(host.followed.get(applying.id)?.done).toBe(false);
    now = { ...applying, state: "applied" };
    await vi.waitFor(() => expect(invalidated).toContainEqual(["resources"]));
    expect(host.followed.get(applying.id)?.done).toBe(true);
    live.close();
  });
});
