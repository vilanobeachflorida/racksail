package ai_test

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/modules/ai"

	// Every bundled module, whose hints describe the assistant's tools.
	_ "github.com/vilanobeachflorida/racksail/modules/all"
)

// The assistant tells a model what the tools it offers are for with the
// modules' hints, and leaves out every other: a hint about a kind no tool
// is about, such as the assistant's own or shell access, which no tool may
// touch, or a module's hint without a kind when none of its operations is
// a tool, never reaches a model. So every hint a module gives goes with
// some tool.
func TestEveryHintIsAboutATool(t *testing.T) {
	if err := modules.Default().Err(); err != nil {
		t.Fatal(err)
	}
	reached := ai.HintReached(t)
	hints := 0
	for _, m := range modules.Default().All() {
		hp, ok := m.(modules.HintProvider)
		if !ok {
			continue
		}
		for _, h := range hp.Hints() {
			hints++
			switch {
			case reached(m.Manifest().ID, h):
			case h.Kind == "":
				t.Errorf("%s gives a hint without a kind, and none of its operations is a tool, so no model ever reads it: %.60s", m.Manifest().ID, h.Description)
			default:
				t.Errorf("%s gives a hint about %q, which no tool of the assistant is about, so no model ever reads it", m.Manifest().ID, h.Kind)
			}
		}
	}
	if hints < 100 {
		t.Errorf("the modules give %d hints; the test sees too few modules", hints)
	}
}
