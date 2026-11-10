# TypeScript SDK

This directory is the add-on SDK for TypeScript on Node.js, published as `@racksail/addon-sdk`. It serves the add-on protocol in [spec/addon-protocol.json](../../spec/addon-protocol.json) with nothing but Node.js itself.

```ts
import * as racksail from "@racksail/addon-sdk";

const addon = new racksail.Addon({
  id: "deploy-guard", name: "Deploy guard", version: "1.0.0", license: "MIT",
  source: "https://github.com/example/deploy-guard", author: "Example Hosting",
  description: "Refuses deploys of sites labelled deploy-freeze.",
  permissions: { read: [{ kind: "web.site", labels: true }] },
});

addon.validate("web.site.deploy.validate", (call) => {
  if (call.change?.["labels"]?.["deploy-freeze"] === "true") {
    throw racksail.deny("Deploys of this site are frozen. Take the deploy-freeze label off to deploy.");
  }
});

await addon.run();
```

`Addon` starts from the manifest, and every registration adds itself to it with the hook level it needs, so `node guard.ts manifest` prints the matching `addon.yaml`, and `node guard.ts --socket /tmp/guard.sock` serves on a socket of your choosing; started by systemd, it serves the socket systemd passes.

| What | The TypeScript SDK |
|---|---|
| Hooks of every kind | `validate`, `modify`, `observe` and `system`. A validate hook throws `deny(reason)` to refuse a change; a modify hook changes `call.changes` in place, or adds changes and effects with `call.add` and `call.addEffect`; a system hook patches `call.config`. Observe hooks answer at once and run in the background, so a slow one never trips the circuit breaker |
| Capabilities | `provide(capability, method, fn)` for any method, and `provideDNS`, which takes what opens a provider with `zones`, `records` and `setRecords`; `decodeSettings` refuses settings a provider doesn't know |
| Kinds an add-on adds | `kind(decl, plan, apply)`, with the steps a plan may use: `writeFile`, `ensureDir`, `removePath`, `readFile`, `statPath` and `listDir` |
| Routes and screens | `route(method, path, fn)`, where `{name}` stands for one part of the path, and `screens(fn)`; both get the request with who asks |
| The panel's API | `addon.panel`, a `Panel` that `run` connects from the environment, with `list`, `all`, `get`, `create`, `update`, `delete`, `action` and `secret` |
| Errors the panel shows | `failed` and `invalid` |

## Testing an add-on

`FakePanel`, from `@racksail/addon-sdk/testing`, fakes the panel. It checks the manifest as the panel does, serves the add-on on a Unix socket and calls it there with only what its permissions let it read, and serves the API the add-on's `panel` calls back, holding those calls to the same permissions:

```ts
import { FakePanel } from "@racksail/addon-sdk/testing";

const panel = await FakePanel.start(addon);
const change = { op: "action", action: "deploy", kind: "web.site", id: "site_01", labels: { "deploy-freeze": "true" } };
const { denied } = await panel.validate("web.site.deploy.validate", change);
await panel.close();
```

It has a method for each call the panel makes: `health`; `validate`, `check`, `modify`, `observe`, `notify` and `system` for hooks; `provide` for capabilities; `plan`, and `apply`, which carries out the plan's steps in `kindDir` first; and `request` and `screen` for routes and screens. `put` and `putSecret` give the add-on's client something to read, and `submitted` says what it changed. A modify hook that changes a field it may not write and a plan whose steps leave the add-on's directory fail, as the panel would refuse them.

[examples/deploy-guard.ts](examples/deploy-guard.ts) is a whole add-on, the deploy guard, with its test in `src/examples.test.ts`.

```sh
cd sdk/ts
npm ci
npm run typecheck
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
