package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/help"
)

// Everyone signed in searches the documentation the panel carries, with or
// without a grant, and gets its sections with their addresses on the
// documentation site; nobody else does.
func TestSearchDocs(t *testing.T) {
	s := newStack(t, RateLimit{})
	var out struct {
		Items []help.DocHit `json:"items"`
	}
	resp := s.call("nobody", http.MethodGet, "/api/v1/docs?q=backups&limit=3", nil, &out)
	if resp.StatusCode != http.StatusOK || len(out.Items) == 0 || len(out.Items) > 3 {
		t.Fatalf("searching the documentation = %d %+v", resp.StatusCode, out.Items)
	}
	for _, h := range out.Items {
		if h.Title == "" || h.Snippet == "" || !strings.HasPrefix(h.Link, help.Base) {
			t.Errorf("a section = %+v", h)
		}
	}
	// It is the index the assistant searches.
	shared, err := help.Docs().Search(t.Context(), "backups", 3)
	if err != nil || len(shared) != len(out.Items) || shared[0] != out.Items[0] {
		t.Errorf("the assistant's search = %+v, %v", shared, err)
	}
	if resp := s.call("nobody", http.MethodGet, "/api/v1/docs?q=%21%21", nil, &out); resp.StatusCode != http.StatusOK || out.Items == nil || len(out.Items) != 0 {
		t.Errorf("text without words = %d %+v", resp.StatusCode, out.Items)
	}
	if resp := s.call("nobody", http.MethodGet, "/api/v1/docs", nil, nil); resp.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("no text = %d", resp.StatusCode)
	}
	if resp := s.call("", http.MethodGet, "/api/v1/docs?q=backups", nil, nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without signing in = %d", resp.StatusCode)
	}
}
