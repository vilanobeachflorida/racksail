package main

import (
	"bytes"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/modules"
)

func TestLookingForWhatIsGone(t *testing.T) {
	var mu sync.Mutex
	asked, now, most := map[string]int{}, 0, 0
	file := func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "file", time.Time{}, strings.NewReader("0123456789"))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked[r.URL.Path]++
		n := asked[r.URL.Path]
		now++
		most = max(most, now)
		mu.Unlock()
		time.Sleep(time.Millisecond)
		// The next question may come while this one's answer is on its way.
		mu.Lock()
		now--
		mu.Unlock()
		switch r.URL.Path {
		case "/ranges", "/archive/moved":
			file(w, r)
		case "/whole":
			// Some servers send all of it whatever they are asked for.
			w.Header().Set("Content-Length", "10")
			_, _ = w.Write([]byte("0123456789"))
		case "/unsized":
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte("0123456789"))
		case "/sent-on":
			http.Redirect(w, r, "/ranges", http.StatusFound)
		case "/busy":
			if n < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			file(w, r)
		case "/down":
			w.WriteHeader(http.StatusBadGateway)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	at := func(path string, size int64) link {
		return link{modules.Download{URL: server.URL + path, Size: size}, "the x module"}
	}
	moved, lost := at("/moved", 10), at("/lost", 10)
	moved.Moved, lost.Moved = server.URL+"/archive/moved", server.URL+"/archive/lost"
	links := []link{
		at("/ranges", 10), at("/whole", 10), at("/unsized", 10), at("/sent-on", 10), at("/busy", 10), moved,
		{modules.Download{URL: server.URL + "/whole"}, "the x module"}, at("/down", 10), at("/gone", 10), at("/ranges", 11), lost,
	}
	var log bytes.Buffer
	c := &checker{client: server.Client(), waits: []time.Duration{time.Millisecond, time.Millisecond}, log: &log}
	gone, err := c.gone(t.Context(), links)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSpace(strings.ReplaceAll(listGone(gone), server.URL, "")), "\n")
	equal(t, "gone", got, []string{
		"- /down for the x module: the server answers 502 Bad Gateway",
		"- /gone for the x module: nothing is there any more",
		"- /lost for the x module: nothing is there any more, and at /archive/lost nothing is there any more",
		"- /ranges for the x module: there is another file, of 10 bytes and not 11",
	})
	// What was found isn't looked for again.
	if asked["/whole"] != 2 || asked["/busy"] != 3 || asked["/gone"] != 3 {
		t.Errorf("asked %v", asked)
	}
	if !strings.Contains(log.String(), "5 of 11 aren't found; looking again in 1ms") {
		t.Errorf("the log says %q", log.String())
	}
	if most > 1 {
		t.Errorf("a server was asked for %d files at once", most)
	}
}

func TestTellingOfWhatIsGone(t *testing.T) {
	h := newHub(t)
	const run = "https://github.com/example/racksail/actions/runs/7"
	one := map[link]error{{modules.Download{URL: "https://example.com/a"}, "the web module"}: os.ErrNotExist}
	two := maps.Clone(one)
	two[link{modules.Download{URL: "https://example.com/b"}, "apps/b"}] = os.ErrNotExist

	if err := tellGone(t.Context(), h.github, nil, run); err != nil || len(h.said) > 0 {
		t.Errorf("with all of them there, GitHub hears %q, %v", h.said, err)
	}
	if err := tellGone(t.Context(), h.github, one, run); err != nil || len(h.said) != 1 {
		t.Fatalf("GitHub hears %q, %v", h.said, err)
	}
	if !strings.HasPrefix(h.said[0], "POST /issues {") || !strings.Contains(h.said[0], `"title":"A download that Racksail pins can't be fetched"`) ||
		!strings.Contains(h.said[0], `- https://example.com/a for the web module: file does not exist`) || !strings.Contains(h.said[0], run) {
		t.Errorf("the issue: %q", h.said)
	}
	h.said = nil
	h.issues = []map[string]any{{"number": 9, "title": "Words", "body": linkMark + "all -->\nWords.", "user": map[string]string{"type": "Bot"}}}
	if err := tellGone(t.Context(), h.github, two, run); err != nil || len(h.said) != 1 || !strings.HasPrefix(h.said[0], "PATCH /issues/9 {") ||
		!strings.Contains(h.said[0], `"title":"2 downloads that Racksail pins can't be fetched"`) {
		t.Errorf("with another, GitHub hears %q, %v", h.said, err)
	}
	h.said = nil
	if err := tellGone(t.Context(), h.github, nil, run); err != nil {
		t.Fatal(err)
	}
	equal(t, "once they are back, GitHub hears", h.said, []string{
		`POST /issues/9/comments {"body":"All of them are there again, or not needed any more."}`, `PATCH /issues/9 {"state":"closed"}`,
	})
}

// notDownloads are the checksums in the code that are of no download.
var notDownloads = map[string]string{
	"modules/migration/sim.go": "a container's made-up ID",
}

// All that the modules' code pins by its checksum is looked for every day.
func TestEveryPinnedDownloadIsLookedFor(t *testing.T) {
	root := filepath.Join("..", "..")
	links, err := pinned(filepath.Join(root, "catalog"))
	if err != nil {
		t.Fatal(err)
	}
	known := map[string]bool{}
	for _, l := range links {
		known[l.SHA256] = true
		if !strings.HasPrefix(l.URL, "https://") || l.Moved != "" && !strings.HasPrefix(l.Moved, "https://") {
			t.Errorf("%s downloads %s, or %s", l.by, l.URL, l.Moved)
		}
	}
	checksum := regexp.MustCompile(`["` + "`" + `]([0-9a-f]{64})["` + "`" + `]`)
	found := 0
	for _, dir := range []string{"cmd", "internal", "modules"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(file string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, file)
			if notDownloads[filepath.ToSlash(rel)] != "" {
				return nil
			}
			data, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			for _, m := range checksum.FindAllSubmatch(data, -1) {
				found++
				if !known[string(m[1])] {
					t.Errorf("%s pins %s, which no module's Downloads has", rel, m[1])
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if found < 150 {
		t.Errorf("the code pins %d downloads", found)
	}
	// So is what the recipes download, with its signatures.
	from := map[string]bool{}
	for _, l := range links {
		from[l.by] = true
	}
	for module := range downloads {
		if !from["the "+module+" module"] {
			t.Errorf("nothing of the %s module is looked for", module)
		}
	}
	if !slices.ContainsFunc(links, func(l link) bool { return strings.HasPrefix(l.by, "apps/") }) {
		t.Error("nothing that the catalog's recipes download is looked for")
	}
}
