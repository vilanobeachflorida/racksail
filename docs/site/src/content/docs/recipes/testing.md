---
title: "Testing recipes"
description: "Check a recipe with the catalog tool, try it on the simulated server with racksail dev, then on a real one."
---

A recipe is tested in three steps: the catalog tool checks it as the panel will read it, the simulated server shows what installing it does, and a real server shows that what it installs works.

## Check it

From a checkout of the repository:

```sh
go run ./catalog/tool validate -dir my-catalog
```

The tool checks every item against the schemas and the catalog's rules, with the same code the panel reads recipes with, and reports every problem it finds at once, with the file it's in:

- the recipe's fields, inputs, references and dependencies, and that password and secret inputs only go into secret fields
- the icon: an SVG or PNG file without scripts, event handlers or references to anything outside it
- the item's files: at most 64, of at most 2 MiB each and 8 MiB in all, without symbolic links
- at least one health check, and an install test that gives every required input a value the recipe accepts
- for a theme or an add-on, that its package and its recipe agree on its id, version and license

For the official catalog, `make catalog-check` does the same, and `make check` runs it with the Go tests.

When the recipe downloads files, let the tool fill in their checksums and sizes rather than copying them by hand:

```sh
go run ./catalog/tool pin -write my-catalog/apps/notes
```

It downloads each file the recipe lists, and corrects the recipe where the checksum or size differ. Without `-write` it only reports. Check the signature of what it downloaded yourself the first time, the way upstream says to.

## Try it on the simulated server

[`racksail dev`](../../getting-started/try-without-a-server/) runs the panel against a simulated server on your own computer, which is the quickest way to see the preview of an install, the resources it creates and what each one does to the server.

1. Make a signing key for your catalog, if you have none yet, and build the catalog:

   ```sh
   go run ./catalog/tool keygen -private dev.key -public dev.pub
   go run ./catalog/tool index -dir my-catalog -name mine -key dev.key -out public/
   python3 -m http.server 8000 -d public
   ```

2. Run `bin/racksail dev`, turn on the marketplace module and the modules the recipe needs in **Settings → Modules**, and add the catalog with your public key:

   ```sh
   curl -X POST "http://127.0.0.1:7070/api/v1/core/catalogs" -d '{
     "spec": {"name": "mine", "title": "My recipes", "url": "http://127.0.0.1:8000/", "keys": ["'"$(tail -n 1 dev.pub)"'"]}
   }'
   ```

3. Preview the install, then apply it:

   ```sh
   curl -X POST "http://127.0.0.1:7070/api/v1/catalog/install?dryRun=true" -d '{
     "catalog": "cat_...", "item": "notes", "scope": {"level": "server"}, "inputs": {"domain": "notes.example.test"}
   }'
   ```

After changing the recipe, build the index again and fetch the catalog again with its **Fetch now** action. Each build is newer than the last, so the panel takes it.

The simulated server installs packages, writes files and starts services the way a real one would, so `resource` and `unit` checks pass or fail as they would on a server. Checks that go over the network, such as an `http` check of the app's address, need the app to run for real.

## Try it on a real server

Install Racksail on a test server or a virtual machine, such as one from the [cloud images](../../install/cloud-images/), add your catalog the same way, with an `https` URL, and install the item with the values of its install test. The install's health checks run as part of applying it, so a change set that applies is an install that works; the installation's status then shows them again every five minutes.

On Linux with KVM, the repository's QEMU harness does all of this on a virtual machine: it sets up a server, installs the item with the values of its install test, checks that its containers keep running, keeps a database on it for a while when it is a database server, and uninstalls it. With `-app-from`, the folder of the version people have, it also upgrades that one:

```sh
make cross cloud-image
go run ./test/qemu -cloud-image build/cloud/debian-13-genericcloud-amd64.qcow2 -binary bin/racksail-linux-amd64 \
  -app my-catalog/apps/notes
```

## The install test

`tests` in the recipe is its install test:

```yaml
tests:
  inputs: {domain: notes.example.test, adminPassword: correct-horse-battery}
  timeoutSeconds: 300
```

The catalog tool checks that every input the recipe requires has a value there that the recipe accepts, and that `timeoutSeconds` is set. To run the test yourself, install the item with those inputs on a fresh server, as in [Try it on a real server](#try-it-on-a-real-server): it passes when the change set applies, since the install ends with its health checks and gives each of them its whole timeout to pass.

Every official recipe has an install test, and `make check` runs those of the apps, stacks, runtimes, services and themes on a simulated server. Each PHP app is published in a signed test catalog, installed into an account with its test's inputs, checked, upgraded to a newer release and uninstalled, in `test/catalog/phpapps`; tests that run the marketplace module with the web, databases and containers modules do the same for the other web apps, the starters and the stacks, in `modules/all`, and the catalog tool's own tests for the apps for home servers. Their downloads are stand-ins the tests build, served at the recipes' own addresses, so nothing goes over the network. Every runtime, service and theme is installed on a simulated server by the tests of the module that installs it: web hosting and the builder, databases, and the marketplace. When an item's install doesn't work, its maintainers list it under `broken` in the catalog's `maintenance.yaml`, with why and since when; panels show it as broken and don't install it until it's fixed.

## New versions

The official catalog keeps itself up to date. Renovate looks for new versions of what its recipes install, and a workflow takes up each one after five days, or two weeks for a new major version: it installs the version people have on a virtual server, upgrades it to the new one, then installs the new one afresh. What works is published, and panels offer it as an upgrade. What fails three times gets an issue that says why.

The runtimes and database engines that Racksail's modules install, such as PHP and MySQL, get their new patch releases the same way, once each file was checked against its vendor's signature, as far as the vendor signs it. Servers get those with Racksail's next release. The [catalog's README](https://github.com/vilanobeachflorida/racksail/blob/main/catalog/README.md#updates) has the details.
