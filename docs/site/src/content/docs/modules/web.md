---
title: "Web hosting"
description: "Sites, domains on sites, runtimes, deploys, releases, staging, previews, per-site rules and temporary URLs."
---

The web hosting module runs websites and web applications. Each site belongs to an account, runs as that account's user in a sandbox of its own, and is served by the edge, which gets its certificates. Software a site needs, such as a PHP or Node.js version, is installed the first time a site needs it and removed when the last site that used it goes.

## Adding a site

**Web hosting → Add a site** asks two things: where the site's files come from, and its domain and what it runs on.

- **A Git repository.** Each deploy fetches a branch, tag or commit and builds it into a new release. Public repositories work over HTTPS; for a private one, make a deploy key on the site's **Deploys** tab and add it to the repository as a read-only deploy key.
- **A zip of its files.** Each upload becomes a release, the same way.
- **Files edited in place.** One copy of the files, changed through the file manager, SFTP or the app's own updates. There is nothing to deploy.
- **An app from the catalog**, such as WordPress, installed ready to use.

Every site gets a temporary address right away, such as `shop-acme.web1.racksail.com`, which works before its own domain points to the server.

## Stacks and runtimes

A site's stack says what runs it:

| Stack | What runs |
| --- | --- |
| Static files | The edge serves the files itself; nothing else runs. |
| PHP | PHP-FPM, one pool per site, PHP 5.6 to 8.5. |
| PHP with .htaccess | Apache per account in front of the site's PHP-FPM, for sites that need `.htaccess` files. |
| Node.js | Node 18 to 26, from the official release archives. |
| Python | Python 3.9 to 3.14, installed with uv, with the site's dependencies in its own environment. |
| Ruby | Ruby 3.3 from Debian; other versions from builder bundles. |
| Bun, Deno | Their official release archives. |
| A program | A binary the site's build makes. |
| A container image | The image, run with rootless Podman as the account. |
| An Incus instance | Requests go to a system container or virtual machine of the virtual machines module. |

Where the software comes from, and how it is checked:

- PHP comes from the packages.sury.org repository, whose signing key is pinned in Racksail, and which may only provide PHP's packages. The distribution's own PHP-FPM and Apache services stay stopped: sites run their own.
- Node.js comes from nodejs.org. Each archive is checked against `SHASUMS256.txt`, whose signature is checked against the Node.js release keys pinned in Racksail.
- uv, Bun, Deno, Composer and WP-CLI are checked against SHA-256 checksums pinned in Racksail. uv installs Python and checks each build it downloads.
- Ruby, Apache, Git, Hugo and Podman come from Debian.
- A version Racksail doesn't ship can be built by the builder module; sites refer to it by its recipe's hash, and the bundle is used once the builder has made it.

Patch releases follow automatically: a site names a line, such as PHP 8.4 or Node 24, and moves to each new patch release, restarting on it.

### Versions past their end of life

Sites can keep running on versions that no longer get security fixes, so moving them can be planned. Such a site is marked in the list, the attention inbox says so, and it runs in the strictest sandbox, with the firewall blocking attacks whatever its own setting.

## Frameworks

Racksail knows how 19 frameworks are built and run: WordPress, Laravel, Symfony, Drupal, Joomla, Magento, Next.js, Nuxt, Astro, SvelteKit, NestJS, Express, Django, FastAPI, Flask, Ruby on Rails, Hugo, Jekyll and Eleventy. A preset gives the build, the commands run before and after a release goes live (such as Laravel's migrations), shared folders kept between releases (such as WordPress's uploads), the processes, scheduled jobs (such as WordPress's cron), PHP settings and the cookies the page cache leaves alone. Leave the framework to Racksail and it detects it from the files of each release.

## Deploys and releases

A deploy:

1. fetches the commit or takes the upload into a new release folder,
2. links the shared folders into it,
3. runs the build as the site's account in a transient unit with the build's limits, its memory, CPU and time capped,
4. runs the commands set to run before the release goes live,
5. switches the site's `current` link to the release in one step, so visitors see the old release or the new one and never half of each,
6. restarts the site's processes one copy at a time, reloading PHP-FPM gracefully, and runs the commands set to run after.

A release that doesn't build never goes live, and the inbox says so with its log. The last five releases are kept, or as many as the site's settings say, and **Go back to this** on the **Deploys** tab makes an older one live again.

### Webhooks and previews

On the **Deploys** tab, **Set up the webhook** gives the address and the secret to add to the repository's webhooks. GitHub, GitLab, Gitea, Forgejo and other hosts that sign their webhooks the same way work. A push to the production branch deploys the site when it deploys automatically. With previews on, every other branch pushed gets a preview of its own at an address of its own, redeployed on each push and removed when the branch is deleted or hasn't had a push for 14 days.

## Domains

A site serves a domain once it is verified, so nobody can take another person's domain:

- its DNS zone is on this server and belongs to the same account,
- it has a TXT record `_racksail-verification.<domain>` with the token the **Domains** tab shows,
- the verification file is served at the domain, or
- the domain already points to the server.

When the DNS module hosts the zone, the site's records are made there. Otherwise the **Domains** tab lists the records to make where the domain's DNS is hosted, and **Look them up** says which are in place. The www address can redirect to the bare domain, the other way round, answer as well, or not exist.

## Processes, sleeping and scheduled jobs

The web process of a site that isn't busy sleeps: its socket stays open and the first request starts it again within a moment, so idle sites use no memory. **Always on** keeps it running. Workers, such as a queue, run all the time, and each process can run several copies. Scheduled jobs run as systemd timers, with crontab lines, shortcuts such as `@daily`, or systemd calendar events.

Commands are a program and its arguments, quoted as in a shell. They don't run through a shell, so operators such as `&&` and `|` aren't accepted.

## Environment

Variables in **Settings → Environment** reach every process, build and job of the site. Encrypted variables, such as API keys, are kept encrypted and never shown again. A site with a database from the databases module gets its connection as `DB_CONNECTION`, `DB_HOST`, `DB_PORT`, `DB_DATABASE`, `DB_USERNAME`, `DB_PASSWORD` and `DATABASE_URL`.

## Staging

**Make a staging copy** on a site's **Overview** makes a copy with the same settings at a temporary address, filled with production's live files and, when asked, a copy of its database in one of its own, with production's address rewritten for WordPress. Search engines are kept out. **Push to production** copies the staging site's files, its database or both back, after a snapshot of production where the storage allows one; **Copy production again** starts over.

## PHP

**Settings → PHP** sets the memory limit, upload and form sizes, time limits, input variables, the number of workers, the time zone, extensions and OPcache, including its JIT. Lines of your own, such as `max_input_time = 120`, go in the advanced php.ini editor and come after Racksail's.

## Rules

A site's rules run on the edge before the site answers:

- redirects and rewrites, with `{uri}`, `{path}` and `{query}` standing for parts of the request,
- headers, a preset of security headers and HSTS,
- protected paths that ask for a username and password,
- addresses let in or kept out, for the whole site or under a path,
- CORS for pages of other origins, and hotlink protection,
- error pages and a maintenance page, which addresses you name still get past,
- the web application firewall, Coraza with the OWASP Core Rule Set, detecting or blocking,
- what happens to search engines, AI crawlers and other bots, with robots.txt,
- the page cache, which answers anonymous visitors without asking the site and leaves alone visitors with the framework's sign-in cookies.

## Logs

The **Logs** tab shows the application's log, PHP's errors, the edge's log of visits and each release's deploy log, filtered by text and followed as they grow.

## Suspending a site

**Suspend** takes a site offline: nothing of it runs, and visitors get a page saying so, in the server's theme. **Bring back online** reverses it.

## For administrators

- A site's files are in `/srv/racksail/accounts/<account>/sites/<name>`: `releases`, `shared`, `logs`, `tmp` and the `current` link, or `files` for a site edited in place. Its generated configuration is in `/etc/racksail/generated/web/<site>`.
- Its units are named `racksail-site-<account>-<name>`: the socket the edge connects to, the wake proxy, the processes and the timers of its jobs. Apache runs as `racksail-apache-<account>`.
- Runtimes are in `/opt/racksail/runtimes/<runtime>/<version>`, with a link from each line to its current patch release.
- Every process runs as the account's user with the account sandbox: a read-only system, no access to other accounts or to Racksail's own sockets, no new privileges and no listening sockets but its own.
- Two system hook points let add-ons patch what the module generates: `system.phpfpm.pool`, a site's PHP-FPM pool, and `system.caddy.config`, each route the edge serves a site with. Patches can't change the pool's sockets and error log, or a route's names and certificates, and a patched document has to load.
- The module adds the `web.site`, `web.runtime`, `web.preview`, `web.publication` and `web.certificate` kinds, with the usual permissions for each operation and action.
