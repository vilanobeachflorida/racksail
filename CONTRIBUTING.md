# Contributing to Racksail

Thanks for helping. Bug reports, documentation, translations, recipes and code are all welcome.

## Before you start

- For anything bigger than a small fix, open an issue first so we can agree on the approach before you spend time on it.
- [docs/architecture/](docs/architecture/) is the plan. [features.md](docs/architecture/features.md) lists what 1.0 includes, and [decisions.md](docs/architecture/decisions.md) records settled choices. To change a decision, open a pull request that edits that file and explains why.
- Security problems never go in public issues. See [SECURITY.md](SECURITY.md).

## Setting up

You need Go 1.27, Node.js 22.23.4 or later with npm (24.15 or later on Node.js 24), Python 3.11 or later for the Python add-on SDK's tests, PHP 8.1 or later for the FOSSBilling server manager's tests, git and make, on macOS or Linux. macOS's own `python3` is 3.9, which is too old: install a newer one, with Homebrew, uv or pyenv, or name it with `make check PYTHON=/path/to/python3`.

```sh
git clone https://github.com/vilanobeachflorida/racksail.git
cd racksail
make dev
```

`make dev` runs `racksail dev`, which is the panel, the agent and the edge in one process against a simulated server, on http://127.0.0.1:7070, and the UI dev server with hot reload on http://127.0.0.1:5173. Nothing touches your machine: the simulated server, the panel's database and secrets, and the edge's certificates are all kept in `.dev/`, so a restart carries on where you left off. `racksail dev --fresh` starts over with a newly installed server, or delete `.dev/`.

[docs/architecture/internals.md](docs/architecture/internals.md) explains how the code fits together: the packages, the module contract, reconcilers and agent operations, the simulated backend and where to add things.

## Checking your work

```sh
make check
```

It runs gofmt, go vet and staticcheck (for darwin and Linux), builds for darwin, linux/amd64 and linux/arm64, the Go tests, the UI's type check, lint, tests and build, the add-on SDKs' tests, the official add-ons' vet, staticcheck and tests, the FOSSBilling server manager's tests and the end-to-end suites' own tools. A pull request needs it to pass on Linux and macOS. CI also runs more, such as `make test-race`, the end-to-end suites, the budgets and `make docs`; [Developing Racksail](https://vilanobeachflorida.github.io/racksail/architecture/development/#check-your-work) lists all of it, and `make help` lists every target.

Other useful targets:

- `make test` runs the Go and UI tests; `make test-race` runs the Go tests with the race detector, which needs a C compiler.
- `make gen` regenerates `spec/openapi.json`, `spec/agent-protocol.json`, `spec/addon-protocol.json`, `spec/kinds.json`, the UI's API types and its theme CSS. Tests fail when these drift from the code, so run it after changing an API operation, a kind, an agent operation, the add-on protocol or the default theme.
- `make fmt` formats Go and UI code.
- `make docs` builds the documentation site.

## Conventions

The full list is in [conventions.md](docs/architecture/conventions.md). The short version:

- **Go:** gofmt, go vet and staticcheck clean, no CGO. Linux-only code lives in `internal/system/linux` or behind a `linux` build tag, and everything also builds for darwin. External programs run only through agent operations, with argument vectors. Rendering configuration is pure and has golden-file tests.
- **API:** every operation has a summary and a description written for a person. Errors carry a stable code, and every code has a message in the UI's catalogs.
- **UI:** TypeScript strict with no `any`. Colors, spacing, radii and type come from theme tokens only. Every user-visible string goes through react-intl. CSS logical properties, keyboard access and visible focus everywhere.
- **Tests:** table-driven Go tests, golden files for renderers, and tests against the simulated backend for anything that changes a machine.
- **Comments** explain why, not what, and stay short.
- **Docs** are written for the person using Racksail: sentence-case headings, plain words, short paragraphs and examples.

## Commits and pull requests

- Write the subject line in the imperative, under 72 characters ("Add DNS zone import"); `make check` checks the length for the commits that aren't on `main` yet. Add a body when the reason for the change isn't obvious.
- When a merge stops on conflicts, finish it with `git commit`, which opens the message so the `# Conflicts:` lines git adds to it go. `git commit --no-edit` keeps them, and `make check` finds them in the commits that aren't on `main` yet.
- Keep a pull request to one topic. Include tests, and update the docs when behaviour changes. Screenshots help for UI changes.
- Sign off every commit of your pull request to certify the [Developer Certificate of Origin](https://developercertificate.org/): that you wrote the change or otherwise have the right to submit it under the project's licenses. `git commit -s` adds the `Signed-off-by:` line, and CI checks that every commit the pull request adds has one for its author; `git rebase --signoff` adds the ones you forgot. It's the only trailer we use, so don't add others. The maintainers' own commits pushed straight to `main` don't go through a pull request and carry no sign-off. We use the DCO instead of a contributor license agreement, so no single party can relicense the project.

## Licenses

Code is licensed under the [GNU Affero General Public License v3.0 or later](LICENSE). Recipes in the official catalog are licensed under [MIT](catalog/LICENSE), and the documentation under [CC BY 4.0](docs/LICENSE). By contributing, you agree that your contribution is licensed the same way. New dependencies need an OSI-approved license compatible with AGPL-3.0, and a reason.

## Conduct

Everyone taking part is expected to follow the [code of conduct](CODE_OF_CONDUCT.md).
