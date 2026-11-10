import assert from "node:assert/strict";
import { test } from "node:test";
import { addon, frozen } from "../examples/deploy-guard.ts";
import { FakePanel } from "./testing.ts";

test("the deploy guard holds frozen sites", async () => {
  const panel = await FakePanel.start(addon);
  try {
    const change = { op: "action", action: "deploy", kind: "web.site", id: "site_01", labels: { "deploy-freeze": "true" } };
    const refused = await panel.validate("web.site.deploy.validate", change);
    assert.equal(refused.denied, true);
    assert.match(refused.reason, /Take the label off/);
    assert.deepEqual(await panel.validate("web.site.deploy.validate", { ...change, labels: { team: "web" } }), { denied: false, reason: "" });
  } finally {
    await panel.close();
  }
});

test("the deploy guard reads dates", () => {
  const now = new Date("2026-12-24T23:30:00Z");
  assert.match(frozen("2026-12-24", now) ?? "", /until the end of 24 December 2026/);
  assert.equal(frozen("2026-12-23", now), undefined);
  assert.equal(frozen("false", now), undefined);
  assert.match(frozen("christmas", now) ?? "", /neither true nor a date/);
});
