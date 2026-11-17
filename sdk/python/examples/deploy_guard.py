"""The deploy guard, written with the Python SDK.

It refuses deploys of a site labelled deploy-freeze: with true, or no
value, until the label is taken off, and with a date such as 2026-12-24
until the end of that day in UTC. The official add-on in
addons/deploy-guard does the same in Go.

    python3 deploy_guard.py manifest > addon.yaml
    python3 deploy_guard.py --socket /tmp/guard.sock
"""

import datetime

import racksail_addon

FREEZE_LABEL = "deploy-freeze"

addon = racksail_addon.Addon({
    "id": "deploy-guard",
    "name": "Deploy guard",
    "version": "1.0.0",
    "license": "AGPL-3.0-or-later",
    "source": "https://github.com/vilanobeachflorida/racksail/tree/main/sdk/python/examples",
    "author": "Racksail maintainers",
    "description": "Refuses deploys of sites labelled deploy-freeze, until the label is taken off or until the date it names.",
    "permissions": {
        "read": [{"kind": "web.site", "labels": True}],
        "resources": {"cpu": "5%", "memoryMB": 32},
    },
})


def frozen(value, now):
    """Return why a deploy can't run while a site's freeze label has value,
    or None when it can."""
    if value in ("", "true"):
        return f"Deploys of this site are frozen: it is labelled {FREEZE_LABEL}. Take the label off to deploy."
    if value == "false":
        return None
    try:
        day = datetime.date.fromisoformat(value)
    except ValueError:
        return f"Deploys of this site are frozen: it is labelled {FREEZE_LABEL}={value}, which is neither true nor a date such as 2026-12-24."
    if now.astimezone(datetime.timezone.utc).date() <= day:
        return f"Deploys of this site are frozen until the end of {day.day} {day:%B %Y} (UTC), as its {FREEZE_LABEL} label says."
    return None


@addon.validate("web.site.deploy.validate")
def guard(call):
    labels = (call.change or {}).get("labels") or {}
    if FREEZE_LABEL in labels:
        reason = frozen(labels[FREEZE_LABEL], datetime.datetime.now(datetime.timezone.utc))
        if reason:
            raise racksail_addon.Deny(reason)


if __name__ == "__main__":
    addon.run()
