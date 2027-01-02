# Conventions

How we write code, tests and docs in this repository, and what "done" means.

## Repository layout

```
cmd/racksail/            the single binary and its roles
internal/                the core (not importable from outside the module)
  api/                   API server, middleware, errors, OpenAPI export, SSE
  agent/                 agent server and the typed operation allowlist
  auth/                  users, accounts, roles, sessions, passkeys, TOTP, tokens
  capabilities/          what modules provide each other, and the registry that answers for them
  changeset/             change sets: diff, plan, preview, apply, undo
  cli/                   client commands built from the API document, profiles, output
  config/                racksail.toml and runtime settings
  edge/                  embedded Caddy and Racksail's Caddy modules
  events/                event bus, timeline, audit log, webhooks
  help/                  search of the documentation the panel carries
  hooks/                 hook pipeline, permissions, CEL rules, add-on runtime
  hugepages/             runs the binary without transparent huge pages
  i18n/                  server-side messages and error codes
  inbox/                 attention inbox: its sources and dismissals
  installer/             install engine, terminal UI, browser mode, answers file
  jobs/                  job queue with progress and logs
  lazyregexp/            regular expressions compiled the first time they're used
  logspace/              how much of the disk logs strangers make grow may take
  modules/               module manager, manifests, lifecycle, registry
  notify/                notification channels
  ownca/                 the server's own certificate authority, for private names
  power/                 restarting the server and shutting it down from the panel
  recipes/               recipe engine and catalog client
  reconcile/             reconciler framework
  secrets/               secret storage
  semver/                the versions of releases and their order
  shellhost/             the shells of accounts and people's programs, each in its sandbox
  stick/                 the panel's side of a server that runs from a USB stick
  store/                 resource store, migrations, TypeIDs
  system/                system adapter interfaces
    linux/               real implementations (build tag linux)
    sim/                 simulated server for development and tests
  theme/                 theme validation, contrast checks, layering
  updates/               self-update and release channels
  usb/                   running from a USB stick: the stick, its images and settings, starting
  vendorkey/             the keys vendors sign with, pinned by their fingerprints
  webterm/               what the panel's terminals share: tickets and the WebSocket
  webui/                 embedded UI assets
modules/<id>/            one Go package per module
modules/all/             imports every module
ui/                      the web UI (React, TypeScript)
  src/app/               shell, routing, layout, command bar, assistant dock slot
  src/design/            tokens, themes, components
  src/lib/               generated API client, live data, i18n, forms
  src/modules/<id>/      each module's screens, messages and registry entry
sdk/go, sdk/ts, sdk/python   add-on SDKs
addons/                  the official catalog's add-ons, such as LDAP and OIDC sign-in (a Go module)
integrations/            what other software installs to work with Racksail, such as FOSSBilling's server manager (PHP)
spec/                    openapi.json, addon-protocol.json, agent-protocol.json, kinds.json, schemas/
catalog/                 the official catalog (recipes, templates, models, themes)
docs/                    the documentation's license, and tests that keep the docs, the community files and the READMEs true to the code
  architecture/          how Racksail is built, and the tests that run its examples
  site/                  the documentation website
brand/                   logo files and brand assets
iso/                     live-build configuration and boot branding
  usb/                   the image a server runs from a USB stick
packaging/               systemd units, install script, cloud images
test/                    end-to-end harness and fixtures
```

## Go

- `gofmt`, `go vet` and `staticcheck` clean. No CGO.
- Linux-only code lives in `internal/system/linux` or behind a `linux` build tag. Everything must also build for darwin so development works on any machine. `make check` builds for darwin, linux/amd64 and linux/arm64.
- Wrap errors with `%w` and context. API errors carry a stable `code` (for example `web.domain_taken`) that the UI translates.
- `context.Context` is the first argument of anything that does I/O.
- No global state other than registries populated in `init()`.
- Never log secrets, tokens, passwords or private keys.
- External programs run only through agent operations, with argument vectors. Never `sh -c`, never string concatenation of commands. The two exceptions are the builder's build script and the assistant's optional shell tool, which security.md's rule 2 describes and decision L5 holds for the maintainers' approval.
- Render and apply are separate. Rendering (config files, units, rulesets) is pure and has golden-file tests. Applying is thin.
- Every kind, action and reconciler has tests against the `sim` backend.
- Prefer the standard library. New dependencies need an OSI-approved license compatible with AGPL-3.0, and a reason.

## API

- Resource paths are plural nouns: `/api/v1/web/sites`, `/api/v1/dns/records/{id}`.
- Actions are `POST /api/v1/<module>/<kind>/{id}/actions/<action>`.
- Every mutating call accepts `?dryRun=true`, which returns the change set without applying it, and an `Idempotency-Key` header. A call that changes something outside the change pipeline, such as revoking a token, takes both too: its dry run checks the request without changing anything, and a repeat with the same key answers as the first request did, for a day. The exceptions are the steps of signing in and of confirming it's you, the steps of setting up a way to sign in and changing your own password, which a retry can't repeat; calls whose answer shows a secret once, such as a new API token, recovery codes or a sign-in link, which a retry mustn't show again; and calls that change nothing, such as trying a rule.
- Lists are cursor-paginated (`?cursor=`, `?limit=`) and filterable.
- Every operation has a summary and a description written for a person, because the same text documents the API, labels CLI help and describes assistant tools.
- Long work returns `202 Accepted` with a job id. Jobs stream progress over SSE.

## UI

- TypeScript strict. No `any` in new code.
- Components take colors, spacing, radii and type only from theme tokens. Biome and a custom lint rule reject hard-coded colors.
- Every user-visible string goes through react-intl. Messages live in a module's catalogs, `ui/src/modules/<id>/messages/en.json` for what its entry names and `messages/rest/en.json` beside it for what its rest names, or in `ui/src/app/messages/en.json`; those of the panel's own screens, which load with them, in `ui/src/app/screens/messages/en.json`, those of the attention inbox, which the home screen loads first, in `ui/src/app/screens/inbox/messages/en.json`, those of the first-boot setup wizard, which load with it, in `ui/src/app/onboarding/messages/wizard/en.json`, those that only a server that runs from a USB stick shows in `ui/src/app/stick/messages/en.json`, those about trusting the server's certificate, which the settings and the sign-in screen share, in `ui/src/app/trust/messages/en.json`, and those of the home screen's card that offers the wizard, which load with the card, in `ui/src/app/onboarding/messages/en.json`, the names of the core's kinds, which the screens and the home screen share, in `ui/src/app/screens/kinds/messages/en.json`, but for the descriptions of those kinds and their actions and the words of their fields, which only screens show and the screens' catalog holds, and the messages of the panel's error codes in `ui/src/app/messages/errors/en.json`, but for the core's own, `core.*`, which the shell keeps. A module's kinds have their words in its rest catalog, the labels of their fields and status, the help under their fields, the examples those show while empty and the names of their choices included, as `<module>.kinds.<name>.fields.<path>` and the like, which `TestEverythingRegisteredIsCovered` holds every kind to as far as the panel's screens show them: all of them for a kind its UI hints don't hide, and for a hidden one its names, description and actions, with its spec's words too unless the test lists it among the hidden kinds whose own screens show their spec in words of their own (`ownWords` in `cmd/racksail/coverage_test.go`), so a new hidden kind edited with the generic form can't go without them. Words that only one screen of a module shows, when there are many of them, are in a catalog of their own beside the module's, which loads with that screen: the builder's words for PHP extensions and build options, which its build form shows, are in `ui/src/modules/builder/options/messages/en.json`. A module's screens' words can be in `ui/src/modules/<id>/screens/messages/en.json`, which loads with the first of its screens, and its error codes' messages in `ui/src/modules/<id>/messages/errors/en.json`, which only other languages load, since the panel's answers explain errors in English themselves; the builder and the network module do both, and mail keeps its screens' words there. Databases and Containers keep their screens' words in `ui/src/modules/<id>/messages/screens/en.json` instead, beside the catalogs that load with the shell, and their screens load them the first time one of them shows; Containers keeps its home card's words in `messages/card/en.json` the same way, which load with the card. The design system's parts that only screens show, such as change previews, forms and tables, bring their words from `ui/src/design/messages/en.json`, so the shell doesn't carry them.
- Values shown as they are rather than words, such as domains, paths, DNS record types and code, are marked `translate="no"`, so neither the browser's translation nor the pseudo-locale tests take them for words that skipped the catalogs. A value that isn't set or known shows as `useFormat().none`, not a dash written into the code.
- A control that opens a dialog says so with `aria-haspopup="dialog"`, and one that shows more of the screen in its place, such as a form it unfolds, with `aria-expanded`, which screen readers announce and the pseudo-locale sweeps follow to open everything a screen offers.
- Use CSS logical properties (`margin-inline-start`, not `margin-left`) so right-to-left works.
- Keyboard first: every action is reachable by keyboard and from the command bar. Visible focus rings everywhere.
- WCAG 2.2 AA. axe runs in CI.
- Loading uses skeletons, not spinners. Optimistic updates where safe. Live data over SSE, never polling: screens and cards subscribe to the live client in `ui/src/lib/live.tsx` and never read on a timer. Only the client itself, when HTTP/1.1 leaves the browser too few connections for every stream, has the subscribers of a stream it can't connect read their data again every 30 seconds until it connects ([internals.md](internals.md#the-web-ui)).
- Copy follows the voice in the brand guidelines: sentence case, plain words, no "please", errors say what happened and what to do.
- Forms are the design system's `Form` (`ui/src/design/components/ui/form.tsx`), or the schema form, never a bare `<form>`, which `src/test/sources.test.ts` holds the UI to: it words the browser's checks, such as required fields and formats, under each `Field` in the panel's catalogs rather than in the browser's bubbles, shows a field's `check`, the screen's own, once it's left or the form is sent, holds the form back while anything needs attention, says how many fields do and takes focus to the first, and to the first of the server's reasons when they arrive as its `problems`. A form that is sent starts over, since the screen may empty it or show its next step, so its fields are checked as they were at first, unless the screen holds it back itself with reasons it shows under the fields as it's sent, which count as the form's own. The form looks for those once what sending it set off straight away has rendered, so the server's reasons from the time before, which a mutation clears a moment after it starts again, aren't taken for them; a screen that keeps those reasons otherwise clears them as the form is sent.
- Screens are lazy-loaded per module. Bundle budget: the first screen, the shell and what the home screen loads with it, under 250 KB compressed, and the sign-in page under the same.
- Module budgets: what a module's rest loads with its words, beyond what the shell has, under 20 KB compressed, and what each screen, card, tab or settings page it loads lazily adds beyond the shell and the rest, with what it may load lazily as it renders, its words and the shared parts that load themselves, such as the code editor and the terminal, under 200 KB. `npm run build` fails when one is over, as it does for the first screen.
- A module's entry, `ui/src/modules/<id>/index.ts`, holds only what the first screen shows of it, which the shell loads before it renders: its name, its entries in the sidebar, its routes, so a link to any of its screens opens, and its home cards, with their words in `messages/en.json`. Everything else it adds, its description and icon, settings pages, commands, tabs, inbox actions, settings sections, resource commands, assistant hints and overlays, is in its rest, `rest.ts`, which the entry names as `rest: () => import("./rest")`, with its words in `messages/rest/en.json`. What `index.ts` imports loads before the first screen too, so it imports only what it names, such as its entries' icons, and leaves what only the rest needs to `rest.ts`. The shell loads the rests of the modules that are on once the first screen has rendered, and straight away when something needs them sooner: a module's screens, a resource's page, the settings, the command bar and the inbox wait for them. An entry that keeps everything in `index.ts` still works, at the cost of loading all of it before the first screen; a module with a rest adds well under 1 KB to it.

## Tests

- Go: table-driven tests, golden files for renderers, the race detector in CI, simulated end-to-end flows through the `sim` backend.
- UI: Vitest and Testing Library for components; Playwright against `racksail dev` for flows. React, the router and the query client report a screen that crashed into its error boundary, repeated keys or a query that answered nothing only on the console, so a component test fails when it says anything there as an error or a warning, unless it allows what it means to happen with `allowConsole` (`ui/src/test/console.ts`).
- End to end on Linux: the QEMU harness boots the ISO, installs unattended, reboots and runs the API and UI suites.
- Budgets: `make budgets` runs `racksail dev` with realistic data with every module off, with web hosting on, and with everything on, and fails when its idle memory misses decision R5's targets, a list or get operation takes 100 ms or more at the 95th percentile or can't be timed though the data gives it something to read, the panel takes 5 seconds or more to answer once started, or a job the data starts fails other than through a fault the harness names until it's fixed. CI runs it on Linux.
- Fuzz every parser that reads outside input: zone files, .htaccess, backup archives, recipes, manifests, themes, uploads.

## Comments and docs

- Comments explain why, not what. Keep them short. No banners, no emoji.
- Exported Go identifiers have doc comments.
- Docs are written for the person using Racksail: sentence-case headings, plain words, short paragraphs, examples.
- Commit messages: an imperative subject line under 72 characters ("Add DNS zone import"), and a body only when the why isn't obvious. `make check` holds the commits that aren't on `main` yet to the subject's length, while they can still be reworded. A merge that stopped on conflicts keeps none of the `# Conflicts:` lines git adds to its message, which `git commit` takes out when it opens the message and `git commit --no-edit` leaves in; `make check` holds the commits that aren't on `main` yet to that too.
- Sign-off: every commit a pull request adds ends with its author's `Signed-off-by` line, which certifies the [Developer Certificate of Origin](https://developercertificate.org/) (decision P3), and the Sign-off workflow checks each of them. The maintainers' own commits pushed straight to `main` don't go through a pull request and carry no sign-off. No commit carries any other trailer.

## Naming

- Kinds: `<module>.<name>` in lowercase (`web.site`, `storage.pool`). TypeID prefixes are short and unique (`site`, `pool`, `mbox`).
- Hook points: `<kind>.<operation>.<stage>`.
- Error codes: `<module>.<snake_case>`.
- Events: `<kind>.<past-tense verb>` (`web.site.created`, `backups.run.failed`).

## Definition of done

A feature is done when all of these are true:

1. Its kinds, actions and settings are exposed through the API with clear descriptions.
2. It has a screen (generated or custom) with every string translatable.
3. CLI commands exist (generated from the API).
4. Assistant tools exist with the right risk levels.
5. Hook points exist for every operation and stage, and events are emitted.
6. Data it stores is covered by backups, restore and the portable account archive: its module contributes it, or its kinds say their settings are all of it (`store.Backup.SettingsOnly`) or why backups leave them out.
7. Anything that runs has metrics and a health check.
8. Unit tests, golden tests and simulated end-to-end tests pass.
9. Its docs page is written.
10. Privileged code has been reviewed against [security.md](security.md), and idle memory targets still hold.
11. There are no placeholders: no "not implemented", no empty handlers, no TODOs standing in for in-scope behaviour.
