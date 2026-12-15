package config

import "testing"

// TestDefaultChannelFollowsTheBuild checks that a server whose racksail.toml
// names no channel starts on the channel of the release it runs, and that
// a file that names one keeps it.
func TestDefaultChannelFollowsTheBuild(t *testing.T) {
	saved := BuildChannel
	t.Cleanup(func() { BuildChannel = saved })
	for build, want := range map[string]string{"": "stable", "dev": "stable", "stable": "stable", "beta": "beta", "nightly": "nightly"} {
		BuildChannel = build
		if got := Default().Updates.Channel; got != want {
			t.Errorf("with a %q build, the default channel is %q, want %q", build, got, want)
		}
		c, err := Parse([]byte("[updates]\nchannel = \"stable\"\n"))
		if err != nil {
			t.Fatal(err)
		}
		if c.Updates.Channel != "stable" {
			t.Errorf("with a %q build, a file naming stable gave %q", build, c.Updates.Channel)
		}
	}
}
