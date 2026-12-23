---
title: "PHP apps"
description: "What the official catalog's WordPress, WordPress with WooCommerce, Laravel, Symfony, Drupal, Joomla, Nextcloud and Magento Open Source recipes install, how they upgrade, and the rules a PHP app's recipe follows."
---

The official catalog installs eight PHP apps as sites of the [web module](../../modules/web/), each with a database of its own on one of the server's database servers: MariaDB, MySQL or Percona for every app, and PostgreSQL too for Laravel, Symfony, Drupal, Joomla and Nextcloud. WordPress, WordPress with WooCommerce and Magento run on MySQL-family servers only, as their upstreams do. They are recipes like any other, so this page is also a guide to writing one of your own.

## The apps

| App | Recipe | Kept from one release to the next | Health check |
|---|---|---|---|
| WordPress | `wordpress-site` | Uploads, plugins, themes and translations | `/wp-login.php` |
| WordPress with WooCommerce | `woocommerce-shop` | As WordPress, with WooCommerce among the plugins | `/wp-login.php` and the Store API |
| Laravel | `laravel-app` | `storage`, and the `.env` holding `APP_KEY` | `/up` |
| Symfony | `symfony` | Logs, sessions, and the `.env.local` holding `APP_SECRET` | `/up`, a route each deploy adds |
| Drupal | `drupal` | Public files; the hash salt, private files and configuration sync directory, outside the document root | `/user/login` |
| Joomla | `joomla` | `configuration.php`, images, temporary files and logs | `/administrator/index.php` |
| Nextcloud | `nextcloud` | The configuration, apps from the app store and the data directory | `/status.php` |
| Magento Open Source | `magento-open-source` | `env.php`, media, imports, exports and logs; the module list moves from one release to the next | `/health_check.php` and the store's home page |

WordPress, WordPress with WooCommerce, Drupal, Joomla, Nextcloud and Magento are installed with an admin account from the install's inputs, so they are ready to sign in to once the install finishes. The admin password stays in the site's encrypted environment, where the site's PHP can read it, since Racksail has no secrets that are used once and then dropped: change it in the app once you have signed in. No installer gets a password on its command line, which every account on the server can read while a process runs: Joomla's, Nextcloud's and Magento's installers run inside a PHP process that reads the passwords from the environment itself, and Drupal is installed with a random password, which the admin's own then replaces from inside Drush. Laravel and Symfony install the framework's skeleton: a starting point, which you replace with your own app by switching the site's source to Git. Laravel's site runs its queue worker all the time and its scheduler every minute.

WordPress with WooCommerce is a WordPress preset, WordPress with the WooCommerce plugin, and its version is the WordPress release it installs, since that is what a new version deploys. WooCommerce itself is a plugin like the others, updated from WordPress's dashboard; each new version of the recipe also moves it up to the WooCommerce release it pins, when it is older, never down. WordPress, in both recipes, can't update its own core files, which belong to the release: the dashboard doesn't offer to, and its automatic core updates are off.

Some ids aren't the app's bare name because the [tuning presets](../../modules/performance/#app-presets) for WordPress, WooCommerce, Laravel and Magento already are, and an id names one item in a catalog. Install the tuning preset for a WordPress, WooCommerce, Laravel or Magento site once it is up.

Magento searches its catalog with OpenSearch, which its recipe doesn't install: start an OpenSearch 2 server the site can reach before installing, such as a container app on the same server, and give its host and port, and the user and password Magento signs in with. Magento turns OpenSearch's authentication on when it has a user, and its installer reads the password from the site's encrypted environment, never from a command line; leave the user empty only for an OpenSearch server nothing else can reach, since every account on the server can reach one on loopback. The names of the store's indexes start with its database's, so stores can share one OpenSearch server. Its admin pages are at a path you choose that starts with `admin_`, which the Magento tuning preset's page cache leaves alone, and it runs in production mode, each release compiled and its static files deployed before it goes live. Its site's rules close what Magento's own nginx sample does: cron's web entry point, the media folders of customers' uploads, downloadable products, imports and custom options' files, and the XML of theme customizations, as the web module's [Magento preset](../../modules/web/#frameworks) does for any Magento site. The preset also sends what doesn't exist below `/media/` to Magento's `get.php`, which makes a product image of a size not made yet the first time it is asked for. Its cron runs as three scheduled jobs, each once a minute: the indexers, the message queue consumers, and the rest. The consumers run while their queues hold messages and stop once they are empty.

## Installing one

Every PHP app asks for:

- the domain it answers on, which the site serves exactly as given: `www.example.com` isn't redirected to `example.com`, nor the other way round, because the app writes its own address into its links;
- the database server, and a name and password for the database, which also name its user. On a server accounts share, the name starts with the account's name and an underscore, such as `acme_blog`;
- the PHP version, from those the app supports.

The database gets the engine's own character set, utf8mb4 on MariaDB, MySQL and Percona and UTF-8 on PostgreSQL, and its user every right on it and none elsewhere. The connection reaches the app through the site's environment, as `DB_CONNECTION`, which is `mysql` or `pgsql`, `DB_HOST`, `DB_PORT` or `DB_SOCKET`, `DB_DATABASE`, `DB_USERNAME` and `DB_PASSWORD`, and as `DATABASE_URL`, whose scheme names the engine. WordPress and Drupal read it from there on every request, so a new database password needs no new release. Laravel reads it when each deploy caches its configuration, Symfony's Doctrine reads `DATABASE_URL` once you add it, and Joomla, Nextcloud and Magento copy it into their own configuration when they are installed. The configuration and installers the recipes run reach a MySQL-family server through its socket, and PostgreSQL through the loopback address, which it always listens on, as Laravel's and Doctrine's own configuration do.

An app's installer never runs over a site's tables. WordPress and Drupal keep their configuration in the database, so a site they find there is used as it is: WordPress installs its tables, each starting with `wp_`, beside any others, and Drupal stops the deploy on a database that holds tables but no Drupal site. Joomla, Nextcloud and Magento keep theirs in a file the site's shared folder holds, so a database that holds tables without that file stops the deploy.

## Upgrades

Every PHP app upgrades with `snapshot-then-replace`: the site's files are snapshotted, then the new release is deployed beside the live one. The build runs, the app's own update step brings the database up to date, and only then does the site switch to the new release, so a release that doesn't build or update never goes live.

The snapshot is kept for a week. It holds the site's files, not its database, which lives with its database server. Before upgrading, keep a dump of the database with its **Dump** action, a restore point its **Restore** action can put back if the update step changed the database in a way you need to undo. Rolling the site back to the release before puts the old code back, not the old database.

| App | What an upgrade runs |
|---|---|
| WordPress | `wp core update-db` |
| WordPress with WooCommerce | The same, then WooCommerce moved up to the release the recipe pins when it is older, and `wp wc update` |
| Laravel | `php artisan migrate --force`, and `php artisan optimize` once the release is live |
| Symfony | `php bin/console cache:clear` once the release is live |
| Drupal | `drush updatedb`, and `drush cache:rebuild` once the release is live |
| Joomla | Joomla's own removal of the files a new version dropped, and `maintenance:database --fix` |
| Nextcloud | `occ upgrade` |
| Magento Open Source | `setup:upgrade`, `setup:di:compile` and `setup:static-content:deploy`, and `cache:flush` once the release is live |

Plugins and extensions installed from WordPress's, Joomla's and Nextcloud's dashboards are kept outside the release or brought into each new one, so a new version of the recipe replaces the app's own code only; update them from the app. Drupal modules and Magento extensions belong in your own repository, added with Composer. While a new Magento release compiles, the store keeps answering, and its cron keeps running, from the release before against the upgraded database, so upgrade it at a quiet time. Nextcloud moves one major version at a time, so take each major version of its recipe in turn, and read the release notes of a new Joomla major version first. Joomla moves with its recipe too: Joomla Update in its administrator can't unpack a new version over the live release, since the site keeps the script it unpacks with from every visitor, and a Joomla package older than the one the live release runs is refused rather than deployed over its database.

Uninstalling keeps the database, its user and the site's files unless you choose to remove them.

## Downloads

Each recipe pins the app's release by SHA-256 checksum and size, and the site deploys that same file, which the server checks again before unpacking anything. Nextcloud's release is checked against Nextcloud's signature too. A hook that fetches another upstream file, as WooCommerce's does for the plugin, reads the file's address and checksum from the site's environment, where the recipe pins them as its downloads do, and checks the file before using it. Laravel, Symfony, Drupal and Magento fetch their libraries with Composer while they build. Drupal's and Magento's lock files pin every library of theirs, and Drupal's build adds Drush on top. Laravel's and Symfony's skeletons carry no lock file, so Composer resolves their libraries when a release is built, Symfony's on the skeleton's release line. What Composer resolves at build time, those libraries and Drush, is the newest release that fits at the time, fetched over HTTPS from Packagist and the packages' own sources but pinned by no checksum of the recipe's, so two builds of one version can differ: once the app is yours, deploy it from your own repository with its lock file.

When a new release comes out, a dependency update moves the version and every address that carries it, and the catalog's pin tool fills in the new checksums and sizes wherever the recipe pins the file: its downloads, the site's archive and the variables that hold its checksum.

## Writing one

A PHP app's recipe of your own follows the same rules as the official ones:

- Make every new version change the release the site's archive names, whose address carries the version: a site deploys again only when that release changes, so a version that moved only something else would deploy nothing.
- Spell out what a new database, user or site would be given by default: the database's and the user's `server` and the site's `stack`. An upgrade replaces each resource's settings with the new recipe's, and defaults are only filled in when a resource is created, so a setting left out reads as a change to one that can't change. For the same reason, the database server is a required input. The database's `charset` is the exception: one left out keeps the character set the database has, so leave it out for an app that runs on PostgreSQL too, which takes none, and read `DB_CONNECTION` to tell the engines apart.
- Keep length rules out of password inputs' `pattern`: an upgrade checks the passwords it keeps against their patterns without knowing what they are.
- Set the site's `www` to `"off"` for an app that knows its own address.
- Pass passwords to the app through the site's `secrets`, never its `env`, and keep them off command lines, which every account on the server can read while a process runs: run an installer that takes them as options inside a PHP process that reads them from the environment itself, as the Joomla, Nextcloud and Magento recipes do.
- Name any other upstream file a hook fetches in the site's `env`, beside its checksum, both as the downloads pin them, rather than in the command, where dependency updates and the pin tool can't move them.
- Write the app's configuration in the build, keep what the app makes once, such as its salts and keys, in the site's shared folder, and run the installer in a hook before the release goes live.
- A scheduled job's end stops whatever it started, so when an app's cron leaves processes running, as Magento's does, run that work as jobs of their own, or have the job wait for it.

Each official PHP app is installed, checked, upgraded to a newer release and uninstalled on the simulated server in CI, in `test/catalog/phpapps`, with the commands each deploy runs checked in order, its scheduled jobs set for when they should run and its workers running. The apps that run on PostgreSQL go through it twice, once with their database on MariaDB and once on PostgreSQL. Upstream files the new release doesn't move stay byte for byte the same, as upstream's do, so an upgrade only passes when it deploys something new. The scripts the commands hand to PHP are checked to parse, and each installer that takes passwords is run against a stand-in that checks it gets them with none of them on its command line. The upstream tools themselves only run on a real server, so [try a recipe on one](../testing/#try-it-on-a-real-server) before you publish it.
