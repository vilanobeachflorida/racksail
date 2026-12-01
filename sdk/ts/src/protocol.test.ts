import assert from "node:assert/strict";
import { join } from "node:path";
import { test } from "node:test";
import { bare } from "../test/fixtures.ts";
import { checkCalls, Protocol } from "../test/protocol.ts";
import { deny, failed, writeFile, type JSONObject } from "./index.ts";
import { FakePanel, Failure } from "./testing.ts";

const protocol = new Protocol();

// The checks find what the document doesn't allow, or the round trip
// below would pass whatever went over.
test("the protocol checks find what the document doesn't allow", () => {
  const cases: [string, string, unknown, string][] = [
    ["a missing field", "HookCall", { point: "web.site.create.validate" }, "kind is missing"],
    ["an unknown field", "HookReply", { deny: true, why: "x" }, "why isn't a field"],
    ["a wrong type", "HookReply", { deny: "yes" }, "isn't of type"],
    ["a value not listed", "HookCall", { point: "a.b", kind: "approve" }, "isn't one of"],
    ["a nested field", "KindPlan", { steps: [{ op: 7 }] }, "body.steps[0].op"],
    ["a pattern", "SSHEndpoint", { host: "h", user: "-oProxyCommand=x", hostKey: "SHA256:x" }, "doesn't match"],
    ["a format", "BillingPeriod", { start: "yesterday", end: "2026-11-01T00:00:00Z" }, "isn't a date-time"],
    ["an address", "FailoverRoute", { address: "198.51.100", server: "1" }, "isn't a ip"],
    ["a length", "ImportWarning", { message: "" }, "shorter than"],
    ["a referenced schema", "HookReply", { changeSet: { changes: "all" } }, "body.changeSet.changes"],
    ["a change's state", "ResourceChange", { op: "update", kind: "web.site", id: "site_01", scope: { level: "server" }, source: { type: "request" }, state: "planned" }, "isn't one of"],
  ];
  for (const [name, schema, body, says] of cases) {
    const found = protocol.check({ $ref: `#/components/schemas/${schema}` }, body);
    assert.ok(found.join("; ").includes(says), `${name}: the checks found ${JSON.stringify(found)}, not ${says}`);
  }
  assert.equal(protocol.operation("POST", "/provide/notifier/send")?.operationId, "provide");
  assert.equal(protocol.operation("POST", "/provide/dns/zones")?.operationId, "provideDnsZones");
  assert.equal(protocol.operation("GET", "/ui/assets/app.js")?.operationId, "screen");
});

// Everything the fake panel sends an add-on built with the SDK, and
// everything the add-on answers, is what spec/addon-protocol.json says:
// the SDK's types and the fake panel stay with the panel's protocol.
test("calls and answers follow the protocol", async () => {
  const addon = bare({
    permissions: {
      read: [{ kind: "web.site", fields: ["domains"], labels: true }, { kind: "chat.room" }],
      write: [{ kind: "backups.policy", fields: ["retention.days"] }],
    },
  });
  addon.validate<{ domains?: string[] }>("web.site.create.validate", (call) => {
    if (call.change?.after?.domains?.includes("blocked.example.com")) throw deny("blocked.example.com may not be hosted here");
  });
  addon.validate("core.user.signin.validate", () => undefined);
  addon.modify<JSONObject>("backups.policy.*.plan", (call) => {
    for (const ch of call.changes) if (ch.after) ch.after["retention"] = { days: 30 };
  });
  addon.observe("web.site.*.applied", () => undefined);
  addon.observe("core.user.signin", () => undefined);
  addon.system("system.caddy.config", (call) => {
    call.config["admin"] = { disabled: true };
  });
  addon.provideDNS(() => ({
    zones: () => ["example.com"],
    records: () => [{ name: "www.example.com", type: "A", ttl: 300, value: "192.0.2.10" }, { name: "example.com", type: "TXT", value: "v=spf1 -all" }],
    setRecords: () => undefined,
  }));
  addon.provideAI(() => ({
    chat: () => ({ text: "Nothing is down.", toolCalls: [{ id: "call_1", name: "list_sites", arguments: {} }], usage: { input: 9, output: 4 }, stop: "end_turn" }),
  }));
  addon.provideBilling(() => ({ notify: () => undefined }));
  addon.provideFailoverIPs(() => ({
    list: () => [{ address: "198.51.100.40", target: "101", id: "ip-1" }, { address: "2001:db8:1::/64" }],
    route: () => undefined,
  }));
  addon.provide("importer", "scan", () => {
    throw failed("the source can't be reached");
  });
  addon.kind(
    {
      name: "chat.room", prefix: "room", scope: "server", title: "Room", plural: "rooms", description: "A chat room.",
      schema: { type: "object", properties: { name: { type: "string" }, topic: { type: "string" } } },
      status: { type: "object", properties: { members: { type: "integer" } } },
      actions: [{ name: "rename", summary: "Rename the room", risk: "low" }],
    },
    (call) => {
      if (call.action) return { spec: { name: "ops", topic: "renamed" } };
      return {
        steps: [writeFile("Write the room", join(call.dir, `${call.resource.id}.json`), JSON.stringify(call.resource.spec), 0o600)],
        effects: [{ type: "network", action: "create", target: "chat.example.com", detail: "the room" }],
      };
    },
    (call) => (call.action ? { output: { renamed: true } } : { status: { members: 3 } }),
  );
  const seen = checkCalls(addon, protocol);
  const panel = await FakePanel.start(addon);
  try {
    assert.equal((await panel.health()).status, "ok");
    const site = { op: "create" as const, kind: "web.site", id: "site_01", after: { domains: ["blocked.example.com"] } };
    assert.equal((await panel.validate("web.site.create.validate", site)).denied, true);
    assert.equal((await panel.validate("web.site.create.validate", { ...site, after: { domains: ["example.com"] } })).denied, false);
    await panel.check("core.user.signin.validate", { user: "ada", source: "ui" });
    const policy = { name: "nightly", retention: { days: 7 } };
    await panel.modify("backups.policy.update.plan", { op: "update", kind: "backups.policy", id: "bpol_01", before: policy, after: policy });
    await panel.observe("web.site.create.applied", site);
    await panel.notify("core.user.signin", { user: "ada" });
    await panel.system("system.caddy.config", "caddy", { apps: {} });
    await panel.provide("dns", "zones", { token: "t" });
    await panel.provide("dns", "records", { token: "t" }, { zone: "example.com" });
    await panel.provide("dns", "set-records", { token: "t" }, { zone: "example.com", set: { name: "www.example.com", type: "A", ttl: 300, values: ["192.0.2.11"] } });
    await panel.provide("ai", "chat", { apiKey: "k" }, {
      model: "large-2", maxTokens: 256, messages: [{ role: "user", content: "Is anything down?" }], tools: [{ name: "list_sites", schema: { type: "object" } }],
    });
    await panel.provide("billing", "notify", {}, {
      id: "evt_01", event: "hosting.usage.monthly", time: "2026-11-01T00:00:00Z", account: { id: "acct_01", slug: "acme" },
      usage: [{ meter: "hosting.bandwidth", unit: "bytes", value: 1073741824 }], period: { start: "2026-10-01T00:00:00Z", end: "2026-11-01T00:00:00Z" },
    });
    await panel.provide("failover-ip", "list");
    await panel.provide("failover-ip", "route", {}, { address: "198.51.100.40", server: "102" });
    // A failure is answered as problem details.
    await assert.rejects(panel.provide("importer", "scan"), (e: unknown) => e instanceof Failure && e.status === 502);
    const room = { id: "room_01", kind: "chat.room", spec: { name: "ops" } };
    await panel.apply(room);
    await panel.apply(room, { name: "rename", input: { topic: "renamed" } });
    await panel.plan({ ...room, deleted: true });
  } finally {
    await panel.close();
  }
  assert.deepEqual(seen.problems, []);
  // Two validate calls, a check, a modify, two observe calls, a system
  // call, three dns calls, four of other capabilities, the scan, and three
  // plans and two applies, each with its answer, and health's answer.
  assert.ok(seen.bodies >= 2 * 20 + 1, `${seen.bodies} bodies were checked`);
});
