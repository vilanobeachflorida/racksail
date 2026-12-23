package containers

import (
	"slices"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// An app that comes over stopped isn't started, whether its engine could be
// asked what it has or not.
func TestPreviewOfAStoppedApp(t *testing.T) {
	for _, running := range []bool{true, false} {
		in := EnsureContainerInput{Engine: docker, Name: "plex", Running: running,
			Spec: system.ContainerSpec{Name: "plex", Image: "plex:latest", Network: "host"}}
		effects, err := agent.PlannedEffects([]agent.Step{EnsureContainer.Titled(containerStep("plex", running, false), in)})
		if err != nil {
			t.Fatal(err)
		}
		want := map[bool]string{true: "start", false: "create"}[running]
		if !slices.ContainsFunc(effects, func(e system.Effect) bool {
			return e.Type == system.EffectProcess && e.Action == want && e.Target == "container plex"
		}) {
			t.Errorf("running %v: the preview says %+v", running, effects)
		}
	}
}
