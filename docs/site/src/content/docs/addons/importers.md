---
title: "Importers"
description: "Writing a source to migrate from: how it is reached, its settings and secrets, the transfers the panel copies for it, and what the plan says of the rest."
---

An importer reads another server for the [Migration](../../modules/migration/) module: what it holds, as the items of the portable account archive, and how each item's data comes over, as transfers. The migration does everything else: it connects to the source, copies the data into its staging directory, imports the accounts as one change, and switches the domains. An add-on provides an importer through `provide.importer`, with the `scan` and `transfers` methods [the SDKs describe](../sdks/#capabilities); the sources Racksail comes with are Go packages under `modules/migration`, described at the end of this page.

## How a source is reached

A source says how it is reached, and the migration's settings carry the block of the reach chosen:

| Reach | Settings | What the importer gets |
|---|---|---|
| `ssh` | `ssh`: `host`, `port`, `user`, `hostKey`, and a `password` or a `key` | A session to the server, pinned to its host key |
| `upload` | `upload`: the archive's `name`, `sizeBytes` and, optionally, `sha256` | The archive someone uploaded to the migration, once every piece is there and checked |
| `download` | `download`: an https `url`, optionally `certSha256`, `sha256`, and a `token` sent in `header` after `prefix` | The archive fetched into the staging directory |
| `api` | `api`: an https `url`, optionally `certSha256`, and a `token` sent in `header` after `prefix` | A client of the API, signed in with the token |
| `mounted` | `mounted`: a `path` below `/mnt` or `/media` | The directory, such as the old server's disk or a share mounted read-only |
| `addon` | The add-on's own settings | Nothing: the add-on reaches its source itself, and says in its transfers how the data comes over |

`header` is `Authorization` and `prefix` `Bearer ` when they are left out, so a token goes as `Authorization: Bearer <token>`; an API that wants `Authorization: whm root:<token>` sets the prefix to `whm root:`. A `certSha256` is the SHA-256 of the server's certificate in hex, for a server whose certificate no authority signed: the migration takes that certificate and no other, and without a pin it takes only what the system's authorities vouch for. Hosts are checked before anything connects: never this server, a loopback, link-local or multicast address, and never an address of its own once the name is resolved.

A source's own settings go in `options`, as its fields declare them. Secrets, such as a password, a token or a key, are never kept in the settings: the screen and the API send them with the change as secrets, by their path, such as `settings.ssh.password`, `settings.download.token` or `settings.options.passphrase`, the migration keeps them in the secrets store, and the settings hold a reference no answer of the API resolves. A source marks its secret fields `Secret`, as many as it needs and under any name of up to 31 characters, such as `whmToken` and `rootPassword`. An option called `password`, `passphrase`, `key`, `token` or `secret` is always kept as a secret, so a field called so is marked secret too, and an add-on's importer's secret options have those names alone, since its fields aren't known when the panel starts.

An add-on's importer gets the migration's settings when it is opened, with the values of their secrets in place of the references: `ssh`, when the migration reads the server over SSH for it, and its `options`. The panel doesn't know an add-on's fields, so the new migration screen asks for its options by name and value, keeps those named as secrets apart, and checks only that each name is a small letter followed by letters and digits, 32 at most, and each value text of up to 64 KiB; the importer checks what they hold when it is opened. Say in your add-on's documentation which options it reads.

Settings saved before sources declared their reaches keep working: a migration whose settings name no reach is reached by its source's first, which for CWP and any SSH server is `ssh`.

## Transfers the panel copies

A transfer fills one item's data with one method, and the migration copies every method itself:

| Method | How the panel copies it |
|---|---|
| `rsync` | From the source over SSH, as the user the transfer reads as, again only what changed |
| `dump` | What a command run on the source writes, such as `mysqldump`, straight into its file |
| `imap` | A mailbox, from the source's IMAP server, with mbsync |
| `download` | A file over HTTPS with curl, as the migration's own user, from the address the panel checked, following no redirect: it stops at the room the migration has, and its `sha256` is checked when the transfer gives one. A download cut off carries on where it stopped only while the server says the file is still the one it began with (`If-Range`, with the `ETag` or `Last-Modified` it sent), or when the transfer gives its `sha256`, and starts again from the beginning otherwise, so a new backup at the same URL is never spliced onto the old one. A file fetched whole with a `sha256` isn't fetched again; one without is asked for again with the `ETag` and `Last-Modified` the server sent, and fetched anew only when the server says it changed, or every time when it sent neither. An answer that isn't the file, such as a redirect, fails the download. A download with an `id` is an archive for `archive` transfers to take data out of |
| `archive` | A file or a directory out of the uploaded or fetched archive, or out of the archive its `archive` names, which a download or another archive transfer with that `id` keeps: tar, gzipped or compressed with zstd, and zip. An archive transfer with an `id` takes a member out as an archive of its own, for others to take data out of, as a backup that holds an archive per site does. A member taken out as a file of text, such as a database's dump, a zone or a certificate, is decompressed when it is gzipped or compressed with zstd |
| `mounted` | A copy from a directory mounted here, by the place the path starts with |
| `adopt` | Nothing is copied: the data stays where it is, on a pool of the source's that the storage module takes in, and the import takes it there. It must be a directory or a file there: a link, a device or a pipe fails the transfer |

Taking data out of an archive is done in one pass for every transfer of that archive, archives kept by an `id` first, each before those taken out of it, and those are removed once the copies are done. It stops at an entry whose name is absolute or climbs out with `..`, and at an archive that expands past the room the migration has; it leaves out links that lead outside the data they are in and devices, and keeps the files as the migration's own, so nothing an archive holds reaches beyond the migration's staging directory. A mounted copy never follows a link either, nor do listing and reading a mounted directory, on the way from `/mnt` or `/media` to it included, so the directory a mounted source names, and every directory on the way to it, must be a directory rather than a link to one. A copy again brings only what changed, by each file's size and modification time as rsync tells it, and drops what the source no longer has. Both keep the modification times and permissions of files and directories, as `rsync -a` does but for set-ID and sticky bits, so a site's `Last-Modified` and `ETag` headers stay as they were and an app can enter the folders it could before.

A transfer's `exclude` patterns leave data out the way rsync's excludes do, whatever the method: a pattern that starts with `/` matches the whole path below the transfer's, one with a `/` elsewhere matches the end of the path, one without matches any single name, and one that ends with `/` matches directories alone; `*`, `?` and `[...]` match as in a shell. A directory left out takes everything in it along, so `cache` leaves out `cache/page.html` and `blog/cache/x/y.html`, and `/cache` only the first.

The path of a `mounted` or `adopt` transfer starts with a place: `mounted` for the directory a mounted source's settings give, such as `mounted/www/example.com`, or a place of one of the source's pools in the inventory, its name, such as `array/media`, or the slot of an array's data disk, such as `disk1/appdata`. In Go, that first place is `source.MountedPlace`. When a sync first needs a pool, the migration has the storage module take its disks in, read-only: as a pool of the server's own when an `adopt` transfer is on it, which stays read-only until the migration finishes, and for the migration alone otherwise, until it finishes or is deleted. A pool taken in for the migration alone, for an earlier copy, is let go and taken in again to stay before an `adopt` transfer reads it, so data is only ever taken over on a pool that stays. An `adopt` transfer on the `mounted` place can't be copied: a directory a person mounted stays theirs, so a source copies from it with `mounted` instead.

What the migration can't copy for a source is known when it is scanned, and the plan warns of each item's data that stays behind, with why, such as an `archive` transfer of a source reached over SSH, which has no archive, or a pool's data while the storage module is off. It is the same for an add-on's importer and the sources Racksail comes with. A copy that finds more of them, as after the storage module was turned off, adds them to the plan's warnings, and drops those it can copy again. The copy leaves those out rather than failing one by one, and the import brings the items without that data. The warning's `params` carry `why`, a code such as `no_archive`, `no_place`, `storage_off` or `mounted_by_hand`, with what it names, so the screens say the reason in the person's words; `reason` has it in English.

## Sources Racksail comes with

The sources in `modules/migration` register a `source.Source` from an init function:

```go
func init() {
	source.Register(source.Source{
		Name: "examplepanel", Title: "Example Panel", Description: "Accounts, sites and databases from Example Panel's backups.",
		Reaches: []source.Reach{source.ReachUpload, source.ReachDownload},
		Fields: []source.Field{
			{Name: "reseller", Title: "Reseller", Description: "The reseller whose accounts come over"},
			{Name: "passphrase", Title: "Backup passphrase", Secret: true},
		},
		Open: func(ctx context.Context, env source.Env) (hooks.Importer, error) {
			return &importer{archive: env.Archive, env: env}, nil
		},
	})
}
```

`Reaches` lists the ways the source is reached, its default first. `Fields` are its options, each for every reach or the ones in its `Reaches`; `Validate` checks the settings further, after the migration checked the chosen reach's block and the options against the fields. A declaration that can't work, such as a reach the migration doesn't connect, a secret field with a name longer than 31 characters, or a field with a secret's name that isn't marked secret, here or in another source, stops the panel when it starts, in every test. Register a source from an `init` function of a package the migration module imports, as `cwp` and `generic` are: the panel marks the secret fields of the sources registered by then, and refuses a source registered later with a secret field of a new name.

The screen shows a field's `Title` and `Description` as the source gives them, in English. A source Racksail comes with puts them in the person's words with messages in the migration module's screen catalog, `ui/src/modules/migration/screens/messages/en.json`, named after the source and the field: `migration.source.examplepanel.field.reseller.title` and `migration.source.examplepanel.field.reseller.description`. An add-on's importer is always shown in its own words.

Before `Open`, the migration runs the source's `Connect`, or when it has none the shared connect step, `source.ConnectReach`, which opens the chosen reach into the `Env` the importer gets: `Session` for SSH, `Archive` for an upload or a download, `API` for an API and `Mounted` for a mounted directory. A `Connect` of its own gets the same `Reacher` and can open more, such as an archive the API says where to fetch. `Env.Secret` resolves one of the migration's secret settings, such as `source.OptionSecret("passphrase")`, and an importer reads with what its `Env` holds, each through the agent's operations, which only read the source:

- `Archive.List` lists the archive's entries, `Archive.ReadFiles` reads files out of it by name, and `Archive.Extract` takes members out into the staging directory in one pass, with the rules above, for a `Copier` that copies out of an archive in its own way.
- `Mounted.List` and `Mounted.ReadFiles` read the mounted directory, and `Mounted.Root` is where it is.
- `APIClient.GetJSON` asks the API, and `APIClient.Download` makes the `HTTPEndpoint` of a `download` transfer that fetches a path of the API, signed in with the API's token and pinned as the API is, so a source's backups come over without the token passing through the importer.
- The commands a `Session` runs read the old server over SSH.

`ReadFiles` reads each file up to the size given, 8 MiB when it is zero and 32 MiB at most, and as many files as asked: the agent answers with up to 48 MiB of them at a time, and `ReadFiles` asks again for the rest.

An importer that copies some transfers itself implements `source.Copier`: `Copies` says which, before anything is copied, and `Copy(ctx, t, to)` fills `to.Dest`, the path in the migration's staging directory where the transfer's data goes, named after the account, the item and the data: a directory for data that is one (`to.Directory`), such as a site's files, and a file otherwise, such as a database dump, ending in `.sql`, `.pem`, `.zone` or `.raw` by its format, within `to.MaxBytes`. `to.Archive` opens an archive a download or an archive transfer kept by its `id`, and `to.Open` a file of the staging directory as an archive, so a copier takes data out of archives inside archives without opening one itself. The importer writes through the agent's operations, such as `Archive.Extract`, so what it writes is the migration's own user's. The migration copies the rest.

The software a copy needs, such as curl for `download` transfers or rsync, is installed from what the scan's transfers use, whatever the source's reach, so an importer reached over SSH may return downloads too. A source that knows password hashes or keys implements `source.SecretReader`, which also gives an encrypted pool's key to the storage module. A certificate's private key is its item's `key` secret, and its chain, the certificate first, its `pem` data; a source that keeps the two in one file sends the chain as the item's `chain` secret instead, so the file with the key is never copied.

Tests of the migration module register sources of their own that are never shipped, one reading an uploaded or fetched archive, one a mounted directory and one an old server's pools, and take each through its scan, plan, copy, import, previews and finish on a simulated machine; `modules/migration/sources_test.go` is a place to start from.
