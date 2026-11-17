package automations

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// FuzzImportYAML feeds imported files to the reader, which takes them from
// whoever uploads one: it must refuse what it can't read without panicking,
// and what it reads must export and read back the same.
func FuzzImportYAML(f *testing.F) {
	if golden, err := os.ReadFile("testdata/export.golden.yaml"); err == nil {
		f.Add(string(golden))
	}
	f.Add("format: 1\nworkflow:\n  name: x\n")
	f.Add("format: 2\nworkflow: {}\n")
	f.Add("workflow: [1, 2]\n")
	f.Add("format: 1\nworkflow:\n  name: x\n  triggers:\n    - id: hook\n      type: webhook\n      nonce: abc\n")
	f.Add("&a [*a, *a]")
	f.Add("format: 1\nworkflow:\n  steps:\n    - id: s\n      type: wait\n      wait: {duration: 999999d}\n")
	f.Fuzz(func(t *testing.T, text string) {
		spec, err := importYAML(text)
		if err != nil {
			return
		}
		for _, tr := range spec.Triggers {
			if tr.Nonce != "" {
				t.Fatalf("an imported trigger kept its nonce %q", tr.Nonce)
			}
		}
		out, err := exportYAML(spec)
		if err != nil {
			t.Fatalf("exporting what was imported: %v", err)
		}
		again, err := importYAML(out)
		if err != nil {
			t.Fatalf("reading back an export: %v\n%s", err, out)
		}
		a, _ := json.Marshal(spec)
		b, _ := json.Marshal(again)
		if !sameJSON(a, b) {
			t.Fatalf("an export read back differently:\n%s", out)
		}
	})
}

// FuzzParseSchedule feeds schedules to the parser, which reads what people
// type and what imported files carry: it must never panic, and a schedule
// it takes must always say when it next fires, after the time it was asked.
func FuzzParseSchedule(f *testing.F) {
	for _, s := range []string{
		"0 3 * * *", "*/15 * * * *", "0 9 * * mon-fri", "0 0 1,15 * *", "@daily", "@every 90m",
		"5/9223372036854775807 * * * *", "0-59/7 0-23/5 1-31/3 1-12/2 0-6/4", "@every 365d", "60 * * * *",
		"* * * * sun-sat", "0 0 31 2 *",
	} {
		f.Add(s)
	}
	from := time.Date(2026, 3, 8, 1, 30, 0, 0, time.UTC)
	f.Fuzz(func(t *testing.T, s string) {
		sc, err := parseSchedule(s)
		if err != nil {
			return
		}
		next := sc.next(from, time.UTC)
		if !next.IsZero() && !next.After(from) {
			t.Fatalf("%q next fires at %v, not after %v", s, next, from)
		}
		if _, err := scheduleNext(Trigger{Type: TriggerSchedule, Schedule: s, Timezone: "America/New_York"}, from); err != nil {
			t.Fatalf("%q parsed but has no next time: %v", s, err)
		}
	})
}

// FuzzParseDuration feeds durations, as waits, retries and @every take
// them, to the parser: whatever it takes is positive and within a year.
func FuzzParseDuration(f *testing.F) {
	for _, s := range []string{"15m", "2h", "1d", "365d", "366d", "1h30m", "-5m", "9223372036854775807d", "0s"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		d, err := parseDuration(s)
		if err != nil {
			return
		}
		if d < 0 || d > 366*24*time.Hour {
			t.Fatalf("%q parsed as %v", s, d)
		}
	})
}

// FuzzTemplate feeds templates, which workflows carry in their steps, to
// the checker and the renderer: neither may panic, and a template the
// checker takes renders or fails with an error.
func FuzzTemplate(f *testing.F) {
	for _, s := range []string{
		"plain", "{{ inputs.site }}", "Disk at {{ event.data.percent }}%", "{{ 1 + }}", "{{", "}}{{",
		"{{ [1,2,3].map(x, x * 2) }}", `{{ "a".repeat(5) }}`, "{{ steps.read.output.items.size() }}",
	} {
		f.Add(s)
	}
	vars := scope{
		"inputs": map[string]any{"site": "example.org"}, "vars": map[string]any{}, "steps": map[string]any{},
		"event": map[string]any{"data": map[string]any{"percent": 91}},
	}
	x := &exprs{}
	f.Fuzz(func(t *testing.T, s string) {
		if checkTemplate(s) != nil {
			return
		}
		_, _ = x.render(s, vars)
		_, _ = x.renderText(s, vars)
	})
}
