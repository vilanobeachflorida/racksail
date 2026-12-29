---
title: "Web hosting"
description: "Sites, domains on sites, runtimes, deploys, releases, staging, previews, per-site rules and temporary URLs."
---

The web hosting module runs websites and web applications. Each site belongs to an account, runs as that account's user in a sandbox of its own, and is served by the edge, which gets its certificates. Software a site needs, such as a PHP or Node.js version, is installed the first time a site needs it and removed when the last site that used it goes, unless a runtime item from the catalog installed it (see [Runtimes from the catalog](#runtimes-from-the-catalog)).

![Web hosting, Sites: the server's sites, each with its main domain, whether it runs PHP or serves static files, its live release and that it is running](../../../assets/screenshots/sites.png)

## Adding a site

**Web hosting → Add a site** asks two things: where the site's files come from, and its domain and what it runs on.

- **A Git repository.** Each deploy fetches a branch, tag or commit and builds it into a new release. Public repositories work over HTTPS; for a private one, make a deploy key on the site's **Deploys** tab and add it to the repository as a read-only deploy key.
- **A zip of its files.** Each upload becomes a release, the same way.
- **Files edited in place.** One copy of the files, changed through the file manager, SFTP or the app's own updates. There is nothing to deploy.
- **An app from the catalog**, such as WordPress, installed ready to use. The wizard lists the apps and stacks the catalogs offer for sites, asks for the values the chosen one needs, such as its domain and an admin password, and previews everything it installs as one change. Apps appear once the marketplace module is on.

Every site gets a temporary address right away, such as `shop-acme.web1.example.com`, which works before its own domain points to the server.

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
- **Build with the builder**, in a site's runtime settings, has the [builder](../builder/) make the site's PHP, Node.js, Python or Ruby, at any version it builds, from a line no package offers any more, such as PHP 5.6, to an exact release. For PHP, the build has the extensions every PHP site gets and those in the site's PHP settings, which may be any extension the builder builds for the version. The site starts once its first build is in place; changing its version or extensions builds again while it keeps running, then switches it to the new build, and back to the build before when its services don't start on the new one.
- A site can also run on any recipe's build by naming its hash under **Custom build**; the bundle is used once the builder has made it, and the site keeps it until its settings name another.

Patch releases follow automatically: a site names a line, such as PHP 8.4 or Node 24, and moves to each new patch release, restarting on it. PHP's come from its repository with the server's updates. Node.js lines also look at nodejs.org's list of releases once a day and move to a new patch release once it has been out three days, or at once when it fixes security problems; the timeline says `web.runtime.updated` when they do. New releases of Bun, Deno, uv, Composer and WP-CLI come with Racksail's updates, after they worked on a test server.

### Runtimes from the catalog

With the marketplace module on, the catalog's runtimes section has an item for every line sites can run on, such as **PHP 8.4** or **Node.js 24**, which installs the line ahead of the sites, the same way a site would. Sites on the line then run on it as on one a site installed. Unlike a runtime a site installed, it stays while the item is installed, even when no site uses it.

- Uninstalling the item removes the runtime when no site runs on it. Otherwise it leaves the runtime to the sites, as if one of them had installed it, and it goes when the last of them moves to another version.
- When the catalog changes an item without a new version of its line, such as its description or the settings it installs the line with, it offers a new revision of the item, which the marketplace lists as an upgrade. Upgrading the item brings that revision of its recipe. The line stays as it is, its patch releases keep following as above, and the PHP extensions sites asked for stay.
- Installing the item when a site already installed the line takes over that runtime rather than install another. From then on it stays with the item.
- Removing the web hosting module with its data removes these runtimes with the sites, whatever items installed them.

Each item says when its line's end of life is, or that it came, and that past it the sites on the line run in the strictest sandbox, with the firewall blocking attacks whatever their own setting, and a warning in the panel. Bun and Deno publish no end of life for their lines, since they fix their newest releases, and their items say so. Lines no package carries any more, such as PHP 5.4 and 5.5, are the [builder's](../builder/#sites-and-the-catalog) items, which say the same of their lines.

### Versions past their end of life

Sites can keep running on versions that no longer get security fixes, so moving them can be planned. Such a site is marked in the list, the attention inbox says so, and it runs in the strictest sandbox, with the firewall blocking attacks whatever its own setting. Node.js and others that compile code as they run keep the one permission they can't run without, and PHP does without its JIT compiler.

## Frameworks

Racksail knows how 19 frameworks are built and run: WordPress, Laravel, Symfony, Drupal, Joomla, Magento, Next.js, Nuxt, Astro, SvelteKit, NestJS, Express, Django, FastAPI, Flask, Ruby on Rails, Hugo, Jekyll and Eleventy. A preset gives the build, the commands run before and after a release goes live (such as Laravel's migrations), shared folders kept between releases (such as WordPress's uploads), the processes, scheduled jobs (such as WordPress's cron), PHP settings, the cookies the page cache leaves alone and the paths no one may open, whatever the site's own rules say. Leave the framework to Racksail and it detects it from the files of each release.

Magento's preset closes what Magento's own nginx sample keeps everyone out of: cron's web entry point, `/cron.php`, which the site's schedule stands in for; customers' uploads, downloadable products, imports and custom options' files, below `/media/customer`, `/media/downloadable`, `/media/import` and `/media/custom_options`, which Magento hands only to those allowed through its own pages; and the XML files of theme customizations below `/media/theme_customization`, to four folders down. A visitor gets a 403 for them, in any case and spelling of the path. They count toward the 200 address rules a site can have, so a Magento site, or one whose framework Racksail detects, has room for nine fewer of its own. What doesn't exist below `/media/` goes to Magento's `get.php` rather than `index.php`, as Magento's own server settings send it, so a product image of a size not made yet, such as after the catalog's image cache is flushed, is made the first time it is asked for.

## Deploys and releases

A deploy:

1. fetches the commit or takes the upload into a new release folder,
2. links the shared folders into it,
3. runs the build as the site's account in a transient unit with the build's limits, its memory, CPU and time capped,
4. runs the commands set to run before the release goes live,
5. with [security scanning](../security/#deploys) on, reads the whole release for known web shells, and marks it complete,
6. switches the site's `current` link to the release in one step, so visitors see the old release or the new one and never half of each,
7. restarts the site's processes one copy at a time, reloading PHP-FPM gracefully, and runs the commands set to run after.

A release that doesn't build, or that holds a known web shell, never goes live, and the inbox says so with its log. The next deploy builds a new release, clearing what one that stopped left of its folder. The last five releases are kept, or as many as the site's settings say, and **Go back to this** on the **Deploys** tab makes an older one live again.

`racksail dev` runs against a simulated server with no network, which deploys from one simulated repository, `https://git.example.com/demo/site.git`: a static site whose `main` branch has its first page and whose `next` branch a newer one. None of it exists outside development.

### Apps' releases

A site can also deploy an app's release, such as WordPress's zip, which is how apps from the catalog install. Its settings name the release's address, its SHA-256 checksum and its size: the server downloads it into the site's folder, checks both and unpacks it as the site's account, so a release that isn't what its checksum says is refused before anything of it is unpacked.

Such a site deploys the release as soon as it is made, and again whenever its settings name a release it hasn't had, as an upgrade from the catalog does. Going back to an earlier release holds the site there until its settings name a new release or you deploy again. A release that doesn't build isn't tried again by itself. A site whose files are edited in place, such as a WordPress site that updates itself, starts from its app's release once and keeps its files after that.

### Webhooks and previews

On the **Deploys** tab, **Set up the webhook** gives the address and the secret to add to the repository's webhooks. GitHub, GitLab, Gitea, Forgejo and other hosts that sign their webhooks the same way work, and GitHub with either of its content types. Only pushes count: other events, such as the ping GitHub sends when the webhook is added, are answered and change nothing. A push to the production branch deploys the site when it deploys automatically. With previews on, every other branch pushed gets a preview of its own at an address of its own, redeployed on each push and removed when the branch is deleted or hasn't had a push for 14 days.

The **Deploys** tab lists the previews with their branch, the commit they run and when it was deployed. **Open** goes to a preview, **Redeploy** builds its branch again, and the remove button next to it takes it away. A preview runs only the site's web process, sleeps after five minutes without visits and never gets the site's database. A preview made through the API or the CLI is for a site with previews on: one for a site without them is refused with `web.previews_off`, since its branch's next push would remove it.

## Domains

A site serves a domain once it is verified, so nobody can take another person's domain:

- its DNS zone is on this server and belongs to the same account,
- it has a TXT record `_racksail-verification.<domain>` with the token the **Domains** tab shows,
- the verification file is served at the domain, or
- the domain already points to the server.

Some names are never a site's to serve. The server's own name and every name under it are where temporary addresses are, the panel's host name and every name under it are the panel's, and names under `sslip.io` are where temporary addresses are when the server has no name, so no site can have them, nor a wildcard that covers one. A site can't have a name the server already serves for another site, such as its www address or a name its wildcard covers, or for someone else, such as an app published there, nor a name in a DNS zone here that is another account's. A name in one of the server's own zones is for the server's admins to give, and so is one that people at home reach the panel at, such as `nas.local`: a page there could pass for the panel's. A site that had one of the server's own names before keeps it in its settings, but isn't served there.

A domain that only points to the server isn't verified when another account's site has a domain above it, such as `example.com` above `shop.example.com`: that account's DNS may send every name below its domain here. The TXT record or the file verify such a domain. Under a domain that isn't verified, **How to verify it** shows the record to make and the address of the file, and **Check again** looks at once rather than at the next check.

When the DNS module hosts the zone, the site's records are made there, pointing at the address the site is reached at: its own dedicated address, its account's or its reseller's, or the server's shared one. A zone created after the site gets them too. What you change in a zone afterwards stays as you left it: point the domain's own address record elsewhere, or delete the site's records for one of your own, and the site doesn't add its address back beside yours. When an address is dedicated to the site, its account or its reseller, or freed, the records follow by themselves. Otherwise the **Domains** tab lists the records to make where the domain's DNS is hosted, and **Look them up** says which are in place. A record is **Kept here** when the zone answers with it, itself, through a wildcard, or through a CNAME such as the `www` one a new zone starts with, and also when a CNAME leads to a host name elsewhere that the world's DNS answers with the record's address for; one a record a person made keeps out, such as a CNAME that sends the name elsewhere, is **Kept out**, with what keeps it out.

Each domain says whether it points here: where the zone's records send it when the zone is on this server, its wildcards included, and where the world's DNS sends the name they lead to when that name is elsewhere, such as the server's host name in another domain, looked up again every hour; otherwise where the world's DNS sends the domain, checked again every hour once it is verified. The first domain is the main one; a domain's menu makes it the main one, or sends its visitors to the main one rather than serving the site there. The www address can redirect to the bare domain, the other way round, answer as well, or not exist.

## Uploaded certificates

The edge gets a certificate for each verified domain by itself. To serve one of your own instead, such as one from your organization's authority, upload it with **Upload a certificate**, in the command bar or on a site's **Domains** tab: its chain in PEM, the certificate itself first, and its private key. The certificate is checked against its key before anything changes, and installed for the edge. Each of the account's sites then serves the names it is for with it while it is valid, and a wildcard covers the names one level below its own. Of two certificates for the same name, the one that lasts longer serves it.

A certificate that has expired isn't accepted, and once one expires its names go back to certificates the edge gets itself, then and there. One that isn't valid yet is accepted, and serves its names from when it is. Uploaded certificates aren't renewed: upload the renewed one in its place. Deleting a certificate does the same at once. Its key is kept with the panel's secrets, and backups keep both with the account's settings.

Certificates come over in an account's archive, and from other panels: a migration brings each valid certificate with its key and chain, unless the import renames a domain it is for, in which case the edge gets one for the new name.

## How a site is doing

![A site's screen: its state and main domain, its tabs, what it uses right now, its uptime and where it lives](../../../assets/screenshots/site.png)

The **Overview** tab shows what the site uses while you look: its memory and CPU next to its limits or its account's, its requests a minute, how many of its processes run and how many sleep until the next visit, and what its files take, with how each went over the last minutes. The uptime strip below has a bar a day for the last 30 days. A site that sleeps until visited counts as up while it sleeps. When what answers its visitors stops running, the site needs attention, says which unit stopped, and the timeline says `web.site.unreachable`, then `web.site.reachable` once it runs again.

An account's own screen has a **Sites** tab with its sites side by side, next to what the whole account uses and may use.

## Processes, sleeping and scheduled jobs

The web process of a site that isn't busy sleeps: its socket stays open and the first request starts it again within a moment, so idle sites use no memory. **Always on** keeps it running. Workers, such as a queue, run all the time, and each process can run several copies. Scheduled jobs run as systemd timers, with crontab lines, shortcuts such as `@daily`, or systemd calendar events. The **Overview** tab lists them, the framework's included, with **Run now**. A framework's job is skipped while the site doesn't have the program it runs, as Drupal's is without Drush.

Commands are a program and its arguments, quoted as in a shell. They don't run through a shell, so operators such as `&&` and `|` aren't accepted. In a PHP site `php` is the version the site uses, also for programs that look for it themselves, such as those Composer puts in `vendor/bin`.

## Environment

Variables in **Settings → Environment** reach every process, build and job of the site. Encrypted variables, such as API keys, are kept encrypted and never shown again. A site with a database from the databases module gets its connection as `DB_CONNECTION`, `DB_HOST`, `DB_PORT`, `DB_DATABASE`, `DB_USERNAME`, `DB_PASSWORD` and `DATABASE_URL`.

## Staging

**Make a staging copy** on a site's **Overview** makes a copy with the same settings at a temporary address, filled with production's live files and, when asked, a copy of its database in one of its own, with production's address rewritten for WordPress. Search engines are kept out. **Push to production** copies the staging site's files, its database or both back, after a snapshot of production where the storage allows one; **Copy production again** starts over. Both are in the staging site's **More actions**. For a site with releases, the files pushed become a new release of production, which stays live until the next deploy or rollback, and undoing the push goes back to the release production ran before.

## PHP

**Settings → PHP** sets the memory limit, upload and form sizes, time limits, input variables, the number of workers, the time zone, extensions and OPcache, including its JIT. Lines of your own, such as `max_input_time = 120`, go in the advanced php.ini editor and come after Racksail's. PHP's `mail()`, like the `sendmail` command in every site's path, sends through the [Mail](../mail/#from-sites) module.

## Rules

A site's rules run on the edge before the site answers:

- redirects and rewrites, with `{uri}`, `{path}` and `{query}` standing for parts of the request,
- headers, a preset of security headers and HSTS,
- protected paths that ask for a username and password; **Who may open protected paths**, under the rules, sets each person's password, which is kept hashed, or takes them away,
- addresses let in or kept out, for the whole site or under a path,
- CORS for pages of other origins, and hotlink protection,
- error pages and a maintenance page, which addresses you name still get past,
- the web application firewall, Coraza with the OWASP Core Rule Set, detecting or blocking,
- what happens to search engines, AI crawlers and other bots, with robots.txt, and bots the edge doesn't know by name that the site counts in a class all the same,
- the page cache, which answers anonymous visitors without asking the site and leaves alone visitors with the framework's sign-in cookies.

## Tools

**Run a tool** in a site's menu runs WP-CLI, Composer, PHP, Laravel's Artisan, Symfony's console or Drush for PHP sites, npm and Node.js for Node sites, Python and uv for Python sites, and Bundler and Rails for Ruby sites. The tool runs in the site's live release, as its account in its sandbox, and the dialog shows what it printed. Arguments are quoted as in a shell, but no shell runs them.

## Logs

The **Logs** tab shows the application's log, PHP's errors, the edge's log of visits and each release's deploy log, filtered by text and followed as they grow. A visit the edge answered with an error page of its own ends with the ID the page showed, so searching for the ID a visitor quotes finds their visit.

## Suspending a site

**Suspend** takes a site offline: nothing of it runs, and visitors get a page saying so. **Bring back online** reverses it. That page and the maintenance page wear the theme of whoever hosts the site, its account's reseller or else the server, with the theme's own templates and logo, and follow when it changes. So do the pages the edge answers with itself for the site, such as a missing file or the firewall's refusal. Their words are in the language each visitor's browser asks for, except a message the site's owner wrote.

## On a hosting plan

When the hosting business module is on, a site is held to the [plan](../hosting/#plans) its account is on. Turning on what the plan doesn't include, such as **Always on**, deploys from Git, a staging copy, scheduled jobs, a custom build of a runtime, a container image, the firewall or the page cache, is refused with the field that asks for it. On a plan that keeps accounts in containers, or in a system container or VM, sites run container images or Incus instances, or serve static files, and nothing that would build or run on the server itself is allowed. What a site had before its account moved to a smaller plan keeps working until someone turns it off.

## On a cluster

With the [Multi-server](../cluster/) module, a site runs on the server its account runs on: its releases, processes and jobs run there, and that server's edge serves it. Its DNS records, and those its **Domains** tab lists, point at that server's public addresses, or at its address when it has none, and its domains are verified once they point there. The runtimes and tools it needs are installed there too, and removed from every server that answers once no site needs them. When Node.js, Bun, Deno, uv, Composer or WP-CLI moves to a new patch release, so do the sites on other servers; runtimes from the system's packages follow each server's own updates. A site there runs on a stock runtime, since the [builder](../builder/) builds runtimes on the panel's own server alone. What a site's screens show and do reach it there, from its logs, the requests it answered and what it uses to the uploads its deploys take, its cache purges and what **Run a tool** runs. The requests each server's edge answers are measured for [Monitoring](../monitoring/) with that server's name.

## For administrators

- A site's files are in `/srv/racksail/accounts/<account>/sites/<name>`: `releases`, `shared`, `logs`, `tmp` and the `current` link, or `files` for a site edited in place. Its generated configuration is in `/etc/racksail/generated/web/<site>`.
- Its units are named `racksail-site-<account>-<name>`: the socket the edge connects to, the wake proxy, the processes and the timers of its jobs. Apache runs as `racksail-apache-<account>`.
- Runtimes are in `/opt/racksail/runtimes/<runtime>/<version>`, with a link from each line to its current patch release.
- Every process runs as the account's user with the account sandbox: a read-only system, no access to other accounts, to the system's spool or to Racksail's own sockets but the one sites send mail through, no new privileges and no listening sockets but its own.
- Two system hook points let add-ons patch what the module generates: `system.phpfpm.pool`, a site's PHP-FPM pool, and `system.caddy.config`, each route the edge serves a site with. Patches can't change the pool's sockets and error log, or a route's names and certificates, and a patched document has to load.
- The module adds the `web.site`, `web.runtime`, `web.preview` and `web.certificate` kinds, with the usual permissions for each operation and action.
- An uploaded certificate is installed in `/etc/racksail/certs/<certificate>`, as `fullchain.pem` and `privkey.pem`, which only root and the edge can read.
- Besides the events of those kinds and their actions, it publishes `web.site.domain_verified`, `web.site.unreachable`, `web.site.reachable`, `web.preview.expired` and `web.runtime.updated`, which webhooks and automations can follow.
- Other modules' web interfaces, published through the edge, and the certificates of services that aren't websites, such as mail, come from the panel itself, so they work whether or not web hosting is on.
