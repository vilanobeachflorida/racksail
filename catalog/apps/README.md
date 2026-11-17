# Apps

Software people install for a site or an account, such as WordPress, Nextcloud or Forgejo. An app's recipe usually creates a site (`web.site`) or a container app (`containers.app`), the databases it needs and anything else it uses, all in one change set.

Rules for apps, besides the catalog's:

- At least one health check that shows the app answering, usually an `http` check of its address.
- An install test with values for every required input, such as `domain: blog.example.test`.
- Downloads of the app's own release, pinned by SHA-256 checksum and size, and verified against the upstream signature where there is one.
- Container images are the project's official ones, each pinned to a digest: a `# renovate: datasource=docker depName=<image>` comment on the line before `image:`, the tag in `image:` and the digest on the line after it, so Renovate moves the two together. The app's `version` is the tag of the image it's served from, without the `v` some tags start with, and is marked the same way, so a new release moves it with its images. An image that moves with another project's release instead, as Immich's PostgreSQL and Valkey move with the compose file of an Immich release, has no comment and is brought in by hand from that release, with the version. The catalog's tests check all of this.
- An app whose image runs it as a user of its own, taking that user's group from a variable, as Syncthing's, Paperless-ngx's and Plex's images do, is given the group of the share it mounts, read from the share when it starts (`stat -c %g`), rather than run as root to reach the share. What it writes then belongs to the shares' group, as every file in a share does.
- `upgrade.strategy` says how new versions are installed, and `uninstall.keepData` whether removing the app keeps its data by default.

```
apps/wordpress/
  recipe.yaml
  icon.svg
```

```yaml
format: 1
kind: app
id: wordpress
name: WordPress
version: "6.8.3"
summary: The blogging platform and content management system.
license: GPL-2.0-or-later
licenseClass: open-source
icon: icon.svg
categories: [blog, cms]
maintainers: [{name: Racksail maintainers, github: vilanobeachflorida}]
requires: {modules: [web, databases], memoryMB: 256, diskMB: 100}
inputs:
  - {name: domain, type: domain, label: Domain, required: true}
  - {name: adminPassword, type: password, label: Admin password, required: true}
resources:
  - name: db
    kind: databases.database
    spec: {name: wordpress}
  - name: site
    kind: web.site
    spec: {domains: ["${inputs.domain}"], database: "${resources.db.id}", admin: {password: "${inputs.adminPassword}"}}
    dependsOn: [db]
health:
  - {type: http, target: "https://${inputs.domain}/wp-login.php", expect: "200"}
tests:
  inputs: {domain: wordpress.example.test, adminPassword: correct-horse-battery}
  timeoutSeconds: 600
```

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
```
