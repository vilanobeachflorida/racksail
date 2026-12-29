---
title: "Marketplace"
description: "Catalogs, browsing and installing recipes, third-party catalogs and add-ons, and themes from catalogs."
---

The Marketplace module is where you find and install apps, runtimes, services, stacks, DNS templates, automations, tuning presets, models for the assistant, themes and add-ons. Everything it offers comes from catalogs: Racksail's own, and any catalog you add with the key that signs it. Find it under **Marketplace** in the sidebar.

Turning the marketplace on installs nothing. While it is on, the panel fetches each catalog's signed index once a day; while it is off, the panel contacts no catalog at all. What you install is checked against this server first and shown as one change you preview before anything happens, and it can be undone.

## Browsing

![The marketplace showing only apps: the search box, the kinds of item and the categories to narrow the list by, and cards for apps such as Ghost, Home Assistant, Jellyfin, Nextcloud, Vaultwarden and WordPress, each with its version and what it does](../../../assets/screenshots/apps.png)

The marketplace's first screen shows what every catalog that is on offers, with the items the catalogs' maintainers feature first. Search by name or by what an item does, or narrow it down by kind of item and by category.

Every item shows:

- its **license class**: open source, free to use, or proprietary. Nothing that isn't open source is installed unless you accept its license, and its label can't be restyled by a theme.
- where it comes from: **Official** for Racksail's own catalog, whose items are reviewed and tested on every release, or the name of the third-party catalog that offers it.
- **Broken** when its install test fails at the moment, so it can't be installed until it's fixed, and **Unmaintained** when nobody looks after it any more. Both are left out of the list unless you choose **Show broken and unmaintained items**.

## What Racksail's catalog has

Racksail's own catalog has more than 100 apps, besides the runtimes, the services and the rest:

| For | Apps, among others |
|---|---|
| Films, series and music | Jellyfin, Plex Media Server, Emby, Navidrome, Radarr, Sonarr, Lidarr, Seerr, Tautulli |
| Downloads | qBittorrent, Transmission, Deluge, SABnzbd, NZBGet, Prowlarr, Jackett, MeTube |
| Photos, books and papers | Immich, PhotoPrism, Audiobookshelf, Calibre-Web, Komga, Paperless-ngx |
| Files and passwords | Nextcloud, ownCloud, Syncthing, Duplicati, SFTPGo, Vaultwarden |
| One sign-in for other apps | authentik, Keycloak |
| The household | Mealie, Grocy, Actual Budget, Firefly III, FreshRSS |
| Home automation | Home Assistant, Zigbee2MQTT, Mosquitto, ESPHome, Frigate, Node-RED, openHAB |
| AI | Ollama, Open WebUI, LM Studio, LiteLLM, OpenClaw |
| Websites and shops | WordPress, WordPress with WooCommerce, Drupal, Joomla, Magento Open Source, Ghost, Matomo |
| Teams | Mattermost, Matrix Synapse, BookStack, Wiki.js, Redmine, Odoo, ONLYOFFICE Docs |
| Development | Forgejo, Gitea, GitLab, Jenkins, code-server, n8n, pgAdmin |
| The network | Pi-hole, AdGuard Home, UniFi Network, Cloudflare Tunnel, LibreSpeed |
| Dashboards and monitoring | Homepage, Homarr, Heimdall, Uptime Kuma, Grafana, Prometheus, Beszel |
| Games | Minecraft Server |

Most apps you install onto the server share a network, on which they find each other by name: Seerr, for example, reaches Jellyfin at `http://jellyfin:8096` and Radarr at `http://radarr:7878`. An app's page gives its address where others need it. An app that others shouldn't reach, or that shouldn't reach them, has a network of its own.

Any other software that comes as a container image can run here too, from its image, its compose file or an Unraid template: see [Containers](../containers/#installing-an-app).

## Before you install

An item's page says what it is, who looks after it and under which license, and checks it against this server, one requirement at a time:

| Check | What it looks at |
|---|---|
| Modules | Each module the item needs is on. Turning one on is a change of its own, in **Settings → Modules**. |
| Memory | The server has the memory the item needs. When it has, but little of it is free now, the check says so: what runs here will share it. |
| Free disk space | The filesystem the item's data goes on has the space it needs: an account's directory for what goes into an account, `/opt/racksail` for what goes onto the server. |
| Architecture | The item runs on this server's processor, amd64 or arm64. |
| Hardware | Features such as KVM, an IOMMU or hardware virtualization. |

An item that doesn't fit can't be installed, and the page says why. The panel checks again when the install is planned, however it was asked for: through the marketplace, the API, an automation or the assistant. With the [Multi-server](../cluster/) module, what goes into an account goes on the server the account runs on, whose free disk space that check measures.

The page also lists the files installing it downloads, each with its size and where it comes from, checked against the checksum its recipe pins and against a signature where there is one, and the health checks that confirm it works once it's installed. **Installed already** lists where you have it.

## Installing

**Install** asks only what the item needs, one step at a time:

1. **Where** it goes: into an account, where it belongs to the account and stays within its plan's limits, or onto the server, for everyone on it. Runtimes, services, models and themes go onto the server.
2. **Settings**, the values its recipe asks for, such as a domain or an admin password. Many apps also ask who can open them: everyone, who then signs in to the app itself, or only people signed in to the panel. Passwords go straight into the secret store, never into the installation's record or the audit log.
3. For an add-on, its **permissions**, to approve. See [Add-ons](#add-ons).
4. For software that isn't open source, its **license**, to accept.

Many apps let you leave their **Domain** empty. Such an app gets a temporary name under the server's or, while the panel has no full host name, as on most servers at home, a port of its own. It then opens at the address you open the panel with, at that port, such as `https://nas:62000`, and its page has the link. [Web interfaces](../containers/#without-a-host-name) has the details.

**Preview the change** shows everything installing it does: the installation that records where the item came from, every resource it creates, what it downloads, installs, starts and opens, and the health checks it ends with. Applying it does all of it, or none, and a health check that doesn't pass fails it, so you can undo it. [How recipes work](../../recipes/overview/) has the details.

## Add-ons

An add-on runs as its own sandboxed service and takes part in the panel through hooks, providers, screens and API routes. Before you install one, its permissions screen lists everything it asks for:

- the changes it takes part in: told about them, able to refuse them, able to add to them, or able to patch the configuration of the server's services;
- the kinds of resources it sees, and the fields of them, and those it may change, delete or run actions on;
- the secrets of what it sees, shown in red;
- the hosts it may reach on the network, or none;
- the most memory and CPU it may use;
- what it adds to the panel: entries on its screens, API routes, kinds and capabilities such as a sign-in provider.

Installing it approves all of that, and the panel holds the add-on to exactly that while it runs. Only a server admin, signed in to the panel, may approve reading secrets, `core.override` or patching services' configuration; an API token or an automation can't. An account's owner may install an add-on for their account when it only takes part in that account's changes, and it then runs in the account's slice, within its plan.

The add-on's program is the archive its catalog's recipe pins for this server's architecture, checked against its checksum before it's unpacked. Its installation lists the add-on, so uninstalling removes it, and a newer version that asks for more needs its new permissions approved before it's upgraded. Add-ons can only be installed from the marketplace, which asks for that approval; installing one as a plain recipe is refused. [Add-ons](../../addons/overview/) says what they can do and [Permissions](../../addons/permissions/) how they're held to theirs.

## Themes

Installing a theme makes it the server's theme, the one everyone sees over Racksail's own. Its files come from its catalog, each checked against the signed index, and the theme is checked as an uploaded one is, contrast included, before it's applied. The brand name and custom CSS you set in **Settings → Appearance** stay as they are.

A theme's page shows its colors in light and dark mode before you install it. Upgrading it follows its new version while it's still the server's theme. Uninstalling it puts back Racksail's own theme, keeping the brand name and custom CSS; when you set another theme in the meantime, uninstalling leaves that one alone. See [Themes](../../themes/overview/).

## What is installed

**Installed** lists everything installed from catalogs and modules' recipes that you may see, into accounts and onto the server, with how its health checks went, a newer version its catalog offers, or a new revision of its recipe, and what its catalog says of it now. Choose **Upgrades** or **Needs attention** to see only those. An account's own screen has an **Installed apps** tab with what is installed into it.

An installed item's page shows its health checks, which run every five minutes, what it made, with what holds data, and where it came from: the catalog, the SHA-256 of its recipe and of the catalog index that listed it, and the values given at install.

- **Upgrade** moves it to the version its catalog offers, in the way its recipe says: in place, or with its data snapshotted first, a snapshot that is kept for a week. Values given at install are kept, passwords included. A recipe that says it's upgraded by hand isn't upgraded by the marketplace, and its notes say how. When the catalog changes how an item is installed without a new version of it, as for a runtime item whose version is the runtime's line, it offers a new revision of the recipe. The upgrade moves to it in place, keeping the version, so it takes no snapshot of the data, even for an item that snapshots its data before a new version, such as a database server.
- **Uninstall** removes what it made, in the reverse of the order it was made in. What holds data, such as databases and site files, is kept unless you turn off **Keep what holds data**, and stays with the `racksail.com/kept-from` label, to use again or remove later. So does what is still in use, such as a runtime sites run on, which its module then looks after as if it had installed it. A kept app or site goes on running and serving, no longer upgraded from the catalog, until it is removed on its module's page; the recipe's notes say what stays.
- **Check health now** runs its health checks at once.

Upgrades, uninstalls and health checks are previewed first, and upgrades and uninstalls can be undone.

## Catalogs

**Catalogs** lists the catalogs the marketplace offers items from, with their address, how many items they offer, when they were last fetched and why a fetch failed. **Fetch now** fetches one at once; **Turn off** stops offering its items without forgetting it.

To add a catalog, choose **Add a catalog** and give its title, a short name, its URL and the contents of its `.pub` file, which its publisher gives you. The form shows the key's fingerprint, the SHA-256 of the key, so you can compare it with the one the publisher reads out. Adding a catalog is a high-risk change: whoever holds its signing key can offer software to install here. Its items are labelled as third-party, every file the panel fetches from it must match its signed index, and an index older than the one the panel has is refused. [Catalogs](../../recipes/catalogs/) says how catalogs are built, signed and served.

## Needs your attention

The home screen's **Installed from catalogs** card counts what is installed, upgrades waiting and what needs attention. The attention inbox lists:

- an upgrade a catalog offers for something installed, a new version or a new revision of its recipe;
- an installed item its catalog now marks broken, or unmaintained;
- a catalog whose index can't be fetched, which the marketplace keeps offering as it last fetched it.

The marketplace's health check fails when a catalog that is on hasn't been fetched for more than two days because fetching it keeps failing. Its metrics, for monitoring, count each catalog's items, whether its last fetch worked and how old its index is, what is installed by kind and state, and the upgrades waiting.

## Events

| Event | When |
|---|---|
| `marketplace.upgrade.found` | An installed item's catalog offers a newer version of it, or a newer revision of its recipe |
| `marketplace.installation.flagged` | An installed item's catalog marks it broken or unmaintained |
| `marketplace.catalog.fetch_failed` | A catalog's index couldn't be fetched |

Installations, catalogs, add-ons and themes have the events every kind has too, such as `core.installation.created`. Webhooks and automations can follow any of them.

## From the API and the command line

The marketplace uses the catalog's own operations, and adds a few:

| Operation | Command | What it does |
|---|---|---|
| `GET /api/v1/marketplace/items/{catalog}/{item}` | `racksail marketplace get-marketplace-item` | Describes an item with its fit, license notice, trust, an add-on's permissions and a theme's colors |
| `GET /api/v1/marketplace/installations` | `racksail marketplace list-marketplace-installations` | Lists what is installed, with upgrades and what its catalog says of it |
| `GET /api/v1/marketplace/installations/{id}` | `racksail marketplace get-marketplace-installation` | Describes one installation |
| `POST /api/v1/marketplace/addons` | `racksail addon install` | Installs an add-on with the permissions you approve |
| `POST /api/v1/marketplace/addons/{id}/upgrade` | `racksail addon upgrade` | Upgrades an add-on, with any new permissions approved |

Other items are installed, upgraded and uninstalled with `racksail catalog install`, `racksail installation upgrade` and `racksail installation uninstall`, and every one of these takes `--dry-run` for the preview.

```sh
api=https://panel.example.com:8443/api/v1
auth="Authorization: Bearer $RACKSAIL_TOKEN"
curl -H "$auth" "$api/marketplace/items/official/ldap-sign-in"     # its permissions, under addon.permissions
curl -H "$auth" -X POST "$api/marketplace/addons?dryRun=true" -d '{
  "catalog": "official", "item": "ldap-sign-in", "scope": {"level": "server"},
  "approved": {"network": ["0.0.0.0/0", "::/0"], "resources": {"cpu": "10%", "memoryMB": 64}}
}'
```

## Turning it off and removing it

Turning the marketplace off stops fetching catalogs. What you installed keeps running and keeps its health checks, and the catalogs you added are kept for when you turn it on again. Removing it does the same: what is installed is yours, not the marketplace's, so nothing installed is removed with it. Uninstall items first if you want them gone.
