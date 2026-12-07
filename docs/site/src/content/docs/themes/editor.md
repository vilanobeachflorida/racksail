---
title: "The theme editor"
description: "Edit a theme with a live preview on real screens and a contrast checker, export it and publish it in a catalog."
---

The theme editor is in **Settings → Appearance → Theme editor**. It changes every token of a theme with a preview on real components in light and dark mode, shows what the panel would refuse before you save anything, exports the result as a `theme.yaml` and lays it out as a catalog item to publish.

## Start

The editor opens with the theme in effect: the default, or the server's or your reseller's theme. **Start from** switches to a built-in theme, and **Import** reads a `theme.yaml` or JSON file. **Start over** goes back to the theme in effect.

An imported file is checked the way the panel checks a theme when it's saved: a file that isn't valid YAML or JSON, is larger than 256 KiB, or sets protected colors is refused with the reason. A file that reads fine but has problems opens, with the problems listed.

## Edit

The tabs on the left hold every token:

- **Colors:** each color token for light mode and for dark mode, with a color picker and a hex field, and the chart colors, from 6 to 12. A field that isn't a color says so and keeps the last good value. Only the overlay takes an alpha.
- **Type:** the text and code fonts, the base size, the type scale and the four weights. A font has to be one the panel bundles, Inter Variable or JetBrains Mono Variable, or one the theme's package will bring: list its files, one path per line, and put them in the package.
- **Shape and motion:** density, corner radius, shadows, motion speeds and the focus ring.
- **Console:** the colors of the installer, the console status screen and the CLI, with a terminal drawn in them. A color left empty is Racksail's.
- **Details:** the name, ID, version, license, author and description.

## Preview

On the right, the same example screen shows in light and dark mode, built from the panel's own components: a heading, stat tiles, a chart, buttons, badges, form fields, a progress bar, an alert and a sample of the protected colors. Every change shows at once.

**Try on the whole panel** applies the theme to every screen, in your browser only, until you stop trying it or leave the editor. Nobody else sees it. It's only offered while every check passes, and trying stops by itself when a change brings a problem, so a theme can't make the panel unreadable, the button that stops it included.

## Check

Above the tabs, the editor lists everything the panel would refuse: fields that don't fit the format, contrasts below WCAG 2.2 AA, with the ratio and what's needed, and status colors that lost their meaning. Each problem names the colors and the mode, in words:

> Light mode: Text on Page surface has a contrast of 1.05:1 and needs 4.5:1. Make one of them lighter or darker.

The **contrast checker** below the preview lists every pair the panel checks, for each mode and for the console: the two colors, what the pair is used for, the ratio, the minimum and whether it passes. **Only failing checks** narrows the list to what needs fixing.

Exporting and making a catalog item stay off until every check passes.

## Export

- **Export theme.yaml** saves the theme in the format theme packages use.
- **Export JSON** saves the same theme as JSON.

To add logos, fonts or templates, put the exported `theme.yaml` in a folder with those files, add their paths to it, and check the folder:

```sh
racksail theme validate ./acme-theme
```

Then zip the folder to install or share it. See [Theme format](../format/) for the files a package can hold and the rules they follow.

## Publish to a catalog

**Make catalog item** lays the theme out as an item of a catalog's themes and saves it as a zip archive named after the theme's ID and version. It asks for what every catalog item says besides the theme:

- **Summary:** the one line the catalog lists the theme with, up to 160 characters, and a longer **Description** if you like.
- **Categories:** up to 5, separated by commas, such as `dark, high-contrast`.
- **Maintainers:** who looks after the item, at least one of them with a GitHub login, so problems reach someone.
- **License class:** open source only for a license the Open Source Initiative approved; otherwise free to use or proprietary.
- **Homepage** and **Source code:** web addresses, if there are any.

The archive holds `themes/<id>/`: the `theme.yaml`, the files it refers to, the item's `recipe.yaml` and an icon drawn in the theme's colors. The logos, fonts and templates come from the themes in effect for you, your reseller's and then the server's: their images and fonts, and their templates if you may read that theme's settings. The panel checks the theme as it checks every theme and the item as the catalog tool checks every item, and lists everything that keeps it out of a catalog at once. Nothing changes on the panel.

Unpack the archive at the root of a catalog's directory: a fork of Racksail's [catalog](https://github.com/vilanobeachflorida/racksail/tree/main/catalog), to propose the theme in a pull request, or a catalog of your own, which the catalog tool checks, indexes and signs (see [Catalogs](../../recipes/catalogs/#catalogs-of-your-own)).

A theme package with files of its own is laid out from its folder or zip archive, here into the catalog in `./my-catalog`:

```sh
racksail theme catalog-item ./acme-theme --out ./my-catalog \
  --summary "Acme's blues, in both modes" --category blue \
  --maintainer "Ada Lovelace <ada>" --license-class open-source
```

Over the API, `POST /api/v1/themes/catalog-items` (`racksail panel-theme catalog-item`) takes the theme as the JSON of its `theme.yaml`, the item's fields, and any of its files by the hashes [uploading its package](../overview/#set-the-servers-theme) answered with, and answers with the archive.
