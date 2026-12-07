import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import { test } from "node:test";
import { bare } from "../test/fixtures.ts";
import {
  AddonError, decodeSettings, failed, invalid, mfaPassed, refuse, signIn, type AIChatAnswer, type AIChatRequest, type AIToolCall,
  type BillingNotice, type FailoverAddress, type JSONObject, type Message, type MFAResult,
} from "./index.ts";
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

// Every capability the protocol document describes method by method has a
// helper registering those methods. Importer, whose inventories hold the
// archive's items, takes provide and the bodies the document describes.
test("has a helper for each capability the protocol describes", async () => {
  const doc = JSON.parse(await readFile(new URL("../../../spec/addon-protocol.json", import.meta.url), "utf8")) as { paths: Record<string, unknown> };
  const described = new Map<string, string[]>();
  for (const path of Object.keys(doc.paths)) {
    const m = /^\/provide\/([a-z][a-z0-9-]*)\/([a-z][a-z0-9-]*)$/.exec(path);
    if (m?.[1] && m[2] && m[1] !== "importer") described.set(m[1], [...(described.get(m[1]) ?? []), m[2]]);
  }
  assert.ok(described.size > 0, "the protocol document describes no capability's methods");
  const closed = () => {
    throw failed("closed");
  };
  const addon = bare();
  addon.provideDNS(closed);
  addon.provideSignIn(closed);
  addon.provideSecondStep(closed);
  addon.provideNotifier(closed);
  addon.provideAI(closed);
  addon.provideBilling(closed);
  addon.provideFailoverIPs(closed);
  await withPanel(addon, async (panel) => {
    for (const [capability, methods] of described) {
      for (const method of methods) {
        // A method that is there answers with what went wrong in it, not that it isn't there.
        await assert.rejects(panel.provide(capability, method, {}, {}), (e: unknown) => e instanceof Failure && e.status !== 404,
          `${capability} has no helper with ${method}`);
      }
    }
  });
});

test("answers the assistant's rounds", async () => {
  const addon = bare();
  const rounds: AIChatRequest[] = [];
  addon.provideAI((settings) => {
    const { apiKey } = decodeSettings(settings, ["apiKey"]);
    if (!apiKey) throw invalid("give the provider's API key");
    return {
      chat: (round): AIChatAnswer => {
        rounds.push(round);
        const last = round.messages[round.messages.length - 1];
        if (last?.role === "tool") return { text: `The tool said ${last.content}`, usage: { input: 20, output: 5 }, stop: "end_turn" };
        // No arguments at all go out as an empty object.
        return { toolCalls: [{ id: "call_1", name: round.tools?.[0]?.name ?? "" } as AIToolCall], usage: { input: 12, output: 4 } };
      },
    };
  });
  await withPanel(addon, async (panel) => {
    const round = {
      model: "large-2", system: "Be brief.", maxTokens: 512,
      messages: [{ role: "user", content: "Which sites are down?" }],
      tools: [{ name: "list_sites", description: "Lists the sites", schema: { type: "object" } }],
      // What a later panel adds to a round doesn't stop the model.
      temperature: 0.2,
    };
    const answer = await panel.provide<AIChatAnswer>("ai", "chat", { apiKey: "k-123" }, round);
    assert.deepEqual(answer, { toolCalls: [{ id: "call_1", name: "list_sites", arguments: {} }], usage: { input: 12, output: 4 } });
    assert.equal(rounds[0]?.model, "large-2");
    const next = {
      ...round,
      messages: [...round.messages, { role: "assistant", toolCalls: answer.toolCalls ?? [] }, { role: "tool", toolCallId: "call_1", name: "list_sites", content: "none" }],
    } as unknown as JSONObject;
    assert.deepEqual(await panel.provide("ai", "chat", { apiKey: "k-123" }, next), { text: "The tool said none", usage: { input: 20, output: 5 }, stop: "end_turn" });
    await assert.rejects(panel.provide("ai", "chat", {}, round), (e: unknown) => e instanceof Failure && e.status === 422 && /API key/.test(e.message));
    await assert.rejects(panel.provide("ai", "chat", { apiKey: "k" }, { ...round, messages: "hi" }), /messages isn't a list/);
    await assert.rejects(panel.provide("ai", "chat", { apiKey: "k" }, { ...round, model: 7 }), /model isn't a string/);
  });
});

test("tells a billing system what happened to its accounts", async () => {
  const addon = bare();
  const notices = new Map<string, BillingNotice>();
  addon.provideBilling(() => ({
    notify: (notice) => {
      if (notice.account.slug === "unknown") throw failed(`the billing system doesn't know ${notice.account.slug}`);
      if (!notices.has(notice.id)) notices.set(notice.id, notice);
    },
  }));
  await withPanel(addon, async (panel) => {
    const notice = {
      id: "evt_01", event: "hosting.usage.monthly", time: "2026-11-01T00:00:00Z", plan: "starter",
      account: { id: "acct_01", slug: "acme", customer: "C-7", service: "S-9" },
      usage: [{ meter: "hosting.bandwidth", unit: "bytes", value: 5368709120, limit: 107374182400 }],
      period: { start: "2026-10-01T00:00:00Z", end: "2026-11-01T00:00:00Z" },
    };
    assert.deepEqual(await panel.provide("billing", "notify", {}, notice), {});
    // A notice sent again after a failure keeps its id.
    assert.deepEqual(await panel.provide("billing", "notify", {}, notice), {});
    assert.equal(notices.size, 1);
    assert.equal(notices.get("evt_01")?.usage?.[0]?.value, 5368709120);
    await assert.rejects(panel.provide("billing", "notify", {}, { ...notice, id: "evt_02", account: { id: "acct_02", slug: "unknown" } }),
      (e: unknown) => e instanceof Failure && e.status === 502);
    await assert.rejects(panel.provide("billing", "notify", {}, { ...notice, id: 7 }), /id isn't a string/);
    await assert.rejects(panel.provide("billing", "notify", {}, { ...notice, account: "acme" }), /account isn't an object/);
  });
});

test("moves failover addresses", async () => {
  const addon = bare();
  const routes = new Map([["198.51.100.40", "101"], ["2001:db8::1", ""]]);
  addon.provideFailoverIPs(() => ({
    list: () => [...routes].map(([address, target]): FailoverAddress => (target ? { address, target, id: `ip-${address}` } : { address, id: `ip-${address}` })),
    route: (address, server) => {
      if (!routes.has(address)) throw new AddonError(`the account has no address ${address}`, 404, "floating.unknown_address");
      routes.set(address, server);
    },
  }));
  await withPanel(addon, async (panel) => {
    assert.deepEqual(await panel.provide("failover-ip", "list"), {
      addresses: [{ address: "198.51.100.40", target: "101", id: "ip-198.51.100.40" }, { address: "2001:db8::1", id: "ip-2001:db8::1" }],
    });
    assert.deepEqual(await panel.provide("failover-ip", "route", {}, { address: "2001:db8::1", server: "102" }), {});
    assert.equal(routes.get("2001:db8::1"), "102");
    await assert.rejects(panel.provide("failover-ip", "route", {}, { address: "203.0.113.9", server: "102" }), (e: unknown) => e instanceof Failure && e.status === 404);
    await assert.rejects(panel.provide("failover-ip", "route", {}, { address: "not-an-address", server: "102" }), /needs an address and a server/);
    await assert.rejects(panel.provide("failover-ip", "route", {}, { address: "198.51.100.40" }), /needs an address and a server/);
    await assert.rejects(panel.provide("failover-ip", "route", {}, { address: "198.51.100.40", server: "102", zone: "x" }), /doesn't take/);
  });
});
