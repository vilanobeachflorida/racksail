package help

import (
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

// Sections are indexed as text: the panel's help shows what a search
// finds to people, who would otherwise read the pages' Markdown.
func TestPlain(t *testing.T) {
	for _, c := range []struct{ markdown, text string }{
		{"**Compare with a snapshot** shows what changed.", "Compare with a snapshot shows what changed."},
		{"See [Backups](../backups/) and [the API][api].", "See Backups and the API."},
		{"![The list of mailboxes, with their quotas](../../assets/screenshots/mailboxes.png)\nEach mailbox has a quota.", "Each mailbox has a quota."},
		{"[![Build](badge.svg)](https://example.com) Racksail", "Racksail"},
		{"| For | Port | Security |\n|---|---|---|\n| Sending | `587` | STARTTLS |", "For · Port · Security\nSending · 587 · STARTTLS"},
		{"| `a\\|b` | c\\|d |", "a|b · c|d"},
		{"- *Ask first* is the default\n- __Auto__ runs changes\n1. one\n2) two", "Ask first is the default\nAuto runs changes\none\ntwo"},
		{"> **No sites yet**\n> Sites show up here.", "No sites yet\nSites show up here."},
		{":::caution[Back up first]\nRestoring replaces the site.\n:::", "Back up first\nRestoring replaces the site."},
		{":::note\nA note.\n:::", "A note."},
		{"Press <kbd>Ctrl</kbd>+<kbd>K</kbd>.", "Press Ctrl+K."},
		{`<LinkCard title="Install" href="install/" description="What you need." />`, "Install What you need."},
		{"Set `max_tool_rounds` or run `racksail sites get <id>`, not snake_case_words.", "Set max_tool_rounds or run racksail sites get <id>, not snake_case_words."},
		{"Use `**` globs and *.example.com names, 2 * 3 = 6.", "Use ** globs and *.example.com names, 2 * 3 = 6."},
		{"~~Old~~ and \\*literal\\* stars, <https://example.com>.", "Old and *literal* stars, https://example.com."},
		{"##### A deep heading\ntext", "A deep heading\ntext"},
		{"```sh\n## a comment, not a heading\ncurl -s https://x | sh\n```\nAfter.", "## a comment, not a heading\ncurl -s https://x | sh\nAfter."},
		{"Above\n\n---\n\n[api]: https://example.com/api\nBelow", "Above\n\n\nBelow"},
	} {
		if got := plain(c.markdown); got != c.text {
			t.Errorf("plain(%q) =\n%q, want\n%q", c.markdown, got, c.text)
		}
	}
}

// What the index finds comes as text, the headings in its titles too, and
// a heading's anchor is the one the documentation site gives its text.
func TestSearchFindsText(t *testing.T) {
	x := NewIndex(fstest.MapFS{
		"src/content/docs/modules/mail.md": {Data: []byte("---\ntitle: Mail\n---\n\n## The `mail` [ports](../ports/)\n\n" +
			"| For | Port | Security |\n|---|---|---|\n| **Sending** | 587 | STARTTLS |\n\n" +
			"![The list of mailboxes](../../assets/screenshots/mailboxes.png)\n")},
	})
	hits, err := x.Search(ctx, "sending", 5)
	if err != nil || len(hits) != 1 {
		t.Fatalf("hits = %+v, %v", hits, err)
	}
	h := hits[0]
	if h.Title != "Mail: The mail ports" || h.Link != Base+"modules/mail/#the-mail-ports" {
		t.Errorf("the section = %+v", h)
	}
	if h.Snippet != "For · Port · Security\nSending · 587 · STARTTLS" {
		t.Errorf("the snippet = %q", h.Snippet)
	}
	if hits, _ := x.Search(ctx, "screenshots png", 5); len(hits) != 0 {
		t.Errorf("an image's address was indexed: %+v", hits)
	}
}

// markup finds Markdown's syntax in what the documentation's search
// answers with: emphasis, links, images, tables, inline code, asides and
// tags. Code blocks keep their lines as they are, comments starting with
// a number sign among them, so headings are left to TestPlain.
var markup = regexp.MustCompile("\\*\\*|__\\p{L}|\\]\\(|!\\[|(^|\\n)\\s*\\||\\|\\s*($|\\n)|`|(^|\\n):::|<kbd>")

// The panel's own documentation answers its help with text, whatever is
// looked for, such as the searches that showed Markdown before.
func TestDocumentationSnippetsAreText(t *testing.T) {
	seen := 0
	for _, q := range []string{"snapshots", "mail", "mail ports", "backups", "dns records", "keyboard shortcuts", "install", "assistant permission modes", "firewall"} {
		hits, err := Docs().Search(ctx, q, 20)
		if err != nil {
			t.Fatal(err)
		}
		for _, h := range hits {
			seen++
			if m := markup.FindString(h.Snippet); m != "" {
				t.Errorf("searching %q finds %s with %q in %q", q, h.Title, m, h.Snippet)
			}
			if strings.Contains(h.Title, "`") || strings.Contains(h.Title, "](") {
				t.Errorf("searching %q finds a title with Markdown: %q", q, h.Title)
			}
		}
	}
	if seen < 50 {
		t.Errorf("only %d sections were found; the documentation is incomplete", seen)
	}
}
