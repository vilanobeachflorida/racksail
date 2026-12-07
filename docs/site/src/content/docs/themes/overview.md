---
title: "Themes"
description: "Change colors, fonts, logos and templates without touching code."
---

A theme changes how Racksail looks: the colors of the panel in light and dark mode, its fonts, corners, shadows and spacing, the logos and favicon, the emails it sends and the pages visitors see when a site is down, and the colors of the installer and console. A theme is a package of settings and files. It contains no code and loads nothing from the internet.

## Built-in themes

| Theme | ID | What it's for |
|---|---|---|
| Racksail | `racksail` | The default: navy and blue on calm surfaces |
| High contrast | `high-contrast` | Black, white and strong colors with a thicker focus ring, for low vision and bright rooms |
| Compact | `compact` | The default colors with shorter controls and tighter tables, so more fits on the screen |

`racksail theme list` lists them. Anyone can also turn on high contrast or compact density for themselves, on top of any theme, in **Settings → Appearance**.

## Who sets a theme

Themes come in layers, each on top of the one before:

1. **The default theme**, the Racksail brand.
2. **The server theme**, set by an admin for everyone on the server.
3. **A reseller theme**, set by a reseller for their customers.
4. **Personal preferences**, set by each person for themselves: light or dark, high contrast, density, text size and reduced motion.

[Theme layers](../layers/) explains how they combine.

## What every theme is checked for

The panel checks a theme when it's imported, saved or installed, and refuses one that fails:

- **The format.** Every field matches the [theme schema](../format/).
- **Contrast.** Text, links, buttons, status colors, borders of controls, the focus ring and chart colors reach WCAG 2.2 AA against the surfaces they're used on, in light and dark mode, and so do the console colors on their background. Only the overlay may be see-through, since a translucent color has no contrast to check. Combining layers is checked too, so a reseller's theme can't make the server's text unreadable.
- **Meaning.** Success stays green, warning amber or orange, danger red and info blue, in the panel and in the console.
- **Files.** Every file the theme refers to is in the package, is the type it claims to be, and loads nothing else: no scripts in images, no remote fonts, no forms or trackers in templates. A font the panel doesn't bundle comes with its files.

Some screens can't be themed at all. Destructive confirmations, warnings in the change preview, security prompts, license labels and permission screens use a protected palette that follows only light or dark mode and high contrast, so no theme can make deleting something look harmless or hide a warning.

## Make a theme

The quickest way is the [theme editor](../editor/) in **Settings → Appearance → Theme editor**: start from a built-in theme, change colors with a live preview, fix what the contrast checker finds and export a `theme.yaml`.

You can also start from the command line:

```sh
racksail theme export racksail > theme.yaml
# edit theme.yaml
racksail theme validate theme.yaml
```

To add logos, fonts or templates, put `theme.yaml` in a folder with the files it names, check the folder with `racksail theme validate ./my-theme`, and zip it. See [Theme format](../format/).

## Set the server's theme

Admins set the server's theme in **Settings → Appearance → The server's theme**. **Upload a theme package** takes the zip archive, checks it as above, and shows what the change does before it applies, as every change does. The brand name, which the panel shows where it would say Racksail, and custom CSS are set there too, and **Go back to Racksail's theme** removes the server's theme. A reseller sets their customers' theme the same way, under **Your customers' theme**, without custom CSS.

A theme is a `core.theme` resource, so changing it has a preview, undo, a history and an entry in the audit log. With the API, upload the package first, and then set the theme with what the upload answers:

```sh
curl -X POST https://panel.example.com/api/v1/themes/packages \
  -H "Authorization: Bearer $RACKSAIL_TOKEN" -H "Content-Type: application/zip" \
  --data-binary @acme.zip
```

The answer has the theme and the hashes of its files, `{"theme": {...}, "files": {"logo.svg": "7d9d…"}}`, which go in the `spec` of `POST /api/v1/core/themes`, with `brandName` and, for the server's theme, `customCSS`. `racksail panel-theme upload --file acme.zip` and `racksail panel-theme create` do the same, and `--check` has the panel check a package without keeping it. The panel keeps the files of uploaded packages while a theme uses them, and for 30 days after, so an undo in that time still finds them.

## Custom CSS

An admin can add CSS of their own to restyle the panel on their own server. It's off by default and shows a warning when turned on, because it isn't checked for contrast the way themes are, and it can't be shared in a catalog: it stays on the server it was written for.

The panel reads custom CSS the way browsers do, escapes and all, and refuses it when it:

- loads anything from the network: `@import`, or `url()`, `image-set()` and the other image functions with anything but `data:` URLs of images and fonts
- uses `!important`, which would outrank personal preferences and the protected palette
- mentions the protected palette (`--rs-critical-*`) or the markers of safety-critical areas, or registers the panel's own custom properties
- declares cascade layers or scopes, or has anything outside a rule

The panel then puts it in a cascade layer above themes and below personal preferences, so high contrast and larger text still work, and in a scope that stops at safety-critical screens, so none of its rules reach destructive confirmations, warnings in the change preview, security prompts, license labels or permission screens.

## Themes in catalogs

Themes are one of the kinds of items catalogs distribute, alongside recipes and add-ons. A theme from a catalog goes through the same checks as one you import. To publish one, the theme editor's **Make catalog item**, or `racksail theme catalog-item` for a package folder, lays it out as an item ready to add to a catalog: see [Publish to a catalog](../editor/#publish-to-a-catalog).
