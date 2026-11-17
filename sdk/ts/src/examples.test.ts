import assert from "node:assert/strict";
import { afterEach, beforeEach, describe, test } from "node:test";
import { chatNotifier, roomKind, shape } from "../examples/chat-notifier.ts";
import { addon as guard, frozen } from "../examples/deploy-guard.ts";
import { body, messagesAPI, pushoverNotifier } from "../examples/pushover-notifier.ts";
import { quiet } from "../test/fixtures.ts";
import type { JSONObject } from "./index.ts";
import { actor, FakePanel, Failure, type ChangeInput } from "./testing.ts";

const slackRoom = "https://hooks.slack.com/services/T000/B000/XXXX";
const discordRoom = "https://discord.com/api/webhooks/123/abc";

describe("the deploy guard", () => {
  test("holds frozen sites", async () => {
    const panel = await FakePanel.start(guard);
    try {
      const change: ChangeInput = { op: "action", action: "deploy", kind: "web.site", id: "site_01", labels: { "deploy-freeze": "true" } };
      const refused = await panel.validate("web.site.deploy.validate", change);
      assert.equal(refused.denied, true);
      assert.match(refused.reason, /Take the label off/);
      assert.deepEqual(await panel.validate("web.site.deploy.validate", { ...change, labels: { team: "web" } }), { denied: false, reason: "" });
    } finally {
      await panel.close();
    }
  });

  test("reads dates", () => {
    const now = new Date("2026-12-24T23:30:00Z");
    assert.match(frozen("2026-12-24", now) ?? "", /until the end of 24 December 2026/);
    assert.equal(frozen("2026-12-23", now), undefined);
    assert.equal(frozen("false", now), undefined);
    assert.match(frozen("christmas", now) ?? "", /neither true nor a date/);
  });
});

describe("the chat notifier", () => {
  let posted: [string, JSONObject][];
  let panel: FakePanel;

  beforeEach(async () => {
    posted = [];
    const addon = chatNotifier(async (url, b) => void posted.push([url, b]));
    addon.log = quiet;
    panel = await FakePanel.start(addon);
    // The panel keeps the rooms' webhooks as their secrets.
    panel.put(roomKind, { id: "room_01", spec: { events: ["deploys"] } });
    panel.putSecrets("room_01", { url: slackRoom });
    panel.put(roomKind, { id: "room_02", spec: { events: ["backups", "deploys"] } });
    panel.putSecrets("room_02", { url: discordRoom });
  });

  afterEach(() => panel.close());

  test("tells every room that asked of deploys", async () => {
    await panel.observe("web.site.deploy.applied", {
      op: "action", action: "deploy", kind: "web.site", id: "site_01", after: { domains: [{ name: "example.com" }], repository: "git@example.com:shop.git" },
    });
    const text = `example.com was deployed by ${actor.name}.`;
    assert.deepEqual(posted, [[slackRoom, { text }], [discordRoom, { content: text, allowed_mentions: { parse: [] } }]]);
  });

  test("tells the rooms that asked of backups that failed", async () => {
    await panel.notify("backups.run.after", { name: "nightly", record: { outcome: "succeeded" } });
    await panel.notify("backups.run.after", { name: "nightly", record: { outcome: "failed", message: "The disk is full." } });
    assert.deepEqual(posted, [[discordRoom, { content: "The backup nightly failed. The disk is full.", allowed_mentions: { parse: [] } }]]);
  });

  test("keeps rooms with a webhook only", async () => {
    const room = { kind: roomKind, id: "room_03", spec: { url: "room_03/url.chg_01", events: ["deploys"] } };
    assert.deepEqual((await panel.apply(room)).plan, {});
    await assert.rejects(panel.plan({ ...room, spec: { events: ["deploys"] } }),
      (e: unknown) => e instanceof Failure && e.status === 422 && /has no webhook/.test(e.message));
    assert.deepEqual(await panel.plan({ ...room, spec: { events: [] }, deleted: true }), {});
    assert.throws(() => shape("https://example.com/hook", "hi"), /isn't a Slack or Discord/);
  });

  test("never names a webhook when posting fails", async () => {
    panel.put(roomKind, { id: "room_03", spec: { events: ["backups"] } });
    panel.putSecrets("room_03", { url: "https://example.com/hooks/s3cret" });
    const failures: string[] = [];
    panel.addon.log = { ...quiet, error: (msg, e) => void failures.push(`${msg} ${e instanceof Error ? e.message : String(e)}`) };
    await panel.notify("backups.run.after", { name: "nightly", record: { outcome: "failed" } });
    assert.equal(failures.length, 1);
    assert.match(failures[0] ?? "", /posting to room_03: the webhook isn't a Slack or Discord incoming webhook/);
    assert.doesNotMatch(failures[0] ?? "", /s3cret/);
  });

  test("declares the webhook a secret field", () => {
    const kind = panel.manifest.kinds?.find((k) => k.name === roomKind);
    assert.deepEqual(kind?.secrets, ["url"]);
    assert.equal(panel.manifest.permissions.secrets, true);
  });

  test("has its rooms' webhooks kept as secrets by the fake panel", async () => {
    const room = panel.resource("room_01");
    assert.match(String(room?.spec["url"]), /^room_01\/url\.chg_test/);
    assert.equal(panel.secrets.get(String(room?.spec["url"])), slackRoom);
    // A change through the API keeps a webhook as the panel does, and a
    // webhook can't stand in the settings themselves.
    panel.grants.permissions.write = [{ kind: roomKind }];
    const client = panel.addon.panel;
    assert.ok(client);
    const cs = await client.create(roomKind, { spec: { events: ["deploys"] }, secrets: { url: discordRoom } });
    const id = cs.changes[0]?.id ?? "";
    const ref = String(panel.resource(id)?.spec["url"]);
    assert.ok(ref.startsWith(`${id}/url.chg_api`), ref);
    assert.equal(await client.secret(ref), discordRoom);
    await assert.rejects(client.create(roomKind, { spec: { url: discordRoom, events: ["deploys"] } }), /value is sent separately/);
    await assert.rejects(client.create(roomKind, { spec: { events: ["deploys"] }, secrets: { events: "x" } }), /isn't a secret field/);
  });
});

describe("the Pushover notifier", () => {
  test("sends messages to Pushover", async () => {
    const sent: [string, JSONObject][] = [];
    const addon = pushoverNotifier(async (url, b) => void sent.push([url, b]));
    addon.log = quiet;
    const panel = await FakePanel.start(addon);
    try {
      const settings = { token: "app-token", user: "user-key" };
      const message = { id: "ntf_01", title: "Disk full", body: "The disk of web1 is full.", severity: "critical", url: "https://panel.test/servers/web1", actionLabel: "Open web1" };
      assert.deepEqual(await panel.provide("notifier", "send", settings, message), {});
      assert.deepEqual(sent, [[messagesAPI, {
        token: "app-token", user: "user-key", title: "Disk full", message: "The disk of web1 is full.", priority: 1,
        url: "https://panel.test/servers/web1", url_title: "Open web1",
      }]]);
      await assert.rejects(panel.provide("notifier", "send", { token: "app-token" }, message), (e: unknown) => e instanceof Failure && e.code === "addon.invalid");
      await assert.rejects(panel.provide("notifier", "send", { ...settings, sound: "siren" }, message), /sound, which the add-on doesn't know/);
    } finally {
      await panel.close();
    }
  });

  test("keeps within Pushover's limits", () => {
    const out = body("t", "u", "phone", { title: "x".repeat(300), body: "", severity: "info" });
    assert.deepEqual([String(out["title"]).length, out["message"], out["priority"], out["device"]], [250, "x".repeat(300), -1, "phone"]);
  });
});
