# TypeScript SDK

This directory is the add-on SDK for TypeScript on Node.js, published as `@racksail/addon-sdk`. It serves the add-on protocol in [spec/addon-protocol.json](../../spec/addon-protocol.json) with nothing but Node.js itself, and types its bodies: those of hooks and kinds, and of the capabilities it has a helper for. Settings, inputs and outputs whose shape depends on a kind, and the methods of a capability without a helper, such as importer's, are `JSONValue`s, and the calls that carry a resource's settings take the shape the add-on knows them by as a type parameter.

```ts
import * as racksail from "@racksail/addon-sdk";

const addon = new racksail.Addon({
  id: "deploy-guard", name: "Deploy guard", version: "1.0.0", license: "MIT",
  source: "https://github.com/example/deploy-guard", author: "Example Hosting",
  description: "Refuses deploys of sites labelled deploy-freeze.",
  permissions: { read: [{ kind: "web.site", labels: true }] },
});

addon.validate("web.site.deploy.validate", (call) => {
  if (call.change?.labels?.["deploy-freeze"] === "true") {
    throw racksail.deny("Deploys of this site are frozen. Take the deploy-freeze label off to deploy.");
  }
});

await addon.run();
```

`Addon` starts from the manifest, and every registration adds itself to it with the hook level it needs, so `node guard.ts manifest` prints the matching `addon.yaml`, and `node guard.ts --socket /tmp/guard.sock` serves on a socket of your choosing; started by systemd, it serves the socket systemd passes.

| What | The TypeScript SDK |
|---|---|
| Hooks of every kind | `validate`, `modify`, `observe` and `system`. A validate hook throws `deny(reason)` to refuse a change; a modify hook changes `call.changes` in place, or adds changes and effects with `call.add` and `call.addEffect`; a system hook patches `call.config`. Observe hooks answer at once and run in the background, so a slow one never trips the circuit breaker. `call.signal` aborts once the panel stops waiting for a hook, and once an observe hook has run for `observeTimeoutMs`, a minute, after which the add-on stops waiting for it too; pass it on, as to `fetch` |
| Capabilities | `provide(capability, method, fn)` for any method, such as importer's, whose bodies [spec/addon-protocol.json](../../spec/addon-protocol.json) describes, and typed helpers for dns, auth-provider, mfa, notifier, ai, billing and failover-ip: `provideDNS`, which takes what opens a provider with `zones`, `records` and `setRecords`; `provideSignIn`, for a provider that checks passwords or one that signs people in on its own page, answering with `signIn` or `refuse`; `provideSecondStep`, whose `verify` answers `mfaPassed`, `mfaPending` or `mfaFailed`; `provideNotifier`; `provideAI`, whose `chat` answers a round of the assistant's conversation; `provideBilling`, whose `notify` gets what happened to an account; and `provideFailoverIPs`, with `list` and `route`. `decodeSettings` refuses settings a provider doesn't know |
| Kinds an add-on adds | `kind(decl, plan, apply)`, with the steps a plan may use: `writeFile`, `ensureDir`, `removePath`, `readFile`, `statPath` and `listDir`. A plan whose steps leave the add-on's directory fails before the panel sees it, as `checkSteps` finds. A kind's `secrets` are its secret fields, which hold references whose values `panel.secret` reads |
| Routes and screens | `route(method, path, summary, fn)`, where `{name}` stands for one part of the path, and `screens(fn)`; both get an `AddonRequest` with who asks, the path's parts and the body, and answer a `Reply`, such as `Reply.json(201, created)` or `Reply.html(page)`, or any other value as JSON |
| The panel's API | `addon.panel`, a `Panel` that `run` connects from the environment, with `list`, `all`, `get`, `create`, `update`, `delete`, `action` and `secret` |
| Errors the panel shows | `failed` and `invalid`, which take a stable code, and `AddonError` for any other status |

Two hooks of the same level whose points cover the same points, such as `web.site.*.validate` and `web.*.deploy.validate`, are refused: the panel calls an add-on once for each hook it declares without saying which, so the add-on couldn't tell them apart. `validateManifest` finds that, and everything else the panel refuses, before the add-on is installed.

## Testing an add-on

`FakePanel`, from `@racksail/addon-sdk/testing`, fakes the panel. It checks the manifest as the panel does, serves the add-on on a Unix socket and calls it there with only what its permissions let it read, and serves the API the add-on's `panel` calls back, holding those calls to the same permissions:

```ts
import { FakePanel } from "@racksail/addon-sdk/testing";

const panel = await FakePanel.start(addon);
const { denied } = await panel.validate("web.site.deploy.validate", {
  op: "action", action: "deploy", kind: "web.site", id: "site_01", labels: { "deploy-freeze": "true" },
});
await panel.close();
```

| The panel's call | The fake panel |
|---|---|
| Health | `health` |
| Hooks | `validate`, `check`, `modify`, `observe`, `notify` and `system`, and `validateSet`, `modifySet` and `observeSet` for a change set of several changes, which `changeSet` fills in as the panel does |
| Capabilities | `provide` |
| Kinds | `plan`, and `apply`, which carries out the plan's steps in `kindDir` first |
| Routes and screens | `request`, which sends a body in chunks as the panel's proxy does, and `screen`; both answer the status, headers and body |
| The API the add-on calls | `put`, `putSecret`, `putSecrets`, which sets secret fields as a change bringing their values would, and `resource`, with `defaults`, `kindTitle` and `onChange` for what the panel plans of a change; `submitted` says what the add-on asked for |

A change set is filled in as the panel fills it in: each change's scope, source and `diff`, a title such as "Create backup policy", and the risk of its riskiest change. The fake panel answers the add-on's API calls in the panel's order, refusing what its token may not do before looking for the resource, and an update replaces a resource's settings whole. A modify hook that changes a field it may not write, or adds a change it may not make, and a plan whose steps leave the add-on's directory fail the test, as the panel would refuse them; an error the add-on answers is a `Failure` with its status, its code and the problem details.

[examples/](examples/) has three whole add-ons with their tests in `src/examples.test.ts`: the deploy guard, a validate hook; the chat notifier, observe hooks that post to the Slack and Discord rooms of a kind it adds; and a Pushover notifier, which provides `notifier`.

```sh
cd sdk/ts
npm ci
npm run typecheck  # the SDK, and with tsconfig.test.json its tests and examples
npm test
npm run build      # writes dist/
```

`apiVersions` lists the hook API versions the SDK speaks, newest first, and `supports` says whether it speaks one; a test keeps the newest equal to the protocol document's version:

```ts
import { supports } from "@racksail/addon-sdk";

if (!supports("v1")) {
  throw new Error("this SDK doesn't speak the hook API version the add-on was written for");
}
```
