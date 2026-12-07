package system

import (
	"errors"
	"testing"
)

// Pins are made only below PinsDir, which only root enters, and never at
// it: a path that leaves it or names it in another way is refused.
func TestCheckPinTarget(t *testing.T) {
	for _, ok := range []string{PinsDir + "/docker/web/0", PinsDir + "/podman/db.1/12", PinsDir + "/docker"} {
		if err := CheckPinTarget(ok); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"", PinsDir, PinsDir + "/", PinsDir + "x/docker/web/0", "/run/docker/web/0", "docker/web/0",
		PinsDir + "/docker/../../etc", PinsDir + "/docker//web", PinsDir + "/docker/web/0/",
		PinsDir + "/docker/web\n0", PinsDir + "/docker/web\x000",
	} {
		if err := CheckPinTarget(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
