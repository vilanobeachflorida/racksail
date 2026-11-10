"""A chat notifier, written with the Python SDK.

It posts to a Slack incoming webhook when a site is deployed and when a
backup doesn't succeed. The webhook is the add-on's only setting, read from
the environment its service starts with, so the example stays to its observe
hooks; the official add-on in addons/chat-notifier keeps rooms as resources
of a kind of its own instead.

    CHAT_WEBHOOK=https://hooks.slack.com/services/... python3 chat_notifier.py --socket /tmp/chat.sock
"""

import json
import os
import urllib.request

import racksail_addon

addon = racksail_addon.Addon({
    "id": "chat-notifier-example",
    "name": "Chat notifier example",
    "version": "1.0.0",
    "license": "AGPL-3.0-or-later",
    "source": "https://github.com/vilanobeachflorida/racksail/tree/main/sdk/python/examples",
    "author": "Racksail maintainers",
    "description": "Posts to a Slack room when a site is deployed and when a backup doesn't succeed.",
    "permissions": {
        "read": [{"kind": "web.site", "fields": ["domains"]}],
        "network": ["hooks.slack.com"],
        "resources": {"cpu": "5%", "memoryMB": 32},
    },
})


def post(text):
    """Post text to the webhook the environment names."""
    url = os.environ.get("CHAT_WEBHOOK", "")
    if not url.startswith("https://hooks.slack.com/services/"):
        raise racksail_addon.Invalid("CHAT_WEBHOOK names no Slack incoming webhook")
    req = urllib.request.Request(url, json.dumps({"text": text}).encode(), {"Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=10) as resp:
        resp.read()


@addon.observe("web.site.deploy.applied")
def deployed(call):
    for change in call.changes:
        domains = (change.get("after") or {}).get("domains") or []
        name = domains[0]["name"] if domains else change.get("id", "A site")
        who = (call.actor or {}).get("name")
        post(f"{name} was deployed by {who}." if who else f"{name} was deployed.")


@addon.observe("backups.run.after")
def backed_up(call):
    data = call.data or {}
    outcome = (data.get("record") or {}).get("outcome")
    said = {"failed": "failed", "partial": "only partly succeeded", "held": "was held back"}.get(outcome)
    if said:
        message = (data.get("record") or {}).get("message", "")
        post(f"The backup {data.get('name', '')} {said}. {message}".strip())


if __name__ == "__main__":
    addon.run()
