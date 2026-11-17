import assert from "node:assert/strict";
import { test } from "node:test";
import { bare, manifest } from "../test/fixtures.ts";
import { dumpYAML, overlap, validateManifest } from "./index.ts";
import { FakePanel } from "./testing.ts";

const problems = (m: unknown) => validateManifest(m).join("\n");
const full = { format: 1, apiVersions: ["v1"], ...manifest };

test("refuses hooks of a level that cover the same points", async () => {
  const addon = bare();
  addon.validate("web.site.*.validate", () => undefined);
  addon.validate("web.*.deploy.validate", () => undefined);
  addon.observe("web.site.*.applied", () => undefined);
  addon.validate("web.site.*.applied", () => undefined);
  const found = addon.validateManifest().join("\n");
  assert.match(found, /the validate hooks on web\.site\.\*\.validate and web\.\*\.deploy\.validate cover the same points/);
  assert.doesNotMatch(found, /applied/);
  await assert.rejects(FakePanel.start(addon), /cover the same points/);
  assert.ok(overlap("web.*.deploy", "web.site.*"));
  assert.ok(overlap("web.s*e.x", "web.*te.x"));
  assert.ok(overlap("web.site*.x", "web.*mail.x"));
  assert.ok(!overlap("web.site*.x", "web.mail*.x"));
  assert.ok(!overlap("web.site.x", "web.site.x.y"));
});

test("needs a summary for each route", () => {
  assert.match(problems({ ...full, routes: [{ method: "GET", path: "/a" }] }), /summary/);
  assert.match(problems({ ...full, routes: [{ method: "GET", path: "/a", summary: "A", auth: "none" }] }), /auth/);
  assert.match(problems({ ...full, routes: [{ method: "GET", path: "/ui/a", summary: "A" }] }), /under \/ui\//);
  assert.equal(problems({ ...full, routes: [{ method: "GET", path: "/a", summary: "A" }] }), "");
});

test("finds what the panel refuses", () => {
  const cases: [Record<string, unknown>, RegExp][] = [
    [{ hooks: [{ point: "web.site.deploy.validate", kind: "validate", deadline: "90s" }] }, /deadline/],
    [{ hooks: [{ point: "web.site.deploy.validate", kind: "validate", deadline: "soon" }] }, /deadline/],
    [{ hooks: [{ point: "web.site.?.validate", kind: "validate" }] }, /point/],
    [{ hooks: [{ point: "web.site.deploy.validate", kind: "validate" }] }, /needs validate under permissions\.hooks/],
    [{ provides: ["teleport"] }, /teleport/],
    [{ permissions: { read: [{ kind: "web.site", fields: "domains" }] } }, /fields/],
    [{ permissions: { read: [{ kind: "web.site", delete: true }] } }, /takes permissions\.write/],
    [{ permissions: { network: "example.com" } }, /network/],
    [{ permissions: { resources: { memoryMB: 8 } } }, /memoryMB/],
    [{ colour: "blue" }, /colour/],
    [{ version: "one" }, /version/],
    [{ source: "ftp://example.com" }, /source/],
    [{ apiVersions: ["v0"] }, /v0/],
    [{ name: "" }, /name/],
    [{ ui: [{ type: "column", label: "B", kind: "web.site", path: "/b" }] }, /GET routes/],
    [{ ui: [{ type: "popup", label: "B" }] }, /popup/],
  ];
  for (const [extra, problem] of cases) assert.match(problems({ ...full, ...extra }), problem, JSON.stringify(extra));
  assert.equal(validateManifest(null)[0], "the manifest isn't a mapping");
  assert.equal(problems(full), "");
});

test("checks the kinds an add-on adds", () => {
  const addon = bare();
  addon.kind({ name: "core.extra", prefix: "wx", scope: "server", title: "Extra", plural: "extras", description: "x", schema: { type: "object" } }, () => ({}), () => ({}));
  assert.match(addon.validateManifest().join("\n"), /core\.extra is in core, which the panel keeps for itself/);
  const kinds = [
    {
      name: "helper.note", prefix: "hnote", scope: "everywhere", title: "Note", plural: "notes", description: "x", schema: { type: "object" },
      actions: [{ name: "Print", summary: "Print it", risk: "huge" }],
    },
    { name: "other.note", prefix: "hnote", scope: "server", title: "Note", plural: "notes", description: "x", schema: { type: "object" } },
  ];
  const found = problems({ ...full, permissions: { hooks: ["system"] }, kinds });
  for (const part of [/everywhere/, /"Print"/, /risk/, /don't share/, /prefix or plural another/]) assert.match(found, part);
  assert.match(problems({ ...full, kinds: kinds.slice(1) }), /adding kinds takes system/);
});

test("writes YAML that reads back as it was written", () => {
  assert.equal(
    dumpYAML({ a: "1:30", b: "on", c: "0x1F", d: "1_000", e: "plain text", f: "- x", g: "a: b", h: ["1.5", "x"], i: "line break", j: {}, k: [], l: 1.5, m: null }),
    'a: "1:30"\nb: "on"\nc: "0x1F"\nd: "1_000"\ne: plain text\nf: "- x"\ng: "a: b"\nh: ["1.5", x]\ni: "line\\u2028break"\nj: {}\nk: []\nl: 1.5\nm: null\n',
  );
  assert.equal(dumpYAML({ list: [{ a: 1, b: [1, 2] }, [], {}, ["x", "y"]] }), "list:\n  - a: 1\n    b: [1, 2]\n  - []\n  - {}\n  - [x, \"y\"]\n");
  assert.equal(dumpYAML({ "1:30": "x", "a,b": ["a,b"] }), '"1:30": x\na,b: ["a,b"]\n');
});

test("checks a kind's secret fields", () => {
  const room = {
    name: "chat.room", prefix: "room", scope: "server", title: "Room", plural: "rooms", description: "x",
    schema: { type: "object", properties: { url: { type: "string" }, events: { type: "array" }, bot: { type: "object", properties: { token: { type: "string" } } } } },
    secrets: ["url", "bot.token"],
  };
  const perms = { hooks: ["system"], read: [{ kind: "chat.room" }], secrets: true };
  assert.equal(problems({ ...full, permissions: perms, kinds: [room] }), "");
  const cases: [Record<string, unknown>, unknown, RegExp][] = [
    [{ hooks: ["system"] }, ["url"], /reads with secrets under permissions/],
    [perms, ["password"], /isn't a property of the schema/],
    [perms, ["events"], /must have type string/],
    [perms, ["url", "url"], /twice/],
    [perms, ["URL"], /camelCase/],
    [perms, "url", /must be a list/],
  ];
  for (const [permissions, secrets, problem] of cases) {
    assert.match(problems({ ...full, permissions, kinds: [{ ...room, secrets }] }), problem, JSON.stringify(secrets));
  }
});
