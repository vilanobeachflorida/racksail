package migration

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
)

// Errors of copies and imports that don't fit on the server's disk.
var (
	ErrNoRoomToCopy = i18n.Define("migration.no_room_to_copy", http.StatusInsufficientStorage,
		"The copies need about {size}, and the disk they go on has room for {room} while it keeps {kept} free for the server. Free some space, or choose less to come over.")
	ErrNoRoomToImport = i18n.Define("migration.no_room_to_import", http.StatusInsufficientStorage,
		"The import puts about {size} in place, and the disk has room for {room} while it keeps {kept} free for the server. Free some space, or import fewer accounts at once.")
)

// room is how much may still be written to the disk the staging
// directory is on before it cuts into what the server keeps free, and
// what it keeps; ok is false when the server can't tell.
type room struct {
	free, kept int64
	ok         bool
}

func (m *Module) stagingRoom(ctx context.Context) room {
	met, err := agent.GetMetrics.Call(ctx, m.services().Agent, agent.MetricsInput{}, agent.CallOptions{})
	if err != nil {
		return room{}
	}
	var fs *system.FSUsage
	for i, f := range met.System.Filesystems {
		under := f.Mount == "/" || remote.StagingRoot == f.Mount || strings.HasPrefix(remote.StagingRoot, f.Mount+"/")
		if under && (fs == nil || len(f.Mount) > len(fs.Mount)) {
			fs = &met.System.Filesystems[i]
		}
	}
	if fs == nil {
		return room{}
	}
	kept := agent.KeptFree(fs.SizeBytes)
	return room{free: max(fs.FreeBytes-kept, 0), kept: kept, ok: true}
}

// forCopies is the room a copy is given: what the disk has free beyond
// what the server keeps, however large, or no limit a disk could reach
// when the server can't tell. An extraction is held to the most one
// writes as well (remote.Archive.Extract).
func (r room) forCopies() int64 {
	if !r.ok {
		return remote.MaxCopyBytes
	}
	return min(max(r.free, 1), remote.MaxCopyBytes)
}

// fits says whether size bytes fit, with err made from the room when not.
func (r room) fits(size int64, err *i18n.Def) error {
	if !r.ok || size <= r.free {
		return nil
	}
	return err.New("size", sizeText(size), "room", sizeText(r.free), "kept", sizeText(r.kept))
}

// toCopy is about how much copying transfers adds to the staging
// directory: what the scan measured of their data, or what a transfer
// says it brings when that is more, as a copy of an Unraid share does
// that keeps the data of an app left out of the migration, less what
// earlier copies of it brought already, since a copy again only brings
// what changed, and the archives archive transfers take out of others,
// which are taken out anew every time.
func toCopy(items map[string]int64, transfers []hooks.ImportTransfer, staged []TransferState) int64 {
	var total int64
	for _, t := range transfers {
		if t.KeepsArchive() {
			if t.Method == hooks.TransferArchive {
				total += t.SizeBytes
			}
			continue
		}
		size := max(items[t.Item+" "+t.Data], t.SizeBytes)
		for _, s := range staged {
			if s.Item == t.Item && s.Data == t.Data && s.Error == "" {
				size -= s.SizeBytes
			}
		}
		total += max(size, 0)
	}
	return total
}

// sizeText is a number of bytes as people read it.
func sizeText(n int64) string {
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " bytes"
	}
	v, unit := float64(n)/1024, 0
	for v >= 1024 && unit < 4 {
		v /= 1024
		unit++
	}
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0") + " " + []string{"KiB", "MiB", "GiB", "TiB", "PiB"}[unit]
}
