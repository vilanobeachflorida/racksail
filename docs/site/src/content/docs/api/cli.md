---
title: "The racksail command"
description: "Manage servers from a terminal with the racksail command, which covers every API operation."
---

The `racksail` binary that runs your server is also a command-line client for any Racksail panel. It has a command for every operation of the API that [API tokens](../../security/api-tokens/) may use, built from the API's own description, so a new module's resources get commands as soon as the module is there.

```sh
racksail account list
racksail webhook create --url https://hooks.example.com/racksail --events '*.failed' --secret @secret.txt
racksail job watch job_01j9…
```

## Sign in

Make an API token in the panel, under **Settings → API tokens**, then sign in with it:

```sh
racksail login --server https://panel.example.com
```

The command asks for the token without showing it, checks it with the panel, and keeps it in a **profile** named after the panel's host. Later commands call that panel with it. In scripts, pass the token on standard input instead:

```sh
racksail login --server https://panel.example.com --profile work --token-stdin < token.txt
```

Profiles are kept in `racksail/cli.json` in your configuration directory (`~/.config` on Linux, `~/Library/Application Support` on macOS), which only you may read: the command refuses to use a file other users can read. Manage them with:

```sh
racksail profile list          # the profiles, the current one starred
racksail profile use work      # make one the current one
racksail logout                # forget the current profile and its token
racksail logout --revoke       # revoke the token first, so it stops working everywhere
```

`racksail whoami` says who the token signs in as, what it may do and which panel it's talking to. `racksail status` says whether the panel is healthy and which version it runs, with each of its health checks, and exits with status 2 when one fails, so scripts and monitors can tell. Without a token it only says whether the panel is healthy, as the panel tells strangers no more. On the server itself, `sudo racksail status` says it all without one.

### Without a profile

Every client command takes these flags and environment variables, which win over the profile:

| Flag | Environment | What it does |
|---|---|---|
| `--profile` | `RACKSAIL_PROFILE` | Uses another profile than the current one |
| `--server` | `RACKSAIL_SERVER` | The panel's address. Without either, the profile's, or the panel of the server the command runs on: where `racksail.toml` says it listens, `https://localhost:8443` to start with, trusting the panel's own certificate when you may read it |
| | `RACKSAIL_TOKEN` | The API token to send. A profile's token is only ever sent to the profile's own panel |
| `--ca-file` | | A file with a certificate authority to trust, such as [the server's own](../../install/trust/); `login` keeps it in the profile |
| | `RACKSAIL_CONFIG` | Where profiles are kept, instead of `racksail/cli.json` |

The token is never a flag, so it stays out of your shell's history.

## Commands

Commands are named after what they act on, then what they do:

- **Resources** are `racksail <kind> <operation>` for the core's kinds and `racksail <module> <kind> <operation>` for a module's: `racksail account list`, `racksail webhook create`, `racksail dns zone get`. Each kind has `list`, `get`, `create`, `update`, `delete` and `history`, and a command per action, such as `racksail webhook test`.
- **The rest of the panel** has commands of its own: `racksail user password`, `racksail user link`, `racksail role list`, `racksail changeset undo`, `racksail job logs`, `racksail event watch`, `racksail audit export`, `racksail me show`, `racksail resource search`, `racksail docs search`, `racksail inbox list`, `racksail hook list`, `racksail notification preferences`, `racksail health`. Users are a kind like any other, `core.user`, so `racksail user list`, `create`, `update` and `delete` are resource commands, with previews and undo.
- **What acts on a kind beside its own operations** is named for what it does: `racksail catalog install` installs an item from a catalog, and `racksail installation upgrade` and `racksail installation uninstall` change what it installed.
- **Modules** have a kind's commands, `racksail module list`, `get`, `turn-on`, `turn-off` and `remove`, which take a module by its id, the first column of the list, as in `racksail module turn-on mail`, and do what the modules page does: the list says what each module needs and what it costs in memory and disk, turning one on turns on the modules it needs too, and removing one deletes its resources in the same change unless `--keep-data` keeps them.

`racksail --help` lists them, and `racksail <command> --help` says what one does, what it needs and its flags, with an example. Operations only people in the panel may use, such as signing in or changing how someone signs in, have no command.

### Arguments and flags

What an operation is about comes first, as arguments: `racksail user get user_01j9…`. Everything else is a flag:

- **The request's fields**, a resource's settings included: `--name`, `--domains`, and the fields inside them joined with dashes, such as `--limits-memory-max`.
- **Lists** take commas or the flag again: `--events 'web.site.*,*.failed'` or `--events 'web.site.*' --events '*.failed'`.
- **Maps** take `key=value`, again for each: `--labels team=ops --labels env=prod`.
- **Sizes** take bytes or units, counting in 1024s as systemd does: `512M`, `2G`.
- **Owners** take `server`, `account:ID`, `reseller:ID` or an account's ID on its own. A new account or reseller belongs to itself, so `racksail account create` and `racksail hosting reseller create` need no `--scope`: the command gives the new one its own ID, the one `--id` names or a new one.
- **Roles** take `ROLE` or `ROLE@OWNER`: `--grants admin`, `--grants owner@acct_01j9…`.
- **Secrets**, such as a webhook's signing secret or an assistant provider's API key, go apart from the settings, as in the panel. Read them from a file with `@file`, or from standard input with `-`, so they stay out of your history: `--secret @secret.txt`. A secret written on the command line is refused; an empty one, `--secret ''`, clears it.
- **Passwords**, such as the one `racksail user password` sets, and the fields the panel's forms take as passwords, such as a mailbox's password or a webhook's signing secret, take `-` to type them without showing them, or to read them from standard input in scripts, and `@file` to read them from a file. A password written on the command line is refused, since shells keep it in their history and other people on the machine can see it in the process list.

For anything the flags don't reach, give the whole request as JSON or YAML with `--file` (`-` reads standard input), and change single fields with `--set path=value`, where values that read as JSON are JSON. `--set-file path=file` sets a field to what a file holds, as it is, such as a workflow's YAML, and `path=-` reads standard input:

```sh
racksail webhook create --file hook.yaml --set spec.disabled=true
racksail automations workflow import --scope server --set-file yaml=deploy.yaml
```

An operation whose body is a file, such as uploading a site's files or a panel theme, sends the file `--file` names as it is, or standard input with `--file -`:

```sh
racksail web site upload site_01j9… --file site.zip
zip -r - public | racksail web site upload site_01j9… --file -
```

An **update** starts from what the panel has now, with its revision, so flags only change what they name, and someone else's change in between makes it fail instead of being lost. `--replace` sends only what you give. Saving a file isn't an update of that kind: `racksail account save-file` saves the file `--path` names whole, holding what `--content` says, or what a file of yours holds with `--set-file content=index.php`.

```sh
racksail account save-file acct_01j9… --path sites/example.com/index.php --set-file content=index.php
```

## Output

Answers print as tables by default. `-o json` prints the panel's JSON and `-o yaml` YAML, for scripts:

```sh
racksail account list -o json | jq -r '.items[].spec.slug'
```

Lists come a page at a time; the table says how to get the next one with `--cursor`, and `--all` reads every page. `racksail audit export` writes CSV or JSON lines, as `--format` says, to standard output.

An answer that is a file, such as an exported workflow or a VPN peer's configuration, prints as the file itself, so `>` saves it, and it goes back in as it came out:

```sh
racksail automations workflow export wf_01j9… > deploy.yaml
racksail automations workflow import --scope account:acct_01j9… --set-file yaml=deploy.yaml
```

What the command says itself, in tables and messages, is in the language your terminal is set to, as `LANG` or `LANGUAGE` names it, where there's a [translation](../../community/translations/) into it, and in English otherwise. JSON and YAML are the panel's own, the same in every language, and so is the help, which comes from the API's reference.

## Changes

Every change goes through the change pipeline. `--dry-run` shows the preview without changing anything: each change with the fields it sets, what happens on the server, what hooks and add-ons added, and what it costs.

```sh
racksail account open --slug acme --name "Acme Inc." --limits-memory-max 2G --dry-run
```

Without `--dry-run` the command shows the same change set, then follows the job that carries it out, with its log as it comes and a progress line, until it's done. When the connection drops, as when the panel restarts, it picks the job up again where it left off, however long the job runs, and only gives up after several tries in a row fail. A job that fails makes the command fail with its reason. Ctrl-C stops following, not the job; `racksail job watch` follows it again. `--detach` returns as soon as the change is accepted, and with `-o json` the command prints the change set and waits quietly, so its exit status says how the job went.

Operations that aren't changes to resources, such as setting a user's password, show the request they would send under `--dry-run`, with secrets and passwords hidden, and send nothing. Those the panel can check without carrying them out take `--check`, which has the panel check the request, whether you may make it included, and answer as it would, without doing anything:

```sh
racksail job cancel job_01j9… --check
racksail web site upload site_01j9… --file site.zip --check
```

Commands that remove data, such as `racksail user delete` or `racksail account delete`, and critical ones ask you to type what they're about before they go ahead, such as the ID of what they delete. Without a terminal to ask on, as in scripts, they need `--yes`; `--dry-run` and `--check` never ask, since they change nothing. `racksail storage pool create` formats the pool's disks, so it asks you to type the pool's name and sends it in `confirm`, which the panel asks for too, previews included; scripts pass it themselves, as `--yes --confirm tank` or `--dry-run --confirm tank`.

```sh
racksail user create --scope account:acct_01j9… --username ana --grants owner@acct_01j9…
racksail user link user_01j9…                         # a sign-in link to choose a password with
racksail user password user_01j9… --password - --must-change
racksail user delete user_01j9… --yes
```

## Live streams

`racksail event watch`, `racksail resource watch`, `racksail inbox watch` and `racksail job watch` print what happens as it happens, until you press Ctrl-C. They pick up where they left off when the connection drops. With `-o json` each event is a line of JSON.

## Shell completion

```sh
racksail completion bash > /etc/bash_completion.d/racksail
racksail completion zsh > "${fpath[1]}/_racksail"
racksail completion fish > ~/.config/fish/completions/racksail.fish
```

Besides commands and flags, completion offers the panel's own IDs, such as `racksail user get <Tab>` listing users by name, and the values a flag takes.
