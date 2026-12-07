import assert from "node:assert/strict";
import { test } from "node:test";
import { bare } from "../test/fixtures.ts";
import { decodeSettings, mfaPassed, refuse, signIn, type JSONObject, type Message, type MFAResult } from "./index.ts";
import { FakePanel, Failure } from "./testing.ts";

async function withPanel(addon: ReturnType<typeof bare>, fn: (panel: FakePanel) => Promise<void>): Promise<void> {
  const panel = await FakePanel.start(addon);
  try {
    await fn(panel);
  } finally {
    await panel.close();
  }
}

test("signs people in with a password", async () => {
  const addon = bare();
  addon.provideSignIn((settings) => {
    decodeSettings(settings, ["url"]);
    return {
      checkPassword: (username, password) => (password === "right" ? signIn("uid=" + username, { username, groups: ["admins"] }) : refuse("The password is wrong.")),
    };
  });
  await withPanel(addon, async (panel) => {
    assert.deepEqual(await panel.provide("auth-provider", "describe", { url: "ldaps://x" }), { method: "password" });
    assert.deepEqual(await panel.provide("auth-provider", "check-password", {}, { username: "ada", password: "right" }), {
      identity: { subject: "uid=ada", username: "ada", groups: ["admins"] },
    });
    assert.deepEqual(await panel.provide("auth-provider", "check-password", {}, { username: "ada", password: "wrong" }), {
      refused: true, reason: "The password is wrong.",
    });
    await assert.rejects(panel.provide("auth-provider", "begin", {}, { callback: "https://panel.test/cb" }), (e: unknown) => e instanceof Failure && /checks passwords/.test(e.message));
    await assert.rejects(panel.provide("auth-provider", "check-password", {}, { user: "ada" }), /doesn't take/);
    await assert.rejects(panel.provide("auth-provider", "check-password", {}, { username: 7 }), /username isn't a string/);
  });
});

test("signs people in on the provider's own page", async () => {
  const addon = bare();
  const state = new Uint8Array([0, ...Buffer.from("state")]);
  addon.provideSignIn(() => ({
    begin: (callback) => ({ redirect: "https://idp.test/authorize?redirect_uri=" + callback, state }),
    complete: (got, _callback, query) => {
      if (!Buffer.from(got).equals(Buffer.from(state)) || query["code"]?.[0] !== "c1") return refuse("The sign-in didn't come back as it left.");
      return signIn("sub-1", { email: "ada@example.com" });
    },
  }));
  await withPanel(addon, async (panel) => {
    assert.deepEqual(await panel.provide("auth-provider", "describe"), { method: "redirect" });
    const began = await panel.provide<{ redirect: string; state: string }>("auth-provider", "begin", {}, { callback: "https://panel.test/cb" });
    assert.equal(began.redirect, "https://idp.test/authorize?redirect_uri=https://panel.test/cb");
    assert.deepEqual(Buffer.from(began.state, "base64"), Buffer.from(state));
    const done = await panel.provide("auth-provider", "complete", {}, { state: began.state, callback: "https://panel.test/cb", query: { code: ["c1"] } });
    assert.deepEqual(done, { identity: { subject: "sub-1", email: "ada@example.com" } });
    assert.deepEqual(await panel.provide("auth-provider", "complete", {}, { state: "", callback: "x", query: {} }), {
      refused: true, reason: "The sign-in didn't come back as it left.",
    });
    await assert.rejects(panel.provide("auth-provider", "complete", {}, { state: "%%%", callback: "x", query: {} }), /base64/);
    await assert.rejects(panel.provide("auth-provider", "check-password", {}, { username: "ada", password: "x" }), /signs in on its own page/);
  });
});

test("has people sign in again when the provider can", async () => {
  const addon = bare();
  const at = new Date("2026-12-06T10:00:00Z");
  addon.provideSignIn(() => ({
    begin: (callback) => ({ redirect: "https://idp.test/authorize?redirect_uri=" + callback, state: Buffer.from("usual") }),
    beginFresh: (callback) => ({ redirect: "https://idp.test/authorize?prompt=login&redirect_uri=" + callback, state: Buffer.from("fresh") }),
    complete: () => signIn("sub-1", { signedInAt: at }),
  }));
  await withPanel(addon, async (panel) => {
    assert.deepEqual(await panel.provide("auth-provider", "describe"), { method: "redirect", fresh: true });
    const fresh = await panel.provide<{ redirect: string; state: string }>("auth-provider", "begin", {}, { callback: "https://panel.test/cb", fresh: true });
    assert.match(fresh.redirect, /prompt=login/);
    assert.equal(Buffer.from(fresh.state, "base64").toString(), "fresh");
    const usual = await panel.provide<{ redirect: string; state: string }>("auth-provider", "begin", {}, { callback: "https://panel.test/cb" });
    assert.doesNotMatch(usual.redirect, /prompt/);
    assert.equal(Buffer.from(usual.state, "base64").toString(), "usual");
    await assert.rejects(panel.provide("auth-provider", "begin", {}, { callback: "https://panel.test/cb", fresh: "yes" }), /fresh isn't true or false/);
    const done = await panel.provide("auth-provider", "complete", {}, { state: fresh.state, callback: "https://panel.test/cb", query: {} });
    assert.deepEqual(done, { identity: { subject: "sub-1", signedInAt: "2026-12-06T10:00:00.000Z" } });
  });

  const plain = bare();
  plain.provideSignIn(() => ({
    begin: (callback) => ({ redirect: "https://idp.test/authorize?redirect_uri=" + callback, state: Buffer.from("usual") }),
    complete: () => signIn("sub-1"),
  }));
  await withPanel(plain, async (panel) => {
    assert.deepEqual(await panel.provide("auth-provider", "describe"), { method: "redirect" });
    await assert.rejects(panel.provide("auth-provider", "begin", {}, { callback: "https://panel.test/cb", fresh: true }), /can't ask people to sign in again/);
  });
});

test("asks for a second step", async () => {
  const addon = bare();
  addon.provideSecondStep(() => ({
    challenge: (user) => ({ prompt: `Approve the sign-in on ${user.username}'s phone.`, input: false, state: Buffer.from("push-1") }),
    verify: (_user, state) => (Buffer.from(state).toString() === "push-1" ? mfaPassed : ("maybe" as MFAResult)),
  }));
  await withPanel(addon, async (panel) => {
    const out = await panel.provide<{ prompt: string; input: boolean; state: string }>("mfa", "challenge", {}, { user: { id: "user_01", username: "ada" } });
    assert.equal(out.prompt, "Approve the sign-in on ada's phone.");
    assert.equal(out.input, false);
    assert.equal(Buffer.from(out.state, "base64").toString(), "push-1");
    assert.deepEqual(await panel.provide("mfa", "verify", {}, { user: { id: "user_01", username: "ada" }, state: out.state, response: "" }), { result: "passed" });
    await assert.rejects(panel.provide("mfa", "verify", {}, { user: {}, state: "", response: "" }),
      (e: unknown) => e instanceof Failure && e.status === 502 && /neither passed/.test(e.message));
    await assert.rejects(panel.provide("mfa", "challenge", {}, { user: "ada" }), /user isn't an object/);
  });
});

test("delivers notifications", async () => {
  const addon = bare();
  const sent: [JSONObject, Message][] = [];
  addon.provideNotifier((settings) => ({ send: (message) => void sent.push([settings, message]) }));
  await withPanel(addon, async (panel) => {
    const message = { id: "ntf_01", title: "Disk full", body: "The disk of web1 is full.", severity: "critical" };
    assert.deepEqual(await panel.provide("notifier", "send", { service: "ops" }, message), {});
    assert.deepEqual(sent, [[{ service: "ops" }, message]]);
    await assert.rejects(panel.provide("notifier", "send", {}, ["not", "a", "message"]), /isn't an object/);
    await assert.rejects(panel.provide("notifier", "send", {}, { title: 1 }), /title isn't a string/);
    await assert.rejects(panel.provide("dns", "zones"), /doesn't provide dns/);
  });
});
