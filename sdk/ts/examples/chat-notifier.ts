/**
 * The chat notifier, written with the TypeScript SDK. It posts to Slack and
 * Discord rooms, through their incoming webhooks, when a site is deployed
 * and when a backup doesn't succeed. The rooms are resources of chat.room, a
 * kind the add-on adds, so people add and change them as they do anything
 * else in the panel. A webhook's address is all it takes to post to its
 * room, so it is a secret field: the panel keeps it as one of the room's
 * secrets, and the add-on reads it when it posts. The official add-on in
 * addons/chat-notifier does the same in Go.
 *
 * Observe hooks can't hold a change up: the panel calls them once it is
 * done, and the SDK answers at once and posts in the background.
 *
 *     node examples/chat-notifier.ts manifest > addon.yaml
 *     node examples/chat-notifier.ts --socket /tmp/chat.sock
 */
import { fileURLToPath } from "node:url";
import { Addon, failed, invalid, isObject, type JSONObject } from "../src/index.ts";

export const roomKind = "chat.room";

/** What a room asks to hear about: deploys of sites, and backups that don't succeed. */
export type Event = "deploys" | "backups";

/** A room's settings, whose url holds the reference to the secret holding the webhook's address. */
export type Room = { url: string; events: Event[] };

// The webhooks' addresses, which are also the only hosts the add-on may
// reach.
const slackHooks = "https://hooks.slack.com/services/";
const discordHooks = "https://discord.com/api/webhooks/";

/** Posts a JSON body to a webhook. */
export type Post = (url: string, body: JSONObject) => Promise<void>;

/**
 * Posts with fetch, giving up after ten seconds. What goes wrong names the
 * webhook's host only, as the rest of its address is the room's secret.
 */
export async function postJSON(url: string, body: JSONObject): Promise<void> {
  const host = new URL(url).host;
  let res: Response;
  try {
    res = await fetch(url, {
      method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body), signal: AbortSignal.timeout(10_000),
    });
  } catch {
    throw failed(`${host} couldn't be reached`);
  }
  if (!res.ok) throw failed(`${host} answered ${res.status} ${res.statusText}`);
}

/** Refuses an address that isn't a Slack or Discord incoming webhook, without repeating it. */
export function checkWebhook(url: string): void {
  if (!url.startsWith(slackHooks) && !url.startsWith(discordHooks)) throw invalid("the webhook isn't a Slack or Discord incoming webhook");
}

/** Returns text as the body a webhook's service takes. */
export function shape(url: string, text: string): JSONObject {
  checkWebhook(url);
  return url.startsWith(slackHooks) ? { text } : { content: text, allowed_mentions: { parse: [] } };
}

const outcomes: Record<string, string> = { failed: "failed", partial: "only partly succeeded", held: "was held back" };

/** Returns the chat notifier, posting with post. */
export function chatNotifier(post: Post = postJSON): Addon {
  const addon = new Addon({
    id: "chat-notifier",
    name: "Chat notifier",
    version: "1.0.0",
    license: "AGPL-3.0-or-later",
    source: "https://github.com/vilanobeachflorida/racksail/tree/main/sdk/ts/examples",
    author: "Racksail maintainers",
    description: "Posts to Slack and Discord rooms when a site is deployed and when a backup doesn't succeed. A small example of observe hooks.",
    permissions: {
      read: [{ kind: "web.site", fields: ["domains"] }, { kind: roomKind }],
      // Only to read the rooms' webhooks: with no more than the domains of
      // sites, it reads none of theirs.
      secrets: true,
      network: ["hooks.slack.com", "discord.com"],
      resources: { cpu: "5%", memoryMB: 32 },
    },
  });

  // Rooms are only settings the add-on reads when it posts, so their plans
  // have no steps. The panel checks a webhook's address against the schema
  // as it keeps it, so the settings only hold a reference to it here.
  addon.kind<Room>({
    name: roomKind, prefix: "room", scope: "server", title: "Chat room", plural: "chat-rooms",
    description: "A Slack or Discord room the chat notifier posts to, by the room's incoming webhook. " +
      "The webhook's address is all it takes to post there, so the panel keeps it as a secret.",
    secrets: ["url"],
    schema: {
      type: "object",
      additionalProperties: false,
      required: ["url", "events"],
      properties: {
        url: {
          type: "string", maxLength: 500,
          pattern: "^https://(hooks\\.slack\\.com/services|discord\\.com/api/webhooks)/[A-Za-z0-9/_-]+$",
          description: "The room's incoming webhook, from Slack or Discord",
        },
        events: {
          type: "array", minItems: 1, uniqueItems: true, items: { enum: ["deploys", "backups"] },
          description: "What to post about: deploys of sites, and backups that don't succeed",
        },
      },
    },
  }, (call) => {
    if (!call.resource.deleted && !call.resource.spec.url) throw invalid("the room has no webhook");
    return {};
  }, () => ({}));

  // Posts text to every room that asked for event.
  async function tell(event: Event, text: string): Promise<void> {
    if (!addon.panel) throw failed("the add-on has no connection to the panel to read its rooms from");
    const failures: string[] = [];
    for (const room of await addon.panel.all<Room>(roomKind)) {
      if (!room.spec.events?.includes(event)) continue;
      try {
        const url = await addon.panel.secret(room.spec.url);
        await post(url, shape(url, text));
      } catch (e) {
        failures.push(`posting to ${room.id}: ${e instanceof Error ? e.message : String(e)}`);
      }
    }
    if (failures.length) throw failed(failures.join("; "));
  }

  addon.observe<{ domains?: { name: string }[] }>("web.site.deploy.applied", async (call) => {
    for (const change of call.changes) {
      const name = change.after?.domains?.[0]?.name ?? (change.id || "A site");
      const who = call.actor?.name;
      await tell("deploys", who ? `${name} was deployed by ${who}.` : `${name} was deployed.`);
    }
  });

  addon.observe("backups.run.after", async (call) => {
    const data = isObject(call.data) ? call.data : {};
    const record = isObject(data["record"]) ? data["record"] : {};
    const said = outcomes[String(record["outcome"] ?? "")];
    if (!said) return;
    const message = typeof record["message"] === "string" ? record["message"].trim() : "";
    await tell("backups", `The backup ${String(data["name"] ?? "")} ${said}. ${message}`.trim());
  });

  return addon;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) await chatNotifier().run();
