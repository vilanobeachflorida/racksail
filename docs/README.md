# Documentation

Racksail's documentation, and the tests that keep it true to the code:

- [site/](site/) is the documentation website, published at [vilanobeachflorida.github.io/racksail](https://vilanobeachflorida.github.io/racksail/). Its pages are the Markdown files under `site/src/content/docs`, and `make docs` builds it with Astro and Starlight.
- [architecture/](architecture/) is how Racksail is built and why: the plan the code follows, its modules, decisions and conventions.
- The Go tests here and in both directories check that every page is written, linked and in the sidebar, that the examples build and run, and that what the documents say of the code is what the code does. `make check` runs them with the rest of the Go tests.

## License

Unlike the code, the documentation is licensed under the [Creative Commons Attribution 4.0 International license](LICENSE), CC BY 4.0: the website in [site/](site/), its pages and images included, and the documents in [architecture/](architecture/). You may share and adapt it for any purpose, as long as you give credit, link to the license and say what you changed. The license covers no trademark: the Racksail name and logo are looked after as [GOVERNANCE.md](../GOVERNANCE.md) describes.

The Go code here, the tests and the package that embeds the site's pages in the panel for its assistant, is part of Racksail's code and licensed under [AGPL-3.0-or-later](../LICENSE) like the rest of it.
