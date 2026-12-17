package modules

import "github.com/vilanobeachflorida/racksail/internal/system"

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
