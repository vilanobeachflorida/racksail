---
title: "Translations"
description: "Translate the panel into your language: where its words live, how a language is added, and how translations are checked."
---

Every word the panel shows comes from a message catalog, so translating it means writing catalogs, never changing code. English is the panel's own language, and every other language goes on top of it: a word that isn't translated yet shows in English rather than as an ID.

## Where the words live

The catalogs are JSON files, one per part of the panel, each in a directory called `messages` beside the code that uses it. Those of the screens are in [ui/](https://github.com/vilanobeachflorida/racksail/tree/main/ui), each loaded with the screens that need it. Those of what the server writes and shows itself, notifications, customer emails, the pages its sign-in shows in front of web interfaces, the installer, the server's own screen and the racksail command, are built into the panel:

| Catalog | Holds |
|---|---|
| `ui/src/app/messages/en.json` | The shell: navigation, the command bar, the home screen and messages for the core's own error codes, `core.*` |
| `ui/src/app/messages/errors/en.json` | Messages for the panel's other error codes, such as those of signing in, changes and add-ons |
| `ui/src/app/screens/messages/en.json` | The panel's own screens: resources, jobs, events, changes, search and settings |
| `ui/src/app/screens/inbox/messages/en.json` | The attention inbox |
| `ui/src/app/screens/kinds/messages/en.json` | The names and fields of the core's kinds of resources |
| `ui/src/app/identity/messages/en.json` | Signing in, your account, people and access |
| `ui/src/app/onboarding/messages/en.json` | The home screen's card that offers the setup wizard |
| `ui/src/app/onboarding/messages/wizard/en.json` | The setup wizard |
| `ui/src/app/stick/messages/en.json` | What only a server that runs from a USB stick shows: where its own data goes, its stick and its system images |
| `ui/src/app/trust/messages/en.json` | Having devices trust the server's certificate, on the sign-in screen and in the settings |
| `ui/src/design/messages/en.json` | The words of the parts screens are made of: change previews, forms, tables, charts, the code editor, the terminal and job logs |
| `ui/src/modules/<id>/messages/en.json` | What the panel's first screen shows of each module: its name, its entries in the navigation, the titles of its screens and of its home cards |
| `ui/src/modules/<id>/messages/rest/en.json` | The rest of what each module adds to the panel: its commands, settings pages, tabs and inbox actions, and the names and fields of its kinds |
| `ui/src/modules/<id>/messages/errors/en.json` | Each module's error codes |
| `ui/src/modules/<id>/screens/messages/en.json` | The words of a module's screens, for most modules, which load them with their screens |
| `ui/src/modules/<id>/messages/screens/en.json` | The words of a module's screens, for the modules that keep them beside their other catalogs, such as Databases and Containers |
| `ui/src/modules/builder/options/messages/en.json` | The builder's words for every PHP extension and build option, which its build form loads |
| `ui/src/modules/containers/messages/card/en.json` | The words of the containers module's card on the home screen, which load with it, beside the module's catalogs that load with the shell |
| `internal/notify/messages/en.json` | What emails and channel messages add to what they tell: how urgent it is, when it happened and what it's about, the link back to the panel and the footer |
| `internal/edge/messages/en.json` | The pages the edge answers sites' visitors with itself, such as a missing page, the firewall's refusal or a site in maintenance |
| `internal/edge/publishing/messages/en.json` | The pages people see while the panel signs them in to an app's or a VM's web interface, such as a refusal or a sign-in that expired |
| `internal/installer/messages/en.json` | The installer's screens, the page of its browser mode, what an unattended install writes and what `racksail install` says, the server's own screen: its status, the menu for its admins, and the status SSH logins show, and the page of a server that runs from a USB stick and waits for its pool |
| `modules/hosting/messages/en.json` | What the hosting business module sends customers: its emails and the pages of suspended sites |
| `internal/cli/messages/en.json` | What the racksail command says to whoever runs it: what its commands print, what they ask before they go ahead and the mistakes they point out |

Messages are written in the ICU message format that react-intl reads. A message names its placeholders, and says how a sentence changes with a number or a choice. A plural chooses among the forms your language has, as the Unicode CLDR's plural rules name them: `zero`, `one`, `two`, `few`, `many` and `other`, with `=0` and the like for exact numbers. Polish, for instance, writes `{count, plural, one {# plik} few {# pliki} many {# plików} other {# pliku}}`. The screens and the notifications choose the same form for the same number:

```json
{
  "web.sites.count": "{count, plural, one {# site} other {# sites}}",
  "web.site.deployed": "{site} was deployed by {name}.",
  "error.web.domain_taken": "{value} is already used by another site."
}
```

IDs start with the module's id, or with `error.` and the code for the messages of error codes. The API answers errors with a stable code, and the panel shows its own words for it, so errors are translated too. A date or a number is a placeholder of its own, which writes it as the language does, such as `{time, date, medium}`, `{time, time, short}` or `{size, number}`:

```json
{
  "notify.details.when": "When: {time, date, medium}, {time, time, long}"
}
```

## Add a language

1. Next to each `en.json`, add a catalog named after the language's tag, such as `de.json`, `fr.json` or `pt-BR.json`, with the same IDs. Leave out what you haven't translated: the panel shows it in English.
2. Translate the values. Keep every placeholder, such as `{site}`, and the structure of plurals and choices; the words around them are yours to order as your language needs.
3. Run `make dev`, choose the language and go through the screens you translated. A message the panel can't read shows its ID instead, and the browser's console says which one it is.

The language is offered once the shell's catalog, `ui/src/app/messages/<tag>.json`, exists: under **Settings → General**, where it's kept in that browser, and in your profile, which keeps it for you. Until someone chooses one, the panel follows the browser's languages, first an exact match, then the same language, then English. Languages written right to left, such as Arabic, Hebrew, Persian and Urdu, turn the whole layout around, and dates, times, numbers and sizes follow each language's conventions.

The sign-in pages of web interfaces use their translation, `internal/edge/publishing/messages/<tag>.json`, for the languages the browser asks for, as the screens do before someone chooses one.

Customer emails and suspension pages use `modules/hosting/messages/<tag>.json` in the language of each customer's emails.

The installer uses its translation, `internal/installer/messages/<tag>.json`, in the language chosen on its **Welcome** screen, or given as `locale` in an [answers file](../../install/unattended/), and the installed server keeps that language: its own screen and the status SSH logins show speak the language `LANG` names in `/etc/default/locale`. The **Welcome** screen offers languages written in the Latin, Greek and Cyrillic scripts, the ones the Linux console has letters for. The page of the installer's [browser mode](../../install/browser/) follows the browser's languages, as the sign-in pages of web interfaces do, and what the server's screen says of it is in the screen's language. What `racksail install` says on a running server, and on the installer image before it has answers, is in the terminal's language: the one the environment names, as `LANGUAGE`, `LC_ALL`, `LC_MESSAGES` or `LANG` does for other programs, or else the server's own, from `/etc/default/locale`.

The racksail command uses `internal/cli/messages/<tag>.json`, in the language of the terminal it runs in, which it picks as `racksail install` does.

Notifications use their translation, `internal/notify/messages/<tag>.json`, for whoever reads them: the language a channel is set to, under **Settings → Notifications**, and for a person's own emails the language they chose in their profile. Their dates and numbers follow the conventions of English, German, French, Spanish, Italian and Portuguese; in other languages, dates are written as ISO 8601, such as 2026-03-02, which reads the same everywhere.

Write the way the panel writes: plain words, sentence case and whole sentences in one message, so they can be reordered. [Voice](../../brand/voice/) has the guidelines.

## How translations are checked

Two pseudo-locales show what a translation will go through, without one:

- **en-XA** accents every letter and makes text about 40% longer, which shows text that didn't come from a catalog and layouts that break with longer words;
- **ar-XB** writes every word backwards, right to left, which shows layouts that don't turn around.

In development they can be chosen like any language. `make e2e-pseudo` opens every screen in both on a desktop and a phone, and fails on text that skipped the catalogs, text that doesn't fit and layouts that don't mirror. The UI's tests run the shell's screens in en-XA too.

## What stays in English

The racksail command's help is English, as the API reference it's built from is, and so is what an event says happened, which notifications pass on in the words of the language they're in. So are the installer's log, which is read to help with an install that failed, what it finds wrong with an answers file, and what Racksail's services log. The API's error messages are English too: people never need to read them in the panel, which has its own words for every code, and the racksail command shows them as the panel sent them.

## Translate in Weblate

[Weblate](https://weblate.org/) is where the panel is meant to be translated: in the browser, message by message, with the English beside each one, its placeholders checked when you save it, and translations already made of the same words suggested. Weblate commits what you translate to its own copy of the repository and opens pull requests with it, so translations reach the panel the same way code does.

`.weblate` at the top of the repository holds the setup, and tests keep it in step with the catalogs: a catalog added to the code is a component Weblate finds. Every catalog above is a component of its own, named by its directory, such as `ui/src/modules/web/messages/rest`, with `en.json` as the English it translates and a file per language beside it, named after the language's tag, with a hyphen, such as `pt-BR.json`. Weblate checks every translation with its ICU MessageFormat check, which compares placeholders, plurals and choices with the English.

### Setting it up

A maintainer sets the project up once, on a Weblate server that can open pull requests on GitHub, with what `.weblate` says:

1. Create the project `racksail`, and in it the first component from the `[component]` section: the shell's catalog, `ui/src/app/messages`, cloned from the repository's `main`, in the JSON file format with the parameters of `[file_format_params]`, so files come back indented as the catalogs are. Its commit messages are the ones the section gives: an imperative subject and the author's sign-off, the only trailer pull requests take, as [Contributing](../contributing/) says.
2. Install the add-ons of the `[addon …]` sections on it. **Component discovery**, with the settings of its section, makes a component of every other catalog and copies the other add-ons to them; it removes a component whose catalog is gone, and makes one for a catalog added later the next time Weblate updates its copy. **Cleanup translation files** drops messages English no longer has, and **Remove blank strings** leaves out what nobody translated, which the panel shows in English.
3. Have GitHub tell Weblate about every push to `main`, so it updates its copy as soon as the English changes.

[wlc](https://docs.weblate.org/en/latest/wlc.html), Weblate's command line client, reads the server and the project from `.weblate` too, so `wlc lock`, `wlc pull` and `wlc push` work from a checkout. Keep your API key in wlc's own configuration, never in the repository.

The project's Weblate isn't running yet: until a maintainer sets it up, send translations as pull requests.

## Send a translation

Send new and corrected catalogs as a pull request, as described in [Contributing](../contributing/), with one language per pull request. Someone who reads the language reviews it before it's merged, whether it comes from Weblate or from you.
