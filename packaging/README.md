# Packaging

This directory is for what turns a `racksail` binary into something people install: the install script for existing servers, the Debian package, the cloud images and the release tooling around them.

| Path | For |
|---|---|
| [install.sh](install.sh) | Converts a fresh Debian 13 server into a Racksail server |
| [nfpm.yaml](nfpm.yaml) and [deb/](deb/) | The Debian package |
| [apt/](apt/) | apt sources and pinning templates |
| [cloud-init/](cloud-init/) | User data that converts a cloud server on its first boot |
| [release/](release/) | Release channels, nightly versions, checksums and the release manifest |
| [licenses/](licenses/) | The license allowlist check and the notices releases ship with |
| [vulncheck/](vulncheck/) and [osv-scanner.toml](osv-scanner.toml) | govulncheck's runs, and the advisories that don't affect Racksail |
| [debcheck/](debcheck/) | The check that Debian 13 has every package Racksail installs |
| [spdx/](spdx/) | SPDX license expressions, shared with the catalog tool |

## systemd units

Racksail runs as three services in `racksail.slice`: `racksail-agent.service`, `racksail-panel.service` and `racksail-edge.service`, with account workloads in `racksail-accounts.slice` and one `racksail-accounts-<account>.slice` per account inside it. The edge sits behind `racksail-edge.socket`: systemd holds its admin socket for the panel and starts the edge the first time the panel sends it routes. The panel then enables `racksail-edge.service`, so the edge starts at boot while it has sites to serve, and disables it again when none are left; with nothing to serve, the edge exits after a few idle minutes. The panel sits behind `racksail-panel.socket` the same way: systemd holds `/run/racksail/panel.sock` for the edge, which reaches the panel through it, and starts the panel when a request arrives there. It holds `/run/racksail/addons.sock` for the panel too, through `racksail-addons.socket`, where add-ons call the panel's API. So stopping `racksail-panel.service` alone lasts only until the next request on either; stop both sockets with it to keep the panel down.

[`systemd/`](systemd/) has the unit files as they are installed with the binary at `/usr/bin/racksail`, for distribution packages. They aren't edited by hand: the system layer renders them (`system.PlatformUnits`), `racksail install` writes the same ones for wherever the binary is, and a test fails when the copies here drift (`go test ./internal/system -update` rewrites them). So a fresh install, a converted server, an upgrade and a package all get the same units.

- The panel runs as `racksail` with the full sandbox: a read-only system, no capabilities, its state in `/var/lib/racksail`, and the key its secrets are encrypted with imported from the systemd credential `racksail-secrets-key`.
- The agent runs as root, since it is what changes the machine, with its own state in `/var/lib/racksail-agent`. It is of type `notify`, so the panel starts once the agent answers.
- The edge runs as `racksail-edge` with `CAP_NET_BIND_SERVICE` only, for ports 80 and 443, and keeps its certificates in `/var/lib/racksail-edge`.
- `racksail-accounts.slice` sits inside `racksail.slice`, next to the three services, and each service outweighs all the accounts together for CPU and I/O, so the agent, the panel and the edge stay responsive when a site is busy. `racksail.slice` itself keeps systemd's default weight, so the platform and the accounts together share the machine evenly with the system's own services.

| Unit | `CPUWeight` | `IOWeight` |
|---|---|---|
| `racksail-agent.service`, `racksail-panel.service`, `racksail-edge.service` | 500 | 500 |
| `racksail-accounts.slice` | 100 | 100 |

## Install script

`install.sh` checks that the machine runs Debian 13 on amd64 or arm64, downloads the matching release from GitHub Releases or a mirror, verifies its Sigstore signatures and its SHA-256 checksum, and hands over to `racksail install --convert`. It never pipes a download into a shell, runs nothing it downloaded before verifying it, and installs nothing Racksail itself wouldn't.

- Signatures are checked with cosign against the identity of the release workflow: `.github/workflows/release.yml` at the release's tag, or at `main` for nightly builds. A cosign already on the server is used; otherwise the script downloads the cosign release it pins and checks it against the checksums written in the script. `go run ./packaging/release check-pins` compares those with cosign's published checksums; the [pins workflow](../.github/workflows/pins.yml) writes them into Renovate's pull requests that bump the version, and checks every other pull request that changes the script.
- The newest release on the chosen channel comes from GitHub's release list; `--version` picks one, and `--mirror` downloads from a mirror instead: each release's files under its tag, the cosign release under `cosign/<version>/`, and Sigstore's trusted root, the keys signatures are checked against, as `sigstore/<checksum>.trusted_root.json`. The script pins the trusted root by its checksum and gives it to cosign, so installing through a mirror needs nothing from GitHub or Sigstore. Without a mirror, cosign fetches Sigstore's current trusted root itself.
- `check-pins` only believes the trusted root that Sigstore's TUF repository lists when the repository's signatures lead to it from [release/sigstore-root.json](release/sigstore-root.json), a version of the repository's own root: every newer root must be signed by enough keys of the one before it and of its own, and the newest root's keys must have signed the timestamp, snapshot and targets that list the trusted root. Its tests follow Sigstore's real repository from its first root. Every day the pins workflow looks whether Sigstore has another trusted root, and puts it on `main`, with the newest TUF root it verified, when the tests pass with it. The release workflow checks every release's signatures against the pinned one before publishing.
- Downloads use HTTPS only, redirects included: curl is held to it with `--proto`, and since wget follows a redirect to plain HTTP, with wget, which a minimal Debian has instead of curl, the script follows each redirect itself and refuses one that leaves HTTPS.
- When cosign can't verify a signature, the script shows cosign's own output, so a network problem or a clock that is off isn't mistaken for a forged release. Programs it downloaded that won't run, as from a temporary directory mounted noexec, are reported as such.
- The binary must also report the version being installed, so a mirror can't serve an older signed release under a newer name.
- `RACKSAIL_ROOT` is for the script's tests: the files the script checks and the binary it installs are looked for and put under that directory, while the conversion still sets up the running system. The tests in [install_test.go](install_test.go) run the script that way, against stand-ins for curl, wget, cosign and the binary, with every shell CI has.

## Debian package

`make deb` builds `racksail_<version>_<arch>.deb` for amd64 and arm64 with nfpm. [deb/](deb/) renders what goes in it besides the binary from the plan `racksail install --convert` carries out: the units, a sysusers.d file for the `racksail` and `racksail-edge` users, a tmpfiles.d file for Racksail's directories, and maintainer scripts that enable and start the same units a conversion does. A server installed from the package is set up the same way as a converted one; a test fails if the convert plan gains a step the package can't express.

The package installs the binary as `/usr/bin/racksail`, with shell completions, the copyright file, the licenses of everything built into the binary, and the templates in [apt/](apt/) under `/usr/share/racksail/apt/`. It refuses to install on a server Racksail's install script set up, whose units in `/etc/systemd/system` run `/usr/local/bin/racksail` and would override the package's, as the script refuses to run where the package is installed. Its maintainer scripts do what debhelper's do for units: an upgrade restarts the services that run, a unit an administrator disabled stays disabled, removing the package stops the services without masking them, so installing it again brings them back, and purging it keeps `/var/lib/racksail` and `/srv/racksail`. [deb/scripts_test.go](deb/scripts_test.go) runs the scripts through each of dpkg's sequences, and CI and the end-to-end harness install, remove and install the package again on real systems.

## apt templates

[apt/](apt/) holds templates with `@...@` values to fill in:

- `racksail.sources.in` and `racksail.pref.in` add Racksail's package from your own apt repository or mirror, pinned so that repository can provide nothing else, the way Racksail pins every vendor repository it adds.
- `racksail-hold.pref.in` keeps the package on one release line.
- `debian-release.pref.in` keeps a server on its Debian release: its own suites, updates and security fixes, backports only by name, and no packages from another release until the server is upgraded.

## Cloud images

Cloud images start from Debian's official images and run the same conversion through cloud-init on first boot, so they need no code of their own. [cloud-init/](cloud-init/) has user data for the newest stable release, for a pinned release and for a mirror, and the meta-data of a NoCloud seed for Proxmox, libvirt and QEMU. The end-to-end harness in [test/qemu](../test/qemu/) boots Debian's cloud image with a seed like these.

## Releases

Release binaries come from `make cross` with `VERSION` and `CHANNEL` set. `make release VERSION=1.2.3` collects everything a release publishes in `dist/`: the binaries, the Debian packages, an SPDX software bill of materials for each binary and for the web UI, the third-party license notices, `install.sh`, `SHA256SUMS` and, once CI has signed every file with cosign, `release.json`, the manifest servers read to update themselves. The [release workflow](../.github/workflows/release.yml) signs each file keyless with Sigstore, attaches the installer ISOs and the images for USB sticks, and publishes a GitHub Release (decision R1 in [docs/architecture/decisions.md](../docs/architecture/decisions.md)).

[release/](release/) decides what the workflow publishes:

- `channel` names a version's channel: `1.2.3` is stable, `1.3.0-beta.1` and `1.3.0-rc.1` are beta, and nightly builds, such as `1.3.0-alpha.nightly.20261015.42`, are nightly.
- `nightly-version` names a nightly build so it sorts after everything released or built before it and before the next release: after 1.2.x it is an alpha of the next minor version, `1.3.0-alpha.nightly.20261015.42`, which sorts before `1.3.0-beta.1`; after a beta or release candidate it follows it, as `1.3.0-rc.1.nightly.20261015.42`. A release candidate of a patch release, such as `1.2.1-rc.1`, leaves nightly builds on the version they were on, so servers on the nightly channel never move backwards.
- `previous` reads release tags and names the newest release before a version on a channel, which is where the upgrade test starts: the workflow publishes nothing until servers on that release, and on the newest stable release, upgrade to the new one in the [QEMU harness](../test/README.md#upgrades).
- `latest` tells whether a stable release is newer than every one published, and so becomes GitHub's latest release, which `releases/latest/download/install.sh` serves; a patch to an older release line doesn't.
- `checksums` and `manifest` write `SHA256SUMS` and `release.json`, the second in the format `internal/updates` reads.
- `usb-files` puts the images for USB sticks that `iso/usb/build.sh` built among a release's files: one image per stick to download, and the files of both by their checksums, which servers update their sticks from.
- `usb-releases`, `usb-fixed` and `usb-notes` are for the images the workflow makes again between releases: which releases' images are worth it, with `-before VERSION` among those before a new release, which its test on a stick starts from; what in them Debian has security updates for, going by the source packages each release lists in `racksail-usb-amd64-sources.txt`, and the new release's notes. Its tag is the release's with the day, such as `v1.2.3+20261222`, and it has nothing but the images. Nightly builds' images aren't made again.
- `notes` writes the start of the release notes, which GitHub's list of changes follows: what the release is, which of its files to download for what, with the install script's command for its channel, and how to check a download.

## Licenses

`make licenses` checks every Go module the code uses on every platform it builds for, tests included, and every package in every npm lockfile: each license must be approved by the Open Source Initiative and compatible with AGPL-3.0-or-later. A dependency whose license files can't be read, or the rare justified exception, goes in [licenses/exceptions.yaml](licenses/exceptions.yaml) with its reason. `go run ./packaging/licenses notices` writes the license texts of everything the release binary contains.

## Vulnerabilities

`make vulncheck` runs govulncheck on the Go code, which reports only vulnerabilities the code can reach, and osv-scanner on every `go.mod` and npm lockfile. An advisory that doesn't affect Racksail, such as one about parsing untrusted input in a tool that only reads the repository's own files at build time, goes in [osv-scanner.toml](osv-scanner.toml) with the reason and a date when it lapses, so it gets looked at again. A package whose code never runs goes there whole, at the version used, so the next advisory about it doesn't fail the check either. govulncheck has no way to be told that, so [vulncheck/](vulncheck/) runs it on each Go module and sets aside the advisories the file lists, by their IDs or aliases, until their dates. CI runs it on every change and once a day, and a pull request fails only for what `main` doesn't have. Renovate reads the same advisories, from GitHub and from the OSV database, and merges a fixed version as soon as it's published and passes CI, without the usual wait.

## Packages from Debian

Racksail installs most software from Debian 13 when something first needs it, and a package Debian doesn't have fails there and then, on someone's server. `make debcheck` reads Debian's package lists for amd64 and arm64, and those of PostgreSQL's and PHP's repositories, and fails when one lacks a package that a module's manifest, the installer, the Debian package or the code installs from there. It fails too when a package from PostgreSQL's or PHP's repository needs another that Debian doesn't have and that servers don't take from there. CI runs it on every change and once a day, since Debian can drop a package in a point release.

The tests run without the network, so they go by [`internal/system/debian`](../internal/system/debian/), which records the packages Debian has out of the ones Racksail installs. A test fails when a manifest names one that isn't recorded, and the simulated server refuses to install it. After naming a new package, write the record again and commit it:

```sh
go run ./packaging/debcheck update
```

It prints what Debian doesn't have. A package that only the code installs, and no manifest names, goes in the list in [debcheck/wanted.go](debcheck/wanted.go) first. The rare package that is missing for a reason is in `KnownMissing` in `internal/system/debian`, with that reason, or in `vendorsLack` beside that list when it is PostgreSQL's or PHP's repository that lacks it.
