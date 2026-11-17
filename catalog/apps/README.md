# Apps

Software people install for a site or an account, such as WordPress, Nextcloud or Forgejo. An app's recipe usually creates a site (`web.site`) or a container app (`containers.app`), the databases it needs and anything else it uses, all in one change set.

Rules for apps, besides the catalog's:

- At least one health check that shows the app answering, usually an `http` check of its address.
- An install test with values for every required input, such as `domain: blog.example.test`.
- Downloads of the app's own release, pinned by SHA-256 checksum and size, and verified against the upstream signature where there is one. A build or hook command that fetches an upstream file checks it against a checksum the recipe pins.
- `upgrade.strategy` says how new versions are installed, and `uninstall.keepData` whether removing the app keeps its data by default.
- An id of its own across the catalog: `wordpress`, `woocommerce`, `laravel` and `magento` are tuning presets, so their apps are `wordpress-site`, `woocommerce-shop` and so on.

Rules for apps that upgrade by replacing their resources' settings, as every PHP app does:

- Spell out what a new resource would be given by default: a database's `server` and `charset`, a database user's `server` and a site's `stack`. Defaults are only filled in when a resource is created, so a setting left out reads as a change to one that can't change. For the same reason, the database server is a required input.
- Keep length rules out of password inputs' `pattern`, since an upgrade checks the passwords it keeps against their patterns without knowing them.
- A site whose app knows its own address sets `www: "off"`, so it is never redirected to the bare or www name.
- Passwords reach the app through the site's `secrets`, never its `env`.
- A scheduled job's end stops whatever it started, so when an app's cron leaves processes running, as Magento's does, the recipe runs that work as jobs of their own, or has the job wait for it.

The PHP apps are tested end to end in [`test/catalog/phpapps`](../../test/catalog/phpapps): each is installed with its install test's inputs, checked, upgraded to a newer release and uninstalled on the simulated server, whose default database server is `dbserver_01kbg000000000000000000mdb`, the server their install tests name. See [PHP apps](../../docs/site/src/content/docs/recipes/php-apps.md) for what each one installs.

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
