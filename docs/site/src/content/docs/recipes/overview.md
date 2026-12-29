---
title: "How recipes work"
description: "Recipes install apps, runtimes, services and stacks as change sets you preview first, record where they came from and keep checking that they work."
---

Everything the [marketplace](../../modules/marketplace/) offers is described by a recipe: an app such as WordPress, a runtime, a database engine, a stack of several, a set of DNS records, an automation, a tuning preset, a model for the assistant, a theme or an add-on. A recipe says what to ask for and which resources to create from the answers. It never runs a script: everything it does goes through the change pipeline, like a change you make by hand.

## Installing

Installing an item asks for the recipe's inputs, such as a domain and an admin password, and shows the preview of one change set: the installation that records it, every resource the recipe creates, in the order it creates them, with what each downloads, installs, starts and opens, and last the recipe's health checks. Applying it creates them all, or none.

Before the preview, the panel checks that the item can be installed here:

- The modules it needs are on; the error says which to turn on. A module that turns itself on for what needs it, as the [builder](../../modules/builder/) does for an item that needs a custom build, is turned on first in the same change set instead, when the modules it needs are on and the person installing may turn modules on, and the preview shows it; anyone else, such as an account's owner, is told which module to have turned on.
- The server has the memory, the architecture and the hardware features it needs, such as hardware virtualization.
- Its catalog doesn't mark it broken.
- Software that isn't open source needs its license accepted first. The panel shows its license class, free to use or proprietary, and its license, and installs nothing that isn't open source unless you accept it.

Passwords and other secrets you give go straight into the secret store, never into a resource's settings, the installation's record or the audit log.

## What the panel keeps

Every install also creates an installation, `core.installation` for what goes into an account and `core.server_installation` for what belongs to the server, such as a runtime or a model. It records:

- where the recipe came from: the catalog, whether it is Racksail's own, and the SHA-256 of the recipe and of the catalog index that offered it, or the module that ships it
- the recipe itself, so upgrading and uninstalling need nothing from the catalog
- the inputs given, without passwords and secrets
- the resources it created, which also carry the `racksail.com/installation` label; an add-on's lists the add-on, which the [marketplace](../../modules/marketplace/#add-ons) installs from the item's manifest once its permissions are approved

The panel works from that record: it checks the downloads its recipe pins and runs its health checks. So an installation is only ever what installing, upgrading and uninstalling build, however a change reaches the panel, through the API, an automation, an add-on or the assistant. A change to one is refused when it says anything its source doesn't:

- a recipe other than the one its catalog's signed index lists, from the index the panel checked last, or the one its module ships
- another catalog, index, item, version or license than the recipe's, or a claim to be Racksail's own that isn't
- inputs the recipe doesn't ask for, values it wouldn't take, or a password
- resources the recipe doesn't create, or that belong to another account

Undoing an upgrade or an uninstall puts back what the installation was before, which was checked when it was written. The installation goes back first, as it came first, so what an upgrade changed goes back once the version it goes back to is in place: its downloads checked and the snapshot the recipe's upgrade strategy asks for taken. Health checks only ever read the installation's own resources: one listed in another account fails its check without saying anything about it.

## Health checks

A recipe's health checks confirm that what it installed works: an `http` check of the app's address, a `unit` check of its service, or a `resource` check that waits for what the recipe created to be ready. An `http` check visits a name this server serves at its own edge, whatever DNS says of the name, and takes the certificate of a private name from the server's own authority or the edge's local CA; anything else it visits where it is. An install or an upgrade ends with them, as the installation's **Check health** action, which gives each check its whole timeout to pass; a check that doesn't pass fails the change set, so it can be undone. One that only waits for something still being made, such as a runtime the server compiles, doesn't: the installation says that it waits. After that they run every five minutes, and the installation's status says how each went.

## Downloads

Files a recipe downloads from upstream, such as an app's release archive, are pinned by checksum and size, and many by the upstream's signature too. The installation comes first in an install's change set, and applying it checks them before anything else is applied, so a file that changed since the recipe was written refuses the install while nothing of it is on the server. What the install would have made then waits, as does an upgrade's, its snapshots included: the panel doesn't carry it out on its own later, even once the file checks out. Retry the change once upstream is right again, or undo it to free the names it holds. The preview lists each file checked, with where it comes from and how large it is. See [the recipe format](../format/#downloads).

## Upgrading

While the marketplace is on, the panel looks in each installation's catalog for a newer version, and the installation's status names it when there is one. A recipe can also change without a new version of what it installs, as when its catalog changes the settings it installs a runtime with: the catalog then lists it with a higher `revision`, and the status names that revision of the version installed. An upgrade to either is one change set too. To a new version, it goes the way the recipe says:

| Strategy | What happens |
|---|---|
| `in-place` | The resources are updated to the new version |
| `snapshot-then-replace` | The data is snapshotted first, then the resources are updated |
| `manual` | The panel doesn't upgrade it; the recipe's notes say how |

A new revision keeps the version, and so the data as it is: the resources are updated in place, with no snapshot whatever the strategy, unless the recipe says it's upgraded by hand. Backups still cover the data, databases through their dumps.

Resources both versions have are updated, ones the new version adds are created, and ones it dropped are removed unless they hold data or are still in use, such as a runtime sites run on, which their module then looks after. An updated resource keeps what the panel filled in when it was made and neither version of the recipe sets, such as where an app keeps its data. Passwords given at install are kept; you only give values for inputs the new version adds.

## Uninstalling

Uninstalling removes what the installation created, in reverse order. What holds data, such as databases and site files, is kept unless you choose otherwise, or the recipe says its data isn't worth keeping; an app whose volumes are all caches holds none and is removed. What is still in use is kept too, such as a runtime item's runtime that sites run on: its module looks after it from then on as if it had installed it, and removes it when nothing uses it any more. A kept resource stays where it is, with its data and the `racksail.com/kept-from` label, and with what it uses, such as the network a kept app joins, and can be used again or removed later. A kept app or site goes on running and serving as it did, no longer upgraded from its catalog, and is looked after on its module's page, such as Containers or Sites, until it is removed there. While it is there, its name is taken: installing the item again needs another name, and an item that gives what it makes fixed names can't be installed again until that is removed. Removing one takes a snapshot of its data first, as every change that deletes data does.

What a kept resource's entry in the recipe depends on stays with it too when it holds no data worth keeping of its own, whatever it is, such as the database user a kept site connects as, so the site goes on reaching its database, or the broker a kept app hands its work to by its host name, whose queue holds nothing worth keeping.

Like every change set, an install, an upgrade and an uninstall can be undone. Only someone who may change the installation's account can upgrade or uninstall it; to anyone else, it doesn't exist.

## From the API

```sh
api=https://panel.example.com:8443/api/v1
auth="Authorization: Bearer $RACKSAIL_TOKEN"
curl -H "$auth" "$api/catalog/items?q=wordpress"            # what the catalogs offer
curl -H "$auth" -X POST "$api/catalog/install?dryRun=true" -d '{
  "catalog": "official", "item": "wordpress-site",
  "scope": {"level": "account", "id": "acct_..."},
  "inputs": {"domain": "blog.example.com", "adminEmail": "admin@example.com", "adminPassword": "...",
             "databaseServer": "dbserver_...", "databaseName": "acme_blog", "databasePassword": "..."}
}'                                                           # preview the install
curl -H "$auth" -X POST "$api/catalog/installations/inst_.../upgrade?dryRun=true" -d '{}'
curl -H "$auth" -X POST "$api/catalog/installations/inst_.../uninstall?dryRun=true" -d '{"keepData": true}'
```

Every call answers with its change set; with `dryRun=true` it is the preview, which `POST /api/v1/changesets/{id}/apply` applies as it was shown.
