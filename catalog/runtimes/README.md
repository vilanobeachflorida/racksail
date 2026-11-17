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

- Each major or minor line is its own item, such as `php-8-4`, so sites stay on the line they chose. An item that creates a `web.runtime` has the line as its version, such as `8.4` or `24`: the runtime's patch releases come from the package repository, uv or the releases Racksail pins and follows, and the server takes them on its own, so an upgrade of the item is a new revision of its recipe and leaves the line as it is. A builder's item has the exact release its recipe builds as its version, such as `5.4.45`, and an upgrade moves the recipe to the line's newest release.
- Downloads are the upstream source or binary archives, pinned by checksum and size and verified against the upstream signature where there is one. Items that create a `web.runtime` list none, since the web module verifies what it installs against the vendor's signature or a pinned checksum itself.
- A `resource` check of the runtime or build, and an install test, which installs, builds or downloads the runtime.
- End-of-life lines stay available for the sites that need them, with the summary and `description` saying the line is at its end of life; sites using them get the strictest sandbox and a warning in the panel. A line that reaches its end of life changes its item, so the tests fail until it is written again.
- Uninstalling a `web.runtime` item is refused while sites run on its runtime, with the line they run on; once they have moved to another, it removes the runtime. Installing one for a line a site installed already takes over that runtime, with the extensions it has, rather than install a second. A build the builder made stays on the server while a site's unit runs it, whether or not the item that asked for it is still installed.

```
runtimes/php-8-4/
  recipe.yaml
  icon.svg
```

The items are written from the modules' tables, and their tests install each one on a simulated server: the `web.runtime` items from the web module's runtimes with `go test ./modules/web -update`, and the builder's items, each line's popular build, from the builder's tables with `go test ./modules/builder -update`. The tests fail until the items match the tables, so change the tables or the writers, not the recipes.
