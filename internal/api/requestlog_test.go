package api

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Strangers can send requests as fast as they like, with whatever they like
// in them. They don't fill the server's log with that, nor hide what people
// who are signed in do.
func TestStrangersDontFillTheLog(t *testing.T) {
	var logged lockedBuffer
	ui := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gone.js" {
			http.NotFound(w, r)
		}
	})
	h := New(Options{Auth: headerAuth{}, UI: ui, RateLimit: RateLimit{PerActor: 600, PerAddress: 120}, Log: slog.New(slog.NewTextHandler(&logged, nil))}).Handler()
	// ask returns the lines logged for so many requests.
	ask := func(n int, method, path string, signedIn bool) []string {
		t.Helper()
		before := len(logged.String())
		for range n {
			r := httptest.NewRequest(http.MethodGet, path, nil)
			r.Method = method
			if signedIn {
				r.Header.Set("X-Signed-In", "yes")
			}
			h.ServeHTTP(httptest.NewRecorder(), r)
		}
		text := strings.TrimSuffix(logged.String()[before:], "\n")
		if text == "" {
			return nil
		}
		return strings.Split(text, "\n")
	}

	// The panel's files aren't worth a line, unless something is wrong.
	if got := ask(10, "GET", "/assets/index.js", false); len(got) != 0 {
		t.Errorf("looking at the panel logs %q", got)
	}
	if got := ask(1, "GET", "/gone.js", false); len(got) != 1 || !strings.Contains(got[0], "path=/gone.js status=404") {
		t.Errorf("a file that isn't there logs %q", got)
	}
	// A line has the start of what someone sent.
	got := ask(1, strings.Repeat("M", 5000), Prefix+"/"+strings.Repeat("a", 20000), false)
	if len(got) != 1 || len(got[0]) > 1000 || !strings.Contains(got[0], " method="+strings.Repeat("M", 29)+"… path="+Prefix+"/aaa") {
		t.Errorf("a long request logs %d lines: %.300q", len(got), got)
	}

	if got := ask(2000, "GET", Prefix+"/nothing", false); len(got) < 500 || len(got) > 650 {
		t.Errorf("2,000 requests of strangers log %d lines", len(got))
	}
	if got := ask(20, "GET", Prefix+"/nothing", true); len(got) != 20 || !strings.Contains(got[19], "actor=user:user_ann") {
		t.Errorf("20 requests of someone signed in log %d lines then: %.300q", len(got), got)
	}
	// What they ask for too often is refused, and counts with the rest.
	if got := ask(1000, "GET", Prefix+"/nothing", true); len(got) < 100 || len(got) > 250 {
		t.Errorf("1,000 more of them log %d lines", len(got))
	}
}
