import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { connect } from "node:net";
import { join } from "node:path";
import { afterEach, beforeEach, describe, test } from "node:test";
import { bare } from "../test/fixtures.ts";
import { exchange, rawRequest } from "../test/wire.ts";
import {
  APIError, AddonError, Reply, checkSteps, decodeSettings, deny, invalid, matchPoint, removePath, writeFile, type Addon, type JSONObject,
} from "./index.ts";
import { FakePanel, Failure, diff } from "./testing.ts";

type Policy = { destinations?: string[]; name?: string; retention?: { days?: number; copies?: number } };

function helper(): { addon: Addon; seen: unknown[] } {
  const addon = bare();
  const seen: unknown[] = [];
  addon.validate("web.site.deploy.validate", (call) => {
    if (call.change?.labels?.["deploy-freeze"] === "true") throw deny("Deploys of this site are frozen.");
  }, { security: true, deadlineMs: 1500 });
  addon.modify<Policy>("backups.policy.create.plan", (call) => {
    for (const ch of call.changes) {
      const after = (ch.after ??= {});
      after.destinations = [...(after.destinations ?? []), "bdst_offsite"];
    }
  });
  addon.observe("web.site.*.applied", async (call) => {
    const sites = await addon.panel?.all("web.site");
    seen.push([call.point, call.changes[0]?.after, sites?.map((s) => s.spec)]);
  });
  addon.observe("backups.run.after", (call) => void seen.push([call.point, call.data]));
  addon.system("system.caddy.config", (call) => {
    call.config["headers"] = { "X-Helper": "1" };
  });
  addon.provideDNS((settings) => {
    decodeSettings(settings, ["secret"]);
    if (!settings["secret"]) throw invalid("the connection needs a token as its secret");
    return {
      zones: () => ["example.com"],
      records: (zone) => [{ name: "www." + zone, type: "A", value: "203.0.113.10" }],
      setRecords: (zone, set) => void seen.push(["set", zone, set]),
    };
  });
  addon.kind<{ text: string }>(
    { name: "helper.note", prefix: "hnote", scope: "server", title: "Note", plural: "notes", description: "A note the helper writes.", schema: { type: "object" } },
    (call) => ({ steps: [writeFile("Write the note", join(call.dir, "note.txt"), call.resource.spec.text)] }),
    (call) => ({ status: { written: call.results?.length ?? 0 } }),
  );
  addon.route("GET", "/sites/{id}/hello", "Say hello", (req) => ({ site: req.params["id"], to: req.actor?.name, permissions: req.actor?.permissions }));
  addon.route("POST", "/notes", "Keep a note", (req) => {
    const note = req.json<{ text: string }>();
    seen.push(["note", note]);
    return Reply.json(201, { kept: note?.text });
  });
  addon.route("PUT", "/notes/{id}", "Replace a note", (req) => ({
    id: req.params["id"], bytes: req.body.length, chunked: req.headers["transfer-encoding"] === "chunked",
  }));
  addon.route("DELETE", "/notes/{id}", "Forget a note", () => new Reply(204));
  addon.route("GET", "/shapes", "Answer data shaped like a reply", () => ({ status: 201, body: "data, not a reply" }));
  addon.screens((req) => Reply.html(`<p>${req.path}</p>`));
  return { addon, seen };
}

describe("an add-on", () => {
  let addon: Addon;
  let seen: unknown[];
  let panel: FakePanel;

  beforeEach(async () => {
    ({ addon, seen } = helper());
    panel = await FakePanel.start(addon);
    panel.kindTitle("backups.policy", "Backup policy");
  });

  afterEach(() => panel.close());

  test("answers how it is", async () => {
    assert.deepEqual(await panel.health(), { status: "ok", version: "1.0.0", apiVersion: "v1" });
  });

  test("refuses with a validate hook", async () => {
    const change = { op: "action" as const, action: "deploy", kind: "web.site", id: "site_01", labels: { "deploy-freeze": "true" } };
    assert.deepEqual(await panel.validate("web.site.deploy.validate", change), { denied: true, reason: "Deploys of this site are frozen." });
    assert.deepEqual(await panel.validate("web.site.deploy.validate", { ...change, labels: {} }), { denied: false, reason: "" });
  });

  test("judges one change of a set", async () => {
    const cs = panel.changeSet([
      { op: "update", kind: "backups.policy", id: "bpol_01", before: { destinations: [] }, after: { destinations: ["bdst_a"] } },
      { op: "action", action: "deploy", kind: "web.site", id: "site_01", labels: { "deploy-freeze": "true" } },
    ]);
    assert.equal(cs.title, "Update backup policy and deploy site");
    assert.equal(cs.risk, "medium");
    assert.deepEqual(await panel.validateSet("web.site.deploy.validate", cs, 1), { denied: true, reason: "Deploys of this site are frozen." });
  });

  test("modifies within its permissions", async () => {
    const cs = await panel.modify("backups.policy.create.plan", { op: "create", kind: "backups.policy", id: "bpol_01", after: { destinations: ["bdst_local"] } });
    assert.deepEqual(cs.changes[0]?.after, { destinations: ["bdst_local", "bdst_offsite"] });
    assert.deepEqual(cs.changes[0]?.diff, [{ path: "destinations", op: "add", after: ["bdst_local", "bdst_offsite"] }]);
    assert.deepEqual(cs.contributions?.[0]?.changes, [0]);
    assert.deepEqual(cs.contributions?.[0]?.source, { type: "addon", name: "site-helper", hook: "backups.policy.create.plan" });
  });

  test("modifies nothing beyond its permissions", async () => {
    const rogue = bare();
    rogue.modify<Policy>("backups.policy.*.plan", (call) => {
      const ch = call.changes[0];
      if (ch?.after) ch.after.name = "renamed";
    });
    const p = await FakePanel.start(rogue);
    try {
      await assert.rejects(p.modify("backups.policy.create.plan", { op: "create", kind: "backups.policy", id: "bpol_01", after: { name: "x" } }), /changed name/);
    } finally {
      await p.close();
    }
  });

  test("modifies nested fields as far as they are granted", async () => {
    const keeper = bare();
    keeper.modify<Policy>("backups.policy.update.plan", (call) => {
      const retention = call.changes[0]?.after?.retention;
      if (!retention) return;
      retention.days = 30;
      if (call.changeSet?.changes[0]?.id === "bpol_02") retention.copies = 9;
    });
    const before = { retention: { days: 7, copies: 2 }, name: "nightly" };
    const p = await FakePanel.start(keeper);
    try {
      const cs = await p.modify("backups.policy.update.plan", { op: "update", kind: "backups.policy", id: "bpol_01", before, after: before });
      assert.deepEqual(cs.changes[0]?.after, { retention: { days: 30, copies: 2 }, name: "nightly" });
      assert.deepEqual(cs.changes[0]?.diff, [{ path: "retention.days", op: "replace", before: 7, after: 30 }]);
      await assert.rejects(p.modify("backups.policy.update.plan", { op: "update", kind: "backups.policy", id: "bpol_02", before, after: before }), /retention\.copies/);
    } finally {
      await p.close();
    }
  });

  test("adds changes and effects", async () => {
    const offsite = bare();
    offsite.modify<Policy>("backups.policy.create.plan", (call) => {
      call.add({ op: "create", kind: "backups.policy", after: { destinations: ["bdst_offsite"] } });
      call.addEffect({ type: "network", action: "notify", target: "offsite.example.com" });
    });
    const p = await FakePanel.start(offsite);
    try {
      p.defaults("backups.policy", { retention: { days: 7 } });
      const cs = await p.modify("backups.policy.create.plan", { op: "create", kind: "backups.policy", id: "bpol_01", after: { destinations: ["bdst_local"] } });
      const added = cs.changes[1];
      assert.deepEqual(added?.source, { type: "addon", name: "site-helper", hook: "backups.policy.create.plan" });
      assert.deepEqual(added?.after, { destinations: ["bdst_offsite"], retention: { days: 7 } });
      assert.ok(added?.id);
      assert.equal(cs.effects[0]?.contributor, "addon:site-helper");
      assert.deepEqual(cs.contributions?.[0]?.changes, [1]);
      assert.deepEqual(cs.contributions?.[0]?.effects, [0]);
    } finally {
      await p.close();
    }
  });

  test("adds nothing it may not write", async () => {
    const cases: [JSONObject, RegExp][] = [
      [{ op: "create", kind: "web.site", after: { domains: [] } }, /web\.site/],
      [{ op: "create", kind: "backups.policy", after: { name: "x" } }, /name/],
      [{ op: "delete", kind: "backups.policy", id: "bpol_01" }, /delete/],
      [{ op: "create", kind: "backups.policy", labels: { a: "b" }, after: {} }, /labels/],
    ];
    for (const [added, refused] of cases) {
      const adder = bare();
      adder.modify("backups.policy.create.plan", (call) => call.add(added as never));
      const p = await FakePanel.start(adder);
      try {
        p.put("backups.policy", { id: "bpol_01", spec: {} });
        await assert.rejects(p.modify("backups.policy.create.plan", { op: "create", kind: "backups.policy", id: "bpol_09", after: {} }), refused);
      } finally {
        await p.close();
      }
    }
  });

  test("observes with only what it may read", async () => {
    panel.put("web.site", { id: "site_01", spec: { domains: [{ name: "example.com" }], repository: "secret" } });
    await panel.observe("web.site.deploy.applied", {
      op: "action", action: "deploy", kind: "web.site", id: "site_01", after: { domains: [{ name: "example.com" }], repository: "secret" },
    });
    assert.deepEqual(seen[0], ["web.site.deploy.applied", { domains: [{ name: "example.com" }] }, [{ domains: [{ name: "example.com" }] }]]);
    await panel.notify("backups.run.after", { name: "nightly" });
    assert.deepEqual(seen[1], ["backups.run.after", { name: "nightly" }]);
  });

  test("is sent nothing of a change set it may not read", () => {
    const cs = panel.changeSet([{ op: "update", kind: "mail.mailbox", id: "mbox_01", before: { quota: 1 }, after: { quota: 2 }, labels: { team: "a" } }]);
    assert.deepEqual(panel.grants.filterSet(cs).changes[0], {
      op: "update", kind: "mail.mailbox", id: "mbox_01", scope: { level: "server" }, source: { type: "request" },
    });
    assert.deepEqual(diff({ a: [1, 2], b: { c: true } }, { a: [1], b: { c: true }, "d e": 1 }), [
      { path: "a[1]", op: "remove", before: 2 }, { path: '["d e"]', op: "add", after: 1 },
    ]);
  });

  test("patches configuration", async () => {
    assert.deepEqual(await panel.system("system.caddy.config", "caddy", {}), { headers: { "X-Helper": "1" } });
  });

  test("provides dns", async () => {
    const settings = { secret: "token" };
    assert.deepEqual(await panel.provide("dns", "zones", settings), { zones: ["example.com"] });
    const records = await panel.provide<{ records: { name: string }[] }>("dns", "records", settings, { zone: "example.com" });
    assert.equal(records.records[0]?.name, "www.example.com");
    const set = { name: "www.example.com", type: "A", values: ["203.0.113.11"] };
    await panel.provide("dns", "set-records", settings, { zone: "example.com", set });
    assert.deepEqual(seen.at(-1), ["set", "example.com", set]);
    await assert.rejects(panel.provide("dns", "zones", {}), /token/);
    await assert.rejects(panel.provide("dns", "zones", { secret: "token", acount: "x" }), /doesn't know/);
    await assert.rejects(panel.provide("dns", "records", settings, { zone: "example.com", type: "A" }),
      (e: unknown) => e instanceof Failure && e.status === 422 && e.code === "addon.invalid");
    await assert.rejects(panel.provide("dns", "set-records", settings, { zone: "example.com", set: { ...set, values: "x" } }), /values/);
  });

  test("plans and applies its kind", async () => {
    const { plan, applied } = await panel.apply({ kind: "helper.note", id: "hnote_01", spec: { text: "hello" } });
    assert.equal(plan.steps?.length, 1);
    assert.deepEqual(applied, { status: { written: 1 } });
    assert.equal(readFileSync(join(panel.kindDir, "note.txt"), "utf8"), "hello");
  });

  test("refuses its own plan when the panel would", async () => {
    const escaping = bare();
    escaping.kind(
      { name: "helper.note", prefix: "hnote", scope: "server", title: "Note", plural: "notes", description: "A note.", schema: { type: "object" } },
      () => ({ steps: [writeFile("Write the note", "/etc/note.txt", "x")] }),
      () => ({}),
    );
    const p = await FakePanel.start(escaping);
    try {
      await assert.rejects(p.plan({ kind: "helper.note", id: "hnote_01" }), (e: unknown) => e instanceof Failure && e.status === 502 && /outside/.test(e.message));
    } finally {
      await p.close();
    }
  });

  test("serves routes and screens", async () => {
    const res = await panel.request("GET", "/sites/site_01/hello");
    assert.deepEqual([res.status, JSON.parse(res.body.toString())], [200, { site: "site_01", to: "ada" }]);
    // A token narrowed to some permissions comes with them, to be held to.
    const narrowed = await panel.request("GET", "/sites/site_01/hello", undefined, {
      type: "token", id: "tok_test", name: "guard scans", user: "user_test", source: "api", permissions: ["dns.*", "core.addon.use"],
    });
    assert.deepEqual(JSON.parse(narrowed.body.toString()), { site: "site_01", to: "guard scans", permissions: ["dns.*", "core.addon.use"] });
    const screen = await panel.screen("overview.html");
    assert.deepEqual([screen.status, screen.body.toString(), screen.headers["content-type"]], [200, "<p>/overview.html</p>", "text/html; charset=utf-8"]);
  });

  test("reads route bodies sent in chunks", async () => {
    const kept = await panel.request("POST", "/notes", { text: "hello" });
    assert.deepEqual([kept.status, JSON.parse(kept.body.toString())], [201, { kept: "hello" }]);
    assert.deepEqual(seen.at(-1), ["note", { text: "hello" }]);
    const replaced = await panel.request("PUT", "/notes/n1", "x".repeat(70000));
    assert.deepEqual([replaced.status, JSON.parse(replaced.body.toString())], [200, { id: "n1", bytes: 70000, chunked: true }]);
    const forgotten = await panel.request("DELETE", "/notes/n1");
    assert.deepEqual([forgotten.status, forgotten.body.length], [204, 0]);
  });

  test("answers data shaped like a reply as data", async () => {
    const res = await panel.request("GET", "/shapes");
    assert.deepEqual([res.status, JSON.parse(res.body.toString())], [200, { status: 201, body: "data, not a reply" }]);
  });

  test("answers what it doesn't serve with coded problems", async () => {
    const sock = join(panel.dir, "addon.sock");
    const cases: [string, string, number, string][] = [
      ["GET", "/routes/nowhere", 404, "addon.not_found"],
      ["PATCH", "/routes/notes/n1", 405, "addon.method_not_allowed"],
      ["POST", "/hooks/web.site.create.validate", 404, "addon.no_hook"],
      ["POST", "/provide/billing/charge", 404, "addon.no_method"],
      ["POST", "/kinds/helper.other/plan", 404, "addon.no_kind"],
      ["GET", "/elsewhere", 404, "addon.not_found"],
    ];
    for (const [method, path, status, code] of cases) {
      const [answer] = await exchange(sock, [rawRequest(method, path, Buffer.from('{"kind":"validate"}'))]);
      const p = JSON.parse(answer?.body.toString() ?? "{}");
      assert.deepEqual([answer?.status, p.status, p.code], [status, status, code], path);
      assert.ok(p.detail, path);
    }
    const [bad] = await exchange(sock, [rawRequest("POST", "/routes/notes", Buffer.from("{not json"), { chunked: true })]);
    assert.deepEqual([bad?.status, JSON.parse(bad?.body.toString() ?? "{}").code], [400, "addon.bad_request"]);
    const [call] = await exchange(sock, [rawRequest("POST", "/hooks/web.site.deploy.validate", Buffer.from("[1]"))]);
    assert.deepEqual([call?.status, JSON.parse(call?.body.toString() ?? "{}").code], [400, "addon.bad_call"]);
    const [index] = await exchange(sock, [rawRequest("POST", "/hooks/web.site.deploy.validate",
      Buffer.from(JSON.stringify({ kind: "validate", changeSet: { changes: [] }, change: 3 })))]);
    assert.deepEqual([index?.status, JSON.parse(index?.body.toString() ?? "{}").code], [400, "addon.bad_call"]);
  });

  test("keeps a connection after a body it didn't read", async () => {
    const body = Buffer.from(JSON.stringify({ text: "x".repeat(5000) }));
    const answers = await exchange(join(panel.dir, "addon.sock"), [
      rawRequest("PUT", "/routes/notes/n1", body, { chunked: true, keepAlive: true }),
      rawRequest("DELETE", "/routes/notes/n2", body, { chunked: true, keepAlive: true }),
      rawRequest("POST", "/routes/notes", body, { chunked: true }),
    ]);
    assert.deepEqual(answers.map((a) => a.status), [200, 204, 201]);
  });

  test("refuses bodies beyond the limit", async () => {
    const sock = join(panel.dir, "addon.sock");
    // In chunks, the add-on reads up to the limit and refuses what goes
    // beyond it.
    const chunks = [...Array.from({ length: 8 }, () => Buffer.alloc(1 << 20, 0x78)), Buffer.from("x")];
    const [chunked] = await exchange(sock, [rawRequest("POST", "/routes/notes", Buffer.alloc(0), { chunked: true, chunks, open: true })]);
    assert.deepEqual([chunked?.status, JSON.parse(chunked?.body.toString() ?? "{}").code], [413, "addon.too_large"]);
    // With a length, it refuses the body before reading it.
    const head = Buffer.from(`POST /routes/notes HTTP/1.1\r\nHost: addon\r\nContent-Length: ${9 << 20}\r\n\r\n`);
    const [whole] = await exchange(sock, [head]);
    assert.deepEqual([whole?.status, JSON.parse(whole?.body.toString() ?? "{}").code], [413, "addon.too_large"]);
  });

  test("calls the panel within its permissions", async () => {
    const client = addon.panel;
    assert.ok(client);
    await client.create("backups.policy", { spec: { destinations: ["bdst_local"] } }, { dryRun: true });
    assert.equal(panel.submitted.at(-1)?.dryRun, true);
    panel.put("backups.policy", { id: "bpol_01", spec: { destinations: [], name: "nightly" } });
    const code = (want: string) => (e: unknown) => e instanceof APIError && e.code === want;
    await assert.rejects(client.delete("backups.policy", "bpol_01"), code("core.forbidden"));
    await assert.rejects(client.update("backups.policy", "bpol_01", { spec: { destinations: [], name: "renamed" } }), code("addons.field_denied"));
    await assert.rejects(client.all("mail.mailbox"), code("core.forbidden"));
    await assert.rejects(client.do("PUT", "/api/v1/kinds/backups.policy/resources/bpol_01", { labels: { a: "b" } }), code("core.invalid"));
  });

  test("changes what it may through the panel", async () => {
    const client = addon.panel;
    assert.ok(client);
    panel.defaults("backups.policy", { schedule: "daily", retention: { days: 7 } });
    let cs = await client.create("backups.policy", { spec: { destinations: ["bdst_local"] } });
    const created = cs.changes[0];
    assert.deepEqual([cs.state, created?.state], ["applied", "done"]);
    assert.equal(cs.actor?.type, "addon");
    assert.equal(cs.title, "Create backup policy");
    assert.deepEqual(created?.diff?.[0], { path: "destinations", op: "add", after: ["bdst_local"] });
    const rid = created?.id ?? "";
    assert.deepEqual(panel.resource(rid)?.spec, { destinations: ["bdst_local"], schedule: "daily", retention: { days: 7 } });
    const spec = { destinations: ["bdst_a"], schedule: "daily", retention: { days: 3 } };
    cs = await client.update("backups.policy", rid, { spec });
    assert.deepEqual(cs.changes[0]?.diff?.map((d) => d.path), ["destinations[0]", "retention.days"]);
    assert.deepEqual(panel.resource(rid)?.spec["retention"], { days: 3 });
    // An update replaces the whole spec, so leaving a field out takes it
    // away, which the add-on may not do to fields it may not write.
    const code = (want: string) => (e: unknown) => e instanceof APIError && e.code === want;
    await assert.rejects(client.update("backups.policy", rid, { spec: { destinations: [] } }), code("addons.field_denied"));
    spec.destinations = [];
    const again = await client.update("backups.policy", rid, { spec }, { idempotencyKey: "k1" });
    assert.deepEqual(await client.update("backups.policy", rid, { spec }, { idempotencyKey: "k1" }), again);
    await assert.rejects(client.update("backups.policy", rid, { spec, revision: 1 }), code("core.conflict"));
    await assert.rejects(client.create("backups.policy", { id: rid, spec: { destinations: [] } }), code("core.already_exists"));
  });

  test("gets change sets the panel shaped", async () => {
    panel.onChange((cs) => {
      cs.effects.push({ type: "network", action: "open", target: "tcp/873" });
      cs.risk = "high";
    });
    const cs = await addon.panel?.create("backups.policy", { spec: { destinations: ["bdst_local"] } }, { dryRun: true });
    assert.deepEqual([cs?.state, cs?.risk, cs?.effects[0]?.target], ["planned", "high", "tcp/873"]);
  });

  test("reads what it may through the panel", async () => {
    for (const i of [0, 1, 2]) {
      panel.put("web.site", { id: `site_0${i}`, labels: { team: i ? "web" : "mail" }, spec: { domains: [{ name: `${i}.example.com` }], repository: "secret" } });
    }
    const client = addon.panel;
    assert.ok(client);
    const page = await client.list("web.site", { limit: 2 });
    assert.deepEqual(page.items.map((s) => s.id), ["site_00", "site_01"]);
    assert.deepEqual(page.items[0]?.spec, { domains: [{ name: "0.example.com" }] });
    assert.equal((await client.all("web.site")).length, 3);
    assert.deepEqual((await client.all("web.site", { labels: ["team=web"] })).map((s) => s.id), ["site_01", "site_02"]);
    assert.equal((await client.resource("site_02")).id, "site_02");
    const code = (want: string) => (e: unknown) => e instanceof APIError && e.code === want;
    await assert.rejects(client.list("web.site", { query: "shop" }), code("addons.query_denied"));
    await assert.rejects(client.secret("site_01/deploy-key"), code("addons.no_secrets"));
  });

  test("writes its manifest", () => {
    const m = addon.manifest();
    assert.deepEqual(m.permissions.hooks, ["observe", "validate", "modify", "system"]);
    assert.deepEqual(m.provides, ["dns"]);
    assert.deepEqual(m.hooks?.[0], { point: "web.site.deploy.validate", kind: "validate", deadline: "1500ms", security: true });
    assert.deepEqual(m.routes?.[0], { method: "GET", path: "/sites/{id}/hello", summary: "Say hello" });
    const text = addon.manifestYAML();
    assert.ok(text.startsWith("format: 1\nid: site-helper\nname: Site helper\nversion: 1.0.0\n"), text);
    assert.ok(text.includes("  - point: web.site.deploy.validate\n    kind: validate\n    deadline: 1500ms\n    security: true\n"), text);
    assert.ok(text.includes("  hooks: [observe, validate, modify, system]\n"), text);
    assert.ok(text.includes("      fields: [domains]\n"), text);
    assert.deepEqual(addon.validateManifest(), []);
    assert.ok(matchPoint("web.site.*.applied", "web.site.deploy.applied"));
    assert.ok(matchPoint("web.*s.*.applied", "web.sites.deploy.applied"));
    assert.ok(!matchPoint("web.site.*.applied", "web.site.deploy.validate"));
    assert.ok(!matchPoint("web.*", "web.site.deploy"));
  });
});

test("checks plans' steps as the panel does", () => {
  assert.deepEqual(checkSteps("/srv/a", [removePath("Escape", "/srv/b")]), ['step 1 reaches "/srv/b", outside /srv/a']);
  assert.deepEqual(checkSteps("/srv/a", [writeFile("Note", "/srv/a/note/", "x")]), ['step 1 reaches "/srv/a/note/", outside /srv/a']);
  assert.deepEqual(checkSteps("/srv/a", [writeFile("Note", "/srv/a/../a/note", "x")]), ['step 1 reaches "/srv/a/../a/note", outside /srv/a']);
  assert.deepEqual(checkSteps("/srv/a", [writeFile("Note", "/srv/ab/note", "x")]), ['step 1 reaches "/srv/ab/note", outside /srv/a']);
  const owned = writeFile("Note", "/srv/a/note", "x");
  owned.input["owner"] = "www-data";
  assert.deepEqual(checkSteps("/srv/a", [owned]), ["step 1 gives \"/srv/a/note\" an owner; what a kind's plan writes belongs to root"]);
  assert.deepEqual(checkSteps("/srv/a", [writeFile("Note", "/srv/a/x/note", "x"), { op: "RunCommand", input: {} }]), [
    "step 2 uses \"RunCommand\", which a kind's plan may not",
  ]);
  assert.deepEqual(checkSteps("/srv/a/", [writeFile("Note", "/srv/a", "x")]), []);
});

test("answers a point two of its hooks cover with a problem", async () => {
  // The manifest's check refuses this, so the add-on is served without the
  // fake panel.
  const addon = bare();
  addon.validate("web.site.*.validate", () => undefined);
  addon.validate("web.*.deploy.validate", () => undefined);
  const dir = mkdtempSync("/tmp/addontest");
  const server = await addon.listen(join(dir, "addon.sock"));
  try {
    const [answer] = await exchange(join(dir, "addon.sock"), [rawRequest("POST", "/hooks/web.site.deploy.validate",
      Buffer.from(JSON.stringify({ kind: "validate", point: "web.site.deploy.validate", changeSet: { changes: [{}] }, change: 0 })))]);
    const p = JSON.parse(answer?.body.toString() ?? "{}");
    assert.deepEqual([answer?.status, p.code], [500, "addon.overlapping_hooks"]);
    assert.match(p.detail, /web\.site\.\*\.validate and web\.\*\.deploy\.validate/);
  } finally {
    await new Promise((r) => server.close(r));
    rmSync(dir, { recursive: true, force: true });
  }
});

test("stops waiting for an observe hook once its time is up", { timeout: 10_000 }, async () => {
  const addon = bare();
  addon.observeTimeoutMs = 50;
  const warned: string[] = [];
  const failed: unknown[] = [];
  addon.log = { warn: (m) => void warned.push(m), error: (m, e) => void failed.push([m, e]) };
  let stuck: AbortSignal | undefined;
  // Waits on something that never answers and never looks at its signal.
  addon.observe("backups.run.after", (call) => {
    stuck = call.signal;
    return new Promise(() => undefined);
  });
  // Stops with its signal, as fetch does.
  addon.observe("web.site.*.applied", (call) => new Promise((_, reject) => {
    call.signal.addEventListener("abort", () => reject(call.signal.reason));
  }));
  const panel = await FakePanel.start(addon);
  try {
    const started = Date.now();
    await panel.notify("backups.run.after", { name: "nightly" });
    assert.equal(stuck?.aborted, true);
    await panel.observe("web.site.deploy.applied", { op: "action", action: "deploy", kind: "web.site", id: "site_01", after: {} });
    assert.ok(Date.now() - started < 5000, "the add-on waited for the hooks past their time");
    assert.deepEqual(warned, [
      "an observe hook at backups.run.after ran for 50 ms, as long as observe hooks may, so the add-on stopped waiting for it",
      "an observe hook at web.site.deploy.applied ran for 50 ms, as long as observe hooks may, so the add-on stopped waiting for it",
    ]);
    assert.deepEqual(failed, []);
  } finally {
    await panel.close();
  }
});

test("aborts a hook's signal once the panel stops waiting", { timeout: 10_000 }, async () => {
  const addon = bare();
  addon.log = { warn: () => undefined, error: () => undefined };
  let started = () => undefined as void;
  const running = new Promise<void>((resolve) => (started = resolve));
  const aborted = new Promise<unknown>((resolve) => {
    addon.validate("web.site.deploy.validate", (call) => {
      call.signal.addEventListener("abort", () => resolve(call.signal.reason));
      started();
      return new Promise(() => undefined);
    });
  });
  let answered: AbortSignal | undefined;
  addon.modify("backups.policy.create.plan", (call) => void (answered = call.signal));
  const panel = await FakePanel.start(addon);
  try {
    // A signal stays as it was for a hook the panel waited for.
    await panel.modify("backups.policy.create.plan", { op: "create", kind: "backups.policy", id: "bpol_01", after: {} });
    assert.equal(answered?.aborted, false);
    const sock = connect(join(panel.dir, "addon.sock"));
    sock.on("error", () => undefined);
    sock.write(rawRequest("POST", "/hooks/web.site.deploy.validate",
      Buffer.from(JSON.stringify({ kind: "validate", point: "web.site.deploy.validate", changeSet: { changes: [{}] }, change: 0 }))));
    await running;
    sock.destroy();
    assert.ok(await aborted);
  } finally {
    await panel.close();
  }
});

test("errors carry a status and a code", () => {
  const e = invalid("the zone is wrong", "cloudflare.bad_zone");
  assert.ok(e instanceof AddonError);
  assert.deepEqual([e.status, e.code, e.message], [422, "cloudflare.bad_zone", "the zone is wrong"]);
  assert.throws(() => decodeSettings({ token: "x", zone: "y" }, ["token"]), /zone, which the add-on doesn't know/);
  assert.deepEqual(decodeSettings({ token: "x" }, ["token", "zone"]), { token: "x" });
});
