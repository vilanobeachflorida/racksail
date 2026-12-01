# Go SDK

This directory is the add-on SDK for Go. It is a Go module of its own, `github.com/vilanobeachflorida/racksail/sdk/go`, so add-ons can import it without the rest of Racksail, and it defines its own types for the add-on protocol in [spec/addon-protocol.json](../../spec/addon-protocol.json) rather than reusing the panel's internal packages. It depends on nothing but the standard library.

```go
package main

import (
	"context"

	addon "github.com/vilanobeachflorida/racksail/sdk/go"
)

func main() {
	a := addon.New(addon.Manifest{
		ID: "deploy-guard", Name: "Deploy guard", Version: "1.0.0", License: "MIT",
		Source: "https://github.com/example/deploy-guard", Author: "Example Hosting",
		Description: "Refuses deploys of sites marked as frozen.",
		Permissions: addon.Permissions{Read: []addon.DataScope{{Kind: "web.site", Labels: true}}},
	})
	a.Validate(addon.Hook{Point: "web.site.deploy.validate", Security: true}, func(ctx context.Context, c *addon.ValidateCall) error {
		if c.Change.Labels["freeze"] == "true" {
			return addon.Deny("Deploys of this site are frozen.")
		}
		return nil
	})
	a.Main()
}
```

`addon.New` starts from the manifest, and every registration adds itself to it with the hook level it needs: `Validate`, `Modify`, `Observe` and `System` for hooks, `ProvideDNS`, `ProvideSignIn`, `ProvideSecondStep`, `ProvideNotifier`, `ProvideAI`, `ProvideBilling`, `ProvideFailoverIPs` or `Provide` for capabilities, `Kind` for kinds the add-on adds, `Route` and `Screens` for its API routes and pages. `Main` serves the socket systemd hands the add-on, or `--socket` when it runs by hand, and with the argument `manifest` prints the matching `addon.yaml`:

```sh
go run . manifest > addon.yaml
go run . --socket /tmp/guard.sock
```

| What | Where |
|---|---|
| Hooks of every kind, with `addon.Deny` for a validate hook's refusal | `Validate`, `Modify`, `Observe`, `System` |
| Capabilities | `ProvideDNS`, `ProvideSignIn`, `ProvideSecondStep`, `ProvideNotifier`, `ProvideAI`, `ProvideBilling` and `ProvideFailoverIPs`, and `Provide` for any method, such as importer's, whose bodies [spec/addon-protocol.json](../../spec/addon-protocol.json) describes |
| Kinds an add-on adds, with the steps their plans may use | `Kind`, `addon.WriteFile`, `addon.EnsureDir`, `addon.RemovePath`, `addon.ReadFile`, `addon.StatPath`, `addon.ListDir`. A kind's `Secrets` are its secret fields, which hold references whose values `Panel.Secret` reads |
| Routes and screens, and who asks for them | `Route`, `Screens`, `addon.RequestActor`, `addon.FrameOf` |
| The panel's API, as the add-on and within its permissions | `addon.Panel`, from `addon.Connect`, with `List`, `All`, `Get`, `Create`, `Update`, `Delete`, `Action` and `Secret` |
| Manifests | `addon.Manifest`, its `Validate`, and `ManifestYAML` |
| Errors the panel shows | `addon.Failed`, `addon.Invalid`, `addon.Error` |

Observe hooks answer the panel at once and run in the background, so a slow reaction never trips the circuit breaker; validate, modify and system hooks answer within their deadline. Two hooks of the same level whose points cover the same points, such as `web.site.*.validate` and `web.*.deploy.validate`, are refused: the panel calls an add-on once for each hook it declares without saying which, so the add-on couldn't tell them apart. The manifest's `Validate` finds that, and everything else the panel refuses, before the add-on is installed.

## Testing an add-on

The `addontest` package fakes the panel. `addontest.New` checks the add-on's manifest as the panel does, serves the add-on on a Unix socket and calls it there with only what its permissions let it read, and serves the API its `Panel` client calls back, holding every call to the same permissions:

```go
func TestFrozenSitesWait(t *testing.T) {
	p := addontest.New(t, guard())
	change := addon.ResourceChange{Op: addon.OpAction, Action: "deploy", Kind: "web.site", ID: "site_01", Labels: map[string]string{"freeze": "true"}}
	d, err := p.Validate("web.site.deploy.validate", change)
	if err != nil || !d.Denied {
		t.Errorf("the deploy went through: %+v, %v", d, err)
	}
}
```

| The panel's call | The harness |
|---|---|
| Health | `Health` |
| Hooks | `Validate`, `Check`, `Modify`, `Observe`, `Notify`, `System`, and `ValidateSet`, `ModifySet` and `ObserveSet` for a change set of several changes, which `ChangeSet` fills in as the panel does |
| Capabilities | `Provide`, and `DNS` with the panel's checks of what DNS providers answer |
| Kinds | `Plan`, and `Apply`, which carries out the plan's steps in `KindDir` first |
| Routes and screens | `Request`, which passes a body on in chunks as the panel's proxy does, and `Screen` |
| The API the add-on calls | `Put`, `PutSecret`, `PutSecrets`, which sets secret fields as a change bringing their values would, `Resource`, `Submitted`, with `Defaults`, `KindTitle` and `OnChange` for what the panel plans of a change |

A change set is filled in as the panel fills it in: each change's scope, source and diff, a title such as "Create backup policy", and the risk of its riskiest change. The harness answers the add-on's API calls in the panel's order, refusing what its token may not do before looking for the resource, and an update replaces a resource's settings whole. A modify hook that changes a field it may not write or adds a change it may not make, a plan whose steps leave the add-on's directory and a DNS provider that answers with records outside the zone all fail, as the panel would refuse them.

The official add-ons in [addons/](../../addons/) are built with this SDK: [deploy-guard](../../addons/deploy-guard/) and [chat-notifier](../../addons/chat-notifier/) are small examples of a validate and an observe hook, [cloudflare-dns](../../addons/cloudflare-dns/) provides `dns`, and [ldap-sign-in](../../addons/ldap-sign-in/) and [oidc-sign-in](../../addons/oidc-sign-in/) provide `auth-provider`, one checking passwords and one signing people in on the provider's page.

```sh
cd sdk/go
go test ./...
```

`addon.APIVersions` lists the hook API versions the SDK speaks, newest first, and `addon.Supports` says whether it speaks one; a test keeps the newest equal to the protocol document's version. Versions of this module are tagged `sdk/go/vX.Y.Z`, as Go expects for a module in a subdirectory.
