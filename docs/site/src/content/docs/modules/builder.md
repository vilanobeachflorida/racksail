---
title: "Builder"
description: "Runtime build recipes, era-matched build roots, the build cache and custom PHP builds."
---

The builder makes runtimes that no package offers: PHP with exactly the extensions a site needs, an old PHP that a site can't leave yet, or a Node.js, Python or Ruby version with the options you choose. You describe what you want as a recipe, and the builder either downloads a prebuilt bundle that Racksail's build service signed, or compiles it on your server at low priority. A site whose runtime settings say **Build with the builder** gets a recipe of its own, built with its extensions; a site can also run on any recipe's build by naming it.

The builder is in no profile. It needs the web hosting module, and while web hosting is on, it turns itself on when someone who may turn modules on, as the server's admins may, installs a catalog item that needs a custom build, such as the runtime of a PHP line no package carries any more, in the same change as the install, which its preview shows; otherwise turn it on in **Settings → Modules**, as installing such an item into an account tells the account's own people to have done.

## Recipes

A recipe says what to build:

- the **runtime**: PHP, Node.js, Python or Ruby
- its **version**: a release, such as `8.4.26`, which the recipe stays on, or a line, such as `8.4`, or `24` for Node.js, which follows the line's newest release. When an update of Racksail brings a new release of the line, the recipe moves to it as it would for any change of yours, and back if the new build's checks fail
- for PHP, the **extensions** to build in, besides those every build has (`ctype`, `json`, `pdo_sqlite`, `openssl`, `zlib` and the other defaults). Extensions from PECL, such as `redis` or `imagick`, come with a release; the builder picks the newest one that supports the PHP version, and you can choose another where it offers more than one
- **build options**, such as a thread-safe PHP (`zts`), Argon2 password hashing (`argon2`), Python's profile-guided optimization (`optimizations`) or Ruby's YJIT (`yjit`)
- for PHP, **php.ini defaults** the build carries in its own `php.ini`, such as `memory_limit`. They apply where PHP reads the build's `php.ini`: the `php` command and other commands run from the build, and modules that run the build as it is. A site's PHP-FPM reads only the site's `php.ini`, which web hosting writes from the site's settings, so set what a site needs there; the defaults don't reach it

The recipe's **hash** is its identity: the same recipe, however you write it, is the same build. It names the build on disk and in Racksail's registry, so two sites that ask for the same PHP with the same extensions share one build, in one place on disk and in memory. The hash also covers how the recipe is built: the sources and options the builder's tables give, the packages of its build root and the build scripts. When an update of Racksail changes any of those for a recipe, the recipe has a new hash, so it is built again, prebuilt or here, and what runs on it switches to the new build.

New releases of the lines upstream still fixes come with Racksail's updates, after a test server built them. Releases stay in the builder's tables once they are there, so a recipe pinned to `8.4.26` keeps building after `8.4.27` arrives. If you go back to an older Racksail that doesn't know a recipe's release, the build in use stays in use, and the recipe says it can't be built again.

Open **Builds** in the sidebar and choose **New build**. The form shows every version the builder knows. Extensions and options a version can't build are greyed out, with the reason:

| Reason | Example |
|---|---|
| The version doesn't have it | `mysql` was removed in PHP 7.0; `ffi` arrived in 7.4 |
| Its build root lacks a package | `imap` needs c-client, which Debian 13, where PHP 8.5 builds, doesn't have |
| A library or compiler is too old | `rdkafka` 6 needs librdkafka 0.11, newer than Debian 9 has for PHP 7.1 |

**Preview the build** shows what the recipe does before anything happens: whether a prebuilt bundle is downloaded, and how large it is, or what compiling it here downloads, the build root included the first time.

## Builds that match their years

An old PHP doesn't build with today's compilers and libraries: PHP 5.6 wants OpenSSL 1.0 and a `freetype-config` that Debian dropped years ago. So each version is built in a **build root** of its own years, a minimal Debian made from [snapshot.debian.org](https://snapshot.debian.org/) as it was on a fixed day, with the compilers and libraries that version was made for:

| Debian | PHP | Python | Ruby |
|---|---|---|---|
| 8 (jessie) | 5.4, 5.5, 5.6, 7.0 | | |
| 9 (stretch) | 7.1, 7.2, 7.3 | | |
| 10 (buster) | 7.4 | | |
| 11 (bullseye) | 8.0, 8.1 | 3.9, 3.10 | |
| 12 (bookworm) | 8.2, 8.3, 8.4 | 3.11, 3.12 | 3.1, 3.2, 3.3 |
| 13 (trixie) | 8.5 | 3.13 and later | 3.4 and later |

Node.js builds unpack the project's own binaries, which already run on any Linux of their architecture, so they need no build root. Roots are made once per Debian release and architecture, with mmdebstrap, and apt checks each snapshot against Debian's archive keys. The snapshots of Debian 8 and 9 are signed only by keys that have expired since; Debian 13's apt checks a signature as of when it was made, when those keys were valid, so they still verify. On the day of Debian 8's snapshot its security archive no longer had arm64, which Debian's long-term support had dropped a few weeks before, so its arm64 root has Debian 8.11 alone. Roots take about 1.5 GB each.

A build carries the libraries its binaries load, copied from its root, so a PHP 5.6 built on Debian 8 runs on your Debian 13 server. Only glibc is the server's own, which runs older binaries unchanged. A build also finds everything else it holds relative to itself: PHP's `php`, `php-fpm` and the other commands are small scripts that find the build's `php.ini`, `conf.d` and extensions beside them, Python's and Ruby's commands run the interpreter beside them, and the libraries are found from each binary's own directory. So a build runs from any directory it is copied or mounted at.

Builds are installed in `/opt/racksail/runtimes/builds/<hash>`, read-only, owned by root, and marked complete only once every file is in place.

Runtime versions their upstream no longer fixes, such as PHP before 8.2, are marked **end of life**. Sites that run on them get the strictest sandbox and the web application firewall in blocking mode, and the panel shows a warning beside them.

## Where builds come from

When a recipe has no build on the server yet, the builder looks in this order:

1. **The build cache**, which keeps builds no recipe uses for a while, so going back to one costs nothing.
2. **Racksail's registry**. Racksail's build service publishes prebuilt bundles of popular recipes to the GitHub Container Registry, for amd64 and arm64, signed keyless with Sigstore by Racksail's builds workflow: every PHP version with `opcache` alone and with the extensions most sites need (`apcu`, `bcmath`, `curl`, `exif`, `gd`, `imagick`, `intl`, `mbstring`, `mysqli`, `opcache`, `pdo_mysql`, `pdo_pgsql`, `redis`, `soap`, `sodium` and `zip`, and for PHP 5 and 7 also `mcrypt`, `mysql` and `xmlrpc`, as far as each version builds them), and every Node.js, Python and Ruby release the builder knows, Ruby with YJIT where it has it. The server checks the signature against the trusted root it pins before it unpacks anything, and a bundle without that signature is refused, wherever it came from. Each bundle also says inside, in the part the signature covers, which recipe hash and architecture it was built as, and the server checks that before it installs it, so a registry or mirror can't hand over an older build, another recipe's or one for the other processor under a recipe's name.
3. **A build on your server**. The build runs as a transient service, `racksail-build-<hash>.service`, as the user `racksail-builder`, inside its root, without network, at idle CPU and disk priority and within the memory and time the build cache allows. The sources are downloaded first and checked against the checksums the builder pins for every release. The first build on a server installs mmdebstrap and adds the user, which its preview lists.

Builds on your server compile one at a time, unless the build cache allows two, so they leave room for everything else the panel does. The others wait their turn, and when a build ends, the accounts that have builds waiting take turns, so one account's many builds don't hold up another's. Recipes with the same hash share one build. A build that fails isn't started again by itself: its log says what went wrong, and **Rebuild**, or changing the recipe, tries again. A build you cancel from the jobs drawer waits for **Rebuild** too, while one that stopped because the panel restarted or the builder was turned off starts again on its own.

The recipe's page shows the latest build with its log, line by line while it compiles. A PHP build takes from five to thirty minutes on a small server, depending on its extensions.

## Switching builds

Each recipe has a **link**, `/opt/racksail/runtimes/current/<recipe>`, that leads to the build in use; what runs on the recipe runs from it. When you change a recipe, its new build is made while the old one keeps running. Once the new build is ready, the link moves to it in a single step and the services that run on it restart. If a service doesn't start on the new build, or the recipe has checks, such as the site answering, and one fails, the link moves back and the services restart on the build before. The recipe then says what failed, and isn't tried again until you change it. Each check waits at most a minute, and all of a recipe's checks three minutes.

The recipe's page says how a switch that didn't work ended: back on the build before, which keeps running; on the new build when it was the recipe's first and there was nothing to go back to; or, rarely, with going back failing too, which it says with the reason. A switch the panel was restarted in the middle of restarts the services and runs the checks again when the panel is back, rather than take the new build as working. A switch that stops before the link moves, as when a service it would restart isn't the account's, changes nothing and is tried again later.

On a recipe of an account, which services restart and the checks are set by the module the recipe is made for, such as web hosting for a site's PHP, or by an admin; the account's own people change the rest of the recipe. The services must run in the account's own slice: a switch that would restart another account's service, or one of Racksail's own, stops before the link moves.

**Roll back** on a recipe's page goes back to the build before the last change at once: it puts the previous settings back, and the build is still in the cache. You can also undo the change itself, like any other.

**Rebuild** compiles a recipe on your server again and swaps the new build in, for a build that seems broken or one that failed. It waits for its turn like any build, and isn't taken while a build of the recipe runs.

## Sites and the catalog

The catalog has an item for each PHP line from 5.4 to 8.5, and for the Node.js, Python and Ruby lines sites run on. Those the web hosting module installs itself, PHP 5.6 to 8.5 from packages.sury.org among them, are [its items](../web/#runtimes-from-the-catalog). The builder's are the lines only it makes, such as PHP 5.4 and 5.5, Python 3.15 and the Ruby versions Debian doesn't ship: each item's recipe is the line's prebuilt build, for PHP with the extensions most sites need. Installing one makes that recipe. It names the line, so it builds the newest release your Racksail knows, and moves to the next one with the update of Racksail that brings it. While the registry has no build of a release, the server compiles one, and the item waits until that's done. A site keeps the build its settings name until they name the new one.

**Build with the builder**, in a site's runtime settings, has the builder make the site's runtime. The site gets a recipe of its own, of its runtime and version, which can be a line no package offers any more, such as PHP 5.6, or an exact release, such as `8.4.26`. For PHP, the recipe has the extensions every PHP site gets, `bcmath`, `curl`, `gd`, `intl`, `mbstring`, `mysqli`, `opcache`, `pdo_mysql`, `pdo_pgsql`, `pgsql` and `zip`, as far as the version has them, and those in the site's PHP settings, which may be any extension the builder builds for the version. The site's services run the runtime from the recipe's link, so:

- the first time, the site is set up while its build is made and starts once it is in place; until then, deploys and tools wait for it
- changing the site's version or extensions builds again while the site keeps running, then switches the site to the new build and restarts its services
- when the site's PHP or its other services don't start on the new build, the site goes back to the build before, and the recipe says what went wrong; change the site's settings again to try something else
- deleting the site, or turning **Build with the builder** off, removes its recipe; its builds stay in the cache for its days

The site's page says which build it runs on and whether a new one is being made, and its **Runtime build** tab shows the recipe, the build in use and the latest build's log. The recipe follows the site's settings, so its page in the builder has no form to change it and no button to delete it. While the builder is off, a site can't ask it for a new build, but its other settings still change, and it keeps running on the build it has.

A site can instead name a build by its hash: copy the hash from a recipe's page into **Custom build** in the site's runtime settings. Web hosting then runs the site's PHP from `/opt/racksail/runtimes/builds/<hash>`, read-only inside the site's sandbox, with the site's own `php.ini` and the build's extensions, and the site waits until the build is on the server. Such a site keeps the build it names when the recipe changes, so a new build reaches it only when you put the new hash in its settings, and the previous hash back if something is wrong.

A site may name a build no recipe here makes, such as one copied from another server. Its **Runtime build** tab then asks Racksail's registry, whose builds say which recipe they were made from: when the registry has the build and its recipe gives the same hash here, **Make its recipe** makes that recipe, after a preview, which installs the registry's build with its signature checked, as for any prebuilt recipe. A build another release of Racksail made can have a recipe that hashes differently here; the tab then says so.

With the [Multi-server](../cluster/) module, the builder builds and keeps its builds on the panel's own server, so only a site there runs on one: a site on another server can't ask for one or name one, and an account with such a site moves only to the panel's own server.

A build a site runs stays while the site runs it, even when no recipe uses it any more: the cache's cleanup leaves alone every build a Racksail service runs from. Other builds no recipe uses are removed once the cache's days for unused builds are up, so keep the recipe of a build you may want to go back to.

Other modules can ask the builder for a recipe of their own the same way, through its `builder.runtimes` capability, and run what they make from the recipe's link, so a change of the recipe switches them to the new build with its checks and rollback, as described above. A recipe made for something that was deleted while the builder was off is removed once the builder is on again.

## The build cache

**Settings → Builder → Build cache** sets how the builder keeps builds:

| Setting | Default | What it does |
|---|---|---|
| Keep unused builds | 14 days | How long a build no recipe uses stays, so going back to it doesn't build it again |
| Keep unused build roots | 30 days | How long a root, or a downloaded source, no build used stays |
| Most the cache may hold | no limit | Unused builds go first, those used longest ago first |
| Prebuilt bundles from | Racksail's registry | A mirror of it, if you keep one; bundles must carry Racksail's signature either way |
| Compile every build here | off | Never downloads prebuilt bundles |
| Compile jobs, memory and time | half the processors, 2 GB, 4 hours | The limits of a build on this server |
| Builds at once | 1 | How many builds compile at once, at most 2; the others wait their turn |

The cache cleans itself up every hour, and as soon as you save new settings. **Clean up now** removes every build, root and downloaded source nothing uses at once, with what builds that stopped halfway left, after a preview of what goes, and then says what it removed and freed. Nothing a running build uses is removed, and no build a service runs from.

## Command line and API

Recipes are resources of the kind `builder.recipe`, so everything the screens do is in the API and the command line:

```sh
racksail builder recipe create --runtime php --version 8.4 --dry-run
racksail builder recipe rollback brcp_01jz...
racksail builder recipe bundle 1aa4210709c2eca3f6288662ccfdd38f2662038ad8d8dbf32ee0da0b7714cd74
racksail builder recipe offers
```

`GET /api/v1/builder/offers` lists what can be built, version by version, with the reason for each extension a version can't build. `GET /api/v1/builder/bundles/{hash}` says what the server has of the build of a recipe hash, and, when no recipe here makes it, what the registry has of it, with the recipe that makes it.

## Removing the builder

Turning the builder off stops builds that run, which start again when it is turned back on; recipes and their builds stay. Removing it with its data deleted removes every build it installed, the links, the build roots and the cache, and the user builds run as, after a preview. Sites that ran on builds need another runtime first, while the builder is still on: turn **Build with the builder** off, or remove the custom build, in their runtime settings. While a site still builds with the builder, removing it with its data is refused, on or off, and the refusal names the site, since the site runs from its own recipe's build.
