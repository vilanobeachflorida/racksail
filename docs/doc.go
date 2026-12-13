// Package docs holds the tests that keep the documentation true to the
// project: every page of the documentation site is written once its subject
// is in the code, its links lead to pages that exist and its sidebar lists
// every page; the community files agree on how to reach the maintainers;
// the READMEs that describe the code say only what the code does; the
// pages that say what the agent runs name its operations that run a shell;
// the guides to developing Racksail say what make help, make check and CI
// run, and which Node.js the npm projects' engines need, which their
// lockfiles record as their package.json files do; and the documentation's
// license, CC BY 4.0, is in docs/LICENSE, which whatever names it links to,
// and on every page of the site.
//
// The tests of docs/architecture itself live in that package.
package docs
