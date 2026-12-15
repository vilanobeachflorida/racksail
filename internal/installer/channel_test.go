package installer

import (
	"strings"
	"testing"
)

// TestDefaultChannelFollowsTheBuild checks that a server installed without
// a channel in its answers follows the channel of the release installing
// it, so one installed from a nightly build keeps getting nightly builds.
func TestDefaultChannelFollowsTheBuild(t *testing.T) {
	for build, want := range map[string]string{
		"stable":  "stable",
		"beta":    "beta",
		"nightly": "nightly",
		"dev":     "stable",
		"":        "stable",
	} {
		if got := defaultChannel(build); got != want {
			t.Errorf("defaultChannel(%q) = %q, want %q", build, got, want)
		}
	}
}

// TestSettingsFileWritesTheChannel checks the channel racksail.toml gets:
// the answers' own, or, for a build that isn't a release, stable.
func TestSettingsFileWritesTheChannel(t *testing.T) {
	for channel, want := range map[string]string{"": "stable", "beta": "beta", "nightly": "nightly"} {
		got := string(settingsFile(&Answers{Channel: channel}))
		if !strings.Contains(got, "[updates]\nchannel = \""+want+"\"\n") {
			t.Errorf("settingsFile with channel %q wrote %q, want channel %q", channel, got, want)
		}
	}
}
