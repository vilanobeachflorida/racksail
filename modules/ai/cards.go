package ai

import (
	"encoding/json"
	"net/url"
	"sort"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/api"
)

// evidenceCard links what a tool read to the panel page it is on: a
// resource's screen for the operations about one resource, so every
// answer that cites it can be checked where it came from.
func evidenceCard(tool Tool, args map[string]json.RawMessage) (Card, bool) {
	if tool.Mutating || tool.Kind == "" {
		return Card{}, false
	}
	cut := strings.Index(tool.Path, "/{id}")
	if cut < 0 {
		return Card{}, false
	}
	var id string
	if raw, ok := args["id"]; !ok || json.Unmarshal(raw, &id) != nil || id == "" {
		return Card{}, false
	}
	base := strings.TrimPrefix(tool.Path[:cut], api.Prefix)
	return Card{Type: "evidence", Title: tool.Summary, ID: id, Link: base + "/" + url.PathEscape(id)}, true
}

// ChartData is what a chart card shows: a few series of numbers over time.
type ChartData struct {
	Series []ChartSeries `json:"series"`
}

// ChartSeries is one line of a chart.
type ChartSeries struct {
	Name   string       `json:"name"`
	Points []ChartPoint `json:"points"`
}

// ChartPoint is one value of a series at a time.
type ChartPoint struct {
	T string  `json:"t"`
	V float64 `json:"v"`
}

// Bounds of what a chart card holds, so a long history stays a card.
const (
	chartMinPoints = 3
	chartMaxPoints = 200
	chartMaxSeries = 3
)

var timeKeys = []string{"at", "time", "t", "timestamp"}

// chartOf finds the first list of measurements in what a tool answered,
// objects with a time and numbers, and makes a chart of their numbers.
func chartOf(body []byte) (json.RawMessage, bool) {
	var v any
	if json.Unmarshal(body, &v) != nil {
		return nil, false
	}
	data, ok := findSeries(v, 0)
	if !ok {
		return nil, false
	}
	raw, err := json.Marshal(data)
	return raw, err == nil
}

func findSeries(v any, depth int) (ChartData, bool) {
	if depth > 4 {
		return ChartData{}, false
	}
	switch t := v.(type) {
	case []any:
		if data, ok := seriesOf(t); ok {
			return data, true
		}
		for _, item := range t {
			if data, ok := findSeries(item, depth+1); ok {
				return data, true
			}
		}
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if data, ok := findSeries(t[k], depth+1); ok {
				return data, true
			}
		}
	}
	return ChartData{}, false
}

// seriesOf reads a list as measurements when every item has a time and
// the same numbers.
func seriesOf(items []any) (ChartData, bool) {
	if len(items) < chartMinPoints {
		return ChartData{}, false
	}
	if len(items) > chartMaxPoints {
		items = items[len(items)-chartMaxPoints:]
	}
	var names []string
	byName := map[string][]ChartPoint{}
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return ChartData{}, false
		}
		at := ""
		for _, k := range timeKeys {
			if s, ok := obj[k].(string); ok && s != "" {
				at = s
				break
			}
		}
		if at == "" {
			return ChartData{}, false
		}
		if i == 0 {
			for k, val := range obj {
				if _, ok := val.(float64); ok {
					names = append(names, k)
				}
			}
			sort.Strings(names)
			if len(names) == 0 {
				return ChartData{}, false
			}
			if len(names) > chartMaxSeries {
				names = names[:chartMaxSeries]
			}
		}
		for _, name := range names {
			n, ok := obj[name].(float64)
			if !ok {
				return ChartData{}, false
			}
			byName[name] = append(byName[name], ChartPoint{T: at, V: n})
		}
	}
	data := ChartData{}
	for _, name := range names {
		data.Series = append(data.Series, ChartSeries{Name: name, Points: byName[name]})
	}
	return data, true
}
