---
title: "Try it without a server"
description: "Run the whole panel on your own computer against a simulated server with racksail dev."
---

`racksail dev` runs the panel, the agent and the edge in one process on your own computer, against a simulated Debian 13 server. Nothing touches your machine: the simulated server, the panel's database and secrets, and the edge's certificates are all kept in its data directory, so a restart carries on where you left off. It works on macOS and Linux, needs no root, and is how Racksail is developed.

## Run it

You need Go 1.27, Node.js 22.23.4 or later with npm (24.15 or later on Node.js 24), git and make.

```sh
git clone https://github.com/vilanobeachflorida/racksail.git
cd racksail
make build
bin/racksail dev
```

Open http://127.0.0.1:7070. You're signed in as the developer, an admin of the simulated server.

To work on Racksail itself, `make dev` runs the same thing plus the UI's development server with hot reload on http://127.0.0.1:5173.

## What's simulated

The simulated server looks like a fresh install with a few empty disks and a network interface. When the panel installs a package, writes a file, starts a service or creates a disk pool, the simulated server changes the way a real one would, so previews, jobs, health checks and undo all behave as they do on a server. It also takes about as long as a small real server to install packages and start services. What reaches the outside world, such as certificates and email delivery, is simulated too, and the world's DNS answers with what the simulated server's own name server serves, so checks of a domain's records find what it publishes.

## Options

| Option | What it does |
|---|---|
| `--addr` | Where the panel listens, 127.0.0.1:7070 by default |
| `--edge-http`, `--edge-https` | Where the edge serves sites once a module adds a route; port 0 picks free ports |
| `--data` | The directory it keeps the simulated server, the panel's state and its sockets in, `.dev` by default |
| `--fresh` | Starts over with a newly installed server and no saved state; deleting the data directory does the same |
| `--usb` | Has a newly installed server run from a [USB stick](../../install/usb-stick/), so give it with `--fresh`. Start `racksail dev` again after that server restarts |
| `--sign-in` | Asks you to sign in, as a server does, instead of signing you in as the developer. The first start prints a setup code for making the first admin |
| `--downloads` | A directory whose files the simulated server downloads, each at `https://` and its path there, such as stand-ins for the archives a catalog's items download, which installs check and unpack |

To run two instances side by side, give each its own addresses and data directory:

```sh
bin/racksail dev --addr 127.0.0.1:7170 --edge-http 127.0.0.1:0 --edge-https 127.0.0.1:0 --data .dev-2
```

## Limits

`racksail dev` signs everyone who reaches it in as the developer, an admin, unless they sign in themselves, so it only listens on loopback addresses: 127.0.0.1, ::1 or localhost. It refuses anything else, `--sign-in` or not. Use a real install for anything other people reach.
