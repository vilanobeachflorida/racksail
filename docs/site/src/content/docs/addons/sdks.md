---
title: "SDKs"
description: "Write an add-on in Go, TypeScript or Python: what it serves on its socket, how it calls the panel, and the SDK packages."
---

An add-on is a program that answers HTTP and JSON on a Unix socket. The panel calls it there for its hooks and for the capabilities it provides, and it calls the panel's API back through a socket of the panel's. Any language that can serve HTTP on a socket can write one. The protocol is described by an OpenAPI document, [spec/addon-protocol.json](https://github.com/vilanobeachflorida/racksail/blob/main/spec/addon-protocol.json), which `racksail openapi --addon` prints for the version you run.

## What an add-on serves

| Request | When the panel sends it | The answer |
|---|---|---|
| `GET /health` | After starting the add-on, and from its health checks | `{"status": "ok", "version": "1.0.0", "apiVersion": "v1"}`, or `degraded` when it can't take calls |
| `POST /hooks/<point>` | A hook of the add-on runs | What the hook decided, below |
| `POST /provide/<capability>/<method>` | The panel uses a capability the add-on provides | What the method returns |
| `POST /kinds/<kind>/plan` | A change to a resource of a kind the add-on [adds](../hooks/#kinds-an-add-on-adds) is previewed, and again when it is applied | Its plan, [below](#kind-calls) |
| `POST /kinds/<kind>/apply` | The steps of that plan have run | The resource's status, below |
| `/routes/<path>`, any method | Someone calls `/api/v1/addons/<id>/<path>`, one of the add-on's [routes](../ui-extensions/#api-routes) | Whatever the route answers |
| `GET /ui/<path>` | The panel shows one of the add-on's [screens](../ui-extensions/#screens) | The page |

Every request carries `Racksail-Hook-API`, the hook API version the panel speaks. An add-on answers within its hook's deadline, with at most 8 MiB, and answers an error as [problem details](https://www.rfc-editor.org/rfc/rfc9457) whose `detail` says what went wrong in plain words; the panel shows it, and the hook's [failure mode](../hooks/#order-deadlines-and-failures) decides what happens to the change.

Hook, capability and kind calls come with their `Content-Length`. A route's body is passed on as it comes, in chunks without a length, so an add-on with routes reads a body to its end rather than by its length; the HTTP servers of Go and Node.js do that already, and Python's `http.server` doesn't.

### The socket

systemd listens on the add-on's socket and starts the add-on the first time the panel connects, handing it the socket as file descriptor 3, with `LISTEN_PID` set to the add-on's process ID and `LISTEN_FDS` to `1`. Serve on that descriptor. To run the add-on by hand, let it listen on a path of your choosing instead, as the examples below do with `--socket`.

### Hook calls

The panel posts a hook call to `/hooks/<point>`:

| Field | What it holds |
|---|---|
| `point` | The point the hook runs at, such as `core.webhook.create.validate` |
| `kind` | `validate`, `modify`, `observe` or `system` |
| `actor` | Who makes the change and through what: `type`, `id`, `name`, `user` and `source` |
| `changeSet` | At points of the change pipeline, the change set, with only what the add-on [may read](../permissions/#how-the-panel-holds-an-add-on-to-them) of each change. Each change has its `op`, `kind`, `id`, `scope` and, as far as it may see them, the settings `before` and `after` and their `diff` |
| `change` | For a validate hook, the index in `changeSet.changes` of the change to decide on |
| `changes` | For modify and observe hooks, the indexes of the changes the point is about |
| `config` | For a system hook, the configuration to patch |
| `data` | At lifecycle points, such as `core.boot`, what happened |

It answers with:

| Kind | Answer |
|---|---|
| validate | `{}` to let the change through, or `{"deny": true, "reason": "…"}` to refuse it with a reason the person making it sees |
| modify | `{"changeSet": …}`: the change set it was sent, with new settings for the changes it is about and any changes or effects it adds. An update it adds holds the resource's settings as the add-on reads them, with its changes; the panel takes only [what it may write](../permissions/#how-the-panel-holds-an-add-on-to-them) |
| observe | Anything; the panel doesn't wait for it to finish its work |
| system | `{"config": …}`: the patched configuration |

The panel calls the add-on once for each hook it declares, with the point the hook runs at but not which hook the call is for. So two hooks of the same level mustn't cover the same points, as `web.site.*.validate` and `web.*.deploy.validate` both cover `web.site.deploy.validate`, where `*` stands for any part of a segment; the panel refuses a manifest whose hooks do. One hook that looks at `point` does the job of both.

### Kind calls

To plan and apply a resource of a kind the add-on adds, the panel posts to `/kinds/<kind>/plan` and then `/kinds/<kind>/apply`:

| Field | What it holds |
|---|---|
| `resource` | The resource: its `id`, `kind`, `scope`, `labels`, `generation`, its settings in `spec`, its `status`, and `deleted` while it is deleted. A [secret field](../hooks/#secret-fields) holds a reference, whose value the add-on reads with `GET /secrets/<reference>` |
| `action` | When an action of the resource is planned or applied rather than its settings, the action's `name` and its `input` |
| `dir` | The only directory the plan's steps may touch, the add-on's own, which it can read |
| `results` | For apply, what each step of the plan returned |

The plan answers `{"steps": […], "effects": […]}`: the agent operations to run, `WriteFile`, `EnsureDir`, `RemovePath`, `ReadFile`, `StatPath` and `ListDir` of paths in `dir`, and what applying does besides, for the preview; an action that changes the resource's settings also answers its new `spec`. Planning must not change anything. Apply answers `{"status": {…}}`, the kind's own status fields, or for an action `{"output": …}`; an error answer fails the change.

## An example

This add-on refuses webhooks that would send events over plain HTTP. Its manifest asks for a validate hook on every operation on webhooks, and to read their `url`, nothing else:

```yaml
format: 1
id: webhook-guard
name: Webhook guard
version: 1.0.0
license: MIT
source: https://github.com/example/webhook-guard
author: Example Hosting
description: Refuses webhooks that would send events over plain HTTP.
apiVersions: [v1]
hooks:
  - point: core.webhook.*.validate
    kind: validate
    security: true
permissions:
  hooks: [validate]
  read:
    - kind: core.webhook
      fields: [url]
```

Because the hook is a security policy, the panel refuses new webhooks while the add-on doesn't answer, rather than let one through unchecked.

In Go, with nothing but the standard library:

```go
// Webhook guard refuses webhooks that would send events over plain HTTP.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
)

// hookCall is the part of a hook call this add-on reads: the change set,
// and which of its changes to decide on.
type hookCall struct {
	ChangeSet struct {
		Changes []struct {
			After struct {
				URL string `json:"url"`
			} `json:"after"`
		} `json:"changes"`
	} `json:"changeSet"`
	Change *int `json:"change"`
}

func main() {
	socket := flag.String("socket", "", "the socket to listen on when systemd passes none")
	flag.Parse()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusOK, map[string]string{"status": "ok", "version": "1.0.0", "apiVersion": "v1"})
	})
	mux.HandleFunc("POST /hooks/{point}", func(w http.ResponseWriter, r *http.Request) {
		var call hookCall
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil || call.Change == nil || *call.Change >= len(call.ChangeSet.Changes) {
			reply(w, http.StatusBadRequest, map[string]any{"status": 400, "detail": "This add-on only has a validate hook."})
			return
		}
		if strings.HasPrefix(call.ChangeSet.Changes[*call.Change].After.URL, "http://") {
			reply(w, http.StatusOK, map[string]any{"deny": true, "reason": "Webhooks send events over HTTPS only, so nobody can read them on the way."})
			return
		}
		reply(w, http.StatusOK, map[string]any{})
	})

	l, err := listen(*socket)
	if err != nil {
		log.Fatal(err)
	}
	log.Fatal(http.Serve(l, mux))
}

func reply(w http.ResponseWriter, status int, body any) {
	if status < 300 {
		w.Header().Set("Content-Type", "application/json")
	} else {
		w.Header().Set("Content-Type", "application/problem+json")
	}
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(body)
}

// listen returns the socket systemd passed the add-on, or one at path when
// it runs by hand.
func listen(path string) (net.Listener, error) {
	if os.Getenv("LISTEN_PID") == strconv.Itoa(os.Getpid()) {
		return net.FileListener(os.NewFile(3, "panel"))
	}
	if path == "" {
		return nil, errors.New("systemd passed no socket; give one with -socket")
	}
	os.Remove(path)
	return net.Listen("unix", path)
}
```

In Python, with nothing but the standard library:

```python
"""Webhook guard refuses webhooks that would send events over plain HTTP."""

import argparse
import json
import os
import socket
import socketserver
from http.server import BaseHTTPRequestHandler


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path != "/health":
            return self.reply(404, {"status": 404, "detail": "There is nothing here."})
        self.reply(200, {"status": "ok", "version": "1.0.0", "apiVersion": "v1"})

    def do_POST(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        call = json.loads(body) if self.path.startswith("/hooks/") and body else {}
        changes = (call.get("changeSet") or {}).get("changes") or []
        index = call.get("change")
        if index is None or index >= len(changes):
            return self.reply(400, {"status": 400, "detail": "This add-on only has a validate hook."})
        if (changes[index].get("after") or {}).get("url", "").startswith("http://"):
            return self.reply(200, {"deny": True, "reason": "Webhooks send events over HTTPS only, so nobody can read them on the way."})
        self.reply(200, {})

    def reply(self, status, body):
        data = json.dumps(body).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json" if status < 300 else "application/problem+json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def address_string(self):
        # Unix sockets have no client address to log.
        return "panel"


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--socket", help="the socket to listen on when systemd passes none")
    args = parser.parse_args()
    if os.environ.get("LISTEN_PID") == str(os.getpid()):
        server = socketserver.UnixStreamServer("", Handler, bind_and_activate=False)
        server.socket.close()
        server.socket = socket.socket(fileno=3)
    elif args.socket:
        if os.path.exists(args.socket):
            os.remove(args.socket)
        server = socketserver.UnixStreamServer(args.socket, Handler)
    else:
        raise SystemExit("systemd passed no socket; give one with --socket")
    server.serve_forever()


if __name__ == "__main__":
    main()
```

In TypeScript on Node.js:

```ts
// Webhook guard refuses webhooks that would send events over plain HTTP.
import { rmSync } from "node:fs";
import { createServer, type IncomingMessage, type ServerResponse } from "node:http";
import { parseArgs } from "node:util";

interface HookCall {
  changeSet?: { changes?: { after?: { url?: string } }[] };
  change?: number;
}

function reply(res: ServerResponse, status: number, body: unknown): void {
  res.writeHead(status, {
    "Content-Type": status < 300 ? "application/json" : "application/problem+json",
  });
  res.end(JSON.stringify(body));
}

async function read(req: IncomingMessage): Promise<string> {
  let body = "";
  for await (const chunk of req) {
    body += chunk;
  }
  return body;
}

const server = createServer(async (req, res) => {
  if (req.method === "GET" && req.url === "/health") {
    return reply(res, 200, { status: "ok", version: "1.0.0", apiVersion: "v1" });
  }
  const call = (req.method === "POST" && req.url?.startsWith("/hooks/") ? JSON.parse(await read(req)) : {}) as HookCall;
  const change = call.change === undefined ? undefined : call.changeSet?.changes?.[call.change];
  if (!change) {
    return reply(res, 400, { status: 400, detail: "This add-on only has a validate hook." });
  }
  if (change.after?.url?.startsWith("http://")) {
    return reply(res, 200, {
      deny: true,
      reason: "Webhooks send events over HTTPS only, so nobody can read them on the way.",
    });
  }
  reply(res, 200, {});
});

const { values } = parseArgs({ options: { socket: { type: "string" } } });
if (process.env.LISTEN_PID === String(process.pid)) {
  server.listen({ fd: 3 });
} else if (values.socket) {
  rmSync(values.socket, { force: true });
  server.listen(values.socket);
} else {
  console.error("systemd passed no socket; give one with --socket");
  process.exit(1);
}
```

The documentation's tests build and run each of these, and call them the way the panel does.

## Try it by hand

Run the add-on on a socket of your own and call it as the panel would, with curl:

```sh
go run . -socket /tmp/guard.sock
curl --unix-socket /tmp/guard.sock http://addon/health
curl --unix-socket /tmp/guard.sock http://addon/hooks/core.webhook.create.validate \
  -H 'Content-Type: application/json' \
  -d '{"point": "core.webhook.create.validate", "kind": "validate", "change": 0,
       "changeSet": {"changes": [{"op": "create", "kind": "core.webhook", "after": {"url": "http://hooks.example.com/"}}]}}'
```

The second call answers `{"deny":true,"reason":"Webhooks send events over HTTPS only, so nobody can read them on the way."}`.

## Capabilities

A capability's methods are posted to `/provide/<capability>/<method>` with the settings an admin saved when they connected the add-on, its secret settings filled in, next to what the method takes:

```json
{"input": {"settings": {"url": "ldaps://ldap.example.com"}, "input": {"username": "ada", "password": "…"}}}
```

So an add-on needs no settings of its own: everything a call needs comes with it, and what a sign-in in progress needs, the panel keeps and sends back.

| Capability | Method | Takes | Answers |
|---|---|---|---|
| `auth-provider` | `describe` | nothing | `{"method": "password"}` for a username and password typed on the panel's own screen, or `{"method": "redirect"}` for the provider's own page, with `"fresh": true` when `begin` takes `fresh` |
| | `check-password` | `{"username", "password"}` | `{"identity": {...}}`, or `{"refused": true, "reason"}` |
| | `begin` | `{"callback", "fresh"}`: where the provider sends the browser back to, and whether to have the person sign in again, which the panel asks when someone confirms it's them, and only of providers whose `describe` says `fresh` | `{"redirect", "state"}`: where to send the browser, and what the panel keeps until it comes back |
| | `complete` | `{"state", "callback", "query"}` | `{"identity": {...}}`, or `{"refused": true, "reason"}` |
| `mfa` | `challenge` | `{"user": {"id", "username", "name", "email"}}` | `{"prompt", "input", "state"}`: what to ask the person, whether they type an answer, and what the panel keeps |
| | `verify` | `{"user", "state", "response"}` | `{"result": "passed"}`, `"pending"` while the person hasn't answered yet, or `"failed"` |
| `notifier` | `send` | A message: `id`, the same on every attempt to deliver it, `title`, `body`, `severity`, `url` and `actionLabel`, the `event` it is about when there is one, and in a summary of quiet hours the messages it stands for, as `digest` | Nothing |
| `dns` | `zones` | nothing | `{"zones": ["example.com"]}`: the zones the provider's account holds |
| | `records` | `{"zone"}` | `{"records": [{"name", "type", "ttl", "value"}]}`: the zone's records |
| | `set-records` | `{"zone", "set": {"name", "type", "ttl", "values"}}` | Nothing. The records of that name and type become those values; no values removes them |
| `importer` | `scan` | nothing | An inventory: `{"source", "accounts": [{"account", "items"}], "items", "warnings"}` |
| | `transfers` | `{"items"}`, the items chosen for import | `{"transfers": [...]}`: how each item's data comes over |
| `ai` | `chat` | A round of a conversation: `{"model", "system", "messages": [{"role", "content", "toolCalls", "toolCallId", "name"}], "tools": [{"name", "description", "schema"}], "maxTokens"}`, with the API key as the `apiKey` setting | The whole answer: `{"text", "toolCalls": [{"id", "name", "arguments"}], "usage": {"input", "output"}, "stop"}` |
| `billing` | `notify` | A notice: `{"id", "event", "time", "account": {"id", "slug", "customer", "service"}, "plan", "reason", "usage": [{"meter", "unit", "value", "limit"}], "period": {"start", "end"}}` | Nothing |
| `failover-ip` | `list` | nothing | `{"addresses": [{"address", "target", "id"}]}`: the account's movable addresses, each once, with the provider's ID of the server each is routed to |
| | `route` | `{"address", "server"}` | Nothing, once the address is routed to the server, by the provider's ID of it |

An identity is `{"subject", "username", "name", "email", "groups", "signedInAt"}`, where `subject` never changes for the person at the provider, and `signedInAt`, an RFC 3339 time, is when they last signed in there, as OpenID Connect's `auth_time` says. After a fresh `begin`, the panel refuses an identity that doesn't say, and one that signed in before the browser left for the provider's page. In the SDKs, a provider that can have people sign in again has `BeginFresh` in Go, `beginFresh` in TypeScript or `begin_fresh` in Python besides `begin`, which `describe` then says. A refusal is a wrong password, or someone the provider doesn't know or turned down; a provider that can't answer, or settings that can't work, answer with problem details instead. The official [LDAP and OpenID Connect add-ons](https://github.com/vilanobeachflorida/racksail/tree/main/addons) implement `auth-provider` in Go.

A DNS provider's names are fully qualified, without the final dot, and its values are written as a zone file writes them: `10 mail.example.com` for an MX record, the text of a TXT record without quotes. The panel checks what it sends and what comes back, and refuses zones that aren't zones' names or come twice, and records that aren't valid or aren't in the zone asked about.

A model provider answers for the assistant, which sends each round of a conversation with the tools the model may call, the model's earlier calls as `toolCalls` of `assistant` messages and their results as `tool` messages. A role is `user`, `assistant` or `tool`. The panel refuses an answer that calls a tool the round didn't offer, gives two calls one ID or calls with arguments that aren't a JSON object, and the assistant runs the calls with the permissions of the person asking, as it does a built-in provider's.

A failover provider is an account at a hosting provider whose floating or failover addresses can be routed to any of its servers, which the network module moves to the server it runs on. An address is an address, or the network of a floating IPv6 block, and servers and addresses go by the provider's IDs of them: a number, a name or an address, which the panel holds every answer to.

A billing system hears what happens to the accounts it bills: an account opened, suspended, unsuspended, slowed down, terminated, reinstated, moved to another plan or removed for good, close to a limit, over it or back within it, and, when its connection asks for usage reports, each account's highest usage of every meter in the month that ended, as `hosting.usage.monthly` with its `period`. `event` is the hosting module's event, `customer` and `service` are the references the billing system gave when it opened the account, and a notice sent again after a failure keeps its `id`, so repeats can be dropped.

An importer describes what a source holds in the items of the portable account archive. The [archive's schema](https://github.com/vilanobeachflorida/racksail/blob/main/spec/schemas/archive.schema.json) describes every item's fields with the shapes they must have, and the [add-on protocol](https://github.com/vilanobeachflorida/racksail/blob/main/spec/addon-protocol.json) every body of `dns`, `importer`, `ai`, `billing` and `failover-ip`, method by method. A site, for one:

```json
{"type": "site", "key": "site:example.com", "title": "example.com",
 "site": {"domain": "example.com", "runtime": "php", "runtimeVersion": "8.2", "root": "public_html"},
 "data": [{"name": "files", "type": "files", "format": "tar"}]}
```

`source` is `{"product", "version", "hostname"}`, with the add-on's name as the product, an account is `{"slug", "name", "email", "plan"}`, by its name on the source, and every item's `key` is unique in the inventory. An account's items are what it has; the inventory's own `items` are what the source holds besides: its plans, which an account's `plan` names by key, and a home server's pools of disks, share users, shares, apps and VMs, which come over as the server's. A pool is `{"name", "type", "disks", "encrypted"}`, its type `parity` for an array of disks with file systems of their own beside disks of parity, or `btrfs`, `zfs` or `xfs` for one file system, and each disk `{"slot", "role", "serial", "sizeBytes", "fileSystem"}`. A transfer fills one item's data, by its `item` key and the `data` name, with one `method`:

| Method | With |
|---|---|
| `rsync` | `ssh` and the absolute `path` on the source |
| `dump` | `ssh` and the `command` to run there, as an argument vector starting with an absolute path |
| `imap` | `imap`: `{"host", "port", "username", "password"}` |
| `download` | `http`: `{"url", "certSha256", "sha256", "header", "prefix", "secret"}`, an https URL, with the file's SHA-256 checked when `sha256` is given; with an `id` instead of `item` and `data`, the file is an archive that `archive` transfers take data out of |
| `archive` | The `path` inside the archive someone uploaded, or inside the download whose `id` is in `archive` |
| `mounted`, `adopt` | The `path` in the source's pools, starting with a pool's name, such as `array/media`, or the slot of an array's data disk, such as `disk1/media`: copied from the disks, or taken where it is when they become the server's own |

`ssh` is `{"host", "port", "user", "hostKey", "key", "password"}`, with the source's host key fingerprint as `ssh-keygen -l` prints it, `SHA256:` and 43 characters, which every connection checks. A transfer never carries a secret's value: `key`, `password` and `secret` name one of the add-on's secret settings by its path in the settings, such as `"password"`, and the panel signs in with what the person saved there. The panel refuses an answer whose transfers fill data the items don't have, name a setting that isn't one of the secrets saved for the migration, or name a host that is this server, written as a loopback or link-local address, an address in shorthand such as `127.1`, or `localhost`. Names are resolved when the panel connects, which refuses an address of this server's own then.

The panel copies every method itself, and an add-on installs nothing for it. A transfer the panel can't copy for the migration, such as a `mounted` one whose pool the inventory doesn't have, is warned of in the plan when the source is scanned and stays behind; [Importers](../importers/) says how each method is copied and when one can't be.

What a transfer says reaches ssh, rsync and the IMAP server as it is, so the panel holds every field to its shape and treats the answer as no more trusted than the source it reads. An ssh `user` is a plain name of letters, digits, `_`, `.` and `-` that starts with a letter or `_`, so it can never be an option such as `-oProxyCommand=…`; ports are between 1 and 65535, or left out for the method's own; an IMAP `username` is one line that doesn't start with `-` or a space; and no path, pattern, command argument, header prefix or item's field holds a line break or any other control character. An `imap` transfer fills mail data only, and a `dump` a database's dump.

## Call the panel

An add-on calls the panel's API over the socket `RACKSAIL_PANEL_SOCKET` names, with the token systemd hands it, which it reads from `$CREDENTIALS_DIRECTORY/token`:

```sh
curl --unix-socket "$RACKSAIL_PANEL_SOCKET" \
  -H "Authorization: Bearer $(cat "$CREDENTIALS_DIRECTORY/token")" \
  http://panel/api/v1/core/webhooks
```

It calls the same API as everyone, described in [Using the API](../../api/overview/), as an actor whose grants are its [permissions](../permissions/): answers hold only what it may read, and the changes it makes go through the change pipeline, with their previews, rules and hooks. An add-on allowed to read secrets reads one at `GET /secrets/<reference>`, with the reference a resource's secret field holds, as long as it may read that resource. `RACKSAIL_ADDON` holds the add-on's own name on the server.

## Package it

The panel installs an add-on from an archive that holds its program, an executable called `addon`, at its top. The program has to run on a Debian 13 server as it is: a Go add-on is one static binary; one in TypeScript or Python is built into a single executable with its runtime, or brings its runtime in the archive. [Publishing add-ons](../publishing/) says how to build the archive and offer it in a catalog.

## The SDK packages

The SDKs in [sdk/](https://github.com/vilanobeachflorida/racksail/tree/main/sdk) follow the protocol's hook API versions: each lists the versions it speaks, newest first, and says whether it speaks one. The examples above need none of them.

| Language | Package | The versions it speaks | Whether it speaks one |
|---|---|---|---|
| Go | `github.com/vilanobeachflorida/racksail/sdk/go`, imported as `addon` | `addon.APIVersions` | `addon.Supports("v1")` |
| TypeScript | `@racksail/addon-sdk` | `apiVersions` | `supports("v1")` |
| Python | `racksail-addon`, imported as `racksail_addon` | `racksail_addon.API_VERSIONS` | `racksail_addon.supports("v1")` |

When the hook API gets a new version, every SDK speaks it in the same release, and deprecated versions keep working for a published period.

### The Go SDK

The Go package serves everything above for you. An add-on starts from its manifest and registers what it answers, and each registration adds itself to the manifest with the hook level it needs, so `go run . manifest` always prints the `addon.yaml` that matches what the program serves:

```go
a := addon.New(addon.Manifest{ID: "deploy-guard", Name: "Deploy guard", Version: "1.0.0", ...})
a.Validate(addon.Hook{Point: "web.site.deploy.validate"}, func(ctx context.Context, c *addon.ValidateCall) error {
	if c.Change.Labels["deploy-freeze"] == "true" {
		return addon.Deny("Deploys of this site are frozen.")
	}
	return nil
})
a.Main()
```

| What | The Go SDK |
|---|---|
| Hooks | `Validate`, `Modify`, `Observe` and `System`, with `addon.Deny` for a refusal. Observe hooks answer at once and run in the background, so a slow one never trips the circuit breaker |
| Capabilities | `ProvideDNS`, `ProvideSignIn`, `ProvideSecondStep`, `ProvideNotifier`, `ProvideAI`, `ProvideBilling` and `ProvideFailoverIPs`, and `Provide` for any method, such as importer's |
| Kinds an add-on adds | `Kind`, with the steps a plan may use: `addon.WriteFile`, `addon.EnsureDir`, `addon.RemovePath`, `addon.ReadFile`, `addon.StatPath` and `addon.ListDir` |
| Routes and screens | `Route` and `Screens`, with `addon.RequestActor` and `addon.FrameOf` for who asks and the frame's address |
| The panel's API | `addon.Panel`, which `Main` connects from the environment, with `List`, `All`, `Get`, `Create`, `Update`, `Delete`, `Action` and `Secret` |

Its `addontest` package fakes the panel for an add-on's tests: it checks the manifest as the panel does, calls the add-on's hooks, capabilities, kinds and routes with only what its permissions let it read, serves the API the add-on calls back and holds those calls to the same permissions, in the panel's order. Changes come filled in as the panel fills them in, in change sets with a title and a risk, and route bodies come in chunks, as the panel's proxy passes them on. A modify hook that changes a field it may not write or adds a change it may not make, a plan whose steps leave the add-on's directory and a DNS provider that answers with records outside the zone fail there as the panel would refuse them.

The official [Cloudflare DNS](https://github.com/vilanobeachflorida/racksail/tree/main/addons/cloudflare-dns), [deploy guard](https://github.com/vilanobeachflorida/racksail/tree/main/addons/deploy-guard) and [chat notifier](https://github.com/vilanobeachflorida/racksail/tree/main/addons/chat-notifier) add-ons are built with it, and are worth reading as examples of a provider, a validate hook, and observe hooks with a kind of their own, as are the [LDAP](https://github.com/vilanobeachflorida/racksail/tree/main/addons/ldap-sign-in) and [OpenID Connect](https://github.com/vilanobeachflorida/racksail/tree/main/addons/oidc-sign-in) sign-ins, which provide `auth-provider`. [Write an add-on](../develop/) walks through building one.

### The Python and TypeScript SDKs

The Python package, `racksail_addon`, and the TypeScript one, `@racksail/addon-sdk`, serve the same protocol with nothing but their language's standard library and Node.js. An `Addon` starts from the manifest as a dictionary or an object, and registers hooks with `validate`, `modify`, `observe` and `system`, capabilities with `provide`, or with a helper for dns, auth-provider, mfa, notifier, ai, billing and failover-ip, such as `provide_sign_in` or `provideSignIn`, kinds with `kind`, and routes, each with the summary the API's documentation shows, and screens with `route` and `screens`; `run` serves the socket systemd passes, or `--socket`, and prints the manifest with `manifest`. Each has a client of the panel's API and a fake panel for tests, `racksail_addon.testing.FakePanel` and `FakePanel` from `@racksail/addon-sdk/testing`, which call the add-on with only what its permissions let it read, fill in change sets and hold its calls back to the same permissions as `addontest` does. An observe hook gets a minute, as in the Go SDK, where it is its context's deadline: then a TypeScript hook's `call.signal` aborts and a Python hook's `call.time_left()` runs out, and the add-on stops waiting for it, so a hook stuck on a slow service never keeps the add-on from stopping. The TypeScript SDK types the bodies of hooks, kinds and the capabilities it has helpers for; importer's are JSON values, as the add-on protocol describes them. Their READMEs in [sdk/python](https://github.com/vilanobeachflorida/racksail/tree/main/sdk/python) and [sdk/ts](https://github.com/vilanobeachflorida/racksail/tree/main/sdk/ts) show a whole add-on and its test.
