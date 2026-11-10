# Internals

How the code fits together, for people working on Racksail. The other documents here say what Racksail is and why; this one says where things live and how to add to them. It describes the code as it is, so update it in the same pull request when that changes.

## Running things

```sh
make dev                     # racksail dev on 127.0.0.1:7070 plus the UI dev server on 127.0.0.1:5173
make check                   # what a pull request must pass; CI also runs make test-race and make docs
go run ./cmd/racksail dev    # just the panel, agent and edge, serving the embedded UI if it's built
go test ./internal/store     # one package
go test ./internal/system -update   # rewrite golden files after an intended change
```

`racksail dev` puts its directories under `.dev/` (or `--data`): `etc/`, `state/`, `run/`, where the simulated agent and the edge have their sockets, and `machine/`, where the simulated server is kept between runs (`machine.json`, with a copy of its files under `machine/root/` that the edge serves from). The panel keeps its state in `state/state.db`, so resources, change sets, jobs and the timeline are still there after a restart, and its secrets and the edge's certificates are kept under `state/` too. The simulated server takes as long as a small real one to install packages or start services; `--fresh` starts over with a newly installed one and no saved state. Everyone who reaches it is signed in as the developer, an admin, which the log says when it starts and with every request, and which is why it refuses to listen on anything but loopback addresses. Its webhooks may send to receivers on the same machine, which a panel only does when `webhooks.allow_networks` says so. The developer isn't rate-limited, since their browser tabs and the test suites all come as that one person; callers without credentials still are. The panel listens on `--addr` (127.0.0.1:7070 by default), and the edge on `--edge-http` and `--edge-https` (127.0.0.1:7080 and 127.0.0.1:7443) once a module adds a route, with certificates from a local CA. The simulated agent and the edge also answer on their Unix sockets when the path is short enough for one.

To run several instances side by side, as separate checkouts do, give each its own addresses and data directory. Port 0 lets the edge pick free ports, which it logs when it starts:

```sh
make dev DEV_ADDR=127.0.0.1:7170 DEV_EDGE_HTTP=127.0.0.1:0 DEV_EDGE_HTTPS=127.0.0.1:0 DEV_DATA=.dev-2
```

The UI dev server moves to the next free port by itself when 5173 is taken, and proxies `/api` to `DEV_ADDR`.

Other commands that help during development:

| Command | What it does |
|---|---|
| `racksail status --server http://127.0.0.1:7070` | Asks a panel for its health and version |
| `racksail openapi` | Prints the API's OpenAPI document; `--agent` prints the agent protocol and `--addon` the add-on protocol |
| `racksail theme validate THEME` | Checks a theme as the panel would: a `theme.yaml` or JSON file, a package folder, a zip archive of one, or a built-in theme's ID |
| `racksail theme css [THEME]` | Prints the token stylesheet the UI loads; `--layer` prints only a theme's own layer, as the panel applies server and reseller themes |
| `racksail theme export THEME` | Prints a theme as `theme.yaml`, or JSON with `--format json` |
| `racksail theme spec` | Prints the built-in themes and the rules themes are checked against, as the UI's `themes.json` |
| `racksail theme list`, `racksail theme mark [THEME]` | List the built-in themes; draw the mark in the terminal in a theme's console colors |
| `go run ./brand/gen` | Writes every brand file from the artwork in `brand/gen`; `-check` writes nothing and lists stale files |
| `racksail install --answers FILE --dry-run` | Shows the steps a convert-mode answers file would take on this server; `--convert` plans the same without a file, and `--sim` carries them out on a simulated server. Install and restore modes erase disks, so they only run from the installer image |
| `racksail install` (on the installer image) | Looks for answers on a volume labelled `RACKSAIL` or at the URL of the `racksail.answers` kernel parameter and installs from them, leaving the log on a USB stick when it fails; `--sim --answers FILE` installs on a simulated image (`installer.SimulatedImage`) and `--dry-run` shows the plan |
| `racksail console`, `racksail motd` | The status screen installed servers show on their first console (a getty drop-in from `packaging/motd`), with the panel's address as a QR code and, while the panel has no admin, its setup code; `motd` is the same status for SSH logins, through `/etc/update-motd.d/50-racksail`. `--once` draws the screen once, `--sim` shows a simulated server |
| `racksail agent --sim` | Runs a standalone agent against a simulated server, without root. It listens in a directory of your own under `$XDG_RUNTIME_DIR` or the temporary directory, and `--socket` picks another path |
| `racksail agent join HUB TOKEN --fingerprint FP` | Enrolls a server with a panel's hub; `--cluster-file` keeps the certificate somewhere other than `/var/lib/racksail-agent`, for trying it without root |
| `racksail edge --state DIR --socket PATH` | Runs an edge by hand, keeping its certificates and routing table in `DIR`; without a socket from systemd it creates its admin socket at `PATH`, for its own user only |

## What the panel keeps

The panel keeps its state in one SQLite database (decision T3), `state.db` in the state directory (`config.Paths.Database`). `store.OpenDB` opens it in WAL mode with a single writing connection, whose transactions start `IMMEDIATE` so they never fail halfway for want of the lock, and a pool of read-only connections, which never wait for the writer. The driver, `modernc.org/sqlite`, is pure Go, so the binary still builds without CGO.

Each part that keeps state brings its own tables as embedded migrations named `NNNN_description.sql`. `DB.Migrate` applies them in order, each once and in a transaction of its own, and records them per owner in `schema_migrations`:

| Owner | What | Kept |
|---|---|---|
| `core` | Resources and their index entries (`store.NewSQLite`), and every version of their specs | Until the resource is purged; its spec versions stay for undo |
| `core.events` | The timeline and the audit log (`events.NewSQL`) | `retention.events`, 90 days, and `retention.audit`, 400 days |
| `core.jobs` | Jobs, their logs and the idempotency keys of retries (`jobs.NewSQL`) | `retention.jobs`, 30 days once finished; keys for a day |
| `core.changesets` | Change sets, previews and idempotency keys (`changeset.NewSQLStorage`) | `retention.change_sets`, 30 days once finished; previews for an hour |
| `core.webhooks` | Webhook deliveries and their attempts (`webhook.NewSQL`) | `retention.deliveries`, 30 days |
| `core.inbox` | Who dismissed or snoozed which items of their attention inbox (`inbox.NewSQL`) | Until the snooze ends; otherwise 180 days |
| `core.notifications` | Notifications sent and waiting, with their messages, and where routing is in the timeline (`notify.NewSQL`) | `retention.deliveries`, 30 days once finished |
| `core.hooks` | The hooks the circuit breaker switched off (`hooks.NewSQLBreakers`) | Until an admin switches them back on |
| `core.addons` | The hashes of add-ons' API tokens (`addons.NewSQLTokens`) | While the add-on is installed |
| `core.answers` | What keyed requests that don't go through the change pipeline answered, such as a job's cancel (`api.NewSQLAnswers`) | A day |
| `core.themes` | The files of themes' packages, by the SHA-256 of their contents (`themes.NewSQLFiles`) | While a theme uses them, and 30 days after |
| `core.publishing` | Sign-ins to web interfaces published with the panel's sign-in in front, by the SHA-256 of their cookies (`publishing.NewSQLSessions`) | A day, or until the panel session they came from ends; at most 100,000 |
| `<module id>` | A module's own tables, from `MigrationProvider` | As the module decides |

Each also caps how many it keeps, apart from the inbox's dismissals, one per person and item. A migration that has run must never change: `Migrate` refuses to go on when one did, and when the database has migrations the binary doesn't know, as after going back to an older release. Add a new migration instead, as `0002_record_history_scope.sql` added owners to the history. When existing rows need values only Go can work out, the part fills them in when it opens, as `store.NewSQLite` does for the sort keys `0003_index_sort_keys.sql` added. Every durable implementation has an in-memory twin (`store.NewMemory`, `events.NewMemory`, `jobs.NewMemory`, `changeset.NewMemoryStorage`, `webhook.NewMemory`) that passes the same tests, for tests and tools.

Writes of different parts can commit together. `DB.Atomic` runs a function in one transaction, and every write made with the context it passes, through `DB.Write` and `DB.Exec`, joins that transaction as a savepoint, so a write that fails is undone on its own and its caller decides whether to go on. Work that others must only see once it is committed waits for the commit with `DB.AfterCommit`: the store tells watchers about writes that way, and the job queue starts jobs queued in a transaction once it commits. The change pipeline applies a change set this way. The transaction holds the only writing connection, so everything inside it must write with its context, and nothing inside it may publish events.

Secrets are kept on disk as well, each in a file of its own rather than in the database (see [Where secrets are kept](#where-secrets-are-kept)). Module states are resources like any other, one `core.module` for every module the binary has, which the module manager creates the first time the panel starts with a module; see [Modules](#modules). So are the rest of the panel's settings that people change: rules, add-ons, catalogs and what was installed from them, notification channels, the mail relay, people's notification preferences and the update settings.

## The binary

`cmd/racksail` is the only binary. `main.go` runs the cobra root command from `root.go`, which groups the commands:

- **Run Racksail:** `panel`, `agent` (with `agent join`), `edge`, `wake-proxy`, `dev`, `install`, `safe-mode` and `update`. `wake-proxy` is what the units of sleeping applications run; it lives in `edge.go`. `safe-mode` and `update` (`maintenance.go`) are for when the panel can't help: turning safe mode on or off from the console, and what the agent runs around a self-update. The mail module adds two (`mailauth.Commands`, with their names in `mailauth.Roles`): `mail-auth`, the mail service its socket units start, which checks passwords for Postfix and Cyrus, answers Postfix's lookups and policy checks and collects reports, and `mail-tool`, which the mail module's agent operations run to keep Cyrus's mailboxes and Sieve scripts and to copy mail in and out.
- **Manage a server:** commands that call a panel's API. `internal/cli` builds one for every operation API tokens may use from the binary's own OpenAPI document (`cli.AddCommands`), named from the operations catalog: a kind's operations are `racksail <kind> <operation>`, with a module's kinds under the module (`racksail web site create`), the core's other operations are named in `internal/cli/names.go`, as are those that act on a kind beside its own, such as installing from a catalog (`racksail catalog install`) or turning a module on with what it needs (`racksail module on`), and anything else a module adds is `racksail <module> <operation id>`. Path parameters are arguments; query parameters, and the request body's fields, a kind's spec fields among them, are flags; `--file` and `--set` reach the rest. Updates start from what the panel has, with its revision. Commands that remove data, and critical ones, ask to have their argument typed first, or take `--yes`; fields marked as passwords take `-` or `@file`, never their value. Without `--server`, a profile or `RACKSAIL_SERVER`, commands call the panel of the server they run on, where `racksail.toml` says it listens (`cli.DefaultServer` to start with). Hand-written commands such as `status` are built from `clientCommands` in `client.go` and get the same shared flags (`--profile`, `--server`, `--ca-file`, `--output`); commands that change something are wrapped in `mutating(cmd)`, which gives them `--dry-run`. `status` reads the health report a failing check answers with, 503, as a report (`cli.Request.Answers`), lists the checks with their states lined up after the longest name, and exits with 2 when one fails. `TestEveryOperationHasACommand` fails when an operation has none, and two commands with one name stop the build of the tree. The roles that run Racksail skip building these commands (`newRootCommandFor`).
- **Tools:** `openapi`, `version` and `theme`.

`core.go` wires the panel. It opens the panel database and brings every part's tables up to date, modules' included, then builds the store, the timeline and audit log, the job queue, the change set storage, the secrets store, the webhook dispatcher, the hook registry and runner, the reconciler registry and runner and the change pipeline, which modules reach through `modules.Services`, plus the module manager, the rule engine, notifications, the add-on runtime, the updater, the catalog client with the recipe engine (`extend.go` builds the add-on runtime, the catalogs and the recipes), the attention inbox (`newInbox` in `inbox.go`), the identity service, whose users are the people notifications reach (`notify.Users`) and whose security alerts go out through channels built as notifications build theirs, and publishing through the edge (`newPublishing`), which provides the edge's capabilities and whose handler (`core.handler`) answers the edge's checks in front of the API on the panel's port and socket. It hands the authorizer which accounts are whose (`account.Ownership`, from the accounts themselves and what the module that keeps resellers says, `OwnershipProvider`), and the add-on runtime what the module that keeps accounts says about where their add-ons run (`AccountProvider`), attaches the enabled rules, starts the modules that are on and notifies `core.boot`. Then it starts the job queue, which picks up the jobs a previous run left behind, the reconcile queue (`reconcile.Runner.Run`), webhook deliveries, notifications, the timeline's pruning, the identity service's watch on the sign-in policy with its cleanup of what expired, the inbox's checks, the module manager's watch on what uses each module, the add-on runtime with the gateway add-ons call the API through, the updater, which first finishes an update the panel restarted onto, the catalogs' daily fetch with the installations' health checks, and the publishing's watch on the edge's certificates for services, with its cleanup of expired sign-ins. It publishes `core.panel.started`, and follows what the agent reports on its own (see [Agent operations](#agent-operations)). Modules that didn't start are reported through the `modules` health check rather than keeping the panel down, so they can still be turned off, and the health report also runs the checks modules declare (`HealthProvider`) while they're on, and a `database` check.

Stopping goes the other way round (`core.stop`): the HTTP server's `Shutdown` first calls `api.Server.Close`, registered with `RegisterOnShutdown`, which ends live streams and waits for actions, so clients that stay connected don't hold it up. Then the background work stops and is waited for, the job queue with it (`jobs.Manager.Stop`, which leaves the jobs it stops for the next start), the modules stop, and only then does the database close. The health report has `jobs`, `reconcile` and `webhooks` checks for that background work, and `core.metrics` gives `GET /api/v1/metrics` its numbers.

Both `panel` and `dev` build the same core; they differ in the agent client (the agent's Unix socket, or a simulated machine in the same process), in how they listen, and in who may connect. The panel only accepts requests from `panel.allow_from` in `racksail.toml` when it is set. Both sign people in with the identity service (`internal/auth/identity`): a session cookie from the panel, or an API token in the `Authorization` header. `dev` also signs every request that carries neither in as its developer, an admin, and logs that it does; `dev --sign-in` doesn't. Until the panel has an admin, `panel` (and `dev --sign-in`) makes the first one from the installer's answers or prints a one-time setup code (see [Sign-in](#sign-in-and-sessions)).

On a server, `racksail install` writes the units `system.PlatformUnits` renders, which `packaging/systemd` keeps a copy of for `/usr/bin/racksail`, through `InstallPlatformUnits` in its own process (only the installer and the self-update code may run it): `racksail.slice` and `racksail-accounts.slice`, the agent (as root, of type `notify`) and the panel (as `racksail`, importing the `racksail-secrets-key` credential) as services, and the edge as `racksail-edge.service` behind `racksail-edge.socket`. It enables and starts the agent, the panel and both sockets. systemd creates the edge's admin socket, `/run/racksail/edge.sock`, for the `racksail` group, so the panel can reach it without the edge belonging to that group (which would let it reach the agent's socket too), and starts the edge the first time the panel sends it routes. It likewise creates the panel's edge-facing socket, `/run/racksail/panel.sock` (`racksail-panel.socket`), for the `racksail-edge` group, so the edge reaches the panel through it; the panel believes a forwarded client address only on that socket, never from a loopback peer, so a site that reaches the panel's own port over loopback can't forge it. The panel still binds its own port (8443) itself. Started without that socket, by hand or by the units of a release from before it, the panel serves its own port only, and the edge reaches it there instead (`panelRoute` in `panel.go`). `racksail edge` takes the socket systemd passes in, and creates one for its own user when started by hand (`--socket`); started by systemd, it exits once it has had nothing to serve for five minutes (`edge.Options.IdleExit`).

`dev.go` builds `racksail dev` from `newDevServer`, which the one-process test in `dev_test.go` also uses: the simulated server, one agent runtime shared by the panel and the agent socket, and the edge serving the same `edge.Table` the panel's core writes to. The panel answers the edge's questions in the same process there. `racksail panel` reaches the edge through an `edge.Link`, the `edge.Router` its core gets: since any request to the socket starts the edge, the link holds changes back until a module sends a route that isn't passive, or the agent reports the edge running. With that first route it sends what waited, asks the edge to serve the panel under `panel.hostname`, answers the edge's questions over its socket with `edge.AnswerQuestions` and has the agent enable `racksail-edge.service`, so sites come back at boot without the panel; when the last such route goes, it undoes all of that.

The binary refuses to start if any registry recorded a problem while packages initialized (`checkRegistries`): an error code defined twice, a malformed agent operation, a kind with problems, an event or job type registered twice, a bad manifest. The same check runs in the tests, so these mistakes never reach a release.

## Packages

| Package | What it holds |
|---|---|
| `internal/store` | Resources, kinds, TypeIDs, the `Store` interface with its SQLite and in-memory implementations, the panel database and its migrations, and the `Overlay` the pipeline plans against |
| `internal/changeset` | The change pipeline: requests, diffs, plans, previews, apply jobs, undo, retention, secret values and where change sets are kept |
| `internal/reconcile` | The reconciler interface, the typed adapter, the runner with its health checks, and the reconcile queue: retries, concurrency limits, drift and the periodic resync |
| `internal/agent` | The typed operation allowlist, the agent's HTTP server, its runtime (audit trail, drift ledger, network rollback), mutual TLS and the hub agents connect to, and the clients that call it |
| `internal/system` | Adapter interfaces for everything the agent touches, and the pure renderers: units, slices, sandbox profiles, the platform units, networkd, nftables, apt sources and pins, kernel defaults, zram and unattended upgrades |
| `internal/system/linux` | The real adapters, for Debian 13 |
| `internal/system/sim` | A simulated Debian 13 server implementing every adapter in memory |
| `internal/modules` | Manifests, the `Module` interface and its optional capabilities, the registry, and the module manager: `core.module` and its reconciler, transitions as change sets with their previews, profiles, install on first use, exports and the gate that holds back the reconcilers of modules that are off |
| `internal/modules/modulesapi` | The module manager's operations: the modules, what they install, turning them on with what they need, off and removing them, exporting their resources, and profiles |
| `internal/modules/modulestest` | A whole panel in memory for modules' tests, with the on, use, off and remove lifecycle every module passes (`Lifecycle`, or `LifecycleWith` for a module that needs the core's capabilities faked), accounts for what they make to belong to (`Env.Account`), and fakes of other modules' capabilities (`Options.Capabilities`, `Env.SetAvailable`) |
| `internal/capabilities` | What modules provide each other: the contracts (DNS records, database provisioning, storage pools, addresses, bridges and firewall openings, publishing through the edge, certificates for services, the platform's mail, the data of every kind, monitoring targets, usage for plans, snapshot requests, account files and the portable account archive), the registry that answers consumers while providers are on, owner labels and `Contribute` |
| `internal/capabilities/capabilitiestest` | Fakes of every capability, and of the `provide.dns` and `provide.importer` interfaces, for consumers' tests |
| `internal/api` | The HTTP API: middleware (request IDs, access logs, rate limits), health, version and metrics, the operations generated for every kind, change sets, jobs, the timeline, the audit log, live streams, the operations catalog, module operations, read authorization, the change parameters, the OpenAPI export |
| `internal/api/httpapi` | Problem details, error mapping and schema naming shared by the panel API, the agent protocol and the add-on protocol |
| `internal/hooks` | Hook points, registrations, providers and extensions, the interfaces of the provide points modules share (`provide_dns.go`, `provide_importer.go`) with the adapters for add-ons that provide them, the hook runner with ordering, deadlines, failure modes, conflicts and the circuit breaker, configuration patches with their checks, invariants and `core.override`, the audit records of what hooks contributed, the add-on manifest and protocol, and the rule spec |
| `internal/hooks/rules` | CEL rules: `core.policy`, `core.reseller_policy` and `core.account_policy`, compiled with a cost limit and attached as hooks, and the rule tester |
| `internal/hooks/addons` | The add-on runtime: `core.addon` and `core.account_addon`, their sandboxed services and sockets, what they are sent and may send back, scoped tokens, the gateway, the kinds add-ons add with the reconcilers that plan and apply them through the add-on, and safe mode |
| `internal/hooks/hooksapi` | The extension system's operations: hook points and hooks, switching a hook back on, the rule tester, safe mode, add-ons' UI entries, routes and screens |
| `internal/auth` | Actors, grants, roles, the permission matrix and the central authorizer, and the credentials: password hashing, TOTP, secrets, SSH keys, and the interfaces of sign-in providers and second steps |
| `internal/auth/identity` | Users, sign-in, sessions, API tokens, passkeys, impersonation, the first admin and the sign-in policy, with their own tables |
| `internal/auth/account` | The `core.account` kind, its reconciler (Linux user, home and slice) and the ownership resellers have of accounts |
| `internal/cli` | The client commands built from the API document, profiles, and printing answers, change sets and jobs |
| `internal/events` | The event bus, the timeline and the audit log, with followers for live streams, and the catalog of event types |
| `internal/events/webhook` | Outgoing webhooks: the `core.webhook` kind, signing, the delivery queue with its retries, and the delivery log |
| `internal/inbox` | The attention inbox: its sources (failed jobs, resources that fail, alerts, updates, certificates, module suggestions), the service that keeps what the slower ones found, and dismissals |
| `internal/jobs` | The job queue with progress, logs, cancel, retry and history |
| `internal/i18n` | Error codes and their English messages, the catalog's words for what the JSON Schema validators find: the API's (`SchemaField`), and that of `spec/schemas`, which checks rules (`JSONSchemaFields`), and catalogs of the server's own words, ICU messages whose dates, times and numbers each language writes its way (`FormatIn`, with CLDR's conventions for the languages it knows and ISO 8601 for the rest) and whose plurals take the forms CLDR's plural rules give each language, as the browser's do |
| `internal/edge` | The routing table and the embedded Caddy that serves it, certificates, the edge's admin API and the wake proxy |
| `internal/edge/publishing` | What the panel does with the edge for modules: `edge.routes` and `edge.certificates`, the `core.publication` and `core.service_certificate` kinds with their reconcilers, and the panel's sign-in in front of publications, with its check, sign-in across hosts and sessions |
| `internal/edge/publishing/publishingapi` | The API's route where a browser signs in to a publication, `GET /api/v1/edge/sign-in` |
| `internal/config` | `racksail.toml`, which refuses settings nothing would honour: `[paths]`, since the agent's roots, the installer and the units only know the standard locations, and `agent.socket` and `edge.socket`, since the units and the add-ons' sandboxes only know the sockets in `/run/racksail` |
| `internal/secrets` | Secret storage, encrypted at rest with a key sealed by systemd-creds |
| `internal/theme` | Themes: parsing and checks (schema, WCAG contrast in both palettes and the console palette, status hues, translucency, fonts), packages, layering, CSS rendering, templates, custom CSS and the terminal mark. Templates are read with a spec-following HTML tokenizer, SVG files as namespaced XML against an allowlist of drawing elements, and every style with a spec-following CSS tokenizer, so checks see what browsers see |
| `internal/theme/themes` | The themes the panel applies over its own: `core.theme`, the server's and resellers', the files their packages bring and what serves them |
| `internal/notify` | Notifications: channel types (email through the mail relay, webhooks, Matrix, ntfy, Telegram, Discord and Slack), `core.notification_channel`, `core.smtp_relay` and `core.notification_preferences`, routing events to channels and people, quiet hours, retries and the delivery log, and messages laid out with the theme's email template and status colors, their own words from ICU catalogs (`messages/<locale>.json`) in each channel's or person's language |
| `internal/notify/notifyapi` | Notifications' operations: channel types, the delivery log and each person's own preferences |
| `internal/recipes` | Recipes, their inputs, the recipe engine that installs, upgrades and uninstalls them as change sets, upstream verification, `core.catalog` and the catalog client, and installations |
| `internal/recipes/recipesapi` | The catalog's operations: items, installing, upgrading and uninstalling |
| `internal/installer` | Answers files and the install, convert and restore plans |
| `internal/updates` | Build information, release channels and versions, `core.update_settings`, the updater with the agent operations that install, confirm and roll back a release, Debian's package updates and its upgrade to the next release |
| `internal/updates/sigstore` | Verifying Sigstore bundles against a pinned trusted root: certificates, transparency log entries, inclusion proofs, checkpoints and timestamps |
| `internal/webui` | The embedded UI and the page shown when a binary was built without it |
| `spec` | The JSON Schemas in `spec/schemas/` and the code that validates documents against them |
| `modules/<id>` | One package per module |
| `modules/all` | Imports every module and lists their ids |
| `brand/gen` | The brand files' generator: the mark's and wordmark's outlines, lockups, icons, rasters and the terminal mark |

Dependencies point one way: `system` knows nothing of Racksail; `agent` builds on `system`; `reconcile` and `changeset` build on `agent` and `store`; `capabilities` builds on those; `modules` sees all of them; `api` and `cmd/racksail` sit on top. Modules never import each other. When one module needs another's data, it reads that module's resources through the store, and when it needs another to do something for it, such as keep DNS records for a site, it asks through a capability (see [Capabilities](#capabilities)).

The other top-level directories of [conventions.md](conventions.md), `catalog/`, `iso/`, `packaging/`, `test/` and `sdk/`, each have a README saying what goes in them.

## Resources and kinds

Everything Racksail manages is a resource of a kind. A kind is defined once, in a package variable, with Go types for its spec and status:

```go
// ZoneSpec is what the user wants: the zone's name and settings.
type ZoneSpec struct {
	Name string `json:"name" doc:"The zone's domain name" example:"example.com"`
	// TSIGKey is a reference to the zone's transfer key, never the key itself.
	TSIGKey string `json:"tsigKey,omitempty" doc:"The key secondaries use to transfer the zone"`
}

// ZoneStatus is what the reconciler last saw. Embedding store.Status puts
// the phase, message and conditions at the top level of the status.
type ZoneStatus struct {
	store.Status
	Serial uint32 `json:"serial,omitempty"`
}

var Zone = store.Define[ZoneSpec, ZoneStatus](store.KindInfo{
	Name: "dns.zone", Prefix: "zone", Scope: store.ScopeAccount,
	Title: "Zone", Plural: "zones",
	Description: "A DNS zone served by the authoritative name server.",
	Indexes:     []store.Index{{Name: "name", Path: "name", Unique: true, Fold: true}},
	UI:          store.UIHints{Fields: map[string]store.FieldHint{"tsigKey": {Sensitive: true}}},
})
```

- The name is `<module>.<name>` and the prefix is short and unique; `Define` records problems, and registration refuses a kind that has any. Some prefixes are reserved for IDs that aren't resources (change sets, jobs, events and so on). Registration also refuses a kind whose API path (`KindInfo.Path`, `<module>/<plural>`) or the ID of one of the operations generated for it (`KindInfo.OperationIDs`) is another kind's, such as two kinds of a module with one plural, or `web.site_history` beside `web.site`, whose history is `getWebSiteHistory`; the API refuses one whose operation IDs a module's own operations have, or whose routes the router couldn't tell apart from theirs, such as a module's `GET /api/v1/web/sites/{name}` beside the site's get (`claimRoute`), naming the kind and both operations.
- `KindInfo` also declares actions (with risk levels, inputs, outputs and whether they're long, destructive or reversible), unique indexes, UI hints and backup coverage. Everything generated for the kind comes from it, so descriptions are written for people: they document the API, label CLI help and describe assistant tools.
- An action's event is `<kind>.<past tense>`, derived from its name: `deploy` gives `web.site.deployed`, `reset_password` gives `web.site.password_reset` and `spin_down` gives `storage.disk.spun_down`. Set `Past` when the derived form is wrong; event names are a public contract that webhooks and automations rely on.
- Fields that hold secrets are marked `Sensitive` in the UI hints. Their paths are camelCase fields joined by dots, and their value is always a reference to one of the resource's own secrets; see [Secrets](#secrets).
- `WithDefaults` and `WithValidator` add typed defaulting and validation. Validation errors use `i18n.Invalid` with field errors, so the UI can highlight fields. What the check of a spec against its JSON Schema finds is said in the catalog's words too (`i18n.SchemaField`): a missing field is `core.required`, an unknown one `core.unknown_name`, and anything else `core.bad_value` with a reason that says what the field takes, such as "use csv or json", never the validator's own wording. In the change pipeline a validator's context also carries the actor, the authorizer and, with `store.ReaderFrom`, the store as the change set would leave it, for rules about the whole, such as `core.user` keeping an admin who can sign in.
- `Scope` is the level a kind's resources belong to; `Levels` adds the lower levels they may belong to as well, as `core.user` is the server's, a reseller's or an account's (`KindInfo.OwnedAt`). A reseller's or an account's resources belong to a resource of the level's owner kind (`KindRegistry.OwnerKind`): `core.account` for accounts, and for resellers `core.reseller` or the kind named `reseller` of the module that keeps resellers, the same rule the screens choose owners by. An owner belongs to itself, as an account's scope is the account. A kind with `Confirm` asks a person in the panel to confirm it's them before any change of it, whatever its risk, and its actions above low risk.
- `Zone.Decode`, `Zone.Encode`, `Zone.Get` and `Zone.List` convert between the untyped `store.Resource` that generic code passes around and the typed `store.Object[ZoneSpec, ZoneStatus]`. `Zone.Get` reports a resource of another kind as not found.

The store keeps a revision per resource for optimistic concurrency (status writes don't change it), bumps the generation whenever the desired state changes, soft-deletes resources until their reconciler has removed what they created, and keeps every spec version for history and undo, with the resource's kind and owner. Lists sort by an indexed field through sort keys kept next to its values, which order numbers by their value, before text, and booleans last; a resource with several values sorts by its lowest, and filters still compare the values as written. A purged resource's ID never goes to a new resource, which would inherit its history and the secrets its change sets stored: `Create` refuses it with `store.id_used`, unless the transaction's `WriteMeta.UndoOf` is the change set whose delete it brings back, as the same kind with the same owner (`store.CheckReuse`).

## The change pipeline

Nothing writes to the store directly. The API, the CLI, recipes, automations, add-ons and the assistant all call `changeset.Pipeline`. A request holds one or more changes, and they become one change set: one preview, one store transaction, one apply job and one undo.

```go
cs, err := svc.Pipeline.Submit(ctx, changeset.Request{
	Actor:  actor,
	DryRun: true,
	Changes: []changeset.Change{{
		Op: changeset.OpCreate, Kind: "dns.zone", Scope: scope, Spec: spec,
	}},
})
```

The changes of a request are planned in order against a `store.Overlay`, so each one sees what the earlier ones create, update or delete. Choose IDs up front to refer from one change to another:

```go
dbID := store.NewID("db")
cs, err := svc.Pipeline.Submit(ctx, changeset.Request{
	Actor: actor,
	Title: "Create example.com with a database",
	Changes: []changeset.Change{
		{
			Op: changeset.OpCreate, Kind: "databases.database", ID: dbID, Scope: scope,
			Spec:    json.RawMessage(`{"name":"example"}`),
			Secrets: map[string]string{"owner.password": password},
		},
		{
			Op: changeset.OpCreate, Kind: "web.site", Scope: scope,
			Spec: json.RawMessage(`{"domains":["example.com"],"database":"` + string(dbID) + `"}`),
		},
	},
})
```

For each change in turn, `Engine.Submit` fills in the kind's defaults, asks the authorizer, takes the change's secret values, runs the kind's validation, makes sure the account or reseller a new resource belongs to exists, stored and not being deleted or created by an earlier change of the request (a field error on `scope.id` otherwise, so nothing ends up outside every account, for an account made later with that ID to inherit, and one on `scope.level` while no kind keeps the level's owners, as resellers until the module that keeps them is built in), runs the validate hooks, then asks the resource's reconciler for a plan and runs its steps in the agent's check mode, so the preview lists the exact downloads, packages, files and ports. A change the authorizer refuses on a resource the actor may not even read answers `core.not_found`, as reading it would. Reconcilers plan against the overlay too, so the site's reconciler can read the database it uses before either exists. Modify hooks then run once per plan point, with the indexes of the changes the point is about. They may rewrite the specs of those changes and add changes and effects, and nothing else: no hook can turn an update into a delete, move a change to another resource or scope, or drop one. What they add is labelled with its source, and two of them changing the same field is reported as a conflict. Every change a hook rewrote or added is authorized for the actor, validated and run past the validate hooks again; for a rewritten one, `changeset.Requested` gives those hooks the change as it was asked for (`hooks.Context.Requested`), so what a hook contributed never passes for what the actor approved. A change the actor's own grants don't allow may still stand as made for others (decision D8): a change of a server resource whose kind says whom its resources are for (`store.OwnersKind`, which `WithOwners` gives a kind, as the network module's openings, addresses and bridges have), that a module's hook added or that an undo reverts as a module's hook made it, and that only keeps what its owners asked for (`ChangeOwners` answers false for one that moves what was made for one owner to another, or changes anything else). It is held until the hooks have run, and stands only if each of its owners is an account's or a reseller's resource that the change set changes with the actor's own grants (`settleOwners`); otherwise the request is refused as the authorizer refused it, and the refusal is audited. An undo of undos counts as made for others only what a module's hook made in the change set the chain started from or along it. Held changes are validated and run past the validate hooks like any other, so plans' limits and the provider's own checks apply: the network module's keep what an account has made from reaching another owner's addresses, ports and bridges or the server's own, and it releases what was made for a resource once the resource is gone. The requested changes are planned again from the first one a hook rewrote, each against the state the change set leaves at that point, and added changes, which can only be creates, updates and deletes, are planned too, so the preview shows what the change set as the hooks left it does to the machine; the effects hooks added stay labelled as theirs. Added changes don't go through modify hooks themselves.

A change set with a destructive effect gets `Snapshot`, and its preview lists the snapshots applying it takes. A dry run then makes the store writes in a transaction it throws away, so the preview also reports a name that's already taken, and returns the change set. Otherwise the pipeline first takes read-only Btrfs snapshots of the subvolumes that hold what the change set removes (`agent.SnapshotPaths`; data that isn't on Btrfs goes without, and if taking them fails nothing changes). Then, in one transaction of the panel database (`Options.DB` with `DB.Atomic`), it writes every change, keeps the change set, queues its `changeset.apply` job, settles the idempotency key, marks the change set an undo undoes and records each change in the audit log, so a crash leaves all of it or none. `NewEngine` takes the database from a `store.SQLite` whose database the change set storage shares; with parts kept in memory each write commits on its own. Once the writes start they finish, even if the client goes away. The job starts once the transaction commits, runs the plans with live progress and verifies the result: the runner runs each plan's health checks, and the job runs an action's `Checks` after its steps. A check that doesn't pass fails the change set, which can then be undone. Events follow. When a request has several changes, field errors say which change they belong to: `changes[1].spec.domains`.

The audit log has every change as `success`. Attempts that don't go through are there too: `denied` when the authorizer refuses a change or a validate hook stops it, previews included, and `failed` when a change that was allowed couldn't be made, because its settings aren't valid, a modify hook that blocks failed, or writing it failed. Failed previews are left out, since they change nothing. Refusals are bounded per actor (`events.Denials`), so a caller who keeps being refused, at whatever rate the API lets them, can't push everyone else's records out before their time: the log counts the actor's refusals in windows of an hour, and one the same as a refusal already recorded in the window, by the same actor from the same address for the same reason, only adds to that record's `repeats` and `lastTime`. Past a hundred different refusals in the window, the rest count together on one record of `core.refusals`. Failed attempts are bounded the same way, in windows and with a cap of their own, past which they count together on one record of `core.failures`, so a caller who keeps sending changes that can't be made floods the log no more than one who keeps being refused. A repeat whose record is gone, pruned or rolled back with the transaction that wrote it, is recorded again, and repeats that come while their record is still being written count once it is, so none of them waits for another's write. To count repeats the log keeps a hash of each refusal it recorded, a quarter of a million at most across actors, after which every window starts over. The export has the two as its last columns.

The snapshots are recorded in `ChangeSet.Snapshots` and deleted when the change set is no longer kept. `Engine.Run`, which the panel starts with its other background work, also deletes the snapshots no kept change set lists, when the panel starts and daily (`CollectSnapshots`): those of change sets dropped by a panel that stopped before it deleted them, of a change whose writes never committed and of a preview whose apply stopped in between. It finds them by their label, the change set's ID, with `ListMounts` and `ListSubvolumes`, and leaves alone the snapshots of a change set whose record isn't written yet and those of anything else, such as updates. Undo puts back specs; bringing back data from a snapshot is a restore, which starts from that list.

The apply job marks each change `started` before it runs and `done` once it's in place (`ResourceChange.State`), and records how the change set ended with a context that outlives the job's, so a canceled job or one out of time still ends its change set as failed. Handlers learn why their context ended from `jobs.Stopped`. When the panel stops under the job, the job returns without recording anything; the next start reports it as interrupted, and the job type's `Ended` marks the change set failed, as it does for a job canceled before it started. The job type doesn't set `Resume`, because an action's steps may not be safe to run twice. A retry of the job (`jobs.Queue.Retry`, asked first through the type's `Retryable`) claims the change set only when it failed, carries on from the first change that isn't done, and refuses with `changeset.action_not_repeated` when that change is an action that may already have done what it does once (steps of its own, or `ActionApplier` work in the panel), since a retry doesn't go through authorization and validate hooks again. A change set that was undone or applied is never claimed again (`changeset.not_retryable`).

- `Undo(ctx, changeset.UndoRequest{Actor, ChangeSet, DryRun, IdempotencyKey})` turns the recorded previous specs, labels and placement into a new request (creates become deletes, deletes become creates with the same ID) and sends it through the same stages, so an undo is authorized, validated, hooked and previewed like any change. Applied and failed change sets can be undone; an action that changed no settings can't. An undo puts back the settings from before its change set whatever happened to the resources since, so it replaces later changes of them too, by design: its preview's diff goes from the settings now to the ones it puts back, and `ChangeSet.ChangedSince` lists the resources whose settings or labels aren't the ones the change set left. It is planned at the revisions it read, so a change that lands after its preview makes applying the preview fail with `core.conflict` instead of being replaced unseen.
- `Apply(ctx, changeset.ApplyRequest{Actor, ChangeSet, DryRun, IdempotencyKey})` applies a preview as it was shown: the request it came from is planned again for the actor, and applied only if the plan is still the one the preview showed; otherwise the answer is `changeset.preview_stale`, naming a fresh preview. The preview becomes the applied change set, keeping its ID. Previews don't keep secret values, so one that carried them has to be sent again (`changeset.preview_has_secrets`). Applies of one preview are taken one at a time: another that arrives meanwhile gets `changeset.applying`, and one after it `changeset.not_preview`. A dry run plans the preview again and applies nothing: it returns the preview while applying it would still do what it shows.
- A request, an undo or the apply of a preview may carry a `Confirm`, which is asked about the change set as planned, with a copy of it, just before anything is written, and whose error stops it; dry runs don't ask it. The writes are made only at the revisions the plan was made from, so what it agreed to is what gets written: a change that lands after it has a request that names no revision planned and asked about again, from what landed, and makes the others fail with `core.conflict`.
- An undo marks its original as undone in the transaction of its own writes, and only an applied or failed change set becomes undone, so nothing is undone twice.
- A retry with the same `IdempotencyKey` by the same actor returns the first change set for 24 hours, as long as it's kept. A second request with the key while the first is still running gets `changeset.duplicate_request`. `Submit`, `Undo` and `Apply` reserve the key before they read or check anything else, so a retry gets the first answer even when the first request did away with what it was about: an undo's change set is undone by then, a deleted resource purged. `Replay` looks a key up without claiming it, for callers that read something before they reach the pipeline, as the API's undo and apply do, and every operation that builds its request from what is there (`api.SubmitFunc`).
- `List` returns the kept change sets newest first, filtered by state, resource or actor, or the previews that can still be applied. `ListQuery.Visible` narrows it to what someone may see, in the query, so pages stay full.
- `Change.Server` places a new resource on a cluster server. Updates keep the placement, and undoing a delete puts the resource back where it was.

## Secrets

Secret values never enter specs, so they never reach change sets, history, events, hooks or previews. A sensitive field holds a reference to one of the resource's own secrets, `<resource id>/<name>`, and the pipeline refuses anything else there, including references to another resource's secrets. Values come in with a change:

```go
changeset.Change{
	Op: changeset.OpUpdate, Kind: "mail.mailbox", ID: id, Spec: spec,
	Secrets: map[string]string{"password": newPassword},
}
```

When the change set is applied (never in a dry run), the pipeline stores each value in `svc.Secrets` under a new name, such as `mbox_01j9.../password.chg_01j9...`, and puts that reference in the field. Because each change set gets new names, undo puts the previous reference back and the previous value is still there. Versions nothing refers to any more are deleted once the change sets that used them are no longer kept.

- Reconcilers resolve references at the moment they need a value, with `req.Secrets.Get(ctx, secrets.Ref(spec.Password))`. During a preview, that also finds the values the change set brings.
- Action inputs are recorded in the change set, so actions never take secrets as input. Setting a secret is an update with the value in `Secrets`.
- A resource that needs another resource's secret, such as a site that needs its database user's password, reads that resource's spec through `req.Read` and resolves the reference from there.
- Recipe inputs of type `password` and `secret` can only be used in sensitive fields, and `Recipe.Request` moves their values into `Secrets`.
- Secrets a module manages itself, such as generated DKIM keys, go straight to `svc.Secrets` under names of its own. The pipeline only deletes the versions it made.

### Where secrets are kept

`secrets.Open` keeps every secret in its own file under the panel's state (`/var/lib/racksail/secrets`), encrypted with AES-256-GCM. The key comes, in order, from the credential systemd imported for the panel (`$CREDENTIALS_DIRECTORY/racksail-secrets-key`), from the sealed credential opened through the agent (`UnsealCredential`), when the panel runs outside systemd, or from the key file `/var/lib/racksail/secrets.key`. The first start makes a key and seals it with `SealCredential`, which runs `systemd-creds` with the TPM2 chip when there is one and the host key always, and keeps it in `/etc/credstore.encrypted`; when that isn't possible it writes the key file instead. A `key-check` file lets a start tell a wrong key from a missing one, and no new key is made while there are secrets the missing one would open. In development the simulated server seals the key and keeps it in `.dev/machine`.

## Reconcilers

A reconciler makes the machine match one kind's resources. Plan is pure: it reads the request and returns agent steps. Apply runs them; `reconcile.ApplySteps` does that and sets the phase and the `Ready` condition.

```go
type zoneReconciler struct{}

func (zoneReconciler) Plan(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], req reconcile.Request) (reconcile.Plan, error) {
	file := "/etc/knot/zones/" + z.Spec.Name + ".zone"
	if z.Deleted() {
		return reconcile.Plan{Steps: []agent.Step{agent.RemovePath.Step(agent.RemovePathInput{Path: file})}}, nil
	}
	// Each generation of the settings gets a serial of its own, so Knot can
	// tell whether it serves the file as written.
	serial := uint32(z.Generation)
	return reconcile.Plan{Steps: []agent.Step{
		agent.EnsureDir.Step(agent.EnsureDirInput{Path: "/etc/knot/zones", Mode: 0o750, Parents: true}),
		agent.WriteFile.Step(agent.WriteFileInput{Path: file, Content: renderZone(z.Spec, serial), Mode: 0o640}),
		ReloadZone.Step(ReloadZoneInput{Zone: z.Spec.Name, Serial: serial}),
	}}, nil
}

func (zoneReconciler) Apply(ctx context.Context, z *store.Object[ZoneSpec, ZoneStatus], plan reconcile.Plan, ex reconcile.Executor) (ZoneStatus, error) {
	st := z.Status
	err := reconcile.ApplySteps(ctx, z.Generation, plan, ex, &st.Status, time.Now())
	if err == nil && !z.Deleted() {
		st.Serial = uint32(z.Generation)
	}
	return st, err
}
```

The module returns `reconcile.Typed(Zone, zoneReconciler{})` from `Reconcilers()`. Each step does one thing: `WriteFile` writes into a directory that exists, so the plan makes sure of the directory first, and `Parents` creates what's missing above it. `docs/architecture/internals_test.go` runs this example, kind and agent operation included, on the simulated server. Plans must be idempotent: every operation reports `Changed: false` when its effect is already in place, so running a plan twice changes nothing, the reload included, which asks Knot which serial it serves before it reloads. The panel relies on that: `reconcile.Runner.Run` reconciles every resource when the panel starts, unfinished ones first, and again every 15 minutes (`reconcile.ResyncInterval`), which puts back what drifted on the machine and carries out changes whose apply job never ran. When the plan of a resource that was ready still changed something, the machine had drifted: the `Drifted` condition says what was put back and `<kind>.drifted` is published. `Runner.ReportDrift` takes a report of drift noticed outside the resync: it marks the resource and publishes `<kind>.drifted` at once, and the queue puts it back as soon as there is room. `Runner.Enqueue` asks for a reconcile when something a resource depends on changed. A reconcile whose context ends part way, as when its job is canceled, still records that in the status, with the reason `Stopped`, so the resource never looks busy with work that stopped. When a reconcile the queue started fails, `<kind>.failed` is published for the first failure in a row, and it's retried after five seconds, then twice as long each time up to ten minutes, eight times at most; after that the resource waits for its next change or the resync. A reconcile a change set's job ran isn't retried by the queue, failed or canceled: the change set reports it, and the resource waits the same way. At most eight reconciles run at once, and two of each kind unless its reconciler implements `reconcile.Limiter`. The runner runs one reconcile per resource at a time, while different resources reconcile side by side, so the queue and an apply job never work on the same resource at once; a reconcile waiting for another of the same resource stops waiting when its context ends, as when its job is canceled. When a resource is deleted, the plan removes what earlier plans created; the runner purges the resource once that has worked. A delete's apply job that finds its resource purged already, as when the resync got to it first, counts the delete as done. Reconcilers of kinds with actions also implement `reconcile.ActionPlanner`.

A plan's `Checks` verify the result once its steps have run:

```go
return reconcile.Plan{Steps: steps, Checks: []reconcile.HealthCheck{
	{Name: "knot", Type: reconcile.CheckUnit, Target: "knot.service"},
	{Name: "answers", Type: reconcile.CheckDNS, Target: z.Spec.Name},
}}, nil
```

Checks are `http` (a status below 400, or `Expect`), `tcp`, `tls` (a certificate valid for the host, or for `Expect`), `dns` and `unit` (active, or `Expect`). Each is tried until it passes or its timeout, 30 seconds unless it sets one, runs out, since a service that was just started may need a moment. Unit checks ask the agent; the others go out from the panel, as visitors' requests would. When one doesn't pass, the resource's `Ready` condition turns false with the reason `VerifyFailed`.

`req.Read` reads other resources: the store, or during a preview the change set's planned state. `req.Facts` describes the machine the resource is placed on, and `req.Secrets` resolves secret references.

`internal/reconcile/reconcile_test.go` is a complete small example, run against the simulated machine, and `internal/changeset/changeset_test.go` shows kinds with secrets and change sets with several changes.

## Events, jobs and webhooks

The change pipeline and the reconcilers publish the events every kind has: `<kind>.created`, `.updated`, `.deleted`, `.failed`, `.drifted` and one per action, plus the core's own (`core.changeset.applied`, `core.hook.disabled` and so on). A module publishes anything else through `svc.Events`, after declaring the type with `EventProvider`, so webhooks, automations and `GET /api/v1/events/types` know it:

```go
err := svc.Events.Publish(ctx, events.Event{
	Type: "backups.run.finished", Severity: events.SeverityInfo,
	Subject: policy.ID, Kind: "backups.policy", Scope: policy.Scope, Actor: actor,
	Message: "The nightly backup finished.",
	Data:    data,
})
```

Publishing stores the event in the timeline, which gives it a sequence number; subscribers, live streams and the webhook dispatcher follow the timeline by that number, so a slow one catches up instead of missing events, and a stream a client reconnects to resumes from `Last-Event-ID`. What someone did, and every attempt that was refused, goes to `svc.Audit.Record` with the actor; the pipeline records every change itself, `api.Authorize` and `api.AuthorizeRead` record the requests they refuse, and records made during an API request carry its ID.

Work that takes a while runs as a job. Register its type from `init` and queue it with arguments; the queue keeps it in the database, runs four at a time, retries it as its type says, and streams its progress and log to whoever follows it:

```go
jobs.RegisterType(jobs.Type{
	Name: "dns.check", Timeout: 10 * time.Minute, Retries: 2,
	Run: func(ctx context.Context, job *jobs.Job, args json.RawMessage, r jobs.Reporter) (any, error) {
		r.Progress(1, 3, "Asking the parent zone")
		r.Log(slog.LevelInfo, "delegation looks right", "servers", 2)
		return result, nil
	},
})

job, err := svc.Jobs.Enqueue(ctx, "dns.check", input, jobs.Options{Title: "Check example.com", Actor: actor, Scope: scope})
```

A job that was running when the panel stopped is marked failed with `jobs.interrupted` when it starts again, unless its type sets `Resume`, which runs it again from the start; only set that for work that is safe to repeat. A handler whose context ends asks `jobs.Stopped` why: `core.canceled`, `core.timeout`, or `jobs.interrupted` when the panel is stopping, when it should return without recording anything of its own. A type's `Ended` hears how every job of the type ended, once, also one that never ran, before `Wait` returns the job, and `Retryable` can refuse a retry. Jobs that need the panel's services, such as the change pipeline's `changeset.apply`, are registered on the queue with `Handle` instead. `Manager.Stop` stops the queue and waits for the jobs running here, and `Stats` and `Check` are the queue's metrics and health check.

A job moves from one state to the next only if it is still in the state it was read in, so a cancel that races the dispatcher either keeps the job from starting or asks it to stop, never both. `Cancel` reports whether it did either; canceling a job that ended, or asking one to stop again, does nothing. A job is retried once, by hand or on its own: `Retry` refuses another with `jobs.already_retried`, naming the retry, unless the request repeats the first one's idempotency key (`RetryOptions`), which answers with the same job for a day, and `Retried` finds that job without reading the one it retried. `RetryOptions.DryRun` checks a retry and queues nothing. `Watch` hands a job's updates to a buffer; a watcher that falls behind gets one update with `Missed` set in place of what didn't fit, and reads the lines it missed back with `LogsAfter`, which always has them, since each line is stored before it is sent.

Webhooks are resources of the core kind `core.webhook`. The dispatcher in `internal/events/webhook` follows the timeline, turns each event into a delivery for every webhook that wants it, signs it the way Standard Webhooks does, and retries failures on `webhook.Schedule`, recording every attempt. An attempt is recorded even when its context ends during it, so no delivery stays pending with nothing to send it again, and deliveries of a webhook that was turned off are given up rather than sent. Deliveries only connect to public addresses, checked once the receiver's name is resolved, plus the networks `webhooks.allow_networks` in `racksail.toml` lists (`Options.AllowNetworks`); the webhook's reconciler refuses a URL written with an address that isn't allowed, so the preview says so. `webhook.Verify` checks a signature the way receivers do, for tests and add-ons.

## The attention inbox

The home screen starts with what needs the person's attention, which `GET /api/v1/inbox` answers from the sources in `internal/inbox`: jobs that failed in the last week and weren't run again or undone, resources whose status says they fail or work only in part, alerts (events of warning or worse from the last three days, one item per type and subject, leaving out what the other sources show), the server's package updates, a new kernel and a restart that would finish installing them, certificates of the edge or installed for other services that couldn't be obtained, expired or expire within two weeks, and modules that are off but would help, such as backups once something worth keeping exists. Sources that find the same for everyone and take a while, the updates and certificates, set `Registration.Keep`: the service checks them when the panel starts and again in the background once what they found is that old, so nobody waits for apt. Every item carries an `Access` (a resource, a job, or a permission on a scope) that the API checks before showing it, the way reads of what it is about are checked, so an account's owner only sees their own.

A module adds items with `InboxProvider`, read while the module is on:

```go
func (m *Module) InboxSources(svc *modules.Services) []inbox.Registration {
	return []inbox.Registration{{Name: "backups", Source: inbox.SourceFunc(func(ctx context.Context, q inbox.Query) ([]inbox.Item, error) {
		return failedRuns(ctx, svc, q)
	})}}
}
```

Items have a `Code` the UI translates as `inbox.<code>` with the item's `Params`, and English `Title` and `Message` it falls back on; a source that couldn't be read is reported with its error's code and params the same way. People dismiss items, or snooze them, with `POST /api/v1/inbox/{id}/dismiss`, and bring them back with `DELETE`, which says whether there was a dismissal to take back; a dismissal holds while the item's `Version` stays the same, so the same failure happening again shows again. Dismissals are what one person sees, not what Racksail manages, so they don't go through the change pipeline: `dryRun=true` checks the request without making it, doing either again leaves the inbox as the first request did, and a repeat with the first request's `Idempotency-Key` answers as that did for a day, even once the item is gone (`api.Answers`). `GET /api/v1/inbox/stream` says when to read the inbox again, and why: `checked` when a check found something new, `event` when an event it shows arrives, `resource` when a resource starts or stops failing, and `dismissal` when the person dismissed or brought back an item, here or in another tab. Each reason settles on its own, so a burst of one is told once and none hides another. Checks reach every stream, and dismissals only the person's own (`Service.Changes`).

## Agent operations

The agent runs as root and only runs operations from its allowlist. Each is registered in a package variable:

```go
// ReloadZoneInput names a zone and the serial its file has.
type ReloadZoneInput struct {
	Zone   string `json:"zone" doc:"The zone's domain name"`
	Serial uint32 `json:"serial" doc:"The serial of the SOA record in the zone's file"`
}

var zoneName = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$`)

// Validate checks every field before anything runs.
func (in ReloadZoneInput) Validate() error {
	if !zoneName.MatchString(in.Zone) {
		return fmt.Errorf("%q isn't a domain name", in.Zone)
	}
	return nil
}

var ReloadZone = agent.Register(agent.Def[ReloadZoneInput, agent.Result]{
	Name:        "dns.ReloadZone",
	Summary:     "Load a zone's file",
	Description: "Has Knot DNS load a zone's file when the serial it serves isn't the file's, and changes nothing when it is.",
	Run: func(ctx context.Context, env *agent.Env, in ReloadZoneInput) (agent.Result, error) {
		// What Knot serves now; a zone it hasn't loaded yet has no serial.
		status, err := env.System.Exec.Run(ctx, system.Command{Path: "/usr/sbin/knotc", Args: []string{"zone-status", in.Zone, "+serial"}})
		if err == nil && strings.HasSuffix(strings.TrimSpace(string(status.Stdout)), "serial: "+strconv.FormatUint(uint64(in.Serial), 10)) {
			return agent.Unchanged(), nil
		}
		effect := system.Effect{Type: system.EffectService, Action: "reload", Target: "knot.service", Detail: in.Zone}
		if env.Check {
			return agent.Changed(effect), nil
		}
		if _, err := env.System.Exec.Run(ctx, system.Command{Path: "/usr/sbin/knotc", Args: []string{"zone-reload", in.Zone}}); err != nil {
			return agent.Result{}, err
		}
		return agent.Changed(effect), nil
	},
})
```

- Names are CamelCase. Core operations have bare names (`WriteFile`); a module's operations start with its id (`dns.ReloadZone`).
- `Validate` checks every field before anything runs: paths absolute, clean and inside allowed roots, names matching strict patterns, sizes bounded.
- `Run` works through `env.System`, never through `os` or `exec` directly, so it runs the same against the simulated machine. External programs get a fixed path and an argument vector; there is no shell and no operation that runs an arbitrary command.
- A path the caller chose is reached through `beneath(env, path, read)`, a `system.Files` view of its managed root that follows no symbolic link below it (`Files.Beneath`). Operations that hand a path to a program instead, such as btrfs, check it with `checkNoSymlinks` first.
- Unit files go through `system.CheckUnitFile`, which parses them as systemd does and allows only the directives the renderers use, and holds an account's services to the sandbox of security.md; neither they nor drop-ins depend on or are ordered against Racksail's own units, since a cycle with the agent would have systemd drop a start job at boot, maybe the agent's; `EnsureUnit` then checks the service's user against the machine, and a racksail-* user must really be one of Racksail's system users, since the checks spare those the account sandbox. Racksail's own units are never written this way: `InstallPlatformUnits` renders them in the agent, and it is a local operation (`Def.Local`), which runs only for a caller in the agent's own process, the installer and the self-update code; `Server.Handler` refuses it on the socket and to other servers before reading its input, and records the refusal. A unit whose service has to run as root belongs in an operation of its own that renders it from typed input. The agent's own unit can't be disabled (`DisableUnits`), since nothing else would start it again.
- Drop-ins and resource limits (`EnsureDropIn`, `SetUnitProperties`) reach only units the panel may adjust (`checkAdjustableUnit`): never Racksail's own, the add-on services the agent renders, the root system services or a dash prefix such as `racksail-.service`, whose drop-ins reach every unit under it. A drop-in's sections are those of its unit's type. `SetUnitProperties` reports no change only when the limits are in effect and, unless `runtime` is set, also kept: `Units.ResourceControl` reads the live values from systemd and the kept ones from the unit's configuration as systemd loads it after a reboot (`system.LoadUnitConfig`).
- Users and groups (`EnsureUser`, `EnsureGroup`, `DeleteUser`, `DeleteGroup`) change only accounts, whose IDs are in the account range, and racksail-* system users and groups: never root, an administrator's login user, a system group or the platform's own users, which only callers in the agent's own process, the installer and the self-update code, make where they're missing (`Env.InProcess`). What a user may be given follows from who it is on the machine, never from the request: an account's home is exactly its own directory, which `DeleteUser` removes itself through the view of its root that follows no link, never with `userdel --remove`, its subordinate IDs its own range (`system.AccountSubIDs`), and asking for a system user where there is an account, or the other way round, is a conflict. No new account or account group takes the name of a privileged group or of a user or group the system or its packages use (`agent.ReservedName`, which `account.Reserved` asks too), since a package installed later adopts the group it finds with whoever is in it.
- Disk operations install the tools Debian 13 doesn't ship before they run: gdisk for `PartitionDisk`; xfsprogs, dosfstools and btrfs-progs for `FormatDevice`; and btrfs-progs with the first `EnsureMounted` of a Btrfs disk brought from elsewhere; smartmontools for `StartDiskSelfTest`, while `DiskHealth`, which changes nothing, says it's missing until then, so a module that reads health first plans its install with `modules.InstallSteps`.
- Mounts take data disks only (`checkDataDevice`), since the mount points are also where file operations write: a disk or partition named by its link under `/dev/disk`, never the system disk, one with RAID or LVM built on it, or a filesystem mounted anywhere else, at `/mnt/racksail/<name>` or over `/srv/racksail`, where no operation can put a symbolic link. Mount units written with `EnsureUnit` are held to the same.
- Snapshots of the system's own subvolumes, such as the root filesystem before an upgrade, go to `/.snapshots/racksail-system`, which no operation reads, sends or copies and `DeleteSubvolume` removes; snapshots of what Racksail manages go to `/.snapshots/racksail`. The agent's state, its audit trail and the system's snapshots are out of reach of every operation's path (`agentOnly` in `policy.go`), whatever roots modules add.
- Received Btrfs streams lose set-ID bits, device nodes, file capabilities and security labels on the way to `btrfs receive` (`system.FilterSendStream` on Linux), and may only build on, or copy from, subvolumes Racksail reads in full (`receiveSources`), since btrfs looks those up anywhere on the filesystem.
- Firewall rulesets may only be `table <family> racksail* { ... }` blocks, with no `include` or `define` (`system.CheckRuleset`), and networkd files only what `NetworkConfig.Render` writes (`system.CheckNetworkdFile`).
- In check mode (`env.Check`) an operation reports what it would change without changing it. `Effects` describes a step without asking the machine, for previews where check mode can't run; `ReadOnly` marks operations that never change anything.
- Inputs and outputs travel as JSON, up to about 86 MiB on the socket: enough for the largest file `WriteFile` writes, base64-encoded. Keep bulk data such as archives out of inputs; operations download it themselves. Streams aren't held to that limit; each bounds what it reads itself.
- What file, unit and package operations may touch is fixed when the binary starts. Modules extend it from `init` functions: `agent.AllowWrite("/etc/knot")`, `agent.AllowRead(...)`, `agent.AllowUnit("knot.service")`, `agent.RegisterAptSource(...)` for vendor repositories and `agent.RegisterSigningKey(...)` for the keys vendor archives are signed with, which the panel can then only name.
- `Sensitive` marks operations that take or return secrets, such as `SealCredential`; the audit trail keeps no hash of their input.

Every call is recorded in the audit trail, including refusals and calls that never reached an operation, callers whose certificate may not call the agent and peers refused during the TLS handshake: who called, from where when it was refused, for which resource, what it touched (paths, units, names), a hash of the input, how long it took and how it ended. A server keeps it in `/var/log/racksail-agent/audit.jsonl`, which only root reads and no operation reaches, never opened through a symbolic link and started again if it is moved away; `ReadAudit` reads it back. The runtime (`agent.Runtime`) also keeps what must outlive single calls in `/var/lib/racksail-agent`, through the backend so the simulated server keeps it too: a ledger of the files, units and drop-ins written for each resource, one small file per target in `ledger/`, which `CheckDrift` and a periodic check compare with the machine (files by size and modification time, plus a few read in full each check); network changes applied with `confirmWithin`, which roll back on their own unless `ConfirmNetworkConfig` comes in time, even across a restart and trying again while putting the files back fails, and how the last one ended, so a late confirmation is a conflict; account IDs handed out by `AllocateAccountID` but not used yet; and the snapshot files `SaveSnapshot` wrote, the only ones `RestoreSnapshot` receives. `GET /v1/events` streams drift, once per change and starting with what the last check found, and network changes to the panel as they happen. The panel follows it (`followAgent` in `cmd/racksail/agentevents.go`, through `agent.FollowEvents`). Drift on a resource waits two seconds for more of the same, as when a directory is edited file by file, and then goes to `reconcile.Runner.ReportDrift` once per resource, which marks the resource, publishes `<kind>.drifted` and has the reconcile queue put it back. What no resource puts back, such as Racksail's own units or the files of a resource that is gone, is recorded as `core.drift.found`, and network changes as `core.network.rolled_back` and `core.network.confirmed`. Streams under `/v1/streams/` move what is too large for JSON, such as Btrfs send streams and uploads, and are validated and audited like operations.

Other servers are reached with mutual TLS. The panel keeps a CA (`agent.NewCA`) and every certificate names its holder in a URI, `racksail://panel` or `racksail://agent/<server>`, which both sides check instead of host names. A server joins with `racksail agent join`, which trades a one-time token for a certificate at the panel's hub (`agent.Hub`, port 8444 by default), pinning the CA's fingerprint. The hub asks the panel's `MemberChecker` before it takes an agent's connection or renews its certificate, keeps a few idle connections per server, and `Hub.Remove` cuts off a server the panel removed. Its agent then connects out to the hub and serves the panel over those connections (`agent.Connector`), so it needs no open management port, and renews its certificate before it expires; `--listen-tls` also accepts the panel directly.

Operations registered anywhere in the binary are in the agent's allowlist, because `cmd/racksail` imports every module through `modules/all`. After adding or changing one, run `make gen` to update `spec/agent-protocol.json`; a test fails until you do.

## System adapters

`system.Backend` is a struct of interfaces, one per area: facts, users, files, units, packages, Btrfs, mounts, disks, firewall, network, sysctl, processes, certificates, the journal, metrics and program execution.

- `internal/system/linux` implements them for Debian 13. Code that only builds on Linux, such as D-Bus access to systemd, sits behind the `linux` build tag; everything else takes injected dependencies (a command runner, a root directory, a systemd connection), so its tests run on any machine with fakes.
- `internal/system/sim` implements them in memory. A new `sim.Machine` looks like a freshly installed server with a few empty disks, network interfaces, CPUs with their flags and a TPM, and every operation changes it the way it would change a real one, including its journal, metrics and SMART data. `sim.Open` keeps one in a directory between runs, with a copy of its files on disk (`HostPath`), and `Options.Realistic` makes operations take as long as on a small real server. It simulates `timedatectl` and `systemd-creds`; modules teach it about their software with `sim.RegisterPackage` (what a package installs) and `sim.RegisterProgram` (what a program does when run), from `init` functions in their simulation code. It has no network, so the files it downloads, vendor archives and what `Packages.Fetch` is asked for, are the ones `sim.RegisterDownload` or `Machine.SetDownload` gave it. Tests inspect `Calls()`, the latest ten thousand adapter calls, make the next operation fail with `FailNext`, offer upgrades with `OfferUpgrade` and reboot with `Reboot`.
- Rendering is separate from applying. Configuration files are produced by pure functions such as `system.ServiceSpec.Render`, `system.PlatformUnits`, `system.WakeSpec.Units`, `system.NetworkConfig.Render`, `system.FirewallPolicy.Render`, `system.AptSource.Render` and `system.KernelDefaults`, with golden files in `testdata/`; `go test -update` rewrites them after an intended change, and also `packaging/systemd`.
- Archives are packed and unpacked inside a directory opened as a `system.Tree`, which never follows a symbolic link, so neither names in an archive nor links in an account's directory can reach outside it. On Linux trees and `Files.Beneath` views open each directory relative to the one before with `O_NOFOLLOW`, which works the same in the tests on any machine.
- `system.ParseUnitFile` reads unit files as systemd does and `system.CheckUnitFile` and `system.CheckDropIn` hold them to the directives Racksail renders; a fuzz test keeps the parser honest. `system.LoadUnitConfig` finds what systemd applies to a unit from its search path (`UnitSearchPath`, or `PersistentUnitSearchPath` for what survives a reboot): the unit file of the highest priority, or its template's, then its drop-ins sorted by name, whichever directory they are in, those of its template, dash prefixes, aliases and type included, each hiding its namesakes of lower priority; `UnitResourceLimits` reads the limits they leave. Both backends read persistent limits this way, and the simulated server keeps what `SetProperties` sets where systemd does, one drop-in per property under `system.control`.

## The edge

`internal/edge` embeds Caddy. Caddy's configuration names no sites: Racksail's router module (`http.handlers.racksail`) serves the `edge.Table`, compiling each route into Caddy handlers in a context of its own and replacing them as the table changes, so adding or changing a site's routing doesn't reload Caddy. Caddy starts with the first route that isn't passive and stops with the last; `Edge.Loads` counts its configuration loads, which the edge's own settings change, and so does dropping the certificates of names no longer served: when an automatic-certificate subject stops being served — a route removed, its hosts changed, or its TLS mode moved off automatic — the keeper reports its cache stale a couple of minutes later and `reloadCaddy` purges it.

Certificates all go through one on-demand automation policy. Its permission module allows the names routes serve and asks the panel about names on routes with `TLS.Ask`; its certificate manager hands out uploaded certificates; and its issuers each take one kind of subject: IP addresses (an ACME profile for short-lived certificates), wildcards (DNS-01, with records the panel publishes), other public names (HTTP-01 and TLS-ALPN-01) and private names (the local CA, which issues everything in development). The edge obtains the certificates of auto routes itself before anyone visits, renews them whether or not anyone does, and lists them with their expiry; `GET /certificates/{subject}/export` hands one to services such as mail.

certmagic keeps certificates name by name, so a route in the `bundle` TLS mode, whose hosts are names (no wildcards, addresses or catch-all), gets one certificate for all of them from the keeper itself (`bundles.go`): it sends one CSR to the first of the policy's issuers whose `PreCheck` takes every name, keeps the certificate with a key of its own in Caddy's storage under the SHA-256 of the hosts, behind storage's lock, so a route that comes back with the same hosts finds it and two edges never obtain it twice, retries what fails with a growing wait, and renews it when a third of its life is left. The route is served with it, and `GET /routes/{owner}/{route}/certificate` (`Edge.RouteCertificate`, `AdminClient.RouteCertificate`, `Link.RouteCertificate`) hands it out, key and all, for services that answer on those names; `Edge.Certificates` lists it with `Bundle` set. Stored bundles that no route has any more go once they expire.

A route with `Auth` asks the panel about every request before its handler sees it (forward authentication), as Caddy's `forward_auth` does, from the handlers it is made of (`compile.go`): the headers `Auth.Headers` names are removed from what the client sent, the panel is asked at `Auth.Check` with a `GET` that keeps the request's body for the upstream and says the request's method and address in `X-Forwarded-Method` and `X-Forwarded-Uri`, an answer of 2xx lets the request on with those headers as the panel set them, and any other answer, a redirect to sign in or a refusal, goes back to the client. The cookie `Auth.Cookie` names is the panel's and never reaches the upstream. Requests to `Auth.SignIn` below the route's path, where the browser comes back from signing in, go to the panel at `Auth.SignInTo` with their query, unasked. The panel is reached at its edge-facing socket, or on a loopback address of its own port (`edge.PanelUpstream`).

The edge never calls the panel. It asks its questions (may this name have a certificate, publish this challenge record) through a `Responder`: directly in `racksail dev`, and through `GET /questions` and `POST /answers` on its admin socket otherwise, where `edge.AnswerQuestions` polls. Modules plug their answers into `edge.DefaultAnswers` with `ApproveNames` and `SetDNSChallenger`. `internal/edge/acme_test.go` runs the whole ACME flow against Pebble, Let's Encrypt's test CA, in the test process.

## Modules

A module is a package in `modules/<id>` with an embedded manifest:

```go
//go:embed manifest.yaml
var manifest []byte

// Module is the DNS module.
type Module struct {
	modules.Base
}

func init() {
	modules.Register(&Module{Base: modules.NewBase(manifest)})
}
```

`manifest.yaml` is validated by `spec/schemas/module.schema.json`, and tests check it against the profiles and dependencies in [modules.md](modules.md). `onDemand` says the module turns itself on with what needs it, rather than asking for it to be turned on first, as the builder does for a catalog item that needs a custom build (see the recipe engine); `Manager.TurnsItselfOn` says it does so now, with the modules it needs on, so turning it on never turns on others. The capabilities a manifest needs must each be provided by a module that is on whenever it is, a required one or one it requires, directly or through others; `Registry.Err` reports any that aren't, so the binary refuses to start with them. Everything beyond the manifest is an optional interface the module implements:

| Interface | Method | Adds |
|---|---|---|
| `KindProvider` | `Kinds() []store.Kind` | Kinds, registered with the store when the module registers |
| `ReconcilerProvider` | `Reconcilers() []reconcile.Reconciler` | Reconcilers for those kinds |
| `APIProvider` | `RegisterAPI(api huma.API, svc *Services)` | Operations beyond the generic kind operations, under `/api/v1/<id>/` |
| `HookProvider` | `Hooks(svc *Services) []hooks.Registration` | Hooks: validate, modify and observe hooks, patches to other services' configuration, and providers of capabilities |
| `EventProvider` | `Events() []events.Type` | Event types beyond the generated kind events |
| `MigrationProvider` | `Migrations() fs.FS` | Tables of its own in the panel database, migrated under the module's id when the panel starts |
| `RecipeProvider` | `Recipes() fs.FS` | Recipes the module ships |
| `BackupProvider` | `Backups() []Backup` | What data belongs to each kind, what isn't worth keeping, how to quiesce it, and how to dump and restore data that isn't plain files; the panel offers them to the rest as `capabilities.Data` |
| `CapabilityProvider` | `Capabilities(svc *Services) []capabilities.Provision` | What the module provides other modules, such as DNS records; see [Capabilities](#capabilities) |
| `HealthProvider` | `HealthChecks() []HealthCheck` | Health checks for what the module runs, in the panel's health report while the module is on |
| `OwnershipProvider` | `Ownership(svc *Services) auth.Ownership` | Which reseller each account belongs to, so reseller grants cover their customers. Only the module that keeps resellers implements it |
| `AccountProvider` | `Accounts(svc *Services) addons.Accounts` | Where each account's add-ons run: the account's slug, which names its slice, and its plan's limits. Only the module that keeps accounts implements it; until one does, accounts' add-ons don't run |
| `HintProvider` | `Hints() []Hint` | Descriptions and examples that help the assistant |
| `InboxProvider` | `InboxSources(svc *Services) []inbox.Registration` | What the module finds needs attention, such as failed backups, in the attention inbox while the module is on |
| `Starter`, `Stopper` | `Start`, `Stop` | Work to start when the module is turned on and to stop when it's turned off |

A few rules that aren't obvious from the types:

- `RegisterAPI` runs when `racksail openapi` exports the document, with empty services. Register operations and nothing else there; use `svc` only inside handlers.
- Schema names of module types get the module's name in front (`dns.ZoneSpec` becomes `DnsZoneSpec`), so two modules can use the same type names.
- Errors are package variables: `var ErrZoneTaken = i18n.Define("dns.zone_taken", http.StatusConflict, "{zone} is already hosted on this server.")`, returned as `ErrZoneTaken.New("zone", name)`. Every code the binary can return needs a message with the same English text in the UI, named `error.<code>`, in `ui/src/modules/<id>/messages/errors/en.json`, which only other languages load, or in `ui/src/modules/<id>/messages/en.json` for a module whose entry has no rest, in the shell's catalog for the core's own `core.*` codes, and in `ui/src/app/messages/errors/en.json` for the rest of the panel's. `TestErrorCodesHaveUIMessages` in `cmd/racksail` checks this.
- Job types are registered with `jobs.RegisterType(jobs.Type{Name: "dns.check", Run: ...})` from `init`.
- Hook points for every operation and stage of every kind exist automatically (`dns.zone.create.validate`, `dns.zone.delete.applied` and so on). A module's manifest declares any others it adds under `hooks`: `system.<service>.<part>` points for configuration it renders, and `provide.<name>` points for capabilities others implement for it.
- `Start` runs when the module is turned on, and when the panel starts while the module is on or active; `Stop` runs when it's turned off and when the panel stops. A module that fails to start while being turned on stays off. After a module is turned on or off, the manager notifies `modules.<id>.on` or `modules.<id>.off` with a `modules.Transition`.

Module states are `core.module` resources, whose `enabled` and `removed` say what is wanted and whose status says where the module is: `off`, `on`, `active` while resources use it, `stopping` while its services stop and `removing` while its software is uninstalled. Every transition is a change set through the pipeline. `Manager.TurnOnRequest` turns a module on with the modules it needs, dependencies first, `TurnOffRequest` turns one off, and `RemoveRequest` removes one, with the deletes of its resources in the same change set unless the data is kept; the kind's own actions change one module at a time. The reconciler of `core.module` checks hardware, dependencies and dependents as it plans, so the preview says why a change can't be made, and plans what the transition does: starting the module, with what it would download from where, install, run, open and take once something uses it (effects whose actions, such as `download_on_first_use`, `Later` tells apart), stopping its services, and uninstalling its software, from `UninstallPlan` and the module's `TransitionPlanner`. What it downloads and how large comes from `Manager.FirstUse`, which asks the agent about the packages the manifest names and which the request builders call before they submit, since plans don't do I/O; it keeps what it found in the module's status (`ModuleStatus.Software`), where plans read it, so a preview and the apply that follows it plan the same however long apart. Turning a module off or removing it leaves alone what other modules still use, those that are on or keep resources they were turned off with: `UninstallPlan` and the stopping effects skip their packages, repositories, runtime directories, units and ports and list them as kept (`ActionKeep`), and `TransitionRequest.Shared` tells a `TransitionPlanner` the same. `Manager.Export` lists a module's resources for keeping before it is removed with its data. Modules install their software the first time a resource needs it, with `modules.InstallSteps` in front of their reconcilers' own steps. `modulestest.Lifecycle` is the on, use, off and remove test every module passes: nothing it installed, wrote or started may be left afterwards but the data the test keeps.

## Capabilities

What one module offers the rest, such as the DNS module keeping records in the zones it serves for the web module's sites, is a capability: a Go interface in `internal/capabilities` with its request and answer types, defined once as a package variable with the name manifests list under `capabilities.provides` and `needs`. A module provides an implementation from `CapabilityProvider`, and the panel keeps them in `svc.Capabilities`, the registry `modules.NewCapabilities` builds and `modules.ProvideCapabilities` fills as the panel starts, after every other service:

```go
func (m *Module) Capabilities(svc *modules.Services) []capabilities.Provision {
	return []capabilities.Provision{capabilities.DNS.Provide(&records{svc: svc})}
}
```

A consumer asks the registry, and decides what to do while nothing can answer:

```go
dns, err := capabilities.DNS.Get(svc.Capabilities)
if err != nil {
	// Without the DNS module the site's screen lists the records to make where
	// the domain's DNS is hosted, and the site goes ahead.
	return nil
}
```

- `Get` answers `capabilities.unavailable` while the module that provides the capability is off or stopping, with the module's name in `module` and its id in `moduleId`, so the screens can offer to turn it on, and `capabilities.not_provided` when no module provides it. `Available` says whether `Get` would succeed. A capability a manifest `needs` comes from the panel itself or from a module that is on whenever its consumer is, which `Registry.Err` checks, so `Get` never answers `capabilities.unavailable` for those.
- Capabilities several modules provide, each for what it keeps, such as usage for plans, set `Info.Many`: `All` returns the providers that are on, by module id, and `Every` those that are off too, for work that covers what a module keeps while it is off, such as archiving an account. None of them is the one, so `Get` refuses those with `capabilities.ErrMany`.
- A spec may name another module's resource by its ID, with the field's UI hint saying of which kind (`Widget: "resource"`, `Kind`), as an app's share volume names a `shares.share`. The containers module checks only what every resource has of the share, its kind, its scope and whether it is being deleted, and finds its files through `storage.pools` and the key of its item in an account's archive through the export of the module that keeps shares (`accounts.archive`), so nothing of the shares module's spec is read outside it.
- A module may only provide what its manifest lists, and once it provides any capability it must provide every name its manifest lists that has a contract here, so manifests, which the module manager checks dependencies with, say what the code does; `ProvideCapabilities` refuses anything else and the panel doesn't start. Each module's manifest lists the contracts the table below says it provides, so a consumer can list one under `needs` before its provider's code exists, and the provider's code is held to them as soon as it provides anything. What the panel provides itself, `core.data`, `edge.routes` and `edge.certificates`, is marked `Info.Core`: it comes from `capabilities.Core` and is always there, so manifests may list it under `needs` (`capabilities.PanelProvides`), and `Registry.Err` refuses a manifest that lists it under `provides`. The edge's two come from `svc.Publishing`, which `ProvideCapabilities` provides them from; `modulestest` leaves it empty, so a consumer's tests give fakes of them as the core's, `Options.Capabilities{"core": ...}`.

Capabilities that make something exist never write to the store or the server. They answer with the changes that make it exist among the provider's own kinds, planned against the `store.Reader` they're given: the store, or, while a change set is planned, the state it leaves, which hooks and validators get from `store.ReaderFrom(ctx)`. The consumer adds those changes to its own change set, in the request its operation submits or from a modify hook with `capabilities.Contribute`, so one preview shows the site with its records, the pipeline authorizes the records as the person's own change, or, for what a provider keeps on the server for the owner, as made for it (decision D8, see [The change pipeline](#the-change-pipeline)), one transaction writes everything and undoing the site's change undoes the records. Hooks never carry actions or secret values, so `Contribute` refuses changes with either, and capabilities whose changes a hook may add, such as database provisioning, generate their secrets themselves. What a capability makes for a resource carries the label `racksail.com/owner` with that resource's ID (`Owner.Labels`): `capabilities.OwnedBy` finds it and `capabilities.ReleaseOwned` returns its deletes, which is all most `Release` methods need. `OwnedBy` only counts what is in the owner's scope or the server's, where what is made for an owner belongs, so a resource of another account that names the owner is never released with it. Labels under `racksail.com/` are Racksail's own (`store.ReservedLabelPrefix`, decision D7): the API's operations that take changes in their body mark them as coming from outside the panel's own code (`store.WithOutsideChanges`), and the core's validate hooks (`hooks.ReservedLabelHooks`) refuse such changes, and what add-ons' and rules' hooks add, when they set, change or remove one, while what the panel's code asks for and modules' hooks add keeps them (`hooks.FromPanel`). An edit that sends a resource's labels back as they are passes. A preview such a request made is held to the same when it is applied by its ID, since the request kept with it says where its changes came from (`changeset.StoredRequest.Outside`). A recipe can't set them either, and an importer takes an archive's resources' labels without them (`store.UnreservedLabels`), as the web module's does for sites. The web module keeps a site's records with the site like this:

```go
{
	Point: hooks.KindPoint("web.site", "create", changeset.StagePlan), Kind: hooks.Modify, Owner: "module:web",
	Failure: hooks.Block,
	OnModify: func(ctx context.Context, c *hooks.Context) error {
		dns, err := capabilities.DNS.Get(svc.Capabilities)
		if err != nil {
			return nil
		}
		rd, _ := store.ReaderFrom(ctx)
		for _, i := range c.Changes {
			site := c.ChangeSet.Changes[i]
			plan, err := dns.Ensure(ctx, rd, capabilities.DNSRecordsRequest{
				Owner:   capabilities.Owner{ID: site.ID, Kind: site.Kind, Scope: site.Scope},
				Records: addressRecords(site),
			})
			if err != nil {
				return err
			}
			if err := capabilities.Contribute(c.ChangeSet, plan.Changes); err != nil {
				return err
			}
		}
		return nil
	},
}
```

The same hook at `web.site.update.plan` keeps the records with the site's domains, and one at `web.site.delete.plan` contributes what `Release` answers. `internal/capabilities/pipeline_test.go` runs a provider and a consumer like these through the change pipeline, undo included. A consumer's own tests hand it the fakes in `capabilitiestest` as the provider's module would. The modules a consumer's manifest requires or uses must be registered in the test, as the manager checks, so the fakes come from a stand-in of the provider's module, `modulestest.StandIn`, with its id and nothing of its own but them. The manager turns the stand-in on with the modules that require it, and `SetAvailable` turns it off and on through the manager, to see what happens then; a module that requires it can't run without it, so that is for modules that only use it, as mail uses dns:

```go
dns := capabilitiestest.NewDNS("example.com")
e := modulestest.New(t, modulestest.Options{},
	modulestest.StandIn("dns", capabilities.DNS.Provide(dns)),
	&Module{Base: modules.NewBase(manifest)})
e.TurnOn(t, "mail")
e.SetAvailable(t, "dns", true)
```

`Options.Capabilities` takes fakes by module id too, of a module the test doesn't register, there until `SetAvailable` turns it off, or of one it registers that doesn't provide them itself, there while the manager has that module on. A fake never stands in for what a module of the test provides itself; `New` stops the test when one would.

Each fake keeps in memory what its provider would, as if the plans it answered with had been applied, and says what it was asked, as `DNS.Requests` does; its `Err` makes every call fail.

| Capability | Interface | Provided by | Used by |
|---|---|---|---|
| `dns.records` | `DNSRecords` | dns | web, mail, hosting, home, network, cluster |
| `databases.provisioning` | `DatabaseProvisioning` | databases | web, containers, migration |
| `storage.pools` | `StorageAllocation` | storage | shares, containers, vms, backups |
| `network.addresses` | `AddressAllocation` | network | web, mail, hosting, dns, containers, vms, cluster |
| `network.bridges` | `BridgeAllocation` | network | vms, containers |
| `network.firewall` | `FirewallOpenings` | network | every module that serves a port, and the panel for the edge's publications and certificates |
| `edge.routes` | `EdgePublishing` | the panel (`internal/edge/publishing`) | containers, vms, home |
| `edge.certificates` | `ServiceCertificates` | the panel (`internal/edge/publishing`) | mail |
| `mail.sending` | `PlatformMail` | mail | the panel's notifications |
| `core.data` | `DataContributions` | the panel, from every `BackupProvider` | backups, snapshots, the account archive, migration, the recipe engine |
| `monitoring.targets` | `MonitoringTargets` | every module that runs something: web, databases, dns, mail, network, containers, vms, shares, home, storage, backups, ai, cluster, security, builder; hosting, for its customers' accounts; the marketplace, for its catalogs and what is installed from them; and performance, for its measuring and what it measured | monitoring |
| `hosting.usage` | `UsageReporter` | every module whose resources plans limit: web, databases, mail, network, ai, vms | hosting |
| `hosting.suspensions` | `AccountSuspensions` | hosting | files, mail, databases, shares: whatever lets an account's people in other than through the edge |
| `hosting.plans` | `AccountPlans` | hosting | every module that offers what a plan decides: web, files, backups, containers, performance, ai, monitoring; and the rules engine, for `plan` |
| `backups.snapshots` | `SnapshotRequests` | backups | containers, web, databases, performance |
| `files.access` | `AccountFiles` | files | files, security, migration |
| `accounts.archive` | `AccountArchive` | every module that keeps an account's things: hosting, dns, web, databases, mail, files, shares, containers, vms, monitoring | backups, migration |
| `builder.runtimes` | `RuntimeBuilds` | builder | web |
| `cluster.servers` | `ClusterServers` | cluster | vms |
| `home.vpn` | `VPNNetworks` | home | modules whose services let in only the devices on the VPN or the mesh network |
| `home.ups` | `PowerStatus` | home | modules that act on a power cut, such as stopping work before the server shuts down |
| `home.sso` | `SignOnClients` | home | modules whose apps sign people in with OpenID Connect |

### DNS records

`capabilities.DNS`, `dns.records`. `Ensure` takes every record an owner needs, in whichever zones they belong, and answers with the changes that make the owner's records those: what it asked for before and no longer does goes, and the records of others and those people added stay. Records for names no zone here serves come back in `Manual`, for the consumer to show as what to make at the domain's DNS host, with `Check`'s answers from the world's name servers beside them; `Check` asks outside servers, so consumers call it when someone asks. Records that clash with what is there, such as a CNAME beside other records, come back in `Conflicts` and are left out. A zone hosted at an outside DNS service (`DNSZone.Provider`) gets its records there through `provide.dns`, which consumers don't see. Names are fully qualified without the final dot and values are as a zone file writes them (`DNSRecord.Validate`).

### Database provisioning

`capabilities.Databases`, `databases.provisioning`. `Provision` makes a database with a user who may use it, for an owner, on the shared server of the engine asked for or the account's own (`Dedicated`), and installs the engine the first time; a `Family` alone takes its default engine, which `Engines` marks. The IDs are chosen up front, so the owner's spec names the database in the same change set, and asking again for the owner and name changes what is there. The databases module generates and keeps the user's password, so the changes carry no secret, and `Connection` says where the server listens for the owner (a socket on the same server, an address from another) and as whom, with `Password` a reference the owner's reconciler resolves with `req.Secrets` where it writes the app's configuration, never copying the value into a spec.

### Storage pools

`capabilities.Storage`, `storage.pools`. `Allocate` makes a volume for an owner in a pool, a Btrfs subvolume or a ZFS dataset with its quota, its compression and, for VM disks and databases, copy-on-write off; its `Path` is known up front for the owner's units and bind mounts, and asking again with the owner's same name changes the volume, as its quota. `Release` with `keepData` leaves the data on its pool, out of the owner's reach, where the storage module lists it as kept. Without the storage module, consumers keep their data on the system disk under `/srv/racksail`; shares, which can't, needs the capability. `StorageVolume.Snapshots` says how a volume takes snapshots, as a Btrfs subvolume or a ZFS dataset, or that it takes none, as a directory made from data in place doesn't, and a provider may also take and delete the snapshots an owner keeps on a schedule of its own (`capabilities.VolumeSnapshotter`), as shares on ZFS pools have theirs, which Windows lists as previous versions.

`Adopt` takes in the disks of another server's pool once they are moved into this one, such as an Unraid server's array or one of its pools, as a migration's inventory describes it (a `pool` item, `PoolItem`). The storage module mounts the disks, never the migration: it finds them by their serials, mounts their file systems read-only with every file where it is, and answers with where (`AdoptPlan.Mounts`), by the names on the source that mounted and adopt transfers' paths start with (`PoolItem.Places`): the pool's name for all of it, which for an array is the mergerfs union of its data disks, as Unraid's `/mnt/user` is, and each of an array's data disks by its slot, such as `disk1`. Disks the source encrypted with LUKS (`PoolItem.Encrypted`, or `PoolDisk.Encrypted` when only some are) open with `AdoptRequest.Key`, the bytes of the passphrase or key file the source opened them with, which a migration finds in the pool item's `key` secret: the storage module keeps it as the pool's secret, never in its settings, opens the containers read-only, and refuses an encrypted pool without it (`storage.encrypted_pool`). An array's data disk formatted with ZFS, as Unraid can format one, is a ZFS pool of its own named after its slot, imported read-only where the disk is mounted, so ZFS has to be allowed first (`storage.zfs_not_allowed`). With `Keep` the disks become a pool of this server's under `/mnt/racksail`: a parity pool, its data disks keeping their file systems, for an array or one XFS disk, and a Btrfs or ZFS pool for one of those. It stays read-only (`StoragePool.ReadOnly`) until a person makes it writable with a typed confirmation, which rebuilds its parity; it is the server's from then on, and `Release` leaves it. A Btrfs or ZFS pool taken in with encrypted disks then adds, replaces and removes disks as the others do: the pool's reconcile encrypts a disk that joined it (`PoolDisk.Joined`) with the pool's key and opens it, as a change's own steps are kept with the change and never carry a key, the action's panel side has Btrfs or ZFS take in the volume it opens as, a replaced disk stays in the pool's settings until the pool has let it go, and the job that follows a disk out closes its container. Without `Keep` the disks are the owner's to copy from, until `Release` unmounts them. Data an import takes in place gets its volume with `VolumeRequest.Existing`, the directory it is in, rather than a new one.

### IP addresses, bridges and firewall openings

The network module, always on, provides three. `capabilities.Addresses` (`network.addresses`): `For` returns where an owner is reached, its own dedicated addresses, its account's or reseller's, or the shared ones, IPv4 first, and `NetworkAddress.Reached` is the public address NAT maps a private one to, which DNS records name; `Assign` dedicates a free address to an account, a reseller or a site, or an account's own outgoing mail address, and the records that name it follow. `capabilities.Bridges` (`network.bridges`): `Ensure` returns the bridge of a mode an owner attaches to, on the local network, behind NAT or isolated, which owners share and which stays while anything uses it. `Separate` asks for a NAT or isolated bridge only the owner's scope's resources are on, which the network module keeps for every scope whether asked or not, so no account's resources share a network, and the addresses its DHCP server hands out, with the server's own or another account's; a consumer that relies on it, as the vms module does, checks the answer's other users and refuses a bridge any of another scope is on. A provider may also take an owner off one of its bridges while it keeps the others (`capabilities.BridgeLeaver`), as the network module does: a VM that drops one of its network cards leaves that card's bridge in the same change, and a bridge made for its users goes with the last of them, while one an admin made stays. `capabilities.Firewall` (`network.firewall`): `Open` makes an owner's openings the ones asked for, ports from everyone or some networks, to some of the server's addresses, or forwarded to an address behind the server, and `Close` closes them. Docker Engine and rootful Podman reach the ports they publish through a forward of their own, past the input chain, so the firewall holds what such a forward sends on for an opening's port to the networks the opening names as well (`system.FirewallPolicy.Published`), and drops whatever a forward sends on that was addressed to the loopback network, which Docker Engine before 28.0 forwards for a port published on `127.0.0.1`, so such a port stays the server's. An owner the server keeps for itself, such as a VPN, may also ask it to route what arrives on an interface of its own from private networks (`FirewallRoute`): the firewall lets it through to the server's other networks and the internet behind the server's address and turns forwarding on for its families, as for a NAT bridge, and refuses a route a change of anyone but a server admin asks for. The ports a manifest lists are opened while its module is active without asking; an opening that belongs to a module rather than one of its resources has the module's `core.module` resource as its owner (`svc.Modules.Resource(id)`). The edge is the core's, so its ports are opened for what the panel keeps through it whichever modules are on: each publication (`edge.routes`) owns openings of tcp/80, tcp/443 and udp/443, and each certificate for a service (`edge.certificates`) of tcp/80 and tcp/443, which `Publish` and `Request` add and their releases close. While any is kept, the module manager counts those ports as the panel's (`modules.PortKeeper`), so turning web hosting off or removing it keeps them open and its preview says so. What these make for an account's or a reseller's resource, such as an app's openings, a VM's seat on a bridge or a site's dedicated address, the pipeline lets the person who changes the resource have, as made for it (decision D8), and the module's validate hooks hold it to what is the owner's: an opening the owner's request makes opens only on the addresses it is reached at, its own or the shared ones, where its ports are free, a forward only on its own addresses to a bridge it is on, and a seat only on a NAT or isolated bridge of its own scope, since what attaches to one reaches what else does; `Ensure` gives each account's resources bridges of their own, and the server's own never share one with an account's. The firewall renders what an account's resource opens to every address on the addresses it is reached at, so no account's opening reaches another's dedicated address. What was made for a resource goes when it does: its consumer releases it in the change that removes it, and the network module, which follows every delete as it is applied (`*.*.delete.applied`) and looks every day, releases what is still kept for a resource that is gone, closing its openings, freeing its addresses and taking it off its bridges, in a change set of its own. Dedicating an address or freeing it, however it happens, publishes `network.address.assigned` (`capabilities.AddressAssigned`, with an `AddressAssignment`), which consumers that keep records of where their resources are reached follow: web hosting points the records of the sites it concerns, of the site, its account or its reseller (`AddressAssignment.Concerns`), at where they are reached now and has them reconciled again, and mail points the mail hostname's address records at the shared addresses and those mail leaves from greeting other servers with the hostname, and the SPF records of the domains it concerns, of the account the address went to or left, those that name it and those whose mail leaves from another address now, at the address their mail leaves from, and has those domains and the mail server reconciled again, so an account's domains send from the address dedicated to its mail and from the server's own once it is freed. An address dedicated to one account's mail carries no other account's: a domain may name only the server's own addresses for mail or its account's. A domain that named an address before it went to another account keeps naming it, and its owners keep changing its other settings, while its mail leaves from its account's address or the server's, or else the default route's, which its status (`outbound`, `outboundElsewhere`), its SPF record and its deliverability checklist follow. The mail hostname a server's admins gave an account's domain stays that domain's: only taking the hostname is refused to the account's own people. The addresses dedicated to an account or its resources are what its plan's `network.dedicated_addresses` meter counts (`hosting.usage`).

### Suspended accounts

`capabilities.Suspensions`, `hosting.suspensions`. The hosting module suspends an account by freezing its slice and putting the suspension page in front of its sites at the edge; what reaches the account some other way is the business of the module that offers it. `Suspension` says whether an account is held back, `suspended` or `terminated`, why and since when, going by what was decided, so a sign-in is turned away as soon as a suspension is asked for. Those modules ask it where they let someone in: the files module's SSH and SFTP sign-ins, which run in logind's user slices rather than the account's, the mail module's IMAP, POP3 and submission sign-ins and its delivery to the account's mailboxes, the databases module's sign-ins from other hosts, and the shares module's SMB and WebDAV sign-ins and shares, which it makes unavailable while the account is held back. To end what is already open, they observe the module's events, `hosting.customer.suspended` and `.terminated`, and let the account back on `.unsuspended` and `.reinstated`. Without the hosting module no account is suspended, so a consumer whose `Get` fails lets everyone in.

### Hosting plans

`capabilities.Plans`, `hosting.plans`. `Plan` says which plan an account is on, by its customer, going by the `store.Reader` it's given, so a change set that moves the account is checked against the plan it moves it to, and what the plan gives the account (`AccountPlan`): its limits with the account's own in their place, shell access, its isolation, a dedicated address, its backup policy and the features it turns on, by the names in `capabilities.PlanFeatures`. The hosting module enforces the limits and the slice itself; the rest is the business of the module that offers it, which asks where a change turns something on and refuses what the plan leaves out with `AccountPlan.NotInPlan`, `capabilities.not_in_plan`: web holds sites to the always-on, Git deploy, staging, scheduled job, custom runtime, container image, firewall and page cache features and keeps them within the plan's isolation, files gives shell access and SSH keys only on plans that include them, backups follows the plan's backup policy, containers its container images, performance its object cache, ai its assistant and monitoring its analytics. A change is held only to what it turns on, so what an account had before it moved to a smaller plan keeps working until someone turns it off. The rules engine hands rule expressions the plan's resource as `plan`. Without the hosting module, or for an account without hosting, no plan holds anything back, so a consumer whose `Get` fails, or whose account has no plan, lets everything through.

### Publishing through the edge

`capabilities.Edge`, `edge.routes`, which the panel provides itself, since the edge is the core's, so a server without web hosting publishes its apps and VMs all the same (`internal/edge/publishing`). `Publish` serves an owner's web interfaces at host names through the edge, a temporary name under the server's own (`<name>-<the owner's ID's last 8 characters>.<hostname>`) when none is given, with their certificates and, where this server serves the zone, their DNS records, through `dns.records` and the addresses `network.addresses` says the owner is reached at, and answers with the addresses people reach them at and the records to make by hand elsewhere (`Manual`). Each publication is a `core.publication` of the owner's scope, labelled with it, whose reconciler sets the edge's route for it; only `Publish` changes them, since the core's validate hooks (`publishing.ManagedHooks`) refuse changes to them, and to `core.service_certificate`, from outside the panel's own code. A host is one an owner may use when it isn't the server's own name or one under it, though the server's own resources may use names under it, and no publication the hostname itself, where the panel answers, whose paths a publication's route would otherwise come before; when no other scope publishes it or has a certificate for it, no other owner of the scope publishes it at the same path, the edge serves it for no other scope's resource, such as a website, nor for another resource of the scope at the same path (a wildcard route counts for the names one label below it), and no zone this server serves for another scope holds it (`capabilities.ErrHostTaken`, `capabilities.ErrHostReserved`). A temporary name sent back as `Publish` or `Publications` answered it, as a form that shows the host and is saved unchanged does, keeps it. An upstream is a port or a socket, never one of the platform's own sockets under the run directory. `EdgePanel` access puts the panel's sign-in in front: the edge asks the panel about every request (forward authentication) and lets through only people who may use the owner, by `Permission`, the owner kind's read permission when empty. Once it lets someone through, it passes who they are upstream in `Remote-User` (their username), `Remote-Email`, `Remote-Name` and `Remote-Groups` (their roles on the owner, such as `owner`, separated by commas), `capabilities.EdgeHeaders`, after removing any of these a client sent, also spelled with underscores for the dashes, which CGI, FastCGI and WSGI servers read as the same variable, such as `HTTP_REMOTE_USER`, so apps that trust those headers, as home's single sign-on for apps configures them to, sign the person in as the panel did.

Forward authentication is the core's too, since home's single sign-on uses it as well. A publication with panel access is a route with `Auth` (see [The edge](#the-edge)), whose check the panel answers at `/_racksail/edge/check/<publication>` and whose sign-in comes back at `/_racksail/edge/sign-in/<publication>`, both served in front of the API (`publishing.Service.Handler`) on the panel's socket and its own port, so the requests to a publication count against no rate limit and fill no access log. They answer only what comes over the panel's socket, which only the edge connects to, or, when the panel has no socket and the edge reaches it on its port, as in development, from a loopback address; loopback peers aren't trusted otherwise, since sandboxed sites reach the panel's port over loopback too. The edge's route for the panel's own hostname answers 404 for these paths itself (`edge.PanelEdgePaths`), however a client spells them, so the edge's own checks are all that reach them over the socket, and anyone else gets 404, whatever `panel.allow_from` lets reach the panel. The panel's session cookie stays on the panel's host, so a publication's host has a cookie of its own, `racksail_edge`, and signing in crosses hosts in three steps:

1. The check finds no sign-in in the request's cookies and sends a browser asking for a page to the panel's `GET /api/v1/edge/sign-in` (`publishingapi`, a route of the API signed in like its others) with the publication, the page and a state, which it also sets as the publication's cookie; any other request gets 401.
2. Signed in to the panel and allowed to use the owner, the person is sent back to `<the publication's path>/.racksail/sign-in` on its host with a one-time code, good for a minute, that stands for them, the publication, the page and the state. The codes live in the panel's memory, each person's newest 16 at most, so nobody's many sign-ins fill the 10,000 the server keeps under way and keep everyone else out. Not signed in, a browser coming from another site, which keeps the panel's strict session cookie from the request, comes again from the panel's own page once, and then goes to the panel's screens with `#continue=`, which go on to the route once the person is signed in (`ui/src/app/identity/continue.ts`).
3. The edge passes the code to the panel, which takes it only from the browser whose state cookie it stands for and on the host it was given for, and sets the publication's cookie (HTTP-only, secure, `SameSite=Lax`, for the publication's path) with a sign-in that lasts a day (`publishing.Sessions`, kept by the SHA-256 of the cookie) before sending the browser to the page.

From then on the check lets a request through while its sign-in is the publication's, the person and what they signed in to the panel with still hold (`auth.SignInChecker`, so signing out of the panel or ending the session ends it too), and they have `Permission` on the owner, with the headers above taken from the directory; what it found is kept for 30 seconds, so a page's many requests don't each look it up. Someone signed in who may not use the owner gets a refusal. The pages people see on the way, such as a refusal or a sign-in that expired, are in the language their browser asks for, from the catalogs in `internal/edge/publishing/messages`, and wear the theme and name of whoever hosts the owner: its account's reseller, the server, or Racksail's own.

### Certificates for services

`capabilities.Certificates`, `edge.certificates`, also the panel's. `Request` has the edge obtain and renew a certificate for the names a service that isn't a website answers on, such as mail's IMAP and SMTP or DNS over TLS, install it as `/etc/racksail/certs/<name>/fullchain.pem` and `privkey.pem` for the service's group, and reload the service's units whenever it changes. The paths are known before the first certificate arrives, so the service's configuration names them from the start; `Certificates` says when each expires and why one couldn't be obtained. Each is a `core.service_certificate` of the owner's scope; its name, which names the files, is one owner's on the whole server (`capabilities.ErrCertificateNameTaken`), and its hosts are held to what publications' are, except that the server's own names are the server's own services' to have, and that anything else of its own scope may serve them too. Its reconciler gives the edge a `bundle` route of its hosts behind every other route of them, installs the certificate through the agent once the edge has it, and reloads the units that run when what is installed changed; until then the status is `pending`, and `degraded` with the edge's reason when it can't get one. `publishing.Service.Run` looks at the edge's certificates every minute and has a certificate reconciled again when the edge's differs from what is installed, so a renewal reaches the service within a minute or so, however many there are. Its names are validated over port 80 or 443, so it owns firewall openings of both, and the module manager keeps them open while it is kept (see [IP addresses, bridges and firewall openings](#ip-addresses-bridges-and-firewall-openings)). Neither kind is backed up (`store.Backup.Exclude`), since owners publish again and certificates are obtained again, and making, changing or removing one is a low risk next to the owner's own change.

### Sending the platform's mail

`capabilities.Mail`, `mail.sending`. `Submission` says where on this server the panel submits the mail it sends itself, as whom and from which address. While no relay is set up in the notification settings, notifications, security alerts and customer emails go out through it: `cmd/racksail` connects it to the notification service as `notify.Options.LocalRelay`. With the mail module off, email waits for a relay as before.

### Data of every kind

`capabilities.Data`, `core.data`, which the panel provides from every module's `BackupProvider`, on or off, since a module turned off keeps its data. For a kind, `Backup` says which paths hold a resource's data, what under them isn't worth keeping (`Exclude`), the steps that pause and resume writes around a snapshot, and for data that isn't plain files, such as databases, the steps that dump it and those that load a dump back (`Restore`, which every `Dump` comes with). `Registry.Err` refuses contributions about another module's kinds, two for one kind, and a dump without its restore. Backups, snapshot requests, the account archive, migration and the recipe engine, for what uninstalling keeps, all read it.

### Monitoring targets

`capabilities.Monitoring`, `monitoring.targets`, which every module that runs something provides. `Targets` lists what runs: each resource's units and slice, whose CPU, memory, I/O and pressure the monitoring module records, the checks that say whether it works, and what it depends on, for the services view; `Collect` returns the module's own metrics, named `racksail_<module>_...` with labels (`MetricSample.Validate`). The module-wide checks of the panel's health report stay with `HealthProvider`.

### Usage for plans

`capabilities.Usage`, `hosting.usage`, which every module whose resources plans limit provides. `Meters` declares what it measures, such as `web.sites` or `mail.storage`, and `Usage` measures an account; a count meter names the kind it counts, so the hosting module refuses creating one over the plan's limit with a validate hook at that kind's create. Plans' limits are by meter name, and so are those of the archive's plan items.

### Snapshot requests

`capabilities.Snapshots`, `backups.snapshots`. `Before` returns the agent steps that snapshot a resource's data, as `core.data` names it, quiescing it meanwhile; the consumer runs them first in its own action's plan, as an app's update does before it pulls the new image, and the backups module lists the snapshot as a restore point for `Keep` once they ran. A snapshot is named by the resource, its generation and the request's `Reason`, so a preview and its apply, which both plan, answer the same steps for one snapshot, and steps run again take no second one; a reason therefore names what is about to happen, such as the version an update goes to. `Restore` returns the changes of a restore from one of them.

### Account files

`capabilities.Files`, `files.access`. It reads and writes an account's files as the account's own user, by paths relative to its directory, which `CleanRelativePath` cleans the way every implementation does, and never follows a symbolic link out of it. File contents are data rather than settings, so this doesn't go through change sets; what changes them records it in the audit log. The files module's file manager uses it as security scanning and migration do.

### The portable account archive

`capabilities.Archive`, `accounts.archive`, which every module that keeps an account's things provides. An archive is a directory, or a tar of one, with `manifest.json` at its top (`ArchiveManifest`), the files of its contents under `data/`, and its secrets file beside the manifest. `spec/schemas/archive.schema.json` describes the manifest, and `ArchiveManifest.Validate` checks a manifest against it and against itself, so backups, customer downloads and migrations write and read one format:

- `resources` are every resource of the account, with their settings, the fields that hold secrets emptied, which an importer that knows a kind recreates as they were.
- `items` (`ArchiveItem`) describe the account's sites, databases and their users, mail domains, mailboxes, aliases and automatic replies, DNS zones, certificates, scheduled jobs, SFTP users, share users and groups, shares, apps, VMs, health checks, alert rules, sites' visitor analytics and plans in terms every module and every migration source shares. Each has a key that items, contents and secrets refer to it by, the resource it was exported from, and what its data is (`ItemData`: a name, a type and a format), never where. One more type, `pool`, the disks a source keeps its data on, is only ever in a migration's inventory. The schema describes every field of every item's typed field, and `ArchiveItem.Validate` holds each to the same shape and further, since what an item holds reaches programs and configuration files through the modules that import it: names that reach a program never start with a dash, addresses, domains, paths and ports have the shapes their fields name, an alias goes on to email addresses only, never to a program, an app's volumes, a VM's disks and a system container's backup (`VMItem.Container`) are the item's own data, and text is one line without control characters unless a field, such as an automatic reply's body, says otherwise (`archive_payloads.go`).
- `contents` (`ArchiveContent`) are the files that hold the data, each an item's data by the item's key and the data's name, at a clean path under `data/` that the schema's pattern allows, with its SHA-256 and size, which `Verify` checks before anything is imported from it. `tar` and `maildir` contents are tars, compressed as their names say.
- Secret values, such as password hashes written as `{SCHEME}hash` and private keys, are never in the manifest. They're in `secrets.json` (`ArchiveSecretsFile`), by item and name, and the manifest's `secrets` says how that file is protected: encrypted with age to its recipients as `secrets.json.age`, which backups do with their repository's keys and downloads with a key the person gives, or `none` for an archive that stays on the server, or that a person asks to download that way. An archive without `secrets` carries no secret values, and importing it makes new ones, such as passwords people then set.

`Export` turns a resource into its items, the contents that hold their data with the agent steps that write them under the archive's directory, and the secrets the items need (`ArchiveExport`). The archive lists the resource itself, runs the steps between the quiesce and resume steps of `core.data`, and fills in each content's checksum and size. `Import` turns the items of the types a module takes into changes in one scope (`ArchiveImport.Scope`), and steps that put their data in place once the changes have applied. Items go where things of their type are kept (`ItemType.At`): an account's things to the account; a plan to whoever sells it, the server or a reseller; and a home server's share users and groups, shares, apps and VMs, which are an account's in an account's archive, to the server. An account's archive holds the account's things and the plan it is on, which `account.plan` names, so whoever imports one makes two imports, the plan to the account's reseller, or the server, first, then the account's things to the account. `ArchiveImport.Validate` checks the scope and every item's type against it, and importers check it first, as the fake does. Whoever builds an `ArchiveImport` says where the data is on the server as absolute paths it checked: `ArchiveManifest.ImportData` for an unpacked archive, which checks every content's path again before joining it, and the migration for what it copied over or takes in place (`ImportData.Unpacked` and `InPlace`). Importers run in `ItemOrder`, each seeing the IDs earlier ones chose (`ArchiveImport.IDs`), so a site refers to its new database and an account to its plan.

The schema had resources and contents from the start; items, the owner's email, and the item and name of a content came with this capability, and a source's `product` is any importer's name, an add-on's too.

### Runtime builds

`capabilities.Runtimes`, `builder.runtimes`, the builder module's. `Ensure` answers with the changes that give an owner, such as a site, a `builder.recipe` of the runtime it asks for under a name, such as `php`, and with `Path`, the recipe's link under `/opt/racksail/runtimes/current`, which the owner's units run from before any build exists. The builder installs the build of the recipe's hash in `/opt/racksail/runtimes/builds/<hash>`, a signed prebuilt bundle from Racksail's registry or one compiled on the server, and moves the link to each new build in one step, restarting the owner's `Restart` units and moving it back when one of them doesn't start on it (`builder.restart_failed`, which only a restart after the link moved reports) or one of its `Checks` fails, which the recipe records so the same settings aren't tried again (`RecipeStatus.Failed`, whose `switchedBack` says whether the build before is back, and whose code says what happened: `builder.switch_failed` or `builder.start_failed` when it is, `builder.no_build_before` for a first build that didn't work, which stays, and `builder.switch_back_failed` when going back failed too). A switch the status doesn't record as done, as one cut off by a restart of the panel after the link moved, restarts the units and runs the checks again; one refused before the link moves, as for a unit outside the account's slice, is tried again at the next reconcile. `Offers` lists what each version can build, and why not where it can't, for the owner's own screens; `Hash` fills in what a recipe leaves to the builder and returns its hash; `Bundle` says what the server has of a hash; `Release` deletes the owner's recipes, whose builds stay in the cache for its days; deleting such a recipe any other way, while its owner stays, is refused (`builder.owned_recipe`), since the owner's units run from its link. A recipe that names a line, such as `8.4`, follows its newest release, so a site moves to new patch releases as Racksail's updates bring them, with its checks and rollback. The `Restart` units and the `Checks` of an account's recipe come only from the owner's module, whose hook adds the changes `Ensure` answers with, or from an admin; the agent restarts only units that run in the account's slice, `racksail-accounts-<slug>.slice`, and each check waits at most a minute. The owner's module is where a site's extensions change, since its next `Ensure` puts the recipe back to what the site asks for. Web hosting asks for a site's runtime this way when its runtime settings say `builder`: its hook calls `Ensure` in the change that creates or changes the site, for the site's runtime at its version, a Node.js major line being the builder's newest line of it, and for PHP with the extensions every PHP site gets, where the version has them, and those the site asks for; the site's services restart on each new build, and those that keep running are checked as units, a sleeping site's services starting on the restart and stopping when nothing needs them. Its units run the runtime from `Path`, read-only in their sandbox, and the site's status names the recipe, the hash it asks for and the one the link leads to (`RuntimePlan.Active`). Until the first build is in place, the site's services are set up but not started, and what needs the runtime, a deploy, a tool, a scheduled job run now, waits (`web.build_waiting`); the builder starts them as it switches and has the recipe's owner reconciled again. Deleting the site, or turning `builder` off, releases its recipe in the same change. While the builder is off, a site can't ask it for another build, the site's other settings still change and its services run from the build they have, and a recipe whose owner went meanwhile is removed once the builder is on again. A site may also name a build by its recipe hash (`runtime.build`): `web.CheckBundle` waits for the `.racksail-bundle.json` the builder writes into a build's directory once the build is complete, and the site's units run the build from `builds/<hash>` itself, so such a site moves to a new build only when its hash changes, without the link's checks and rollback. A bundle is relocatable: its libraries are found through `$ORIGIN` run paths, PHP's commands are sh scripts that set `PHPRC`, `PHP_INI_SCAN_DIR` and `RACKSAIL_PHP_ROOT`, through which the build's `conf.d` finds its extensions, from their own path, Ruby is built with `--enable-load-relative`, and Python's scripts start with a line that runs the python beside them. Every bundle holds `.racksail-build.json`, which states its format, recipe hash, recipe and architecture; local builds write it, it is packed into the layer a prebuilt bundle's signature covers, and `builder.InstallBundle` refuses a bundle whose statement isn't the build it asked for, so a registry can't substitute one signed build for another, and `builder.NewArtifact` refuses to publish one. Installing makes every file root's and refuses anything others than root could change. Prebuilt bundles are OCI artifacts tagged with their recipe hash in `ghcr.io/vilanobeachflorida/racksail/runtimes`, which `.github/workflows/builds.yml` publishes with `modules/builder/publish`, signed keyless as that workflow on main. Builds are the one place Racksail runs a shell script, as security.md's rules for code record: `builder.Build` renders it from the tables and the validated recipe and runs it as the build user, chrooted into the build root, without network; Node.js, whose own build is only unpacked, runs it without a root, in an empty `/build`.

### Migration sources

Sources are a provide point rather than a capability of one module: `provide.importer`, whose interface, `hooks.Importer`, is in `internal/hooks/provide_importer.go`. The migration module registers the sources it comes with as providers, and add-ons can add more. `Scan` reads what a source holds into an `ImportInventory`: its accounts, each with its items, and what it holds besides, all as archive items, so the modules that import archives import migrations as well. Accounts' items are of types kept in an account, and the source's own are its plans, which the migration imports for the server or a reseller people choose, and a home server's pools, share users, shares, apps and VMs, which it imports for the server; an account's `plan` names one of the source's plans. Pools, which only inventories have, go to the storage module's `Adopt` rather than to an importer. Keys are unique in an inventory, since transfers refer to items by key alone, and so are the names of the places in its pools. `Transfers` says how the chosen items' data comes over, for the migration to copy into its staging directory and copy again before cutover:

| Method | For |
|---|---|
| `rsync`, `dump` | Files, or what a command such as `mysqldump` writes, over SSH pinned to the source's host key: CWP, Plesk, any SSH server |
| `imap` | A mailbox, from the source's IMAP server |
| `download` | A file over HTTPS, its certificate pinned when no authority signed it, such as the backup of an account a cPanel server makes through its WHM API token |
| `archive` | A file or directory out of an archive someone uploaded, such as a cpmove file or a DirectAdmin or HestiaCP backup, or out of one a download fetched |
| `mounted` | A copy from the source's disks moved into this server, such as an Unraid server's, which the storage module mounts read-only (`Adopt` without `Keep`) |
| `adopt` | Data that stays where it is on those disks when they become a pool of this server's (`Adopt` with `Keep`), as an imported Unraid array's do; the import takes it in place |

A mounted or adopt transfer's path starts with a place in the source's pools, such as `array/media` or `disk1/appdata/jellyfin`, and `ImportTransfer.Under` joins the rest below where `AdoptPlan.Mounts` says that place is mounted.

Every field of an answer is held to its shape, whoever the importer is: an add-on's answers are trusted no further than the source it reads. Inventories' items are checked as archives' are, and transfers as strictly as what they reach needs (`ImportTransfer.Validate`): an ssh user is a plain name that can't be an option such as `-oProxyCommand=`, a host key is a SHA256 fingerprint, ports are real ones, an IMAP user is one line that doesn't start with a dash, no path, pattern, command argument or header holds a control character, and an `imap` or `dump` transfer fills only mail or a database's dump. Transfers sign in with the migration's own secrets alone. They name a secret setting of the importer (`hooks.SecretSetting`), such as `ssh.password`, never a value or a reference: add-ons get their settings with the values filled in, and the migration resolves the name against the settings it saved, whose secret fields the change pipeline only lets hold references to the migration's own secrets (`ImportScope.Ref`), refusing anything else, so no source can have another resource's secret sent to a host it chose. The migration uses every importer through `hooks.ScopedImporter`, and an add-on's through `hooks.RemoteImporter`, the same checks over the add-on's socket: the inventory is valid, transfers fill only data the items asked about have, once each, their paths stay where their method keeps them, every secret they name resolves to one of the migration's, and no host is written as this server: a loopback, unspecified, link-local or multicast address, `localhost`, or a name ending in a number, which ssh, rsync and curl read as an address in shorthand, such as `127.1` or `2130706433`. A name can still resolve to this server, so the migration resolves every host when it connects, checks each address with `hooks.SourceAddress` against those rules and this server's own addresses, and connects to the address it checked.

### Cluster servers

`capabilities.Servers`, `cluster.servers`, which the cluster module provides. `Servers` lists the servers of a multi-server installation, the panel's own with an empty ID, with where the others reach each one, its roles, whether its agent answers, and what it can run (`Arch`, `KVM`, `CPU`). `Agent` returns a client of a server's agent, so work that spans servers runs from the panel, which reaches them all: the vms module moves a machine by having the receiving server's Incus pull it from the sending one's, at the sending server's cluster address on port 8446 (`system.MigrationPort`), the vms module's own, apart from the panel's 8443 and the hub's 8444. Incus listens there only while a move lasts and stops once no move is left, and the cluster keeps the port open between its servers. `Moved` records that a resource runs on another server once its module moved what it holds there, since updates keep a resource's placement (`Change.Server`); from then on its reconciles and agent steps go to that server. The `capabilitiestest.Cluster` fake keeps servers with the agents that answer for them, such as those of simulated servers, and the moves it was told of.

### Outside DNS services

`provide.dns`, whose interface, `hooks.DNSProvider`, is in `internal/hooks/provide_dns.go`: the zones of a DNS service outside Racksail and their record sets. The DNS module keeps the records of a zone hosted there through it, and the home module's dynamic DNS keeps a name's addresses current there; add-ons provide them through `hooks.RemoteDNSProvider`, which checks what goes out and what comes back: zones are zones' names (`hooks.ValidDNSZone`), once each, and every record sent or answered is valid and in the zone it is about (`hooks.InDNSZone`), with no owner, since only Racksail knows which records it keeps for what.

## Recipes

The official catalog's recipes live in `catalog/`. A module can also ship recipes of its own, such as presets it always offers: they go in `modules/<id>/recipes/<recipe id>.yaml`, embedded and returned from `Recipes()`, and the manifest lists their ids under `recipes`. `TestShippedRecipesMatchTheManifests` checks that the two agree.

Whatever installs a recipe (the marketplace, the setup wizard, an automation) checks the file, checks the person's inputs, turns the recipe into one change set request and submits it as the person:

```go
rec, err := recipes.Parse(data)
if err != nil {
	return nil, err
}
values, err := rec.Values(inputs)
if err != nil {
	return nil, err
}
req, err := rec.Request(values, store.AccountScope(account), svc.Kinds)
if err != nil {
	return nil, err
}
req.Actor, req.DryRun = actor, dryRun
return svc.Pipeline.Submit(ctx, req)
```

`Recipe.Request` chooses the resources' IDs up front, so `${resources.db.id}` in one resource's spec refers to another, and orders the resources by `dependsOn`. The whole install is then one change set, previewed, applied and undone as a whole.

The recipe engine (`recipes.Engine`) builds those change sets for the marketplace and anything else that installs from a catalog or a module. `InstallRequest` puts the installation first, a `core.installation` or `core.server_installation` that records where the recipe came from, then the recipe's resources, and last the installation's `check` action with `wait`. A recipe that needs a module that is off is refused (`recipes.module_off`), unless the module turns itself on (`onDemand` in its manifest, as the builder's is, and the modules it needs on, which `Manager.TurnsItselfOn` reports): the change set then turns it on first, from `Manager.TurnOnRequest`, so a catalog item that needs a custom build turns the builder on with its install or upgrade, and its preview says so. Applying the installation checks the upstream files the recipe pins, by checksum and signature (`recipes.Verifier`), before any resource applies, so a file that changed refuses the install with nothing on the server; the `check` action gives each health check its whole timeout and fails the change set when one doesn't pass. `UpgradeRequest` and `UninstallRequest` work the same way, and operations on an installation authorize the caller before they read anything for it. Since the panel works from what an installation records, the kinds' validation checks a spec against the recipe it carries, saying what the recipe schema finds at the recipe's fields in the catalog's words (`i18n.JSONSchemaFields`), and the engine's own validate hooks (`Engine.Hooks`, owned by `core:recipes`) hold every create and update, whoever makes it, to its source: the recipe's checksum must be the one the catalog's signed index lists, from the index the panel checked last, or the module's shipped recipe, and the resources it lists that exist must be of their kind and in its scope. A spec the installation had before, as an undo writes, passes, since it was checked when it was written; and a health check reads only resources in the installation's scope. `Catalogs.AddonItem` returns an add-on item with its recipe and manifest, checked against the index, for the add-on runtime. Add-on and theme items' recipes create nothing; the marketplace module installs them from the item's own files. An add-on goes in with its installation through `installMarketplaceAddon`, with the permissions the person installing it approved, and the installation lists it under the recipe's id (`recipes.IsItemResource`), so the recipe's `resource` checks wait for it, an upgrade keeps it for the marketplace to move to the new version, and uninstalling removes it; the marketplace's validate hook at the installation's `check` refuses an add-on item installed or upgraded without its add-on. A theme item's installation, onto the server, has the marketplace's modify hook make the theme the server's `core.theme`, from its package checked against the index and kept by the theme service (`svc.Themes`), keeping the brand name and custom CSS, and its uninstall put back Racksail's theme while it is still the one the installation set. The marketplace's hooks also refuse an install or an upgrade whose recipe needs more free disk space than there is where its data goes, which `Engine.Fit` doesn't check. `recipes.Catalogs` fetches catalogs' signed indexes, checks every file it fetches against them and keeps them under the panel's state, only while the marketplace module is on.

## Updates

The updater (`internal/updates`) keeps `core.update_settings`, the server's single update settings, whose actions check for releases, install one, roll it back, upgrade Debian's packages and upgrade Debian to its next release. It only offers a release whose `release.json` the release workflow signed for its tag, checked with `internal/updates/sigstore` against the trusted root Racksail pins. Installing one backs up the panel's database and asks the agent's `InstallRelease`, which downloads the binary through the system's packages adapter (`Packages.Fetch`, which the simulated server answers from its registered downloads) and checks its signature again itself, against the trusted roots the binary pins (`updates.TrustRoot` adds one from an init function), takes the panel's backup into its own state, where the panel can't reach, reading it without following links, snapshots the system, keeps the running binary and arms a guard: a transient unit that runs the binary it replaced fifteen minutes later and rolls the release back, database and all, unless the new release confirmed it works (`Updater.Confirm`, once the core's own health checks pass). Debian's next release is moved to with `SetDebianRelease` and an upgrade of every package, after `core.os_upgrade.check` lets it.

## Hooks

Hooks attach to points. A module returns its hooks from `Hooks(svc)`; the add-on runtime registers an add-on's hooks from its manifest and calls the add-on over its socket with the same data, described in `spec/addon-protocol.json` (`racksail openapi --addon`).

```go
// One hook of each kind, as four modules would return them from Hooks.
var examples = []hooks.Registration{{
	// Allow or deny one change. Returning a coded error denies it, with that
	// message; a security hook also denies it when it fails or times out,
	// because its failure mode is block.
	Point: hooks.KindPoint("web.site", "deploy", changeset.StageValidate),
	Kind:  hooks.Validate, Owner: "module:security",
	Security: true, Failure: hooks.Block, Deadline: 5 * time.Second,
	OnValidate: func(ctx context.Context, c *hooks.Context) error {
		if shell := findWebShell(ctx, c.Change); shell != "" {
			return ErrWebShell.New("file", shell)
		}
		return nil
	},
}, {
	// Change the plan before the preview. c.Changes are the changes the
	// point is about. The hook may rewrite their specs and add changes and
	// effects; what it does is labelled as its own, and changing anything
	// else counts as a failure.
	Point: hooks.KindPoint("backups.policy", "create", changeset.StagePlan),
	Kind:  hooks.Modify, Owner: "module:cluster",
	Priority: 10, Failure: hooks.Allow, Deadline: time.Second,
	OnModify: func(ctx context.Context, c *hooks.Context) error {
		for _, i := range c.Changes {
			after, err := addStandbyDestination(c.ChangeSet.Changes[i].After)
			if err != nil {
				return err
			}
			c.ChangeSet.Changes[i].After = after
		}
		return nil
	},
}, {
	// React once the change set is applied, in the background.
	Point: hooks.KindPoint("web.site", "deploy", changeset.StageApplied),
	Kind:  hooks.Observe, Owner: "module:monitoring",
	OnObserve: func(ctx context.Context, c *hooks.Context) {
		for _, i := range c.Changes {
			markDeploy(c.ChangeSet.Changes[i].ID, c.ChangeSet.AppliedAt)
		}
	},
}, {
	// Patch another service's generated configuration at plan time.
	Point: "system.caddy.config", Kind: hooks.System, Owner: "module:performance",
	OnConfig: func(ctx context.Context, p *hooks.ConfigPatch) error {
		p.Config["encode"] = []string{"zstd", "gzip"}
		return nil
	},
}}
```

- Hooks run in a fixed order, by priority and then owner. Synchronous hooks get `Deadline` (two seconds by default, ten at most). When one fails or times out, its `Failure` mode decides: `hooks.Allow` lets the change through and is the default, `hooks.Block` stops it and is the default for `Security` validate hooks. A hook that fails five times in a row is switched off and `core.hook.disabled` is published.
- Every hook works on its own copy of what it's given, the actor included. Validate and observe hooks can't change anything; a modify hook's copy is checked against the original, and if it changed more than it may, the hook has failed (`hooks.overstep`) and its work is thrown away. System hooks patch a copy of the configuration, which only replaces it when the hook succeeds in time. An add-on's modify hook answers with `HookReply.ChangeSet`, which takes the place of its copy, so it goes through the same checks.
- Points outside the change pipeline are run by the code that reaches them: `svc.Hooks.Check(ctx, point, actor, data)` runs validate hooks, as for `auth.login.validate`, and `svc.Hooks.Notify(ctx, point, actor, data)` runs observe hooks, as for `backups.run.after`. Hooks find what happened in `c.Data`. The core notifies `core.boot`, the module manager `modules.<id>.on` and `.off`, and the updater `core.update.before` and `.after`, `core.os_upgrade.before` and `.after`, after checking `core.os_upgrade.check`.
- The add-on runtime (`internal/hooks/addons`) attaches what an installed add-on's manifest declares and calls the add-on over its socket with only what its approved permissions let it read, taking back from a modify hook's answer only the fields it may write (`Grants.Merge`). The changes an answer adds are held to the same: an update or delete is about the resource it names as the change set leaves it, at that resource's own scope whatever the answer claims, and an update's spec is the resource as the add-on reads it, so only the fields it may write change. The runtime's validate hook at `*.*.*.validate` checks every change an add-on added again as the pipeline planned it, with the resource's scope, spec and labels (`Grants.CheckAdded`), since the pipeline authorizes it only for the person whose change it joined. An add-on an account owner installed, a `core.account_addon`, attaches only to points of the change pipeline (`hooks.AccountPoint`) and never provides a capability; it is never called with what other points describe, and a change set that reaches beyond its account comes to it with the other accounts' changes, and what the change set says as a whole, left out. It comes from a catalog, and runs in its account's slice with memory and CPU capped by the account's plan, as `addons.Accounts` says; without one, it doesn't run (`addons.no_account`). Add-ons call the API through the gateway with a token of their own, as an actor whose grants are their permissions: a data scope that names only a kind gives every operation on it, and one that names fields, labels, deleting or actions gives creating and changing for its fields and the rest only as far as it names them (`Grants.Actor`, `Grants.CheckWrite`, which holds what the add-on asked for, apart from what modify hooks added, and lets a new resource have what its kind fills in by itself). The gateway filters every answer down to what the add-on may read, a resource's history, resources cut down to some fields and changes outside change sets included, refuses lists of a kind it may read only part of that search, filter or sort by the rest, and refuses reads whose `fields` ask for the rest (`addons.fields_denied`).
- An add-on with the `system` level adds kinds from its manifest's `kinds`, each an `addons.Kind`: a `store.SchemaKind` whose spec, status and action inputs are the JSON Schemas there, compiled to refer only to themselves. When the add-on is applied, and as the panel starts (`Runtime.LoadKinds`, before anything reconciles), the runtime registers them with the store's kind registry, declares their hook points and registers a reconciler per kind that asks the add-on that adds it now: `POST /kinds/{kind}/plan` returns the steps, held to the file operations of `kindSteps` under `KindDir`, and effects labelled as the add-on's; once the steps have run, `POST /kinds/{kind}/apply` does the rest and returns the kind's own status fields, which go next to the shared ones. Actions are planned and applied the same way, their input checked against its schema first. A newer version replaces a kind's definition (`KindRegistry.Replace`), which takes the kind's API path and operation IDs with it; removing the add-on, or a version without a kind, unregisters its kinds and their points, which frees everything they had (`KindRegistry.Unregister`), so the kind can come back. The runtime's validate hooks keep a kind's namespace, name and prefix to one add-on, register its kinds in a copy of the store's registry (`KindRegistry.Clone`, `checkRegistrable`), so what registering them would refuse, a prefix kept for IDs that aren't resources or an operation ID another kind has, the add-on's own included, refuses the add-on first (`addons.kind_taken`, from the registry's `store.KindConflict`), and its namespace out of the names the panel keeps for itself (`hooks.ReservedNamespaces`: core, the first parts of its own screens' and operations' paths) and out of every module's id (`Options.Modules`), on or off, with kinds or not; `LoadKinds` registers no kind there either. They refuse a version that drops a kind or changes its prefix while its resources exist, and removing an add-on that runs while they do, those still being deleted included (`addons.kind_remove`), so it can undo what it did for them; and they refuse changes of the resources while the add-on doesn't run, except that removing an add-on that doesn't run, as in safe mode, takes them with it: the runtime's modify hook at `core.addon.delete.plan` adds their deletes, which the preview lists with what stays behind, and their reconciler finishes those and the deletes already under way without the add-on once its add-on is gone. An undo that would put back resources of a kind that is gone is refused before it's planned (`changeset.undo_kind_gone`), since nothing could plan them; installing the add-on again brings the kind back, but the undo of its removal would also put back the add-on beside the one installed again, which the add-ons' unique ids refuse.
- The runtime's own validate hooks (`core:addons`) hold every change an add-on asks for through the gateway to its write scopes, deletes, actions and new labels included, which carry no change of a field to check; refuse what only a server admin may approve, `core.override`, `secrets.read` and system hooks, to anyone but a server admin in person, whose tokens and whatever else acts for them are refused too, as well as a new program for an add-on that holds one, and to every hook, whose contributions are never the actor's: a change a hook added approves nothing of the kind, and of one a hook rewrote only what the actor asked for counts (`addons.hook_approval`); and an add-on that names a catalog, as every account's add-on does, unless its manifest is the one the catalog's signed index lists and its program one the item's recipe pins (`Options.Catalogs`). Changes that keep the program, and a program the add-on ran before, as an undo puts back, pass.

### Providers

A provide hook registers one implementation of a capability: `provide.dns`, `provide.registrar`, `provide.backup-target`, `provide.notifier`, `provide.ai`, `provide.billing`, `provide.importer`, `provide.failover-ip`, `auth.provider` and `auth.mfa`, and the `provide.<name>` points modules declare. Modules register their built-in providers from `Hooks(svc)`; the add-on runtime registers the ones add-ons declare under `provides` when they're installed, and removes them with `Registry.Unregister`.

```go
{
	Point: hooks.ProvideNotifier, Kind: hooks.Provide, Owner: "module:home",
	Provider: &hooks.Provider{
		Name: "gotify", Title: "Gotify", Description: "Push notifications through your own Gotify server.",
		Settings: GotifySettings{},
		Open: func(ctx context.Context, settings json.RawMessage) (any, error) {
			return newGotify(settings, svc.Secrets)
		},
	},
}
```

The code that needs the capability lists providers with `svc.Hooks.Registry.Providers(point)`, for people to choose from, and connects the chosen one with its saved settings:

```go
ch, err := hooks.Open[notify.Channel](ctx, svc.Hooks.Registry, hooks.ProvideNotifier, "gotify", settings)
```

The consumer of a capability also defines its interface: in `internal/hooks/provide_<capability>.go` for the provide points modules share, so the DNS module and the home module's dynamic DNS see the same `provide.dns` interface (`provide_dns.go`), migration sources the same `provide.importer` (`provide_importer.go`), and the network module's failover addresses `provide.failover-ip` (`provide_failover.go`); in `internal/auth` for `auth.provider` and `auth.mfa`; and `notify.Channel` for `provide.notifier`. An add-on's provider opens to an `auth.Caller` rather than the interface, and each of these files has the adapter that speaks the methods add-ons answer at `POST /provide/<capability>/<method>` (`hooks.RemoteDNSProvider`, `hooks.RemoteImporter`, `hooks.RemoteFailoverIPs`), checking what they answer. What modules provide each other, rather than what people choose a provider of, are capabilities of `internal/capabilities` (see [Capabilities](#capabilities)). Channel types built into the core register with `notify.RegisterType` from `init` functions, and are offered next to the `provide.notifier` providers: email through the mail relay, webhooks, Matrix, ntfy, Telegram, Discord and Slack. Provider settings are a kind's spec like any other, so secret fields in them hold references.

### Extensions

Extend hooks are how add-ons add to the panel declaratively. The add-on runtime registers one per UI entry in the add-on's manifest, at `ui.nav`, `ui.tab`, `ui.card`, `ui.command`, `ui.settings` or `ui.column`, and one at `api.routes` with a handler for the routes it serves under `/api/v1/addons/<id>/`. `Registry.Extensions(point)` lists them for the API and the UI. Modules don't use extend hooks: they add operations through `APIProvider` and screens through their UI entry.

`GET /api/v1/addons/entries` lists the entries of the add-ons the signed-in person may use, and `GET /api/v1/addons/entries/stream` sends them whole as it opens and again whenever they change. Add-ons starting and stopping are what changes them (`addons.Runtime.Changes`); the stream waits 300 ms for more, so a burst, as when safe mode goes off, is sent once, and sends a person's entries only when theirs are different, so nobody learns of the add-ons of accounts they can't see. `ui/src/app/addons.tsx` lists them for the shell, which follows the stream (`AddonEntriesWatch`) and puts them in the rail, the home screen, the command bar, the settings index, the tabs of a kind's detail screen and the columns of its list (`screens/resources/addon-columns.ts`), with the pages they open at `/addons/<id>/<path>`. What shows them, the frames (`addon-frame.tsx`), the icons entries name (`addon-icons.ts`) and the rail's and home screen's parts for them (`addon-nav.tsx`, `addon-cards.tsx`, which load only when there are entries for them), loads apart from the shell, so the first screen of a panel without add-ons downloads none of it. Pages load from `/api/v1/addons/<id>/ui/<path>`, which sends the frame on to an address of its own, `/api/v1/addons/<id>/frames/<token>/`, whose token signs in as the person who opened it what the page loads there and the add-on's routes it calls (`addons.Runtime.OpenFrame`, `Runtime.Frames`), in a frame sandboxed without the panel's origin. A frame works while the person who opened it may use the add-on and what they opened it with still does (`auth.SignInChecker`, which the directory of users implements): signing out, ending the session or revoking the token closes it. Its requests don't count as the session's activity, so an add-on's page that keeps calling its routes can't keep the session from going idle. A person keeps 16 frames at most, their least recently used closing first, and when many people's fill the table, whoever holds the most gives one up. Extensions declare such paths in `api.Extension.PathCredentials`, which the panel's check against other sites' pages lets through, since the session doesn't sign them in, and its access log keeps without the token, and `PathActor` says who a token stands for, whose rate limit its requests count against and whom the log names; a column's values come from one of the add-on's `GET` routes, as `{"values": {"<id>": "<text>"}}` for `?ids=`. `ParseAddonManifest` refuses tabs and columns without a kind and columns whose path isn't one of the add-on's `GET` routes, so every entry an add-on declares has a place to show.

## The API

`internal/api` builds the API on Huma with the standard library's router. Errors become RFC 9457 problem details with the error's code and parameters, whatever produced them: `httpapi.NewError` replaces Huma's error constructor, and errors without a code become `core.internal`, logged with the request's context and never shown. A request whose client went away, so its handler fails with the end of its context, is the client's cancel rather than a failure: `core.canceled` with the status access logs know it by, 499 (`httpapi.StatusClientClosed`), and nothing logged as an error. Every role makes the logger `racksail.toml` describes the default one (`useLogger` in `cmd/racksail`), so what the error mapping and libraries log follows `[log]` too, and a line logged with an API request's context says which request it is about. What Huma finds wrong with a request's parameters and body becomes field errors of the catalog (`i18n.SchemaField`), with their messages, as a spec's check does. Paths under `/api` that no operation matches answer `404` with `core.not_found`, or `405` with `core.method_not_allowed` and an `Allow` header when the path has operations for other methods.

Every request is authenticated, but credentials that aren't valid, such as an expired session cookie, only matter to protected operations, which answer with the authenticator's error. Everything else, the UI and its sign-in screen included, treats the request as anonymous. Without an authenticator (`api.Options.Auth`), protected operations answer `api.no_sign_in`, unless `Options.Dev` signs every request in as the developer. When `panel.allow_from` is set, requests from other addresses are refused with `api.address_not_allowed` before anything else happens.

`Server.Handler` also gives every request an ID (the caller's `X-Request-Id` when it's sensible, otherwise a new `req_` TypeID), which it sends back, logs with the method, path, status, duration, actor and address (the status the handler set last, of which only the first reaches the client, since an answer's status line goes out once), and passes on through the context to audit records (`events.WithRequestID`). Requests under `/api` are rate-limited with a token bucket per actor, or per address without credentials (per /64 for IPv6), from `api.rate_limit` and `api.anonymous_rate_limit` in `racksail.toml`. A bucket holds a quarter of a minute's requests and ten more, and answers describe it: `RateLimit-Limit` is what it holds, `RateLimit-Remaining` what is left, and `RateLimit-Reset` the seconds until it is full. A caller over the limit gets `core.rate_limited` with `Retry-After`, and so does any other answer of 429 whose problem says `retryAfter`, such as those of the limits on signing in and of lockouts (`retryAfterHeader`). The health check is never limited. `GET /api/v1/metrics` reports the API's own counts and what `Options.Metrics` adds, in the Prometheus text format, to callers with `core.metrics.read`.

### Generated operations

Every registered kind gets its operations without code of its own, under `/api/v1/<module>/<plural>` (`api.KindPath`): list, get, create, update, delete and history, and `POST .../{id}/actions/<action>` for each action. Their IDs are `listDnsZones`, `getDnsZone`, `createDnsZone`, `getDnsZoneHistory`, `checkDnsZone` and so on; their schemas are the kind's spec and status types, and `DnsZone`, `DnsZoneList`, `DnsZoneCreateRequest` and `DnsZoneUpdateRequest` built around them; and their summaries and descriptions come from `KindInfo`, which is why those are written for people. Lists take the owner, labels, phase, search text, sort, field selection and every index of the kind as parameters, and pages with cursors. Changes go through the change pipeline. An action that isn't `Long` answers when it's done, with its output in the change set, or with `202` after 30 seconds while its job carries on. `GET /api/v1/kinds/{name}` describes a kind with standalone JSON Schemas of its spec, status and action inputs and outputs, for forms. `APIProvider` is for operations beyond the generated ones; kinds' operations are registered after modules' own, so a schema a kind builds never takes a name a Go type needs.

Kinds described by JSON Schema documents rather than Go types, `store.SchemaKind`, as the kinds add-ons add are, come and go while the panel runs, so nothing is generated for them. They share operations whose paths name the kind, `/api/v1/kinds/{name}/resources` with `/{id}`, `/{id}/history` and `/{id}/actions/{action}` (`registerSchemaKinds`), which look the kind up on every request and use the same handlers as the generated ones, so they authorize with the kind's own permissions and change through the pipeline. Their descriptions in `GET /api/v1/kinds` give that path, which the screens follow.

The core's own operations sit next to them:

| Path | What |
|---|---|
| `/changesets` | List change sets and previews, get one, submit several changes as one, apply a preview by ID, undo |
| `/jobs` | List jobs, get one, read and follow its log, cancel and retry |
| `/events`, `/events/stream`, `/events/types` | The timeline, live, and the catalog of event types |
| `/audit`, `/audit/export` | The audit log, and its export as CSV or JSON lines |
| `/resources/{id}`, `/resources/stream` | Any resource by its ID, and live notices of changes to resources |
| `/core/webhooks/{id}/deliveries` | A webhook's delivery log |
| `/kinds`, `/operations` | The kinds and the operations catalog |
| `/search` | Resources of every kind whose ID, title, subtitle or indexed fields contain some text, a few of each kind |
| `/inbox`, `/inbox/stream`, `/inbox/{id}/dismiss` | The attention inbox, live, and dismissing or snoozing its items |
| `/themes/packages`, `/themes/{id}/files/{path}`, `/themes/custom.css` | Uploading a theme's package, and the files of the themes and the server's custom CSS (see [Themes](#themes)) |

Live streams are Server-Sent Events with IDs a client sends back as `Last-Event-ID` to resume, and a comment every 20 seconds to keep proxies from closing them. `Server.Close` ends them all, and so does the client going away; a stream never writes after its handler has returned. Every one of these operations authorizes what it returns, as below. Lists of jobs and change sets ask their storage for what the actor may see (`jobs.Filter.Visible`, `changeset.ListQuery.Visible`) and check each item again, reading on until a page is full. Anyone signed in may read and act on the jobs and change sets they started, so the catalog lists no permission for those operations; `core.job.read`, `core.job.cancel`, `core.job.retry` and `core.changeset.read` reach other people's.

Every operation records what it does for the operations catalog with `api.Describe`: the kind and operation, the permission it needs, the risk, and whether it takes `dryRun`, runs as a job, destroys data, can be undone or streams. `GET /api/v1/operations` and the `x-racksail-` extensions in the OpenAPI document come from it, and the CLI and the assistant's tools are built from those, so call `Describe` on every operation a module adds; without it, a GET counts as a read and anything else as medium risk. The fields of what operations take and answer with are described too, with `doc` tags, which become their schemas' descriptions, and the schemas the API builds itself for every kind describe theirs (`described` in `schemas.go`); `TestCoreSchemasDescribeEveryField` fails when a field of the core's schemas has none, and `TestEverySchemaFieldIsDescribed` in `cmd/racksail` when one of the whole document does, those of modules, the extension system, notifications, updates and the catalog included.

### Access

`api.Protected` as an operation's security requirement only establishes who is calling: without a signed-in actor, the request is refused with 401. What the caller may do is decided by the central authorizer, `svc.Authorizer`, every time. Changes are authorized change by change in the pipeline, but reads never go through it, so every handler that returns data authorizes it first. `api.Authorize` and `api.AuthorizeRead` are for an operation's own decision, and record each refusal in the audit log; `api.Readable` filters what a list or stream shows and records nothing, and so does asking `svc.Authorizer` directly:

```go
type delegationInput struct {
	ID store.ID `path:"id" doc:"The zone's ID"`
}

func (m *Module) RegisterAPI(a huma.API, svc *modules.Services) {
	op := huma.Operation{
		OperationID: "checkDnsDelegation",
		Method:      http.MethodGet,
		Path:        api.Prefix + "/dns/zones/{id}/delegation",
		Summary:     "Check a zone's delegation",
		Description: "Asks the parent zone which name servers it delegates to, and compares them with this server's.",
		Tags:        []string{"DNS"},
		Security:    api.Protected,
	}
	api.Describe(&op, api.Info{Kind: "dns.zone", Operation: "delegation", Permission: "dns.zone.read", Risk: store.RiskRead})
	huma.Register(a, op, func(ctx context.Context, in *delegationInput) (*delegationOutput, error) {
		zone, err := Zone.Get(ctx, svc.Store, in.ID)
		if err != nil {
			return nil, err
		}
		// A zone of another account is reported as not found.
		if err := api.AuthorizeRead(ctx, svc.Authorizer, zone.Meta); err != nil {
			return nil, err
		}
		return checkDelegation(ctx, zone)
	})
}
```

A list reads the store through `api.List`, which authorizes it:

```go
page, err := api.List(ctx, svc.Authorizer, svc.Store, store.Query{
	Kind: "dns.zone", Scope: &scope, Cursor: in.Cursor, Limit: in.Limit,
})
```

When a grant covers the whole scope listed (or every scope, when `Scope` is nil), the store's page is used as it is. A list of every scope by an actor whose grants cover only some, such as an account's owner, lists the scopes those grants cover, a reseller's customers' accounts included when the authorizer can list them (`auth.ScopeAuthorizer`, which `RoleAuthorizer` implements with an `Ownership` that is also an `auth.AccountLister`). The timeline and the audit log reach the same scopes. Otherwise the list falls back to the resources the actor holds grants on single resources for (`auth.ObjectAuthorizer`), so a collaborator granted one zone sees that zone. The query names those scopes or resources, so pages stay full. With none of these, the list answers `core.forbidden`. Each resource on the page is authorized again before it's returned. Anything else an operation does is checked the same way, with the permission it needs.

### Changes

An operation that changes something embeds `api.ChangeParams`, which adds the `dryRun` query parameter and the `Idempotency-Key` header every mutating operation accepts, and answers through `api.Submit`: 200 with the preview for a dry run, and otherwise 202 with the change set, whose `job` carries out the system changes. Before an operation reads anything for a change, it leaves the reading to the pipeline, which looks up the key first, or asks `Pipeline.Replay`: the generated updates, deletes and actions only parse the ID in their path, and undoing and applying a preview replay the key before they read the change set. An operation that builds its request from what is there, or checks against it first, answers through `api.SubmitFunc`, which runs the function that builds the request only when the key isn't a retry's (`api.Replayed`): turning a module on reads which modules it needs are off and refuses one that is on, uninstalling reads the installation the first uninstall removed, and removing an SSH key reads the user, and a retry gets the first change set from each. One whose answer holds more than the change set, such as turning a profile on with the modules it left out, or opening an account with its owner's sign-in link, asks `api.Replayed` itself and builds that answer around the first change set. A job's cancel and retry change no settings, so their `dryRun` checks the request and answers with the job, queuing or stopping nothing, as the inbox's dismissals do. Keyed requests like these that don't reach the pipeline claim their key before they read anything, through `api.Answers` (the queue's own keys for a retry), and keep their answer with it for a day, so a retry answers as the first request did whatever became of what it was about. So do the other calls that change something outside the pipeline, such as revoking a token, ending a session, switching a hook back on, safe mode and test messages, with `api.KeyedParams` for their `dryRun` and key and `api.Keyed` in extensions; the identity service runs a dry run's every check through `identity.WithDryRun` and changes, sends and records nothing but refusals. `TestEveryChangeTakesDryRunAndAKey` in `cmd/racksail` fails when a call that changes something takes neither, unless its table says why it can't: the steps of signing in, confirming it's you and setting up a way to sign in, answers that show a secret once, and calls that change nothing.

```go
var ErrBadZoneFile = i18n.Define("dns.bad_zone_file", http.StatusUnprocessableEntity, "The zone file can't be read: {reason}.")

type importInput struct {
	api.ChangeParams
	Body struct {
		Account store.ID `json:"account" doc:"The account the zone belongs to"`
		Name    string   `json:"name" doc:"The zone's domain name" example:"example.com"`
		File    string   `json:"file" doc:"The zone file, in the format of RFC 1035"`
	}
}

// In RegisterAPI:
op := huma.Operation{
	OperationID: "importDnsZone",
	Method:      http.MethodPost,
	Path:        api.Prefix + "/dns/zones/import",
	Summary:     "Import a zone file",
	Description: "Creates a zone and its records from a zone file, as one change you can preview and undo.",
	Tags:        []string{"DNS"},
	Security:    api.Protected,
}
api.Describe(&op, api.Info{
	Kind: "dns.zone", Operation: "import", Permission: "dns.zone.create", Risk: store.RiskLow,
	DryRun: true, Reversible: true,
})
huma.Register(a, op, func(ctx context.Context, in *importInput) (*api.ChangeSetOutput, error) {
	changes, err := zoneFileChanges(store.AccountScope(in.Body.Account), in.Body.Name, in.Body.File)
	if err != nil {
		return nil, ErrBadZoneFile.New("reason", err.Error())
	}
	return api.Submit(ctx, svc.Pipeline, in.ChangeParams, changeset.Request{
		Title: "Import " + in.Body.Name, Changes: changes,
	})
})
```

`api.Submit` fills in the signed-in actor, and has the pipeline ask a person in the panel to confirm it's them first when what the changes do needs it, as a new user or a user's new email address does (see [Sign-in and sessions](#sign-in-and-sessions)); the pipeline authorizes each change for it. The OpenAPI document is generated from the code and committed as `spec/openapi.json`. Change an operation, run `make gen`, and commit both. Every operation needs a summary and a description, and every parameter, every field of a request body, a kind's spec fields and an action's input among them, and every field of what it answers with a description, which a field takes from its `doc` tag: the API reference, the command line's help, the panel's forms and the assistant's tools are made of them, and `TestEveryOperationIsDescribed` in `cmd/racksail` fails, naming each one, when one is missing, a field of a schema among the document's components by that schema, so the answers of streams and the fields of bodies that aren't components are held to it too.

The core's operations that live outside `internal/api`, those of the extension system, the module manager, notifications and the catalog, register with `api.RegisterExtension` from `init` functions in their packages (`hooksapi`, `modulesapi`, `notifyapi`, `recipesapi`), since those import `api`; those that answer with Server-Sent Events go in `Extension.Streams`, which gives them what every stream of the API has. A module serves what an operation can't describe as `Extension.Routes` the same way, as the home module's OpenID Connect provider does under `/api/v1/home/oidc`, and lists in `Extension.CrossSite` those that other sites' pages post to signed in by what the request carries rather than the session, such as the provider's token endpoint, which apps in the browser call with their PKCE verifier; the panel's check against other sites' pages lets those through. `TestEveryPanelOperationIsAuthorized` in `cmd/racksail` builds the whole panel and calls every operation it serves without signing in and signed in without a grant: every one must answer as the authorizer would, forbidden or not found, unless the test's table says it only needs a sign-in, and an operation missing from the table fails it. Add a new operation to that table, with a body its handler takes. The operations generated for kinds are called for every kind the binary registers, a create with an empty spec where the kind's resources belong and the rest on a resource that doesn't exist; `TestEveryOperationIsAuthorized` in `internal/api` calls them on resources that exist, with a module's operation among the core's, and holds anything that answers without signing in to `api.PublicOperations`.

Every update or action is written only at the revision it was planned against, so two changes made at the same moment never undo each other silently. A request that names a revision fails with `core.conflict` when the resource changed since. One that names none asks for the change whatever is there, so when another change of the resource lands between its planning and its writes, `Engine.Submit` plans it again from what landed, three times at most, the way it would have been planned a moment later: it neither undoes the other change nor fails for it, unless changes keep landing first. Undoing and applying a preview plan once.

## Sign-in and sessions

`internal/auth` holds what every part needs to decide who may do what: actors, grants and roles, the permission names and the matrix, and `RoleAuthorizer`. A grant gives a role on a scope, optionally kept to one resource (`Object`), with named permissions for collaborators or special permissions for the other roles, and narrowed by `Limit` for API tokens. Special permissions (`core.impersonate`, `secrets.read`, `core.override`) are never matched by a pattern. What only grants on the whole server carry (`auth.ServerOnly`, such as `core.signin_policy.*`), and changing an account itself (`auth.AboveAccount`) on an account's grants, a grant elsewhere doesn't carry even by name: `Grant.Validate` refuses to name it, the authorizer doesn't count it, and `CanGrant` doesn't let such a grant pass it on. `auth.GrantChecker` decides whether someone may give a grant: only when they could use every permission of it themselves there, which the identity service checks for users and the account validator for accounts opened by resellers. `TestEveryOperationIsInThePermissionMatrix` builds the whole binary's API and fails when an operation names no permission and isn't listed in `api.PublicOperations` or `api.SignedInOperations` with a reason. The matrix counts only where each permission is checked: a kind's levels for its operations, and the levels `RegisterPermission` was given for the rest, such as the server for `core.metrics.read`, which grants on a reseller or an account never reach.

`internal/auth/identity` is the identity service (see its package documentation). Users are `core.user` resources (`identity.UserKind`): username, name, email, language, grants, allowed addresses, SSH keys and whether they're turned off, owned by the server, a reseller or an account, and changed only through the change pipeline, so every change of a user has a preview, hooks at `core.user.*`, rules, history, backups and undo. Its validator keeps grants inside where the user belongs and lets nobody give or take a grant they couldn't use, nobody turn themselves off, and the server keep an admin who can sign in; its reconciler signs out a user who is turned off, removes everything of a user who is deleted, alerts the person about SSH keys someone added, and keeps the user's status, how they sign in, current. Everyone may read their own user and take the `update_profile`, `add_ssh_key` and `remove_ssh_key` actions on it (`auth.SelfPermissions`, `auth.SelfAllowed`), which the `/me` operations submit for them; an API token narrowed to permissions that leave users out, or to some accounts (`Actor.Limit`, `Actor.Accounts`), gets no more of its own user than its grants give, and `Service.ReadOwn` holds the `/me` reads to that too. A change of one's own username, email address, allowed addresses or SSH keys is refused unless it comes from one's own session in the panel, not a token and not someone viewing the panel as one (`ownSignIn`), since each could become a way in that outlasts them. How someone signs in is their credentials, kept apart in the service's own tables (migrations under `identity`, with an in-memory twin) and written column by column, never part of a change set: the password hash, second steps, failed sign-ins and lockout, sessions, devices, API tokens, passkeys, recovery codes, sign-in links and links to outside identities.

The service implements `auth.Authenticator`: a request carries a session cookie (`racksail_session`, `HttpOnly`, `SameSite=Strict`, `Secure` behind HTTPS) or an API token in `Authorization: Bearer`, and becomes an `auth.Actor` with the person's grants, a token's narrowed to what it says, and the names the audit log shows: a token's person (`UserName`) and whoever is viewing the panel as someone (`ImpersonatorName`). The secrets of sessions, trusted browsers, tokens and sign-in links are 256-bit values kept as SHA-256 hashes, and so is the setup code, of about 98 bits; recovery codes, of about 49, are kept as HMAC-SHA-256 with a key of the user's in the secrets store (`auth.KeyedCodeHash`), so the database alone can't be guessed against. A session gets a new secret on every sign-in, step-up and change of impersonation, and when its person's grants change (`Session.GrantsHash`), which `api.Server.Handler` sets as the cookie of the answer. After a change of grants, the one before keeps working for 30 seconds (`rotationGrace`) for requests already on their way; after a step-up it stops at once, so a copy of the old cookie gains nothing. `Store.RotateSession` writes a new secret only over the one it replaces, so of requests racing to rotate a session one wins and the others go on with the secret before, and recording a session's use (`Store.TouchSession`) writes nothing but when and from where. `api.Server.Handler` also works out the client's address (believing `X-Forwarded-For` only on a request that came in on the panel's edge-facing Unix socket, `/run/racksail/panel.sock`, which the edge proxies through and account sandboxes can't reach, and from loopback only in development, where the edge runs in the same process) and the browser's origin for passkeys.

Two middlewares keep sessions honest. `gate` keeps a session whose person must first set up a second step or choose a password (`Actor.Pending`) to the operations that let them, and asks for a recent confirmation (`identity.Service.RequireStepUp`, within the sign-in policy's minutes) before operations marked `Info.StepUp` and critical changes. Only a preview spares the confirmation: a request for a dry run of an operation that takes `dryRun` (`Info.DryRun`), read the same way by Huma and by `url.Values` (`previewOnly`); other operations ignore the parameter and go ahead, so it never spares them. Opening an account with an owner asks for it too, as adding a user does. Changes are also judged by what they do, however they're sent: `api.Submit`, which every operation that changes something answers through, modules' and the extension system's included, or `api.SubmitAs` for a change made as an actor built from the signed-in one, as the person's own notification preferences are, and the operations that apply a preview and undo a change set give the pipeline `confirmPlan` (in `security.go`) as their `Confirm`, which it asks about the change set as planned, just before writing it. A critical change set needs a recent confirmation, and so does every change of a kind with `Confirm` but its low-risk actions, and anything that gives a user another username or email address than the one it was planned from (`identity.SignInMatchChanged`), their own or someone else's, since a provider that matches people by either the first time they sign in could make it a way in. Addresses are compared trimmed and in lowercase (`identity.NormalizeEmail`), as the users' email index keeps them and outside sign-in looks them up, not with Unicode's case folding, which would count an address with a long s as the same. What hooks added is judged with the rest, an undo by the changes it makes, of which one that puts back exactly what an action did counts as that action (`revertsOnly`), so undoing a new name asks no more than giving it did, and whoever makes the change needs no permission to read what it changes for it to be judged. The pipeline writes the change set only at the revisions it was planned against, so a change landing after the judgment has the request planned and judged again from what landed, or the apply of a preview fail with `core.conflict`, rather than make a new name put back an old address. Operations marked `Info.Session`, which are signing in and changing how the caller signs in, refuse API tokens with `auth.panel_only`; the service refuses them itself as well (`requirePerson`). The racksail command leaves these out. Cross-site requests that change something are refused (`http.CrossOriginProtection`), and API answers carry a Content Security Policy that loads nothing.

Sign-in steps live in `signin.go`, `passkeys.go` (WebAuthn through `go-webauthn`, with the relying party worked out from the origin the panel was opened at), `totp.go` in `internal/auth`, and `providers.go`, which reaches outside identity providers and add-ons' second steps through the `auth.provider` and `auth.mfa` provide points; `auth.login.validate` lets policies refuse a sign-in. A provider whose `Open` returns an `auth.Caller` rather than the capability's interface, as an add-on's does, is reached through `auth.RemoteIdentityProvider` and `auth.RemoteMFAMethod`, which speak the methods of `internal/auth/remote.go`; the official LDAP and OpenID Connect add-ons in `addons/` answer them. An outside identity signs in as the user it is linked to, or matches one the first time by username or email, never a user with a grant on the whole server; people link identities themselves from their security settings (`LinkMine`, `BeginLinkMine`). Per-address attempt limits (`limits.go`) and per-user lockouts slow down guessing, both saying how long to wait in `retryAfter`, which answers carry as `Retry-After`, and a wrong password for a name nobody has, or for someone without a password, takes as long as checking one (`auth.WasteTime`); `Store.RecordFailure` counts failures in one write, so attempts at the same moment each count, and failures at outside directories count the same. The sign-in policy (`core.signin_policy`, a singleton) and providers (`core.signin_provider`) are kinds whose reconcilers hand the service the current settings. A provider names what an add-on or a module provides at `auth.provider` or `auth.mfa`: its reconciler, the service's own (`Service.ProviderReconciler`), refuses one that names anything else in the change pipeline, where the context carries who makes the change (`auth.provider_missing`, pointing at `spec.provider`), and outside it marks one whose provider went, as when its add-on was removed, degraded with the same code; the service's `Run` has every provider reconciled again when what add-ons provide changes, since add-ons attach theirs as they're reconciled, after the panel starts. Security alerts go to the channel each person chooses (`alerts.go`), of the notification channel types registered with `notify.RegisterType` and those `provide.notifier` add-ons offer, built with the notification service's client and mail relay (`Options.Channels`). A person's channel settings are kept encrypted whole, so their secret settings hold the values themselves and never name one of the panel's secrets. A sign-in through a provider's own page keeps the browser's trusted-device cookie from its start, on the panel's own page, since the cookie is `SameSite=Strict` and the way back from the provider's site doesn't carry it.

The first admin comes from `bootstrap.json`, which the installer leaves with the answers' account, or from a one-time setup code `racksail panel` prints and keeps in `state/setup-code` for the console until someone uses it, when the service removes it (`Options.SetupFile`; `cmd/racksail/bootstrap.go`). Either way the admin is added through the change pipeline, as the panel itself holding the first admin's grants, after their password hash is kept: credentials of a user whose resource never came are removed an hour later. `racksail dev` signs requests without credentials in as its developer through `identity.DevAuthenticator`, recording each with the address it came from and the surface it came through (`auth.SourceOf`: the panel's pages, which say where their requests come from in `Sec-Fetch-Site`, the racksail command by its User-Agent, or any other program as the API); `dev --sign-in` behaves as a server does.

Opening an account with an owner (`openCoreAccount`) is one change set with both, so a taken username leaves no account behind; the owner then gets a sign-in link, which only that answer shows. A retry with the first request's `Idempotency-Key` answers with the same account and owner and makes no other link, which would stop the first one working; when the first answer got lost, `issueSignInLink` makes another. People who may help a user back in set a password for them, or ask them to choose a new one, with `setUserPassword`, which isn't a change of the user's settings.

Impersonation (`impersonate.go`) starts a session of the viewed user marked with who is viewing; everything done in it is recorded with both, it lasts an hour at most, and what the user signs in with is out of its reach (`auth.ErrImpersonating`), their sessions, trusted browsers, passkeys' names and where their alerts go included, as is helping others back in. The identity screens leave out what would change any of it while someone views the panel as the person (`useViewing` in `ui/src/app/identity/session.tsx`), rather than offer what is refused. Accounts are the `core.account` kind in `internal/auth/account`: its reconciler makes the Linux user and group, the home and the slice through typed agent operations, and `account.Ownership` tells the authorizer which reseller each account belongs to, including accounts a reseller is opening that the store doesn't have yet (`Ownership.Expect`).

## Themes

The server's theme and each reseller's are `core.theme` resources (`internal/theme/themes`), one at the server and at most one per reseller, changed through the pipeline like any other. Their spec is the theme, as the JSON of its `theme.yaml`, the files it refers to by the SHA-256 of their contents, a brand name and, for the server's alone, the admin's custom CSS. The kind's validator checks the theme as `theme.Parse` does, every file it refers to named once and no other, and custom CSS with `theme.CheckCustomCSS`; the service's validate hooks at `core.theme.create.validate` and `core.theme.update.validate` (`Service.Hooks`) check the files themselves, that the panel has them and that they are what their names say, with `theme.CheckPackage`, so a theme can't name a file uploaded as something else. `POST /api/v1/themes/packages` takes a package's zip archive from whoever may change the owner's theme (`?owner=` the server or `reseller:<id>`, `core.theme.update`), reads it with `theme.ReadArchive`, keeps its files (`themes.Files`, in `theme_files`) and answers with what the resource takes; with `dryRun` it only checks the package. The files are served at `/api/v1/themes/<id>/files/<path>` to anyone signed in, and without signing in wherever a sign-in screen wears the theme (`shownAt`): the server's at every host name, a reseller's at the reseller's panel host name. The server's custom CSS, wrapped by `theme.WrapCustomCSS`, is served at `/api/v1/themes/custom.css` to everyone, since it goes with the server's theme, which every sign-in screen wears; templates are for what the panel renders itself and aren't served. Both answer with an ETag, which the browser asks about again each time. `GET /api/v1/session` names the server's theme, and the reseller's for the reseller's own people and the people of their customers' accounts (`sessionTheme`), with where their files are, the brand name, the reseller's over the server's, and where the custom CSS is, a URL that changes with the theme's revision. `Service.Run` marks the files the themes use as used, daily, and forgets the files no theme has used for 30 days (`themes.Keep`), so undoing a change in that time still finds them. Resellers are the hosting module's (`hosting.reseller`); without it, nothing belongs to one through the pipeline, so resellers' themes wait for it too. What the panel renders for an owner's people, emails and the pages visitors of hosted sites see, wears the owner's theme: `Service.Package` gives the reseller's, the server's for a reseller without one, or Racksail's, with the files its templates use, and modules reach it as `svc.Themes`. A notification names whose theme dresses its email in `notify.Message.Theme`, with `Brand` for the name it comes from and `ReplyTo`, as the hosting module's customer emails do, and the core gives notifications the themes as `notify.Options.Theme` and `ThemeOf`.

## The web UI

The UI lives in `ui/`: React 19, TypeScript, Vite, TanStack Router and Query, Tailwind CSS v4 and shadcn/ui on Radix. `npm run build` writes it to `internal/webui/dist/app`, which the binary embeds.

- `src/app/` is the shell: providers, the router, the frame with the icon rail and top bar, the home screen and error screens (`errors.tsx`; every route catches what its screen throws, so a screen that fails shows what went wrong in the shell, with Try again and the technical details folded away), the change tracker (`changes/`), page titles (`page-title.tsx`) and the general preferences (`general.tsx`). `src/app/screens/` holds the panel's own screens, which load when they're first shown: the generic screens of every kind (`resources/`), the jobs, events, changes and search screens, and the attention inbox.
  - `identity/` is signing in and everything about people: the sign-in screens, the first admin's setup and sign-in links (`sign-in.tsx`), what someone must do before the panel opens (`pending.tsx`), confirming it's you (`step-up.tsx`, whose `guard` asks and runs an action again, and which also asks when any change fails with `auth.step_up_required`), the impersonation banner, the user menu and the command bar's entries for people and access (`commands.tsx`, whose additions open a screen's form with `?new=1`, `asked.ts`), and the screens under `account/` (your profile, security, sessions, tokens and SSH keys) and `people/` (users, roles, accounts, the audit log and the sign-in settings). `app.tsx` shows the sign-in screens instead of the shell when the session answers 401, and reads the session again when any request finds the person signed out. Its messages are in `identity/messages/`, loaded with its screens rather than with the shell, except the few the shell shows itself and the entries of the settings index and the command bar, which are in the screens' catalog.
- `src/design/` holds `theme.css` (generated by `racksail theme css`), `globals.css`, which maps the tokens onto Tailwind and shadcn names, `tokens.ts`, the theme engine and the components.
  - `theme/` is the browser's half of `internal/theme`: the same checks, CSS renderer and layering, driven by `themes.json` (generated by `racksail theme spec`), whose rules and rendered layers the tests compare against. `provider.tsx` applies the server and reseller themes as a style element and personal preferences as attributes on the root element.
  - `components/ui/` are the shadcn/ui primitives on Radix; next to them are the data table, charts on uPlot, the CodeMirror editor, the xterm.js terminal, the change preview, the jobs drawer and the form generated from a JSON Schema.
- `src/lib/` holds the API client (`api/schema.d.ts` is generated from `spec/openapi.json` by `npm run gen:api`), live data, i18n and helpers.
  - `api/operations.ts` has the calls the shell and several screens share, those of the jobs, the event timeline and the session, on the same `openapi-fetch` client, so the generated types check them; the paths of their live streams are checked against the document's too. Every operation the UI calls is in `spec/openapi.json`; the UI declares none of its own.
  - `live.tsx` keeps TanStack Query data current over Server-Sent Events, one connection per stream. A reconnect can't resume where the stream left off, so after one, and on a `resync` event, live queries load again. Data the panel answers 404 for isn't streamed.
  - `i18n.tsx` loads the shell's and each module's messages per locale; `pseudo.ts` makes the en-XA and ar-XB pseudo-locales, and `src/test/pseudo.ts` finds text that skipped the catalogs.
- `src/modules/registry.ts` lists every module with a lazy import of its entry file, `src/modules/<id>/index.ts`, which the shell loads before it renders. An entry is a `ModuleStart` (see `src/modules/types.ts`) with only what the first screen shows of the module: its name, and optionally navigation entries, routes, so a link to any of its screens opens, and home cards. Its `rest` loads the rest of it, `src/modules/<id>/rest.ts`, a `ModuleRest`: the module's description and icon, and optionally settings pages and command-bar actions, and what it adds to other screens: tabs on kinds' detail screens, actions on inbox items, sections of settings pages, commands for the resource on screen, hints for the assistant and overlays (see [What modules add to other screens](#what-modules-add-to-other-screens)). Screens, cards and pages are loaded the first time they're shown.
- The shell loads the rests of the modules that are on once the first screen has rendered, when the browser is first idle, and straight away when something needs them sooner (`createModuleRests` in `app/module-rests.ts`, which `ModulesProvider` in `app/modules.tsx` keeps). Until then it knows each module by its entry alone (`ShellModule`), and whatever shows what modules add waits for them: every route but the home screen's loads them before it renders (`waitForRests` in `app/router.tsx`), so a link to a module's screen, a settings page, a resource's page or the search shows what every module adds there, and the command bar, the shortcuts' help, the home screen's cards and quick actions and the inbox's items show once they have (`useRestsReady`), the inbox with its skeleton meanwhile. An entry that is a `ModuleUI`, with everything in `index.ts` and no `rest`, still works, at the cost of loading all of it before the first screen.

```ts
// src/modules/web/index.ts
import { Globe } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "web",
  name: m("web.name"),
  nav: [{ id: "sites", label: m("web.nav.sites"), icon: Globe, to: "/sites", permission: "web.site.read" }],
  routes: [
    { path: "/sites", title: m("web.sites.title"), screen: () => import("./screens/sites") },
    { path: "/sites/$siteId", title: m("web.site.title"), screen: () => import("./screens/site") },
  ],
  homeCards: [{ id: "traffic", title: m("web.cards.traffic"), card: () => import("./cards/traffic"), size: "medium" }],
  rest: () => import("./rest"),
});
```

```ts
// src/modules/web/rest.ts
import { Globe, Plus } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineRest } from "../types";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";

const m = messageIds<typeof entry & typeof messages>();

export default defineRest({
  description: m("web.description"),
  icon: Globe,
  settings: [{ id: "php", title: m("web.settings.php"), page: () => import("./settings/php") }],
  commands: [
    {
      id: "new-site",
      label: m("web.commands.newSite"),
      icon: Plus,
      keywords: ["website", "domain"],
      permission: "web.site.create",
      run: ({ navigate }) => navigate("/web/sites?new=1"),
    },
  ],
});
```

Navigation entries and routes use paths relative to the module, so `/sites` is `/web/sites`; settings pages are mounted at `/settings/<module id>/<page id>`, and commands navigate to full paths. Every lazily imported file default-exports its component. What the entry imports loads before the first screen, so it imports only what it names, such as the rail's icons, and leaves the rest, with whatever only the rest needs, to `rest.ts`; `src/modules/registry.test.ts` checks that the entry's catalog holds the words of what the entry names, and only those.

Each module's messages live in `src/modules/<id>/messages/en.json`, the words of what its entry names, which load before the first screen, and `src/modules/<id>/messages/rest/en.json`, the words of what its rest names, which `loadRestMessages` loads with the rests; their ids start with the module's id (or `error.<id>.` for its error codes), and `messageIds` turns a catalog's ids into typed descriptors. Many words that only one of a module's screens shows can have a catalog of their own that loads with that screen, which keeps the shell within its budget: the builder's words for every PHP extension and build option are in `src/modules/builder/options/messages/`, which its build form loads (`options.ts`), and no id is in both. A module can also keep the words of its screens in `src/modules/<id>/screens/messages/`, loaded with the first of them, as web hosting (`catalog.tsx`), the builder (`catalog.tsx`, whose `withBuilderMessages` wraps each screen, settings page and tab) and the network module (`i18n.tsx`, whose `withNetworkMessages` does the same, and whose `NetworkWords` gives the countdown in front of every screen its words once a change waits) do, and its error codes' messages in `src/modules/<id>/messages/errors/`, which `loadMessages` loads only for other languages and the pseudo-locales, as the panel's own other errors: the panel's answers explain errors in English, which `problemMessage` shows when the catalogs have no message for a code. Databases keeps only what the shell shows before its screens in its first two catalogs, its entry's and its rest's (its name, its rail, command bar and inbox entries, its home card and its kinds' words), its error codes' messages in `messages/errors/` as the builder does, and the words of its screens in a third, `src/modules/databases/messages/screens/en.json`, one file per language like the others, which its screens load the first time one of them shows; the translations page and the catalog tests read all of them, and the module's tests check that no id is in the screens' catalog and another. Containers keeps its catalogs the same way, with a fourth, `src/modules/containers/messages/card/`, the words of its home card, which load with the card (`i18n.tsx`). The shell's own messages are in `src/app/messages/en.json`, with those of the core's own error codes, which explain what the shell finds itself, such as a proxy's answer that isn't the panel's. The design system's parts that show only on screens, change previews, forms, tables, charts, the code editor, the terminal and job logs, bring their words themselves, from `src/design/messages/en.json`: `design/words.tsx` has their descriptors (`designWords`) and `useDesignIntl`, which those parts format with, the person's messages with these English words beneath them, and `loadMessages` loads that catalog's translations, and its English for the pseudo-locales, with the shell's, so the first screen downloads none of them. The panel's other error codes have theirs in `src/app/messages/errors/en.json`, which only other languages load: the panel's answers explain errors in English themselves, and `problemMessage` shows that text when the catalogs have no message for the code, so the first screen downloads none of them. The panel's own screens have a catalog of their own, `src/app/screens/messages/en.json`, with the words of the settings screens, the theme editor, the shortcuts' help and the command bar, its entries for people and your own account included, which `ScreenMessages` (`screens/catalog.tsx`) loads the first time a screen needs it and shows beside the shell's, so the shell stays within its budget: `screen()` wraps a route's lazy screen in it, and `ScreenOutlet` does the same for every route below one. The attention inbox, which the home screen shows first, has a small catalog of its own in `screens/inbox/messages/`. The words of the core's kinds are in one of their own, `screens/kinds/messages/`, which loads with the screens' catalog, and which the inbox and the home screen's quick actions load alone (`catalog="kinds"`) when they name one of the core's kinds, so the home screen stays light. With `optional`, `ScreenMessages` shows its fallback rather than fail when a catalog can't load. No id is in two of these catalogs, which a test checks.

Before the shell, the app reads `GET /api/v1/session`: who is signed in, with their profile's language, their permission patterns (as roles grant them, such as `*` or `*.read`), each module's state and the person's preferences, which it keeps with `PUT /api/v1/session/preferences` when they change. Display and general preferences are one document, which the person's other browsers change too, so a change reads what the account keeps again and sends it with only what the change changed (`changedPreferences` in `app.tsx`): what another browser chose since stays, and so does a value this browser can't show, such as a time zone it doesn't know. Saves wait for each other. The UI also applies the server's and reseller's themes, with where their package files are served, the brand name and the custom CSS URL, when the session names them (see [Themes](#themes)). `src/lib/api/session.ts` has the document's shape. A panel that answers 404 runs the UI without a session, with every module on and nothing hidden for lack of a permission; the server checks every request either way.

`npm run build` holds the first screen to its bundle budget (`scripts/bundle-budget.mjs`): what the browser loads before it can show the panel, which is the entry chunk with everything it imports and its styles, each module's entry file with the English messages of what it names, and the theme engine, and what the home screen then loads, the attention inbox with its words, the words of the core's kinds and the quick actions, has to stay under 250 KB compressed. The browser suite checks the same of a running panel (`test/e2e/specs/budget.spec.ts`). The build puts what the shell loads before it renders in as few files as it can, since small files compress poorly on their own: the entry chunk holds everything the entry imports, every module's entry file is in one file with what only they use, and their English messages are in another (`vite.config.ts`). The modules' rests load after it, each in a file of its own, as screens do, and so do their English messages, so the rests of modules that are off never load. Screens, the command bar, the jobs drawer, the shortcuts' help, the navigation and assistant sheets of phones, what the assistant's dock holds, toasts, pseudo-locales and what add-ons add load when they're first needed. So do the menus of the top bar and the inbox: a `DeferredMenu` (`design/components/ui/deferred-menu.tsx`) is a plain button that looks like the menu's until it's pressed, and its entries are data, so the dropdown menu's code loads when the browser is first idle, or once the button is pointed at, focused or pressed, and a press opens the menu as soon as it has. Popovers, tooltips and dropdown menus are in files of their own (`popover.tsx`, `tooltip.tsx` and `menu.tsx`, which `overlay.tsx` gathers), so the shell imports only the tooltips it shows.

Components take colors, spacing, radii and type only from tokens. Tailwind's default palette and type scale are removed, and `scripts/check-tokens.mjs`, part of `npm run lint`, reports hard-coded colors and text sizes off the scale. Tests use Vitest and Testing Library; `src/app/app.test.tsx` shows how to render the shell or a module's contributions against a fake API, and runs the shell's screens under the pseudo-locale to catch text that skipped the catalogs.

### What modules add to other screens

A module adds to screens that aren't its own, another module's or the panel's, without touching their files, as the files module could add to the web module's sites, from its rest:

```ts
export default defineRest({
  description: m("files.description"),
  icon: FolderOpen,
  tabs: [
    { id: "files", kinds: ["web.site"], title: m("files.tabs.files"), tab: () => import("./tabs/site-files") },
  ],
  resourceCommands: [
    {
      id: "browse",
      kinds: ["web.site", "containers.app"],
      label: m("files.commands.browse"),
      icon: FolderOpen,
      permission: "files.access",
      run: ({ navigate, resource }) => navigate(`/files/browse?owner=${resource.id}`),
    },
  ],
  settingsSections: [
    { id: "uploads", page: "web/php", title: m("files.settings.uploads"), section: () => import("./settings/uploads") },
  ],
  inbox: [
    {
      source: "security",
      codes: ["web_shell_found"],
      actions: (item) => [
        { id: "show", label: m("files.inbox.show"), run: ({ navigate }) => navigate(`/files/browse?item=${item.id}`) },
      ],
    },
  ],
  assistantHints: [
    { id: "site-files", kind: "web.site", description: m("files.hints.siteFiles"), examples: [m("files.hints.changed")] },
  ],
});
```

- `tabs` go on the detail screens of the kinds named, or of every kind with `"*"`, after the screen's own tabs and before add-ons'; each gets the resource and its kind (`ResourceContext`). The generic detail screen shows them, and a module's own detail screen shows those other modules add to its kinds with `useDetailTabs` and `DetailTabContent` (`src/app/contributions.tsx`).
- `resourceCommands` join the command bar's group for the resource on screen, with the resource's title as `{name}` in their label. Generic screens say what they show themselves; a module's own screens call `useShowOnScreen({ kind, resource })`, which the assistant's hints follow too.
- `settingsSections` go at the end of a settings page: a module's, as `"<module id>/<page id>"`, which the router adds them after, or one of the panel's own (`panelSettingsPages`: general, appearance, notifications, modules, rules and updates), which render `<SettingsSections page="..." />` themselves.
- `inbox` adds actions to the attention inbox's items, by their source, the module's own when left out, `"core"` for the panel's or `"*"` for every source, and by their codes, `"*"` for every code. They come after the actions the panel's API gives the item.
- `assistantHints` say what a kind or one of its actions is for, in the person's language, with requests they might make; the assistant's panel gets those of what is on screen as `AssistantPanelProps.hints`: hints about the kind shown, whichever module gives them, and hints without a kind from the module whose screens these are. The server's own `HintProvider` describes the tools to the model; these are what the panel offers people to ask.
- `overlays` show in front of every screen while the module is on, for those with the permission, such as the network module's countdown to keep a network change, which has to be seen wherever the change was made. The shell renders them (`ModuleOverlays`, `app/overlays.tsx`) after the first screen, each lazily and showing nothing while it loads or when it fails, so an overlay is a small watch that loads more only once it has something to show.

Everything a module adds loads the first time it shows, inside a boundary of its own (`Contribution`), so one that fails says so in its place, with Try again, which loads it afresh even when its file didn't arrive, rather than take the screen down with it. Only modules that are on add anything, and an entry with a `permission` shows only to people who have it. `src/app/contributions.test.tsx` renders each of them in the shell.

### The panel's own screens

Every kind whose UI hints don't hide it gets generic screens at `/<module>/<plural>`, the path of its API: the list (`screens/resources/list.tsx`), with the columns its hints name, filters, sorting, saved views, which each browser keeps for itself (`viewsKey` in the data table's `model.ts`), and bulk delete and actions, those that take input with the same input for each; `new` and `<id>/edit`, with the form generated from the kind's spec schema and hints, an owner for kinds that belong to accounts or resellers, and labels; and `<id>`, with its settings, details, status and conditions, the history of its settings with what each version changed and undo, its events and its actions, which `?action=<name>` (or `delete`) also opens, as the command bar does. The owner is chosen from the resources of `core.account` or `core.reseller`, or a module's kind of that name, and a kind whose resources own themselves, as accounts do, gets its new resource's ID chosen by the form (`ids.ts`) and given as its owner too. A field with the resource widget lists the resources of the kind its hint names (`FieldHint.Kind`), or takes an ID when it names none. `<id>/edit` makes the change against the settings, labels and revision it opened with, so the panel refuses it with `core.conflict` when someone else changed the resource meanwhile rather than quietly undo their change; the form says what they changed, from the live resource or the refusal, and offers to start again from the latest settings. A module's own routes are static, so they win over the generic ones where they name the same path, and a module without a first screen of its own gets the list of its kinds at `/<module>`. A kind's words are in its module's catalogs, or `screens/kinds/messages/` for the core's kinds, under `<module>.kinds.<name>.`: `title` and `plural` for headings, `noun` and `nouns` inside sentences, `description`, `fields.<path>`, `status.<path>`, `values.<path>.<value>` for a field's choices, `groups.<name>`, and `actions.<name>.title` and `.description`. The panel's English is the fallback, so a kind without them still reads well in English.

`/jobs` and `/jobs/<id>` list jobs and show one with its whole log, live while it runs; `/events` is the timeline, with its filters in the address; `/changes` and `/changes/<id>` list change sets, previews that weren't applied included, and show one with undo; `/search` finds resources of every kind (`GET /api/v1/search`); `/resources` lists every kind by module. Screens name their page in the breadcrumb and the browser tab with `staticData.title`, or with `usePageTitle` (`page-title.tsx`) when the name is data, such as a resource's.

Every change a screen makes goes through `ChangeDialog` and `useChangeFlow` (`screens/changes/`): a dry run for the preview, then apply. A preview applies by its ID (`POST /api/v1/changesets/{id}/apply`) unless the change carries secret values, which previews don't keep, and is then sent again; when the change would now do something else, the API answers `changeset.preview_stale` and the dialog shows the fresh preview instead. `apply` never fails: it resolves with the state it left the flow in. A change the toasts follow closes the dialog once it's applied; one someone waits for, an action on one resource that answers when it's done, stays in the dialog with its progress, log and result, and undoing it from there leaves the toast that would offer the same out. The changes screen applies a preview kept from before through the same flow, without the request that made it: a stale one opens the dialog on the fresh preview, and one that carried secret values says it can't be applied and links to the form that makes the change again. Applied change sets go to the change tracker (`changes/tracker.tsx`, with the code that follows them in `changes/follow.ts`, which loads with the first change), which follows their job, shows its progress and outcome in a toast with **Undo**, and loads the resources and change sets they touched again. Undo, there and on every screen, is only offered to those who may do what it takes (`undoPermissions`): deleting what the change created, putting back the settings it changed and creating again what it deleted. An undo is previewed first: one that deletes something, is risky, has conflicting contributions or replaces what changed since (`changedSince`) shows its preview to apply; any other is applied at once. The command bar offers to undo the last change made in the tab.

The command bar adds to the shell's navigation and module commands: resources found by the search once typing settles, every kind's list, a new resource of every kind the person may create (from the operations catalog, `GET /api/v1/operations`), leaving out kinds of modules that are off and those the entries for people and access stand for (`peopleKinds` in `identity/commands.tsx`), which offer their own screens instead, the actions of the resource on screen, what was opened recently (kept in the browser, which the general settings can turn off) and undo. The home screen's quick actions offer new resources the same way after the modules' own commands, for kinds whose module offers no commands (`screens/resources/quick.tsx`). The general settings (`general.tsx`) keep the person's time zone, clock, single-key shortcuts and whether recent items are remembered; like the display preferences, they're kept in the browser and with the account, whose preferences replace the browser's once the session arrives, so they follow the person to every browser they sign in on. What was opened recently stays in each browser. The panel's language is the one chosen in the browser, which the general settings set and saving the profile clears, or else the profile's (`user.locale` in the session), or else the best match for the browser's languages.

## Generated files

| File | Generated by | Checked by |
|---|---|---|
| `spec/openapi.json` | `racksail openapi` | `TestOpenAPIMatchesTheCommittedDocuments` |
| `spec/agent-protocol.json` | `racksail openapi --agent` | the same test |
| `spec/addon-protocol.json` | `racksail openapi --addon` | the same test |
| `ui/src/design/theme.css` | `racksail theme css` | `TestThemeCSSMatchesTheUI` |
| `ui/src/design/themes.json` | `racksail theme spec` | `TestUISpecMatchesTheUI` |
| `catalog/themes/<id>/theme.yaml` | `racksail theme export <id>` for each built-in theme | `TestCatalogThemesMatchTheBuiltins` |
| `brand/logo/`, `brand/icons/`, `brand/terminal/`, the icons in `ui/public/`, `docs/site/src/assets/mark-*.svg` and `docs/site/public/favicon.svg` | `go run ./brand/gen` | `TestGeneratedFilesAreCurrent` in `brand/gen` |
| `ui/src/design/brand.ts`, `internal/theme/mark_grid.go` | `go run ./brand/gen` | the same test |
| `ui/src/lib/api/schema.d.ts` | `npm run gen:api` | `npm run check:api`, part of `make check` |

`make gen` regenerates all of them.
