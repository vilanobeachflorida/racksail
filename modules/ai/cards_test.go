package ai

import (
	"encoding/json"
	"testing"
)

// A tool that reads one resource links its screen as evidence; one that
// changes something or isn't about a resource doesn't.
func TestEvidenceCard(t *testing.T) {
	args := map[string]json.RawMessage{"id": json.RawMessage(`"site_01abc"`)}
	read := Tool{Name: "getWebSiteLogs", Summary: "Read a site's logs", Method: "GET", Path: "/api/v1/web/sites/{id}/logs", Kind: "web.site"}
	card, ok := evidenceCard(read, args)
	if !ok || card.Type != "evidence" || card.Link != "/web/sites/site_01abc" || card.ID != "site_01abc" {
		t.Errorf("card = %+v, %v", card, ok)
	}
	change := read
	change.Mutating = true
	if _, ok := evidenceCard(change, args); ok {
		t.Error("a change was cited as evidence")
	}
	list := Tool{Name: "listWebSites", Method: "GET", Path: "/api/v1/web/sites", Kind: "web.site"}
	if _, ok := evidenceCard(list, nil); ok {
		t.Error("a list was cited as one resource")
	}
}

// Measurements over time in what a tool answered become a chart, with a
// series for each of their numbers; other answers don't.
func TestChartOf(t *testing.T) {
	body := []byte(`{"site":"site_1","history":[
		{"at":"2026-11-01T00:00:00Z","cpuPercent":12,"memoryBytes":100,"note":"x"},
		{"at":"2026-11-01T01:00:00Z","cpuPercent":30,"memoryBytes":120,"note":"y"},
		{"at":"2026-11-01T02:00:00Z","cpuPercent":18,"memoryBytes":110,"note":"z"}]}`)
	raw, ok := chartOf(body)
	if !ok {
		t.Fatal("no chart")
	}
	var data ChartData
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	if len(data.Series) != 2 || data.Series[0].Name != "cpuPercent" || data.Series[1].Name != "memoryBytes" {
		t.Fatalf("series = %+v", data.Series)
	}
	if p := data.Series[0].Points; len(p) != 3 || p[1].V != 30 || p[1].T != "2026-11-01T01:00:00Z" {
		t.Errorf("points = %+v", p)
	}
	for _, other := range []string{
		`{"items":[{"name":"a"},{"name":"b"},{"name":"c"}]}`,
		`{"history":[{"at":"2026-11-01T00:00:00Z","v":1},{"at":"2026-11-01T01:00:00Z","v":2}]}`,
		`"text"`,
	} {
		if _, ok := chartOf([]byte(other)); ok {
			t.Errorf("%s made a chart", other)
		}
	}
}
