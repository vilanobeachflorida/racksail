// Package site holds the documentation site's pages for the panel itself,
// whose help and assistant search them through internal/help.
package site

import "embed"

// Pages are the site's pages, the Markdown under src/content/docs.
//
//go:embed src/content/docs
var Pages embed.FS
