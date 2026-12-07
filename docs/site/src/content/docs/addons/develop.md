---
title: "Write an add-on"
description: "Build, test and run an add-on with the Go SDK, from its manifest to a catalog item, using the official add-ons as examples."
---

This guide builds an add-on with the Go SDK, step by step: the deploy guard, which refuses deploys of sites labelled `deploy-freeze`. It is one of the official add-ons, so its whole source is in [addons/deploy-guard](https://github.com/vilanobeachflorida/racksail/tree/main/addons/deploy-guard), next to two more to read once this one makes sense: the [chat notifier](https://github.com/vilanobeachflorida/racksail/tree/main/addons/chat-notifier), which reacts to deploys and backups and adds a kind of its own, and [Cloudflare DNS](https://github.com/vilanobeachflorida/racksail/tree/main/addons/cloudflare-dns), which provides a capability.

Before writing one, check that a [rule](../rules/) can't do the job: a line of CEL needs no program to trust, approve and keep up to date.

## Choose what it does

An add-on takes part in the panel in a few ways, and most do one or two of them:

| To | Use | The SDK's |
|---|---|---|
| Allow or refuse a change, with a reason | A validate hook | `Validate` |
| Add to a change before it's previewed | A modify hook | `Modify` |
| React once something happened | An observe hook | `Observe` |
| Patch a service's generated configuration | A system hook | `System` |
| Sign people in, ask for a second step, keep DNS zones elsewhere, send notifications, answer the assistant, tell a billing system, move failover addresses, import from another panel | A capability | `ProvideSignIn`, `ProvideSecondStep`, `ProvideDNS`, `ProvideNotifier`, `ProvideAI`, `ProvideBilling`, `ProvideFailoverIPs`, and `Provide` for the rest, such as importer |
| Keep resources of its own | A [kind](../hooks/#kinds-an-add-on-adds) | `Kind` |
| Show screens and serve API routes | [UI extensions](../ui-extensions/) | `Screens`, `Route` |

Whatever it does, what it must remember belongs in the panel. Its service has a directory of its own, `/var/lib/racksail-addon/<id>`, but backups keep only the add-on's settings and the resources of its kinds, so whatever must outlast a restore, such as what someone asked it to do, goes in one of those; [The sandbox](../permissions/#the-sandbox) says what else its service has.

The deploy guard needs one validate hook, at `web.site.deploy.validate`, the point every deploy of a site passes before anything is planned. [Hooks](../hooks/) lists the points and the order hooks run in.

## Start from the manifest

Make a Go module for the add-on and add the SDK to it:

```sh
mkdir deploy-guard && cd deploy-guard
go mod init example.com/deploy-guard
go get github.com/vilanobeachflorida/racksail/sdk/go
```

An add-on starts from its [manifest](../manifest/): its id, name, version, license, where its source is, and the [permissions](../permissions/) it asks for. Ask for as little as the job takes, since the person installing it approves every permission and the panel sends the add-on nothing more. The guard reads nothing of a site but its labels:

```go
a := addon.New(addon.Manifest{
	ID: "deploy-guard", Name: "Deploy guard", Version: "1.0.0", License: "AGPL-3.0-or-later",
	Source: "https://github.com/example/deploy-guard", Author: "Example Hosting",
	Description: "Refuses deploys of sites labelled deploy-freeze.",
	Permissions: addon.Permissions{
		Read:      []addon.DataScope{{Kind: "web.site", Labels: true}},
		Resources: &addon.Resources{CPU: "5%", MemoryMB: 32},
	},
})
```

The hooks, capabilities, kinds and routes aren't written in the manifest by hand: each registration adds itself, with the hook level it needs, so the manifest the program prints always matches what it serves.

## Register the hook

A validate hook returns nothing to let the change through, and `addon.Deny` to refuse it. The reason is shown to the person deploying, so write it as the panel writes, in plain words that say what to do:

```go
a.Validate(addon.Hook{Point: "web.site.deploy.validate"}, func(ctx context.Context, c *addon.ValidateCall) error {
	if v, ok := c.Change.Labels["deploy-freeze"]; ok && (v == "" || v == "true") {
		return addon.Deny("Deploys of this site are frozen. Take the deploy-freeze label off to deploy.")
	}
	return nil
})
a.Main()
```

Any other error is a failure rather than a refusal: the hook's failure mode decides what happens to the change, `allow` unless the hook is marked as a security policy, and five failures in a row switch it off. Validate and modify hooks answer within their deadline, two seconds unless `Hook.Deadline` asks for more, ten at most. Observe hooks answer the panel at once and do their work in the background, so a chat service that is slow to answer never trips the [circuit breaker](../hooks/#the-circuit-breaker).

A point may have a `*` for any part of a segment, such as `web.site.*.validate` for everything done to sites. Two hooks of the same level mustn't cover the same points, as `web.site.*.validate` and `web.*.deploy.validate` both cover `web.site.deploy.validate`: the panel calls the add-on once for each hook it declares, with the point but not which hook it was for, so the add-on couldn't tell the calls apart. The manifest's `Validate` refuses such hooks, as the panel does when the add-on is installed; register one hook and look at `c.Point` instead.

## Test it against a fake panel

The SDK's `addontest` package fakes the panel. It checks the manifest as the panel does when the add-on is installed, serves the add-on on a Unix socket and calls it there with only what its permissions let it read, so a test also proves the permissions are enough:

```go
func TestFrozenSitesWait(t *testing.T) {
	p := addontest.New(t, guard())
	change := addon.ResourceChange{Op: addon.OpAction, Action: "deploy", Kind: "web.site", ID: "site_01",
		Labels: map[string]string{"deploy-freeze": "true"}}
	d, err := p.Validate("web.site.deploy.validate", change)
	if err != nil || !d.Denied {
		t.Errorf("the deploy went through: %+v, %v", d, err)
	}
}
```

The harness has a method for each call the panel makes: `Validate`, `Modify`, `Observe` and `System` for hooks, `Notify` and `Check` for points outside the change pipeline such as `backups.run.after`, `Provide` and `DNS` for capabilities, `Plan` and `Apply` for kinds, and `Request` and `Screen` for routes and screens, whose bodies it passes on in chunks as the panel's proxy does. The changes it sends are filled in as the panel fills them in, with a scope, a source and a diff of their settings, in a change set with a title and a risk; `ChangeSet` makes one of several changes for `ValidateSet`, `ModifySet` and `ObserveSet`, so a hook can be tried on a change set as a person's request makes it.

It also serves the panel's API to the add-on's own client: `Put` gives it resources to read, `Submitted` says what it changed, and `Defaults`, `KindTitle` and `OnChange` shape the change sets its requests make, as the panel's modules would. Every call is held to the add-on's permissions in the panel's order: what its token may not do is refused before the resource is looked for, then a missing resource, a revision someone changed since and the fields it may not write. A modify hook that changes a field it may not write or adds a change it may not make, a plan whose steps leave the add-on's directory and a DNS provider answering with records outside the zone all fail, as the panel would refuse them.

## Run it by hand

Run the add-on on a socket of your choosing and call it as the panel does:

```sh
go run . --socket /tmp/guard.sock
curl --unix-socket /tmp/guard.sock http://addon/health
```

[SDKs](../sdks/#what-an-add-on-serves) describes every call the panel makes on the socket, with the JSON it sends and expects back, so you can call a hook with `curl` too.

## Call the panel

An add-on that needs more than a hook is sent, such as the chat notifier listing its rooms, calls the panel's API with `a.Panel`, which `Main` connects from what systemd hands the add-on. Its calls are made as the add-on, with a token limited to its permissions:

```go
rooms, err := a.Panel.All(ctx, "chat.room", addon.ListOptions{})
```

`Get` and `List` read, `Create`, `Update`, `Delete` and `Action` change resources through the change pipeline as anyone's changes go, with a preview when `addon.Change{DryRun: true}` asks for one, and `Secret` reads a secret of a resource the add-on may read, when it was allowed to read secrets. An update's settings replace the resource's whole, so read the resource, change what the add-on means to, and send it back with the revision it was read at, which turns a change someone made in between into a conflict rather than losing it.

A webhook's address is all it takes to post to a room, so the chat notifier's kind lists it among its secret fields, `Secrets: []string{"url"}`, which asks for the `secrets` permission too. The panel then keeps each room's webhook as a secret of the room, and the room's `url` holds only a reference, which the add-on reads when it posts; [Secret fields](../hooks/#secret-fields) says how:

```go
var r Room // a room's settings: its url and events
if err := res.DecodeSpec(&r); err != nil {
	return err
}
hook, err := a.Panel.Secret(ctx, r.URL)
```

## Provide a capability

A capability is an interface the panel already knows, so the add-on only implements it. The Cloudflare add-on implements `addon.DNSProvider`, three methods that list zones, list a zone's records and replace the records of one name and type, and hands the SDK a function that opens it with the settings an admin saved:

```go
a.ProvideDNS(func(ctx context.Context, settings json.RawMessage) (addon.DNSProvider, error) {
	var s struct {
		Secret string `json:"secret"`
	}
	if err := addon.DecodeSettings(settings, &s); err != nil {
		return nil, err
	}
	return newCloudflare(s.Secret), nil
})
```

The panel sends the settings with every call, the connection's secret filled in as `secret`, so a provider keeps nothing of its own. `addon.DecodeSettings` refuses settings it doesn't know, so a misspelt one is reported to the admin instead of ignored.

## Package and publish it

`go run . manifest > addon.yaml` writes the manifest the catalog item holds. A release of the add-on is an archive with the program, called `addon`, built for Linux:

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o addon .
tar -czf deploy-guard-1.0.0-linux-amd64.tar.gz addon
```

[Publishing add-ons](../publishing/) says how to put the archive, its checksum and the manifest in a catalog, and what panels check before they install it. The official add-ons follow the same path from [addons/](https://github.com/vilanobeachflorida/racksail/tree/main/addons): `make addons` builds their archives, and a test of each keeps its catalog item's `addon.yaml` the same as the manifest it prints.

## In other languages

The Python and TypeScript SDKs have the same parts under the names their languages expect: an `Addon` whose decorators or methods register hooks, capabilities, with helpers for dns, auth-provider, mfa, notifier, ai, billing and failover-ip, kinds and routes, a client of the panel's API, and a fake panel for tests, `racksail_addon.testing.FakePanel` and `FakePanel` from `@racksail/addon-sdk/testing`, which fills in change sets and holds the add-on to its permissions as `addontest` does. Each has whole add-ons to read in its `examples` directory: the deploy guard and the chat notifier in both, and in TypeScript a Pushover notifier, which provides `notifier`. The protocol is HTTP and JSON on a Unix socket, so an add-on can also be written in any language that serves HTTP; [SDKs](../sdks/) shows a whole add-on in Go, Python and TypeScript with nothing but each language's standard library.
