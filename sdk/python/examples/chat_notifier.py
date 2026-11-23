"""The chat notifier, written with the Python SDK.

It posts to Slack and Discord rooms, through their incoming webhooks, when a
site is deployed and when a backup doesn't succeed. The rooms are resources
of chat.room, a kind the add-on adds, so people add and change them as they
do anything else in the panel. A webhook's address is all it takes to post to
its room, so it is a secret field: the panel keeps it as one of the room's
secrets, and the add-on reads it when it posts. The official add-on in
addons/chat-notifier does the same in Go.

    python3 chat_notifier.py manifest > addon.yaml
    python3 chat_notifier.py --socket /tmp/chat.sock
"""

import http.client
import json
import urllib.error
import urllib.parse
import urllib.request

import racksail_addon

ROOM_KIND = "chat.room"
EVENT_DEPLOYS, EVENT_BACKUPS = "deploys", "backups"

# The webhooks' addresses, which are also the only hosts the add-on may
# reach.
SLACK_HOOKS = "https://hooks.slack.com/services/"
DISCORD_HOOKS = "https://discord.com/api/webhooks/"

addon = racksail_addon.Addon({
    "id": "chat-notifier",
    "name": "Chat notifier",
    "version": "1.0.0",
    "license": "AGPL-3.0-or-later",
    "source": "https://github.com/vilanobeachflorida/racksail/tree/main/sdk/python/examples",
    "author": "Racksail maintainers",
    "description": "Posts to Slack and Discord rooms when a site is deployed and when a backup doesn't succeed. "
                   "A small example of observe hooks.",
    "permissions": {
        "read": [{"kind": "web.site", "fields": ["domains"]}, {"kind": ROOM_KIND}],
        # Only to read the rooms' webhooks: with no more than the domains of
        # sites, it reads none of theirs.
        "secrets": True,
        "network": ["hooks.slack.com", "discord.com"],
        "resources": {"cpu": "5%", "memoryMB": 32},
    },
})


def plan_room(call):
    # Rooms are only settings the add-on reads when it posts, so they need
    # no steps. The panel checks a webhook's address against the schema as
    # it keeps it, so the settings only hold a reference to it here.
    resource = call.get("resource") or {}
    if not resource.get("deleted") and not (resource.get("spec") or {}).get("url"):
        raise racksail_addon.Invalid("the room has no webhook")
    return {}


addon.kind({
    "name": ROOM_KIND, "prefix": "room", "scope": "server", "title": "Chat room", "plural": "chat-rooms",
    "description": "A Slack or Discord room the chat notifier posts to, by the room's incoming webhook. "
                   "The webhook's address is all it takes to post there, so the panel keeps it as a secret.",
    "secrets": ["url"],
    "schema": {
        "type": "object",
        "additionalProperties": False,
        "required": ["url", "events"],
        "properties": {
            "url": {
                "type": "string", "maxLength": 500,
                "pattern": r"^https://(hooks\.slack\.com/services|discord\.com/api/webhooks)/[A-Za-z0-9/_-]+$",
                "description": "The room's incoming webhook, from Slack or Discord",
            },
            "events": {
                "type": "array", "minItems": 1, "uniqueItems": True,
                "items": {"enum": [EVENT_DEPLOYS, EVENT_BACKUPS]},
                "description": "What to post about: deploys of sites, and backups that don't succeed",
            },
        },
    },
}, plan_room, lambda call: {})


def send(url, text):
    """Post text to a webhook, in the shape its service takes, giving up
    after ten seconds. What goes wrong names the webhook's host only, as the
    rest of its address is the room's secret."""
    if url.startswith(SLACK_HOOKS):
        body = {"text": text}
    elif url.startswith(DISCORD_HOOKS):
        body = {"content": text, "allowed_mentions": {"parse": []}}
    else:
        raise racksail_addon.Invalid("the webhook isn't a Slack or Discord incoming webhook")
    host = urllib.parse.urlsplit(url).hostname
    req = urllib.request.Request(url, json.dumps(body).encode(), {"Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=10) as resp:
            resp.read()
    except urllib.error.HTTPError as e:
        raise racksail_addon.Failed(f"{host} answered {e.code} {e.reason}") from None
    except (OSError, http.client.HTTPException):
        raise racksail_addon.Failed(f"{host} couldn't be reached") from None


def post(event, text):
    """Post text to every room that asked for event."""
    if addon.panel is None:
        raise racksail_addon.Failed("the add-on has no connection to the panel to read its rooms from")
    failed = []
    for room in addon.panel.all(ROOM_KIND):
        spec = room.get("spec") or {}
        if event not in (spec.get("events") or []):
            continue
        try:
            send(addon.panel.secret(spec.get("url", "")), text)
        except Exception as e:
            failed.append(f"posting to {room.get('id')}: {e}")
    if failed:
        raise racksail_addon.Failed("; ".join(failed))


@addon.observe("web.site.deploy.applied")
def deployed(call):
    for change in call.changes:
        domains = (change.get("after") or {}).get("domains") or []
        name = domains[0]["name"] if domains else change.get("id", "A site")
        who = (call.actor or {}).get("name")
        post(EVENT_DEPLOYS, f"{name} was deployed by {who}." if who else f"{name} was deployed.")


@addon.observe("backups.run.after")
def backed_up(call):
    data = call.data or {}
    record = data.get("record") or {}
    said = {"failed": "failed", "partial": "only partly succeeded", "held": "was held back"}.get(record.get("outcome"))
    if said:
        message = (record.get("message") or "").strip()
        post(EVENT_BACKUPS, f"The backup {data.get('name', '')} {said}. {message}".strip())


if __name__ == "__main__":
    addon.run()
