# Runtimes

Language runtimes sites run on: PHP versions with their extensions, Node.js lines, Python, Ruby, Bun and Deno. Sites get the runtime they name without anyone installing it first; a runtime item installs one ahead of them, so it is in place before the first site arrives and stays while the item is installed, whether or not a site uses it.

A runtime comes the way the web module installs it for sites wherever it has a way:

- PHP from packages.sury.org, every line side by side, with PHP-FPM, the command line and the extensions most sites need.
- Node.js from nodejs.org's release archives, checked against the checksum list the release keys sign.
- Python through uv, from the python-build-standalone builds.
- Ruby from Debian's packages.
- Bun and Deno from their release archives, pinned by checksum.

Those items create a `web.runtime`. The lines only the builder makes, those no repository carries any more, such as PHP 5.4 and 5.5, and those the web module doesn't install itself, such as Python 3.15 and Ruby 3.4, are the builder's: their recipe creates the build recipe the builder module turns into an immutable, versioned directory under `/opt/racksail/runtimes/`, which sites then mount read-only. Popular builds are published prebuilt and signed, so most servers download them instead of compiling.

Rules for runtimes, besides the catalog's:

- Each major or minor line is its own item, such as `php-8-4`, so sites stay on the line they chose. The line is the item's version, such as `8.4` or `24`, and an upgrade of the item is a new revision of its recipe, which leaves the line as it is. Patch releases don't come through the catalog. Those of a `web.runtime` come from the package repository, uv or the releases Racksail pins and follows, and the server takes them on its own. Those of the builder come with Racksail's updates.
- A builder's recipe names its line, such as `3.15`, and the extensions of PHP, and never a release of either. The catalog reaches servers before the Racksail that knows a new release does, and the builder refuses a release it doesn't know. Given no release, each server builds the newest ones that its Racksail knows.
- The items list no `downloads`, since the web module and the builder check what they download themselves, against the vendor's signature or a pinned checksum.
- A `resource` check of the runtime or build, and an install test, which installs, builds or downloads the runtime.
- End-of-life lines stay available for the sites that need them. Each item's `description` names its line's end of life and says what happens past it: the sites on the line run in the strictest sandbox, with the web application firewall blocking attacks whatever their own setting, and a warning in the panel. Bun and Deno publish no end of life for their lines, fixing their newest releases, and their items say so. Whether a line's end has come is judged as of a fixed day, `recipestest.ItemsAsOf`, not the day the tests run, so the items don't change on their own and `make check` doesn't start failing: the description of a line whose end is still to come names the date, which stays true past it. The catalog workflow's daily job moves it to the day it runs and writes the items again, so lines whose end came since say so, and puts them on `main` when that changes any.
- The web module judges a line it installs by its end of life's date, and the builds of the builder's lines by the end of life its tables mark, so the builder's tests fail until its tables mark a line's releases once its items say the line's end came, and not before.
- When the tables change an item without changing its version, the writer gives its recipe the next `revision`, which the catalog index lists, so panels that installed the item offer the upgrade. A new version starts again at no revision. The next revision is counted from the recipe as `main` has it where the branch last shares history with it, from which the catalog is published, so writing the items again, or more commits on the branch, add none, and an item new on the branch has none. The writer takes the newest of `main`, `origin/main` and `upstream/main` the checkout has. When HEAD has a revision further on than they allow, they are behind the `main` it came from, and the writer stops until `main` is fetched rather than take the revision back. A checkout with none of them counts from HEAD, except in GitHub Actions, where the writer stops instead, so CI's checkouts have the whole history: counting from HEAD there would let a branch that merges cleanly publish new content at a revision `main` already published, which panels that installed it would never offer.
- Uninstalling a `web.runtime` item removes its runtime when no site runs on it, and otherwise leaves the runtime to the sites, as if one of them had installed it: it goes when the last of them moves to another line. Installing one for a line a site installed already takes over that runtime, with the extensions it has, rather than install a second. A build the builder made stays on the server while a site's unit runs it, whether or not the item that asked for it is still installed.

```
runtimes/php-8-4/
  recipe.yaml
  icon.svg
```

The items are written from the modules' tables, and their tests install each one on a simulated server: the `web.runtime` items from the web module's runtimes with `go test ./modules/web -update`, and then the builder's items, each line's popular build, from the builder's tables with `go test ./modules/builder -update`, which leaves the lines the catalog has other items for to those. The tests fail until the items match the tables, so change the tables or the writers, not the recipes. New patch releases [go into the tables by themselves](../README.md#what-racksails-modules-install) and leave the items as they are.
