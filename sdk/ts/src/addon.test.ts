import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { after, before, test } from "node:test";
import { Addon, APIError, checkSteps, decodeSettings, deny, invalid, matchPoint, removePath, writeFile, type HookCall } from "./index.ts";
import { FakePanel } from "./testing.ts";

const manifest = {
  id: "site-helper", name: "Site helper", version: "1.0.0", license: "AGPL-3.0-or-later",
  source: "https://example.com/site-helper", author: "Example Hosting", description: "Helps with sites.",
  permissions: {
    read: [{ kind: "web.site", fields: ["domains"], labels: true }],
    write: [{ kind: "backups.policy", fields: ["destinations"] }],
    resources: { cpu: "5%", memoryMB: 32 },
  },
};

const seen: unknown[] = [];

function helper(): Addon {
  const addon = new Addon(manifest);
  addon.validate("web.site.deploy.validate", (call: HookCall) => {
    if (call.change?.["labels"]?.["deploy-freeze"] === "true") throw deny("Deploys of this site are frozen.");
  }, { security: true, deadlineMs: 1500 });
  addon.modify("backups.policy.create.plan", (call) => {
    for (const ch of call.changes) (ch["after"]["destinations"] ??= []).push("bdst_offsite");
  });
  addon.observe("web.site.*.applied", async (call) => {
    const sites = await addon.panel!.all("web.site");
    seen.push([call.point, call.changes[0]?.["after"], sites.map((s) => s["spec"])]);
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
  addon.kind(
    { name: "helper.note", prefix: "hnote", scope: "server", title: "Note", plural: "notes", description: "A note the helper writes.", schema: { type: "object" } },
    (call) => ({ steps: [writeFile("Write the note", join(call["dir"], "note.txt"), call["resource"]["spec"]["text"])] }),
    (call) => ({ status: { written: call["results"].length } }),
  );
  addon.route("GET", "/sites/{id}/hello", (req) => ({ site: req.params["id"], to: req.actor?.["name"] }), "Say hello");
  addon.screens((req) => ({ status: 200, body: `<p>${req.path}</p>`, contentType: "text/html; charset=utf-8" }));
  return addon;
}

let addon: Addon;
let panel: FakePanel;

before(async () => {
  addon = helper();
  panel = await FakePanel.start(addon);
});

after(() => panel.close());

test("answers how it is", async () => {
  assert.deepEqual(await panel.health(), { status: "ok", version: "1.0.0", apiVersion: "v1" });
});

test("refuses with a validate hook", async () => {
  const change = { op: "action", action: "deploy", kind: "web.site", id: "site_01", labels: { "deploy-freeze": "true" } };
  assert.deepEqual(await panel.validate("web.site.deploy.validate", change), { denied: true, reason: "Deploys of this site are frozen." });
  assert.deepEqual(await panel.validate("web.site.deploy.validate", { ...change, labels: {} }), { denied: false, reason: "" });
});

test("modifies within its permissions, and no further", async () => {
  const cs = await panel.modify("backups.policy.create.plan", { op: "create", kind: "backups.policy", id: "bpol_01", after: { destinations: ["bdst_local"] } });
  assert.deepEqual(cs["changes"][0]["after"]["destinations"], ["bdst_local", "bdst_offsite"]);
  const rogue = new Addon(manifest);
  rogue.modify("backups.policy.create.plan", (call) => {
    if (call.changes[0]) call.changes[0]["after"] = { name: "renamed" };
  });
  const p = await FakePanel.start(rogue);
  try {
    await assert.rejects(p.modify("backups.policy.create.plan", { op: "create", kind: "backups.policy", id: "bpol_01", after: { name: "x" } }), /permissions don't let it write/);
  } finally {
    await p.close();
  }
});

test("observes with only what it may read", async () => {
  panel.put("web.site", { id: "site_01", spec: { domains: [{ name: "example.com" }], repository: "secret" } });
  await panel.observe("web.site.deploy.applied", { op: "action", action: "deploy", kind: "web.site", id: "site_01", after: { domains: [{ name: "example.com" }], repository: "secret" } });
  assert.deepEqual(seen.at(-1), ["web.site.deploy.applied", { domains: [{ name: "example.com" }] }, [{ domains: [{ name: "example.com" }] }]]);
  await panel.notify("backups.run.after", { name: "nightly" });
  assert.deepEqual(seen.at(-1), ["backups.run.after", { name: "nightly" }]);
});

test("patches configuration", async () => {
  assert.deepEqual(await panel.system("system.caddy.config", "caddy", {}), { headers: { "X-Helper": "1" } });
});

test("provides dns", async () => {
  const settings = { secret: "token" };
  assert.deepEqual(await panel.provide("dns", "zones", settings), { zones: ["example.com"] });
  const set = { name: "www.example.com", type: "A", values: ["203.0.113.11"] };
  await panel.provide("dns", "set-records", settings, { zone: "example.com", set });
  assert.deepEqual(seen.at(-1), ["set", "example.com", set]);
  await assert.rejects(panel.provide("dns", "zones", {}), /token/);
  await assert.rejects(panel.provide("dns", "zones", { secret: "token", acount: "x" }), /doesn't know/);
});

test("plans and applies its kind", async () => {
  const { plan, applied } = await panel.apply({ kind: "helper.note", id: "hnote_01", spec: { text: "hello" } });
  assert.equal(plan["steps"].length, 1);
  assert.deepEqual(applied, { status: { written: 1 } });
  assert.equal(readFileSync(join(panel.kindDir, "note.txt"), "utf8"), "hello");
  assert.deepEqual(checkSteps("/srv/a", [removePath("Escape", "/srv/b")]), ['step 1 reaches "/srv/b", outside /srv/a']);
});

test("serves routes and screens", async () => {
  const res = await panel.request("GET", "/sites/site_01/hello");
  assert.deepEqual([res.status, JSON.parse(res.body.toString())], [200, { site: "site_01", to: "ada" }]);
  const screen = await panel.screen("overview.html");
  assert.deepEqual([screen.status, screen.body.toString()], [200, "<p>/overview.html</p>"]);
});

test("calls the panel within its permissions", async () => {
  await addon.panel!.create("backups.policy", { spec: { destinations: ["bdst_local"] } }, { dryRun: true });
  assert.equal(panel.submitted.at(-1)?.dryRun, true);
  await assert.rejects(addon.panel!.delete("backups.policy", "bpol_01"), (e: unknown) => e instanceof APIError && e.code === "addons.delete_denied");
  await assert.rejects(addon.panel!.all("mail.mailbox"), APIError);
});

test("writes its manifest", () => {
  const m = addon.manifest();
  assert.deepEqual(m["permissions"]["hooks"], ["observe", "validate", "modify", "system"]);
  assert.deepEqual(m["provides"], ["dns"]);
  const text = addon.manifestYAML();
  assert.ok(text.startsWith("format: 1\nid: site-helper\nname: Site helper\nversion: 1.0.0\n"), text);
  assert.ok(text.includes("  - point: web.site.deploy.validate\n    kind: validate\n    deadline: 1500ms\n    security: true\n"), text);
  assert.ok(text.includes("  hooks: [observe, validate, modify, system]\n"), text);
  assert.deepEqual(addon.validateManifest(), []);
  assert.ok(matchPoint("web.site.*.applied", "web.site.deploy.applied"));
  assert.ok(!matchPoint("web.site.*.applied", "web.site.deploy.validate"));
});
