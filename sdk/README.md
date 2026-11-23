# Add-on SDKs

This directory is for the libraries add-on authors use, in Go, TypeScript and Python. An add-on runs as its own sandboxed systemd service and talks to the panel over a Unix socket: the panel calls the add-on for its hooks, and the add-on calls the panel's API with a token limited to the permissions it was granted.

| Directory | For |
|---|---|
| [go/](go/) | Go |
| [ts/](ts/) | TypeScript on Node.js |
| [python/](python/) | Python |

Each SDK has the same things, under the names its language expects:

| What | Go | TypeScript | Python |
|---|---|---|---|
| The hook API versions the SDK speaks, newest first | `addon.APIVersions` | `apiVersions` | `racksail_addon.API_VERSIONS` |
| Whether the SDK speaks a version | `addon.Supports` | `supports` | `racksail_addon.supports` |

The Go SDK also serves the protocol in [spec/addon-protocol.json](../spec/addon-protocol.json): hooks of every kind, the capabilities with typed helpers, the kinds an add-on adds, its routes and screens, a client of the panel's API held to the add-on's permissions, manifests that follow what the add-on registers, and `addontest`, which fakes the panel for an add-on's tests. Its [README](go/README.md) shows it, and the Cloudflare DNS, deploy guard and chat notifier add-ons in [addons/](../addons/) are built with it. The [Python SDK](python/README.md) serves the same protocol with the standard library, with `racksail_addon.testing` to fake the panel, and the [TypeScript SDK](ts/README.md) with nothing but Node.js, with `FakePanel` from `@racksail/addon-sdk/testing`. An add-on can also serve the protocol without an SDK, as the [SDKs page](https://vilanobeachflorida.github.io/racksail/addons/sdks/) of the documentation shows with each language's standard library.

The SDKs follow the hook API version of the protocol document. When it changes, every SDK supports the new version in the same release, and deprecated versions keep working for the published period. A test in each keeps the newest version it lists equal to the protocol document's, and `docs/sdk_test.go` keeps this table, and the examples in each SDK's README, to what the SDKs define.

`make sdk-check`, part of `make check`, runs the tests of all three: `go test` in [go/](go/), which is a Go module of its own, the type check and tests of [ts/](ts/) with Node.js, and the tests of [python/](python/) with the standard library's unittest, on Python 3.11 or later.

How hooks, permissions and manifests work is described in [docs/architecture/extensibility.md](../docs/architecture/extensibility.md).
