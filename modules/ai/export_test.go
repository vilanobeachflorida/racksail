package ai

import (
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// HintReached reports whether a module's hint goes with some tool of the
// whole API, read from the generated API document, as the assistant picks
// the hints a model reads, for the tests outside the package, which see
// every module.
func HintReached(t *testing.T) func(module string, h modules.Hint) bool {
	t.Helper()
	tools, _ := generatedTools(t)
	about := subjectsOf(tools)
	return func(module string, h modules.Hint) bool {
		_, ok := about.hint(module, h)
		return ok
	}
}
