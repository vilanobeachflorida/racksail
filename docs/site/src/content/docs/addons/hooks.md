---
title: "Hooks"
description: "Where hooks attach, the six kinds, the order they run in, deadlines, failures and the circuit breaker."
---

Every change in Racksail goes through one pipeline, so hooks can attach to every stage of every operation on every kind of resource. Modules, add-ons and rules all take part through hooks; the pipeline treats them alike.

## Hook points

Points are named `<kind>.<operation>.<stage>`:

- `web.site.create.validate`, `web.site.create.plan`, `web.site.create.applied`
- `mail.mailbox.delete.validate`, `storage.pool.scrub.applied`

Operations are `create`, `update`, `delete` and every action a kind declares, such as `deploy` or `restart`. Stages are `validate`, before anything is planned; `plan`, while the change set is assembled; and `applied`, once it was carried out. Reads have no hooks. A test fails when a kind, an action or an API operation is added without its points, so nothing escapes them.

Validate, modify and observe hooks can name several points with a pattern, where `*` stands for one part of the name: `web.site.*.validate` or `*.*.create.plan`.

Other points:

| Points | When |
|---|---|
| `system.<service>.config` | A service's generated configuration is being written: `system.caddy.config`, `system.postfix.main`, `system.mariadb.server` and others modules declare |
| `core.boot`, `modules.<id>.on`, `modules.<id>.off` | The panel started; a module was turned on or off |
| `core.update.before`, `core.update.after` | Racksail is about to update itself, and did |
| `core.os_upgrade.check`, `core.os_upgrade.before`, `core.os_upgrade.after` | An upgrade of Debian to its next release is planned (validate hooks can refuse it), starts, and finished or failed |
| `backups.run.before`, `backups.run.after`, `migration.cutover.before`, `migration.cutover.after` | Around a backup and a migration's cutover |
| `auth.login.validate`, `auth.provider`, `auth.mfa` | Sign-in policies, identity providers and second factors |
| `provide.<capability>` | Providers: `provide.dns`, `provide.registrar`, `provide.backup-target`, `provide.notifier`, `provide.ai`, `provide.billing`, `provide.importer`, `provide.failover-ip` |
| `ui.nav`, `ui.tab`, `ui.card`, `ui.command`, `ui.settings`, `ui.column`, `api.routes` | An add-on's entries in the panel and the API routes it serves |

**Settings → Rules** and `GET /api/v1/hooks/points` list every point; `GET /api/v1/hooks` lists the hooks attached to them, in the order they run.

## Kinds of hooks

| Kind | What it can do | Runs | Example |
|---|---|---|---|
| observe | React after something happened; it can't block | in the background | post to a chat channel when a deploy fails |
| validate | Allow or refuse, with a reason shown to the person making the change | in line, with a deadline | refuse deploys that contain known web shells |
| modify | Add to or change the change set before it is previewed | in line, with a deadline | send every backup to a second destination |
| system | Patch a service's generated configuration, or add new kinds with their own reconcilers | while the change is planned | add a CDN directive to every site |
| provide | Implement a capability behind a standard interface | when asked | Cloudflare DNS, LDAP sign-in |
| extend | Add API routes under `/api/v1/addons/<id>/`, screens, tabs, cards and settings | when asked | a "Security" tab on every site |

What a modify hook adds is labelled with where it came from in the preview, and the audit log records it as the hook's.

## Order, deadlines and failures

- Hooks run in a fixed order: by priority, then by owner, so the order never depends on what was installed first.
- The panel calls each observe hook with what happened in the order it happened, one call at a time, so a hook hears that an account was created before it hears that the account was suspended. Different hooks don't wait for each other, and a call that runs out of time lets the next one go ahead. An add-on answers each call at once and does the work in the background, so the work of two calls can overlap.
- Two hooks setting the same field to different values is a conflict. The preview shows it, and the change can't be applied until it's resolved.
- Every in-line hook has a deadline: two seconds unless it asks for more, ten at most.
- A hook that errs or runs out of time follows its failure mode: `allow` lets the change through, and is the default; `block` stops it, and is the default for validate hooks marked as security policies.
- A modify hook that changes more than it may, such as another resource, has failed, and its work is thrown away.

### The circuit breaker

A hook that fails five times in a row is switched off, as is a system hook at once when a service stops working with its patch (see below). Refusals don't count: a validate hook that denies a change, or a module's modify hook that finds it can't be planned, is doing its job. The panel publishes `core.hook.disabled`, which reaches admins through their notifications, and records it in the audit log. It stays off across restarts until an admin switches it back on, from **Settings → Rules** or with `POST /api/v1/hooks/enable`.

## Configuration patches and invariants

System hooks patch a copy of a service's configuration. The patched configuration goes through the service's own check, such as `postfix check` or `caddy validate`, before it is written; when the check fails, the patch is left out. When the service won't take its configuration with the patches in it, as when it refuses to reload, or doesn't come back healthy with them, Racksail writes it again without them, one at a time, the last first, and then all of them: the first configuration the service works with stays, and the hooks whose patches it left out are switched off at the point, with `core.hook.disabled` and an audit record, until an admin switches them back on. When the service doesn't work without any patch either, the patches weren't to blame and stay.

Some settings can't be loosened by any hook: authentication, authorization checks, the audit log, the minimum sandbox of services and the agent's allowlist of operations. Hooks can always make them stricter. Loosening one needs the `core.override` permission, which only a server admin can grant; every time it is used, the panel logs it and records it in the audit log. Rules never hold it. **Settings → Rules** marks the hooks that hold it in red.

Only a server admin approves `core.override`, `secrets.read` and system hooks for an add-on, whoever else may install or change add-ons: someone with a narrower grant on add-ons, a token, or an add-on allowed to change add-ons is refused with `addons.admin_approval`. The same goes for giving an add-on that holds one of them another program, since it would run with what was approved for the first. Changing anything else of such an add-on, such as turning it off, needs no admin.

No hook is a server admin either. What a modify hook adds to an admin's change, or changes in it, approves nothing of the kind and gives no such add-on another program, whatever fields the hook may change: the change is refused with `addons.hook_approval`, which names the hook. In a change a hook rewrote, the admin still approves what they asked for themselves.

## Kinds an add-on adds

An add-on with the `system` hook level can add kinds of its own, under `kinds` in its `addon.yaml`. Each is described by JSON Schema, and its resources are planned and applied by the add-on, as a module's reconciler would:

```yaml
kinds:
  - name: guard.rule
    prefix: grule
    scope: server
    title: Guard rule
    plural: rules
    description: A pattern the site guard watches for.
    schema:
      type: object
      required: [pattern]
      properties:
        pattern: {type: string, minLength: 2}
    status:
      type: object
      properties:
        watching: {type: string}
    actions:
      - name: purge
        summary: Forget what the rule caught
        risk: low
        input: {type: object, properties: {older: {type: string}}}
```

- Once the add-on is installed, the kind is a kind like any other: its changes go through the change pipeline with a preview, undo, history and audit; it has hook points, `guard.rule.create.validate` and the rest, for other hooks and rules; and settings that don't match its schema are refused. `GET /api/v1/kinds` lists it, and its operations are at `/api/v1/kinds/guard.rule/resources`: list, create, get, change, delete, history and `/{id}/actions/<action>`, authorized with the kind's own permissions, `guard.rule.read`, `guard.rule.create` and so on. The panel's screens show it as they show every kind.
- To plan a change, the panel calls the add-on's `POST /kinds/guard.rule/plan`, for the preview and again to apply it. The plan is the steps the agent runs and what applying does besides, which the preview shows as the add-on's. Its steps may only be `WriteFile`, `EnsureDir`, `RemovePath`, `ReadFile`, `StatPath` and `ListDir`, of files under `/opt/racksail/modules/addons/<id>/kinds`, the add-on's own directory, which its process can read; a plan that reaches anywhere else is refused. Planning must not change anything.
- Once the steps have run, the panel calls `POST /kinds/guard.rule/apply` with what they returned. The add-on does the rest, such as calls to an outside service, and answers with the resource's status fields, which must match the kind's status schema; an error answer fails the change. Deleting a resource is planned and applied the same way, so the add-on can undo what it did.
- Resources of the kind change only while the add-on runs; while it is off or in safe mode, they stay readable and changes are refused with `addons.kind_off`.
- Backups keep the kind's resources as they keep every resource's settings, the secrets of its secret fields included, and the add-on applies what a restore brings back from those settings. They keep nothing the add-on keeps itself: not the files its plans write under its own directory, which it writes again from the settings, nor what it keeps in `/var/lib/racksail-addon/<id>` or with an outside service. So whatever a resource must still have after a restore belongs in its settings, as [the sandbox](../permissions/#the-sandbox) says of what the add-on keeps for itself.
- The kinds of an add-on share one namespace, `guard` here, which no other add-on may use, nor a module: every module's id is its kinds' namespace, whether the module is on or has kinds yet. Nor may it be one of the names the panel keeps for itself, `core` and the first parts of the paths of its own screens and operations, such as `settings`, `addons` and `resources`, where the kind's screens and those of the panel would meet. A kind's prefix can't be one the panel keeps for IDs that aren't resources, such as `job` or `chg`, and none of the operations the API has for a kind may be another kind's, the add-on's own included: `guard.rule_history` beside `guard.rule` would have `getGuardRuleHistory`, which is the rule's history. Each of these refuses the add-on as it's installed, `addons.kind_taken`, rather than leave it without the kind.
- While the add-on runs, it can't be removed while resources of its kinds exist, those still being deleted included, `addons.kind_remove`: delete them first, in the same change set ahead of the add-on if you like, so the add-on undoes what it did for them. It can't be changed to a version that drops a kind or changes its prefix while they exist either, `addons.kind_in_use`.
- An add-on that doesn't run, because it's off, in safe mode or kept crashing, can still be removed, and its kinds' resources go with it: the removal deletes them in the same change set, those already being deleted included, without the add-on, which can't undo what it did for them. The preview lists them, and says that whatever the add-on made for them outside the panel stays.
- The kinds go with the add-on, so what went with it can't be put back: undoing a change set that removed the add-on together with resources of its kinds, as the removal of one that doesn't run does, is refused with `changeset.undo_kind_gone`, and so is undoing any other change that would put back resources of a kind that is gone. Installing the add-on again brings its kinds back, empty; after that, an undo of resources removed on their own, before the add-on, works again.
- Only a server admin installs add-ons that add kinds, since the `system` level is for them alone.

### Secret fields

Settings can hold secrets, such as an API token or a webhook's address. List those fields under the kind's `secrets`, as dotted paths of string properties of its schema, such as `url` or `auth.token`, and the panel keeps their values as it keeps the secrets of its own kinds:

```yaml
kinds:
  - name: chat.room
    # …
    schema:
      type: object
      required: [url, events]
      properties:
        url: {type: string, pattern: "^https://hooks\\.slack\\.com/services/"}
        events: {type: array, items: {enum: [deploys, backups]}}
    secrets: [url]
```

- A change sends a secret field's value apart from the settings, in its `secrets` by the field's path: `{"spec": {"events": ["deploys"]}, "secrets": {"url": "https://hooks.slack.com/services/…"}}`. The panel checks the value against the field's schema, with problems that never repeat it, stores it encrypted as one of the resource's secrets, and puts a reference to it in the field, such as `room_01j9…/url.chg_01j9…`. Settings that hold anything but a reference to the resource's own secret there are refused, so the value never reaches the settings, their history, previews, hooks or the audit log.
- An empty value clears the field, and a change that sends none keeps the reference the field holds. The panel's forms show the field as a secret, never shown again once saved.
- The add-on gets the reference in the settings it plans and applies, and reads the value with `GET /secrets/<reference>` on the panel's socket when it needs it, which takes the `secrets` permission; a kind with secret fields can't be added without it. A new value is stored once its change is applied, so a plan for the preview can't read it yet, and leaves checking it to the panel.

## What an add-on may read and change

An add-on's `permissions` name the kinds it may read and change, each as a data scope:

```yaml
permissions:
  read: [{kind: web.site, fields: [domains]}]
  write: [{kind: web.site, fields: [cdn], actions: [purge]}]
```

A scope that names only its kind covers all of it. One that names fields covers those fields and nothing else, unless it adds the labels, deleting or the actions it lists: here the add-on may change a site's `cdn` and purge it, but not delete sites or change their labels. The panel holds the add-on to its scopes in what hooks are sent, in what a modify hook's answer may add and in its calls to the API; [Permissions and sandboxing](../permissions/) has the rules.

## Add-ons of an account

An add-on an account owner installs, a `core.account_addon`, affects only that account:

- its hooks attach only to points of the change pipeline, `<kind>.<operation>.<stage>` or patterns of them such as `web.site.*.validate`, never to `core.boot`, `auth.login.validate`, `modules.<id>.on` or any other point that belongs to the whole server;
- it hears only about the changes to its account: a change set that also changes other accounts reaches it with those changes left empty, and without its title, effects and estimate;
- it can't provide a capability, since what add-ons provide serves the whole server, patch configuration with system hooks, or hold `core.override`;
- it comes from a catalog, which it names with the item: its manifest must be the one the catalog's signed index lists, and its program one the item's recipe pins;
- it runs in the account's slice, `racksail-accounts-<slug>.slice`, with the account's other services and within the limits of the account's plan, and the memory and CPU it is given never exceed what the plan allows the whole account.

An add-on whose manifest asks for any of these can only be installed by a server admin, as a `core.addon`. Account add-ons run once the module that keeps accounts says where each account's services run; until then, installing one is refused with `addons.no_account`.

## Safe mode

Safe mode takes every add-on out of the pipeline and stops it, so a misbehaving add-on can't keep the panel from working. It comes on:

- with the `racksail.safe_mode` boot option, until the server boots without it: at the boot menu, press <kbd>e</kbd>, add `racksail.safe_mode` to the end of the line that starts with `linux`, and press <kbd>Ctrl</kbd>+<kbd>X</kbd> to boot;
- from the server's console, with `racksail safe-mode on`, until `racksail safe-mode off`;
- from the panel, in **Settings → Rules**, or with `POST /api/v1/safe-mode`;
- by itself, when an add-on crashes three times within two minutes of starting.

Modules and rules keep working in safe mode. `racksail safe-mode status` says why it's on.
