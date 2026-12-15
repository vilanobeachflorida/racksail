package updates

import (
	"runtime"
	"runtime/debug"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/semver"
)

// Set by release builds:
//
//	-ldflags "-X github.com/vilanobeachflorida/racksail/internal/updates.version=1.2.3 ..."
//
// commit and commitTime are the commit the release is built from and the
// time it was made, in RFC 3339.
var (
	version    = ""
	commit     = ""
	commitTime = ""
	channel    = ""
)

// BuildInfo describes the running binary. It names the commit the binary
// was built from and when that commit was made, and no time of its own: a
// build of the same commit is the same binary, whenever it was made.
type BuildInfo struct {
	Version    string `json:"version" example:"1.0.0" doc:"Racksail version"`
	Commit     string `json:"commit,omitempty" doc:"Source commit the binary was built from"`
	CommitTime string `json:"commitTime,omitempty" format:"date-time" doc:"When that commit was made"`
	Channel    string `json:"channel" enum:"stable,beta,nightly,dev" doc:"Release channel the binary belongs to"`
	GoVersion  string `json:"goVersion" doc:"Go version used to build it"`
	OS         string `json:"os" doc:"The operating system it was built for, such as linux"`
	Arch       string `json:"arch" doc:"The processor architecture it was built for, such as amd64 or arm64"`
}

// Build returns information about the running binary. Builds without
// release flags report version 0.0.0-dev on the dev channel, with the commit
// and its time from Go's version control stamping when it is available.
func Build() BuildInfo {
	b := BuildInfo{Version: version, Commit: commit, CommitTime: commitTime, Channel: channel, GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	if b.Version == "" {
		b.Version = "0.0.0-dev"
	}
	if b.Channel == "" {
		b.Channel = "dev"
	}
	if info, ok := debug.ReadBuildInfo(); ok && commit == "" {
		modified := false
		for _, s := range info.Settings {
			switch s.Key {
			case "vcs.revision":
				b.Commit = s.Value
			case "vcs.time":
				b.CommitTime = s.Value
			case "vcs.modified":
				modified = s.Value == "true"
			}
		}
		if modified && b.Commit != "" {
			b.Commit += "-dirty"
		}
	}
	return b
}

// Channel is a release channel.
type Channel string

// Channels.
const (
	Stable  Channel = "stable"
	Beta    Channel = "beta"
	Nightly Channel = "nightly"
)

// Valid reports whether c is a known channel.
func (c Channel) Valid() bool { return c == Stable || c == Beta || c == Nightly }

// Accepts reports whether a release on channel r is offered to servers on c:
// nightly servers get everything, beta servers get beta and stable releases,
// stable servers only stable ones.
func (c Channel) Accepts(r Channel) bool {
	switch c {
	case Nightly:
		return true
	case Beta:
		return r == Beta || r == Stable
	}
	return r == Stable
}

// Version is a semantic version.
type Version = semver.Version

// ParseVersion reads a version such as 1.2.3, v1.2.3-beta.1 or
// 1.2.3+20261015.
func ParseVersion(s string) (Version, error) { return semver.Parse(s) }

// ReleaseAsset is a file attached to a release.
type ReleaseAsset struct {
	Name   string `json:"name" doc:"The file's name, such as racksail-linux-amd64"`
	URL    string `json:"url" doc:"Where the file is downloaded from"`
	Size   int64  `json:"size" doc:"The file's size in bytes"`
	SHA256 string `json:"sha256" doc:"The file's SHA-256, as the release's checksums list it"`
	// Bundle is the Sigstore bundle that signs the asset.
	Bundle string `json:"bundle,omitempty" doc:"Where the Sigstore bundle that signs the file is downloaded from"`
}

// Asset is the name the release tooling knows ReleaseAsset by; the API
// documents it under the longer name, which no theme asset shares.
type Asset = ReleaseAsset

// Release is a published version.
type Release struct {
	Version   Version   `json:"-"`
	Tag       string    `json:"tag"`
	Channel   Channel   `json:"channel"`
	Published time.Time `json:"published"`
	NotesURL  string    `json:"notesUrl,omitempty"`
	Assets    []Asset   `json:"assets"`
}

// Binary returns the release's racksail binary for an architecture.
func (r Release) Binary(arch string) (Asset, bool) {
	want := "racksail-linux-" + arch
	for _, a := range r.Assets {
		if a.Name == want {
			return a, true
		}
	}
	return Asset{}, false
}

// Latest returns the newest release a server on channel c should be offered
// that is newer than current, or false when it is up to date.
func Latest(releases []Release, c Channel, current Version) (Release, bool) {
	var best Release
	found := false
	for _, r := range releases {
		if !c.Accepts(r.Channel) || r.Version.Compare(current) <= 0 {
			continue
		}
		if !found || r.Version.Compare(best.Version) > 0 {
			best, found = r, true
		}
	}
	return best, found
}
