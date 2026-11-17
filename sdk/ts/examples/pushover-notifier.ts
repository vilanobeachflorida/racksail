/**
 * A Pushover notifier, written with the TypeScript SDK: a small example of
 * a capability an add-on provides. It provides notifier, so people pick
 * Pushover as a notification channel in the panel and get alerts on their
 * phones; the panel sends the add-on each message to deliver, with the
 * channel's settings: the Pushover application's token, the user or group
 * key to send to, and optionally a device of theirs.
 *
 *     node examples/pushover-notifier.ts manifest > addon.yaml
 *     node examples/pushover-notifier.ts --socket /tmp/pushover.sock
 */
import { fileURLToPath } from "node:url";
import { Addon, decodeSettings, failed, invalid, isObject, type JSONObject, type Message } from "../src/index.ts";

/** Where Pushover takes messages. */
export const messagesAPI = "https://api.pushover.net/1/messages.json";

// Pushover's priorities for the panel's severities: quiet for what is only
// worth knowing, and high, past the user's quiet hours, for what needs
// someone now. Emergency priority, which repeats until acknowledged, takes
// settings a channel doesn't have.
const priorities: Record<string, number> = { info: -1, notice: 0, warning: 0, error: 1, critical: 1 };

/** Posts a JSON body to Pushover. */
export type Post = (url: string, body: JSONObject) => Promise<void>;

/** Posts with fetch, giving up after ten seconds; Pushover's own reasons for refusing a message come back as the error. */
export async function postJSON(url: string, body: JSONObject): Promise<void> {
  const res = await fetch(url, {
    method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(body), signal: AbortSignal.timeout(10_000),
  });
  if (res.ok) return;
  let reasons = "";
  try {
    const out: unknown = await res.json();
    if (isObject(out) && Array.isArray(out["errors"])) reasons = out["errors"].join("; ");
  } catch {
    reasons = "";
  }
  // Pushover refuses a bad token or key with a 4xx, which the channel's
  // settings have to fix; anything else may pass.
  const detail = `Pushover refused the message${reasons ? ": " + reasons : ` with ${res.status}`}`;
  throw res.status >= 400 && res.status < 500 ? invalid(detail, "pushover.refused") : failed(detail, "pushover.unavailable");
}

/** Returns a message as the body Pushover takes, within its limits of 250 characters of title and 1024 of message. */
export function body(token: string, user: string, device: string, message: Message): JSONObject {
  const out: JSONObject = {
    token, user, title: message.title.slice(0, 250), message: (message.body || message.title).slice(0, 1024),
    priority: priorities[message.severity] ?? 0,
  };
  if (device) out["device"] = device;
  if (message.url) {
    out["url"] = message.url;
    if (message.actionLabel) out["url_title"] = message.actionLabel.slice(0, 100);
  }
  return out;
}

/** Returns the Pushover notifier, posting with post. */
export function pushoverNotifier(post: Post = postJSON): Addon {
  const addon = new Addon({
    id: "pushover-notifier",
    name: "Pushover notifier",
    version: "1.0.0",
    license: "AGPL-3.0-or-later",
    source: "https://github.com/vilanobeachflorida/racksail/tree/main/sdk/ts/examples",
    author: "Racksail maintainers",
    description: "Sends the panel's notifications to phones through Pushover. A small example of a capability an add-on provides.",
    permissions: { network: ["api.pushover.net"], resources: { cpu: "5%", memoryMB: 32 } },
  });
  addon.provideNotifier((settings) => {
    const s = decodeSettings(settings, ["token", "user", "device"]);
    const text = (v: unknown) => (typeof v === "string" ? v.trim() : "");
    const token = text(s.token);
    const user = text(s.user);
    if (!token || !user) throw invalid("the channel needs the Pushover application's token as token and a user or group key as user");
    return { send: (message) => post(messagesAPI, body(token, user, text(s.device), message)) };
  });
  return addon;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) await pushoverNotifier().run();
