package help

import (
	"context"
	"strings"
	"testing"
	"testing/fstest"
)

var ctx = context.Background()

// The documentation is searched by its sections, best first, with their
// addresses: a page's own, or a heading's anchor on it. Headings in code
// blocks start no section.
func TestSearch(t *testing.T) {
	x := NewIndex(fstest.MapFS{
		"src/content/docs/modules/mail.md": {Data: []byte("---\ntitle: Mail\n---\n\nIntro.\n\n## Delivery problems\n\nCheck SPF, DKIM and DMARC records when mail lands in spam.\n\n" +
			"```sh\n## not a heading\n```\n\n## Quotas\n\nMailboxes have quotas.\n")},
		"src/content/docs/modules/web.md":   {Data: []byte("---\ntitle: Web\n---\n\n## PHP versions\n\nSites choose a PHP version.\n")},
		"src/content/docs/guides/index.mdx": {Data: []byte("---\ntitle: Guides\n---\n\nimport Card from './card.astro';\n\nWalkthroughs of migrations.\n")},
	})
	hits, err := x.Search(ctx, "mail spam DKIM", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Title != "Mail: Delivery problems" || hits[0].Link != Base+"modules/mail/#delivery-problems" {
		t.Fatalf("hits = %+v", hits)
	}
	if hits, _ := x.Search(ctx, "walkthroughs", 5); len(hits) != 1 || hits[0].Title != "Guides" || hits[0].Link != Base+"guides/" {
		t.Errorf("an index page = %+v", hits)
	}
	if hits, _ := x.Search(ctx, "heading", 5); len(hits) != 1 || hits[0].Title != "Mail: Delivery problems" {
		t.Errorf("a heading in a code block = %+v", hits)
	}
	if hits, _ := x.Search(ctx, "   ", 5); len(hits) != 0 {
		t.Errorf("an empty search found %+v", hits)
	}
	if hits, _ := x.Search(ctx, "mail sites quotas", 1); len(hits) != 1 {
		t.Errorf("a search of one = %+v", hits)
	}
	// The panel's own documentation is searchable, in an index of its own
	// that every search shares.
	real, err := Docs().Search(ctx, "assistant", 3)
	if err != nil || len(real) == 0 {
		t.Errorf("the documentation = %+v, %v", real, err)
	}
	for _, h := range real {
		if strings.HasPrefix(h.Title, "Mail:") || strings.HasPrefix(h.Title, "Web:") || !strings.HasPrefix(h.Link, Base) {
			t.Errorf("the documentation found %+v", h)
		}
	}
	if first, again := Docs(), Docs(); first != again {
		t.Error("each search of the documentation builds an index of its own")
	}
	if hits, _ := x.Search(ctx, "assistant", 5); len(hits) != 0 {
		t.Errorf("the test pages found the documentation: %+v", hits)
	}
	// An index whose connection was lost is built again.
	x.mu.Lock()
	x.conn.Close()
	x.mu.Unlock()
	if hits, err := x.Search(ctx, "quotas", 5); err != nil || len(hits) != 1 || hits[0].Title != "Mail: Quotas" {
		t.Errorf("after losing the connection = %+v, %v", hits, err)
	}
}
