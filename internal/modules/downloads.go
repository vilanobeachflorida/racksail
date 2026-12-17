package modules

import (
	"maps"
	"slices"

	"github.com/vilanobeachflorida/racksail/internal/system"
)

// Download is a file servers get from a vendor, of a version that a
// module's code pins. Such a module has a function called Downloads that
// lists its own, by which a workflow looks every day whether all of them
// are still there (catalog/updates).
type Download struct {
	URL string
	// Moved is where the vendor moves the file once a newer version is out,
	// for one that does.
	Moved string
	// SHA256 and Size are what is pinned of the file. They are left out for
	// what only goes with another, such as a signature or a key.
	SHA256 string
	Size   int64
}

// ArchiveDownloads lists an archive and what it is checked with.
func ArchiveDownloads(a system.Archive) []Download {
	out := []Download{{URL: a.URL, SHA256: a.SHA256, Size: a.Size}}
	if s := a.Signature; s != nil {
		out = append(out, Download{URL: s.URL})
		if s.Checksums != "" {
			out = append(out, Download{URL: s.Checksums})
		}
	}
	return out
}

// Release is the one release of a program that a module installs, pinned in
// the module's code: servers get its files from the program's own project
// and check them against this. A workflow writes newer releases in here by
// itself, once one worked on a server (catalog/updates/vendors). That is why
// nothing else names the version, be it a test, a manifest or the docs: it
// would soon be wrong there.
type Release struct {
	Version string
	// Files are the release's files by architecture, such as amd64, or its
	// one file for all of them as AnyArch.
	Files map[string]Download
}

// AnyArch is the architecture of a file that is the same for all of them.
const AnyArch = "all"

// Downloads lists the release's files.
func (r Release) Downloads() []Download {
	var out []Download
	for _, arch := range slices.Sorted(maps.Keys(r.Files)) {
		out = append(out, r.Files[arch])
	}
	return out
}
