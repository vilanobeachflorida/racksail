# Apps

Software people install for a site, an account or a home, such as WordPress, Nextcloud, Forgejo or Jellyfin. An app's recipe usually creates a site (`web.site`) or a container app (`containers.app`), the databases it needs and anything else it uses, all in one change set.

Rules for apps, besides the catalog's:

- At least one health check that shows the app answering, usually an `http` check of its address.
- An install test with values for every required input, such as `domain: blog.example.test`.
- Downloads of the app's own release, pinned by SHA-256 checksum and size, and verified against the upstream signature where there is one, by a key the panel carries. A hook that fetches another upstream file reads its address and checksum from the site's `env`, where the recipe pins them as its downloads do, and checks the file before using it; addresses and checksums inside commands are out of reach of dependency updates and `catalog/tool pin`, which move every other copy.
- Container images are the project's official ones. A project that publishes none, such as Radarr or Calibre-Web, runs from an image somebody else keeps up to date, LinuxServer's where there is one, and the item's description says whose it is.
- Each image is pinned to a digest: a `# renovate: datasource=docker depName=<image>` comment on the line before `image:`, the tag in `image:` and the digest on the line after it, so Renovate moves the two together. The app's `version` is the tag of the image it's served from, without the `v` some tags start with or whatever else is around it, and is marked the same way, so a new release moves it with its images. When the version is only part of the tag, its comment ends with the pattern that finds it there, such as `extractVersion=^v(?<version>.+)$`. Tags Renovate can't put in order by itself, or whose last part changes too, as Plex's does, have `versioning=regex:` and their form in both comments, and an image that stays on one line of releases, as most apps' PostgreSQL does, has that line in it. An image that has every tag both with a `v` and without, as LiteLLM's does, has the form of the recipe's in its comment, since Renovate takes one for the other. An image that moves with another project's release instead, as Immich's PostgreSQL and Valkey move with the compose file of an Immich release, has no comment and is brought in by hand when a release needs a newer one. The catalog's tests check all of this.
- Container apps and stacks set `updates: {policy: manual}`, so they're checked for new images only when someone asks: a new version comes as the catalog's upgrade, with the images its release pins, rather than as whatever a tag points to between releases, which an update would move the app to off its pins. The catalog's tests check this too.
- An input a container app or stack writes into its secret variables, `secretEnv`, has a `pattern` that refuses what their `NAME=value` text would change: spaces at the end, a double quote first and a line break, which would start another variable. A password typed by hand takes `[!#-~]([ -~]{0,254}[!-~])?`. The containers module's tests try each such input with these and check that what it takes reaches the app as it was given.
- An app that stays on one line of releases, as Symfony stays on its long-term support release, has a package rule in [.github/renovate.json](../../.github/renovate.json) whose `allowedVersions` keeps Renovate on that line. So has one whose image has tags that aren't the app's versions, such as Deluge's `18.04.1`.
- A new major version waits for a person, and the rest goes by itself, as the [catalog's README](../README.md#updates) says. An app whose version starts with the year has a new first number every January, which Renovate's rules take for what it is when the year has four digits. One that writes it with two, as BookStack does, is named in those rules.
- An app that starts from a commit of a starter project, rather than a release, pins GitHub's archive of the commit from codeload.github.com, with a `# renovate: datasource=git-refs depName=<owner>/<repository> branch=<branch>` comment on the line before its `url:`, so Renovate moves it to the newest commit of the branch it follows, once a month. Its `version` is the day of the commit, in UTC, such as `2026.11.09`, which `catalog/tool pin -write` writes with the archive's checksum and size.
- The server's apps share a network, named `racksail`, on which they find each other by name, as Sonarr finds SABnzbd at `http://sabnzbd:8080`. A `containers.network` of its own keeps an app apart from them: one with a database or a helper, which join that network with it; one without a sign-in that the others have no use for, such as Cloud Commander, which any of them could open there; and one that gives its users a terminal, such as code-server, which could open any of them. LiteLLM has a database and stays on the shared network, as the other apps ask it by name.
- Only people signed in to the panel can open an app that asks nobody to sign in and runs programs, changes files or sets up devices: its `web.access` is `panel`. One that other servers or the visitors of other sites have to reach, such as Synapse, is `public`, and asks for a sign-in or a key itself. Any other app asks who can open it, with an `access` input whose description gives the reason for its default: `public` when people or programs without an account on the panel need it from the start, as phone apps and Git do, and `panel` otherwise. An app that is `public` and lets its first visitor set it up says so there and in its description, and to open it right after installing.
- A port is `open` to everyone only where other people's programs connect to it, as a torrent's other downloaders and a game's players do. One the devices at home use is open to private networks alone, with `from`, and any other isn't open.
- An app's volumes are root's when they are made. An image that runs as a user of its own, and doesn't give them to that user itself, starts as root with a few lines of shell that do, and that switch to the user before its program starts, with the tools the image has. One with no tool for it, such as Mattermost's, runs as root.
- An app that mounts a share runs in the shares' group, read from the share when it starts (`stat -c %g`), rather than as root, so what it writes belongs to that group, as every file in a share does. An image that runs its app as a user of its own, taking that user's group from a variable, as Syncthing's, Paperless-ngx's and Plex's do, is given the group in that variable. One that runs its app as root, as Immich's server's and Audiobookshelf's do, is started by a shell that switches to the image's own unprivileged user in that group, with `setpriv` or `su`, and the umask 002, so the share's users can change what the app writes; before it does, it gives that user what root owns in the app's volumes and, the first time, in the share, as versions that ran as root left it.
- `upgrade.strategy` says how new versions are installed, and `uninstall.keepData` whether removing the app keeps its data by default.
- An id of its own across the catalog: `wordpress`, `woocommerce`, `laravel` and `magento` are tuning presets, so their apps are `wordpress-site`, `woocommerce-shop` and so on.

Rules for apps that upgrade by replacing their resources' settings, as every PHP app does:

- Every new version changes the release the site's archive names, whose address carries the version: a site deploys again only when that release changes. That is why the WooCommerce shop is a WordPress preset, named WordPress with WooCommerce, whose version is the WordPress release its site deploys.
- Spell out what a new resource would be given by default: a database's and a database user's `server` and a site's `stack`. Defaults are only filled in when a resource is created, so a setting left out reads as a change to one that can't change. For the same reason, the database server is a required input. A database's `charset` is the exception: one left out keeps the character set the database has, so an app that runs on PostgreSQL as well as MySQL-family servers leaves it out, and its hooks tell the engines apart by the site's `DB_CONNECTION`, `mysql` or `pgsql`.
- Keep length rules out of password inputs' `pattern`, since an upgrade checks the passwords it keeps against their patterns without knowing them.
- A site whose app knows its own address sets `www: "off"`, so it is never redirected to the bare or www name.
- Passwords reach the app through the site's `secrets`, never its `env`, and never go on a command line, which every account on the server can read while a process runs: an installer that takes them as options runs inside a PHP process that reads them from the environment itself.
- A scheduled job's end stops whatever it started, so when an app's cron leaves processes running, as Magento's does, the recipe runs that work as jobs of their own, or has the job wait for it.

The PHP apps are tested end to end in [`test/catalog/phpapps`](../../test/catalog/phpapps): each is installed with its install test's inputs, checked, upgraded to its version with the last number one up and uninstalled on the simulated server, whose default database server is `dbserver_01kbg000000000000000000mdb`, the MariaDB server their install tests name. Laravel, Symfony, Drupal, Joomla and Nextcloud run on PostgreSQL too, so they go through the same again with their database on the test server's PostgreSQL server, `dbserver_01kbg000000000000000000pgs`. An upgrade snapshots the site's files, not its database, so the recipes' upgrade notes ask for a dump of the database first. The scripts their commands hand to PHP are checked to parse, and each installer that takes passwords is run against a stand-in that checks it gets them and that none shows on its command line; the upstream tools themselves only run on a real server. Magento's install test needs an OpenSearch server answering at `127.0.0.1:9200` on the test server, as any Magento install needs one. See [PHP apps](../../docs/site/src/content/docs/recipes/php-apps.md) for what each one installs.

The container apps for home servers are tested in [`catalog/tool`](../tool): each is installed on the simulated server with its install test's inputs, checked and uninstalled, and Jellyfin and Immich are upgraded too. The lines of shell a container starts with run there as well, on files of the test's own, with stand-ins for the image's programs. The tests keep lists of what must not change unnoticed: the data each app keeps (`homeapps_test.go`), who can open it and the ports it opens (`homeaccess_test.go`), and what its start does (`homestarts_test.go`). A new app goes in those lists with its recipe. The images themselves only run on a real server.

```
apps/wordpress-site/
  recipe.yaml
  icon.svg
```

```yaml
format: 1
kind: app
id: wordpress-site
name: WordPress
version: "7.1.4"
summary: The blogging platform and content management system.
license: GPL-2.0-or-later
licenseClass: open-source
icon: icon.svg
categories: [blog, cms]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [web, databases], memoryMB: 512, diskMB: 300}
inputs:
  - {name: domain, type: domain, label: Domain, required: true}
  - {name: adminPassword, type: password, label: Admin password, required: true, pattern: '[^"\\\x00-\x1f]+'}
  - {name: databaseName, type: string, label: Database name, required: true, pattern: "[a-z][a-z0-9_]{0,31}"}
  - {name: databasePassword, type: password, label: Database password, required: true}
  - {name: databaseServer, type: resource, kind: databases.server, label: Database server, required: true}
downloads:
  - url: https://wordpress.org/wordpress-7.1.4.tar.gz
    sha256: 881e53a4681ff2cd911651b11cccdede5ae477ddf0765af5d6a1a8b219a1d835
    size: 35378819
resources:
  - name: database
    kind: databases.database
    spec: {server: "${inputs.databaseServer}", name: "${inputs.databaseName}", charset: utf8mb4}
  - name: databaseUser
    kind: databases.user
    spec:
      server: "${inputs.databaseServer}"
      username: "${inputs.databaseName}"
      password: "${inputs.databasePassword}"
      grants: [{database: "${resources.database.id}", access: all}]
    dependsOn: [database]
  - name: site
    kind: web.site
    spec:
      name: blog
      domains: [{name: "${inputs.domain}"}]
      www: "off"
      stack: php
      framework: wordpress
      database: "${resources.database.id}"
      source:
        type: archive
        archive:
          url: https://wordpress.org/wordpress-7.1.4.tar.gz
          sha256: 881e53a4681ff2cd911651b11cccdede5ae477ddf0765af5d6a1a8b219a1d835
          size: 35378819
          strip: 1
      secretNames: [WORDPRESS_ADMIN_PASSWORD]
      secrets: '{"WORDPRESS_ADMIN_PASSWORD":"${inputs.adminPassword}"}'
    dependsOn: [database, databaseUser]
health:
  - {type: resource, target: site, timeoutSeconds: 600}
  - {type: http, target: "https://${inputs.domain}/wp-login.php", expect: "200"}
upgrade: {strategy: snapshot-then-replace}
tests:
  inputs:
    domain: blog.example.test
    adminPassword: correct-horse-battery-staple
    databaseName: acme_blog
    databasePassword: another-long-database-password
    databaseServer: dbserver_01kbg000000000000000000mdb
  timeoutSeconds: 900
```

The full recipe, in [`wordpress-site`](wordpress-site/recipe.yaml), also writes `wp-config.php` in its build and installs WordPress with the admin account in a hook before the first release goes live.

A container app's image, pinned as the rules say:

```yaml
# renovate: datasource=docker depName=jellyfin/jellyfin
version: "12.4"
resources:
  - name: app
    kind: containers.app
    spec:
      name: jellyfin
      # renovate: datasource=docker depName=jellyfin/jellyfin
      image: jellyfin/jellyfin:12.4
      digest: sha256:fea863d0cd9ec445985d9c75fc6ed64e38a1d2766cf0c250a33d553f4fc1b771
      updates: {policy: manual}
```
