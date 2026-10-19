---
title: "Builder"
description: "Runtime build recipes, era-matched build roots, the build cache and custom PHP builds."
---

The builder makes runtimes that no package offers: PHP with exactly the extensions a site needs, an old PHP that a site can't leave yet, or a Node.js, Python or Ruby version with the options you choose. You describe what you want as a recipe, and the builder either downloads a prebuilt bundle that Racksail's build service signed, or compiles it on your server at low priority. Sites then run on it, and switch to a new build when you change the recipe.

The builder is in no profile. It turns itself on when a site or a catalog item needs a custom build, and you can turn it on in **Settings → Modules** to build runtimes yourself. It needs the web hosting module.

## Recipes

A recipe says what to build:

- the **runtime**: PHP, Node.js, Python or Ruby
- its exact **version**, such as `8.4.26`; when you create a recipe you can name a line, such as `8.4`, and it takes the newest release of that line
- for PHP, the **extensions** to build in, besides those every build has (`ctype`, `json`, `pdo_sqlite`, `openssl`, `zlib` and the other defaults). Extensions from PECL, such as `redis` or `imagick`, come with a release; the builder picks the newest one that supports the PHP version, and you can choose another where it offers more than one
- **build options**, such as a thread-safe PHP (`zts`), Argon2 password hashing (`argon2`), Python's profile-guided optimization (`optimizations`) or Ruby's YJIT (`yjit`)
- for PHP, **php.ini defaults** the build carries, such as `memory_limit`. Sites can still set their own

The recipe's **hash** is its identity: the same recipe, however you write it, is the same build. It names the build on disk and in Racksail's registry, so two sites that ask for the same PHP with the same extensions share one build, in one place on disk and in memory.

Open **Builder** in the rail and choose **New build**. The form shows every version the builder knows. Extensions and options a version can't build are greyed out, with the reason:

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

Node.js builds unpack the project's own binaries, which already run on any Linux of their architecture. Roots are made once per Debian release and architecture, with mmdebstrap, and checked against Debian's archive keys. They take about 1.5 GB each.

A build carries the libraries its binaries load, copied from its root, and finds them relative to itself, so a PHP 5.6 built on Debian 8 runs on your Debian 13 server. Only glibc is the server's own, which runs older binaries unchanged.

Runtime versions their upstream no longer fixes, such as PHP before 8.2, are marked **end of life**. Sites that run on them get the strictest sandbox and the web application firewall in blocking mode, and the panel shows a warning beside them.

## Where builds come from

When a recipe has no build on the server yet, the builder looks in this order:

1. **The build cache**, which keeps builds no recipe uses for a while, so going back to one costs nothing.
2. **Racksail's registry**. Racksail's build service publishes prebuilt bundles of popular recipes to the GitHub Container Registry, for amd64 and arm64, signed keyless with Sigstore by Racksail's builds workflow: every PHP version with `opcache` alone and with the extensions most sites need (`apcu`, `bcmath`, `curl`, `exif`, `gd`, `imagick`, `intl`, `mbstring`, `mysqli`, `opcache`, `pdo_mysql`, `pdo_pgsql`, `redis`, `soap`, `sodium` and `zip`, and for PHP 5 and 7 also `mcrypt`, `mysql` and `xmlrpc`, as far as each version builds them), and every Node.js, Python and Ruby release the builder knows, Ruby with YJIT where it has it. The server checks the signature against the trusted root it pins before it unpacks anything, and a bundle without that signature is refused, wherever it came from.
3. **A build on your server**. The build runs as a transient service, `racksail-build-<hash>.service`, as the user `racksail-builder`, inside its root, without network, at idle CPU and disk priority and within the memory and time the build cache allows. The sources are downloaded first and checked against the checksums the builder pins for every release.

The recipe's page shows the latest build with its log, line by line while it compiles. A PHP build takes from five to thirty minutes on a small server, depending on its extensions.

## Switching builds

Each recipe has a **link**, `/opt/racksail/runtimes/current/<recipe>`, that leads to the build in use; what runs on the recipe runs from it. When you change a recipe, its new build is made while the old one keeps running. Once the new build is ready, the link moves to it in a single step and the services that run on it restart. If the recipe has checks, such as the site answering, and one fails, the link moves back and the services restart on the build before. The recipe then says what failed, and isn't tried again until you change it.

**Roll back** on a recipe's page goes back to the build before the last change at once: it puts the previous settings back, and the build is still in the cache. You can also undo the change itself, like any other.

**Rebuild** compiles a recipe on your server again and swaps the new build in, for a build that seems broken.

## Sites and the catalog

The catalog has an item for each PHP line, from PHP 5.4 to 8.5, whose recipe is the line's prebuilt build with the extensions most sites need; installing one makes that recipe, and upgrading it moves the recipe to the line's newest release.

A site that needs a runtime no package offers asks the builder for one, and its page gets a **Runtime build** tab. **Change extensions** there opens the site's recipe: add `imagick`, preview the change, and the site switches to the new build once it is ready, or stays where it was if it fails.

## The build cache

**Settings → Builder → Build cache** sets how the builder keeps builds:

| Setting | Default | What it does |
|---|---|---|
| Keep unused builds | 14 days | How long a build no recipe uses stays, so going back to it doesn't build it again |
| Keep unused build roots | 30 days | How long a root no build used stays |
| Most the cache may hold | no limit | Unused builds go first, those used longest ago first |
| Prebuilt bundles from | Racksail's registry | A mirror of it, if you keep one; bundles must carry Racksail's signature either way |
| Compile every build here | off | Never downloads prebuilt bundles |
| Compile jobs, memory and time | half the processors, 2 GB, 4 hours | The limits of a build on this server |

The cache cleans itself up every hour. **Clean up now** removes every build and root nothing uses at once, after a preview of what goes.

## Command line and API

Recipes are resources of the kind `builder.recipe`, so everything the screens do is in the API and the command line:

```sh
racksail builder recipe create --runtime php --version 8.4 --dry-run
racksail builder recipe rollback brcp_01jz...
racksail builder recipe bundle 1aa4210709c2eca3f6288662ccfdd38f2662038ad8d8dbf32ee0da0b7714cd74
racksail builder recipe offers
```

`GET /api/v1/builder/offers` lists what can be built, version by version, with the reason for each extension a version can't build. `GET /api/v1/builder/bundles/{hash}` says what the server has of the build of a recipe hash.

## Removing the builder

Turning the builder off stops builds that run; recipes and their builds stay. Removing it with its data deleted removes every build it installed, the links, the build roots and the cache, and the user builds run as, after a preview. Sites that ran on builds need another runtime first.
