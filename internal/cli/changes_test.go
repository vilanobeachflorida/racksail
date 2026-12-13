package cli

import (
	"bytes"
	"strings"
	"testing"
)

// A preview names what hooks added by how people know their hooks, the
// way the panel's preview does, and by their ids when nothing names them.
func TestContributorsGoByTheirNames(t *testing.T) {
	var out bytes.Buffer
	if err := printChangeSet(&out, []byte(`{"id":"cs_1","title":"Create a site","risk":"low","state":"planned","dryRun":true,
		"changes":[{"op":"create","kind":"web.site","id":"site_1","source":{"type":"request"}},
			{"op":"create","kind":"dns.record","id":"rec_1","source":{"type":"addon","name":"cdn","hook":"web.site.create.plan","label":"CDN 1.2"}},
			{"op":"create","kind":"dns.record","id":"rec_2","source":{"type":"module","name":"dns","hook":"web.site.create.plan"}}],
		"contributions":[{"source":{"type":"addon","name":"cdn","hook":"web.site.create.plan","label":"CDN 1.2"},"summary":"Caches the site"}],
		"estimate":{}}`)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"create dns.record rec_1  added by CDN 1.2 (through web.site.create.plan)\n",
		"create dns.record rec_2  added by module dns (through web.site.create.plan)\n",
		"  CDN 1.2 (through web.site.create.plan): Caches the site\n",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the preview lacks %q:\n%s", want, out.String())
		}
	}
}
