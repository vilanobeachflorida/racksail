---
title: "Official add-ons"
description: "The add-ons the official catalog offers, how to set each one up and what it may reach."
---

The official catalog offers add-ons that Racksail's maintainers build and publish with every release. They are free software under AGPL-3.0-or-later, built with the [Go SDK](../sdks/) from `addons/` in Racksail's repository, and each one asks for no more than its job needs. Install them from **Marketplace → Add-ons** like any other add-on, with a preview of what they download and the permissions you grant; see [Install one](../overview/#install-one).

| Add-on | What it does | Who can install it |
|---|---|---|
| [Deploy guard](#deploy-guard) | Holds deploys of sites labelled `deploy-freeze` | Anyone who may install add-ons, and an account's owner for their account |
| [Chat notifier](#chat-notifier) | Posts to Slack and Discord rooms when a site is deployed and when a backup doesn't succeed | A server admin |
| [Cloudflare DNS](#cloudflare-dns) | Keeps the records of zones hosted at Cloudflare | A server admin |
| LDAP sign-in | Signs people in with their username and password in an LDAP directory or Active Directory | A server admin |
| OpenID Connect sign-in | Signs people in on an OpenID Connect provider's own page | A server admin |

The two sign-in add-ons have a page of their own, [Signing in with LDAP or OpenID Connect](../../security/outside-providers/).

## Deploy guard

The deploy guard holds a site's deploys while the site has the `deploy-freeze` label, such as for a launch or over a holiday. Add the label in the site's form, among your own labels, or through the API like any other label. What it holds depends on the label's value:

| Value | Deploys |
|---|---|
| `true`, or no value | Refused until the label is taken off |
| A date, such as `2026-12-24` | Refused until the end of that day in UTC. From the next day they go through again, and the label can stay or go |
| `false` | Not held, which keeps the label on a site without freezing it |
| Anything else | Refused, saying the value is neither `true` nor a date, so a mistyped date holds deploys rather than letting them through |

A deploy of a frozen site is refused before anything is planned, with the reason shown to the person deploying, such as *Deploys of this site are frozen until the end of 24 December 2026 (UTC), as its deploy-freeze label says.* Other changes to the site, and deploys of other sites, go on as usual.

It attaches a validate hook at `web.site.deploy.validate` and reads nothing of a site but its labels. It asks for no permission that takes a server admin, so anyone who may install add-ons can install it for the whole server, and an account's owner for their own account's sites. Its source is also the example the [developer guide](../develop/) builds step by step.

## Chat notifier

The chat notifier posts to Slack and Discord rooms, through their incoming webhooks, when a site is deployed and when a backup fails, only partly succeeds or is held back:

- *example.com was deployed by ada.*
- *The backup nightly failed. The disk is full.*

### Adding a room

Each room is a **chat room**, a kind of resource the add-on adds, so once the add-on is installed rooms have their own screens in the panel and are added, changed and removed like anything else, with a preview, undo and the audit log. A room has:

| Field | What it holds |
|---|---|
| Webhook, `url` | The room's incoming webhook: `https://hooks.slack.com/services/…` from a Slack app's incoming webhooks, or `https://discord.com/api/webhooks/…` from a Discord channel's integrations |
| Events, `events` | What to post about there: `deploys` of sites, `backups` that don't succeed, or both |

A webhook's address is all it takes to post to its room, so the panel keeps it as a secret of the room: it is stored encrypted, never shown again once saved, and left out of the room's settings, history and logs, which hold only a reference to it. Leave the field empty when editing a room to keep the webhook it has. Through the API, a room's webhook goes in the request's `secrets`, as `url`, rather than in its settings:

```sh
curl -X POST https://panel.example.com:8443/api/v1/kinds/chat.room/resources \
  -H "Authorization: Bearer $RACKSAIL_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "spec": { "events": ["deploys"] },
    "secrets": { "url": "https://hooks.slack.com/services/T000/B000/XXXX" }
  }'
```

The add-on posts once a change is done, so a room that is slow or doesn't answer never holds a deploy or a backup up. A post that fails is in the add-on's log, with the room's ID and the reason, such as what the service answered, but never the webhook's address.

### Approving it

The chat notifier needs two permissions only a server admin can approve, so only a server admin can install it, and others who try are refused with `addons.admin_approval`:

- the `system` hook level, which adding a kind of resources takes. It attaches no system hook and patches no configuration;
- `secrets`, to read the rooms' webhooks. It reads no more of sites than their domains, so it reads none of their secrets.

It may connect to `hooks.slack.com` and `discord.com` and nothing else. Removing it while it runs is refused as long as rooms exist: delete them first, in the same change set if you like.

## Cloudflare DNS

The Cloudflare DNS add-on adds Cloudflare as a DNS provider, so zones hosted at Cloudflare are kept from the panel like the server's own: sites, mail domains and certificate challenges get their records there, and [dynamic DNS](../../modules/home/#dynamic-dns) keeps a home server's address current there.

1. In Cloudflare, create an API token with **Zone:Read** and **DNS:Edit** on the zones Racksail should keep, and no others.
2. Install the add-on.
3. Under **Settings → DNS → Connections to DNS services**, add a connection with `cloudflare-dns` as the provider and the token as its secret. Its settings can be left empty, or name the one setting the add-on takes:

| Setting | What it is | To start with |
|---|---|---|
| `accountId` | The Cloudflare account whose zones the connection keeps, for a token that can see zones in more than one account. Cloudflare's dashboard shows it as the Account ID on the overview of each of the account's zones | Every zone the token can see |

```json
{"accountId": "023e105f4ecef8ad9ca31a8372d0c353"}
```

Applying the connection lists the zones it can keep. A setting the add-on doesn't know, such as `account`, or a token Cloudflare turns down fails the connection, with the reason. Then add a zone served by the connection, as [Outside DNS services](../../modules/dns/#outside-dns-services) describes.

A dynamic DNS name connects on its own: choose `cloudflare-dns` as the name's provider, give a token as its secret, and `accountId` among its settings if you need it. The name is kept in the longest of the zones it can keep that the name is in, unless you name the zone.

Racksail keeps A, AAAA, CNAME, MX, TXT, SRV, CAA, NS, PTR, TLSA, HTTPS, SVCB and DS records at Cloudflare. A CNAME at a zone's apex, which Cloudflare flattens, is Racksail's ALIAS record. Records Cloudflare proxies stay proxied when their values change, and records of other types are left alone.

It may connect to `api.cloudflare.com` and nothing else, and reads no resources of the panel: it only ever gets the connection's settings and token with each call. What an add-on provides serves the whole server, so only a server admin installs it.
