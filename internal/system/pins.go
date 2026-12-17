package system

import (
	"context"
	"fmt"
	"path"
	"strings"
)

// PinsDir holds the pins the server's container engines take containers'
// bind mounts from. Only root may enter it, and like the rest of /run it
// is empty again after a boot.
const PinsDir = "/run/racksail-pins"

// Pins hold what the server's container engines mount into containers. An
// engine opens a bind mount's source by its path each time the container
// starts, at boot and on restarts the agent never sees, so it follows a
// symbolic link put in place of any directory on the way, and the engine
// runs as root. The agent instead opens each source once, one name at a
// time without following links, and mounts what it opened on a pin of its
// own below PinsDir, which the container then mounts: the pin stays what
// was checked, whatever becomes of the path after.
type Pins interface {
	// Pin mounts what rel names below root, reached from root without
	// following symbolic links, on target, a path below PinsDir, making
	// target and the directories on the way to it as needed. Mounts below a
	// directory come along. A pin already on target is covered rather than
	// taken away first, so target never shows an empty directory meanwhile;
	// one that fails leaves no empty target behind.
	Pin(ctx context.Context, root, rel, target string, readOnly bool) error
	// Pinned reports whether target has what rel names below root mounted
	// on it now, read-only as asked or as root's filesystem is mounted: a
	// pin made while that was read-only stays so once it is writable.
	Pinned(ctx context.Context, root, rel, target string, readOnly bool) (bool, error)
	// Unpin unmounts the pin at target, or every pin in the directory
	// target, and removes them; what isn't there is no error. Nothing that
	// is still mounted is ever removed.
	Unpin(ctx context.Context, target string) error
}

// CheckPinTarget holds pins to PinsDir.
func CheckPinTarget(target string) error {
	if path.Clean(target) != target || !strings.HasPrefix(target, PinsDir+"/") || strings.ContainsAny(target, "\x00\n") {
		return fmt.Errorf("%s isn't below %s: %w", target, PinsDir, ErrInvalid)
	}
	return nil
}
