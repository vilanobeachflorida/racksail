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

A source's own settings go in `options`, as its fields declare them. Secrets, such as a password, a token or a key, are never kept in the settings: the screen and the API send them with the change as secrets, by their path, such as `settings.ssh.password`, `settings.download.token` or `settings.options.passphrase`, the migration keeps them in the secrets store, and the settings hold a reference no answer of the API resolves. A source's secret fields are called `password`, `passphrase`, `key`, `token` or `secret`.

Settings saved before sources declared their reaches keep working: a migration whose settings name no reach is reached by its source's first, which for CWP and any SSH server is `ssh`.

## Transfers the panel copies

A transfer fills one item's data with one method, and the migration copies every method itself:

| Method | How the panel copies it |
|---|---|
| `rsync` | From the source over SSH, as the user the transfer reads as, again only what changed |
| `dump` | What a command run on the source writes, such as `mysqldump`, straight into its file |
| `imap` | A mailbox, from the source's IMAP server, with mbsync |
| `download` | A file over HTTPS with curl, as the migration's own user, from the address the panel checked, following no redirect: a download cut off carries on where it stopped, a file fetched whole isn't fetched again, it stops at the room the migration has, and its `sha256` is checked when the transfer gives one. A download with an `id` is an archive for `archive` transfers to take data out of |
| `archive` | A file or a directory out of the uploaded or fetched archive, or out of the download its `archive` names: tar, gzipped or compressed with zstd, and zip |
| `mounted` | A copy from a directory mounted here, by the place the path starts with |
| `adopt` | Nothing is copied: the data stays where it is, on a pool of the source's that the storage module takes in, and the import takes it there |

Taking data out of an archive is done in one pass for every transfer of that archive. It stops at an entry whose name is absolute or climbs out with `..`, and at an archive that expands past the room the migration has; it leaves out links that lead outside the data they are in and devices, and keeps the files as the migration's own, so nothing an archive holds reaches beyond the migration's staging directory. A mounted copy never follows a link either, and a copy again brings only what changed and drops what the source no longer has.

The path of a `mounted` or `adopt` transfer starts with a place: `mounted` for the directory a mounted source's settings give, such as `mounted/www/example.com`, or a place of one of the source's pools in the inventory, its name, such as `array/media`, or the slot of an array's data disk, such as `disk1/appdata`. When a sync first needs a pool, the migration has the storage module take its disks in, read-only: as a pool of the server's own when an `adopt` transfer is on it, which stays read-only until the migration finishes, and for the migration alone otherwise, until it finishes or is deleted.

What the migration can't copy for a source is known when it is scanned, and the plan warns of each item's data that stays behind, with why, such as an `archive` transfer of a source reached over SSH, which has no archive, or a pool's data while the storage module is off. The copy leaves those out rather than failing one by one, and the import brings the items without that data.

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

`Reaches` lists the ways the source is reached, its default first. `Fields` are its options, each for every reach or the ones in its `Reaches`; `Validate` checks the settings further, after the migration checked the chosen reach's block and the options against the fields. A declaration that can't work, such as a reach the migration doesn't connect or a secret field of another name, stops the panel when it starts, in every test.

Before `Open`, the migration runs the source's `Connect`, or when it has none the shared connect step, `source.ConnectReach`, which opens the chosen reach into the `Env` the importer gets: `Session` for SSH, `Archive` for an upload or a download, `API` for an API and `Mounted` for a mounted directory. A `Connect` of its own gets the same `Reacher` and can open more, such as an archive the API says where to fetch. `Env.Secret` resolves one of the migration's secret settings, such as `source.OptionSecret("passphrase")`, and an importer reads with what its `Env` holds: `Archive.List`, `Archive.ReadFiles` and `Mounted.List`, `Mounted.ReadFiles`, `APIClient.GetJSON`, and the commands a `Session` runs, each through the agent's operations, which only read the source.

An importer that copies some transfers itself implements `source.Copier`: `Copies` says which, before anything is copied, and `Copy` fills the transfer's place in the staging directory. The migration copies the rest. A source that knows password hashes or keys implements `source.SecretReader`, which also gives an encrypted pool's key to the storage module.

Tests of the migration module register sources of their own that are never shipped, one reading an uploaded or fetched archive, one a mounted directory and one an old server's pools, and take each through its scan, plan, copy, import, previews and finish on a simulated machine; `modules/migration/sources_test.go` is a place to start from.
