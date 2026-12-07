package remote

import (
	"context"
	"errors"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
)

// MaxCopyBytes bounds the room a copy is given: more than any disk holds,
// so a copy is held to the room the migration has on the disk it writes to
// and to nothing else, however large a share or a disk image is.
const MaxCopyBytes = 1 << 62

// errPastRoom stops a copy that would take more than the room it has.
var errPastRoom = errors.New("the copy takes more than the room the migration has; free some space on this server, then copy again")

// copyRoom holds a copy to the room it has on the disk it writes to. It
// counts all of each file the copy is about to write, since a file is
// written whole beside the copy it replaces until it takes its place.
// When the count would pass the room, it measures what the copy has added
// to the disk since it started, which the copies it replaced and the files
// it removed have given back by then, and refuses the file only if it
// doesn't fit that either: a copy again of a share whose files changed
// adds little to the disk, however much it writes.
type copyRoom struct {
	room, added int64
	// measure says what the copy has added to the disk since it started;
	// nil, or false, when the server can't tell.
	measure func() (int64, bool)
}

// take counts a file of size bytes the copy is about to write, and reports
// whether it fits.
func (r *copyRoom) take(size int64) bool {
	if size > r.room-r.added && r.measure != nil {
		if added, ok := r.measure(); ok {
			r.added = added
		}
	}
	if size > r.room-r.added {
		return false
	}
	r.added += size
	return true
}

// give takes back what the copy removed, or the copy a file replaced, when
// it knows how much that was.
func (r *copyRoom) give(size int64) { r.added -= size }

// diskUse returns what has been written to the disk dir is on since it was
// called, as the room the disk has free went down, which counts every
// writer's files and what deleting gave back; nil when the server can't
// tell.
func diskUse(ctx context.Context, env *agent.Env, dir string) func() (int64, bool) {
	mounts, err := env.System.Mounts.List(ctx)
	if err != nil {
		return nil
	}
	target := ""
	for _, mt := range mounts {
		if (mt.Target == "/" || dir == mt.Target || strings.HasPrefix(dir, mt.Target+"/")) && len(mt.Target) > len(target) {
			target = mt.Target
		}
	}
	if target == "" {
		return nil
	}
	free := func() (int64, bool) {
		u, err := env.System.Mounts.Usage(ctx, target)
		return u.FreeBytes, err == nil
	}
	start, ok := free()
	if !ok {
		return nil
	}
	return func() (int64, bool) {
		now, ok := free()
		return start - now, ok
	}
}
