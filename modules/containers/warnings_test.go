package containers

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// warningCall finds the warnings the module's code makes by their codes.
var warningCall = regexp.MustCompile(`\b(?:warn|warning|note)\("([a-z_]+(?:\.[a-z_]+)+)"[,)]`)

// TestWarningsHaveWords holds every warning the module makes to words of
// its own, and the screens' catalog to the same words, so the screens
// translate what the panel says.
func TestWarningsHaveWords(t *testing.T) {
	used := map[string]bool{"compose.secret_owner": true, "compose.config_owner": true}
	for _, reason := range ignoredServiceKeys {
		used["compose.left_out."+reason] = true
	}
	sources, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range sources {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range warningCall.FindAllStringSubmatch(string(raw), -1) {
			used[m[1]] = true
		}
	}
	for code := range used {
		if warningMessages[code] == "" {
			t.Errorf("the warning %s has no words", code)
		}
	}
	for code := range warningMessages {
		if !used[code] {
			t.Errorf("the warning %s is never made", code)
		}
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "ui", "src", "modules", "containers", "messages", "screens", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var catalog map[string]string
	if err := json.Unmarshal(raw, &catalog); err != nil {
		t.Fatal(err)
	}
	for code, message := range warningMessages {
		if got := catalog["containers.warning."+code]; got != message {
			t.Errorf("the screens' catalog says %q for the warning %s, which says %q", got, code, message)
		}
	}
	for id := range catalog {
		if code, ok := strings.CutPrefix(id, "containers.warning."); ok && warningMessages[code] == "" {
			t.Errorf("the screens' catalog has %s, but no warning has that code", id)
		}
	}
}

func TestWarningsCarryTheirValues(t *testing.T) {
	w := warning("compose.port_unpublished", "service", "web", "port", 80, "protocol", "tcp")
	if w.Message != "web: port 80/tcp is reached only from other containers. Give it a port on the server to publish it." {
		t.Errorf("message %q", w.Message)
	}
	if w.Params["service"] != "web" || w.Params["port"] != 80 {
		t.Errorf("params %+v", w.Params)
	}
	sorted := sortWarnings([]Warning{warning("compose.build", "service", "b"), warning("compose.build", "service", "a"), warning("compose.build", "service", "b")})
	if len(sorted) != 2 || !slices.IsSortedFunc(sorted, func(a, b Warning) int { return strings.Compare(a.Message, b.Message) }) {
		t.Errorf("sorted %+v", sorted)
	}
}
