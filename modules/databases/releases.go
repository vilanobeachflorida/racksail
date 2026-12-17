package databases

import (
	"fmt"
	"strings"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// Vendor archives are checked before they're unpacked: MySQL's against
// Oracle's detached signature, made with the MySQL release key, and Percona
// Server's and MariaDB's against the SHA-256 pinned here for each, so a host
// serving another archive can't pass its own checksum with it. A new release
// of MariaDB is pinned once MariaDB's signature of its archive was checked;
// Percona doesn't sign its archives, and publishes the checksum beside each.
// The keys repositories and archives are signed with are pinned here by
// their fingerprints and fetched from their vendors the first time they're
// needed, so the panel can name a key but never supply one.

// Ways an archive is checked.
const (
	// verifySignature checks the vendor's detached signature of the
	// archive with its pinned key.
	verifySignature = "signature"
	// verifyChecksum checks the archive against the SHA-256 pinned for it.
	verifyChecksum = "checksum"
)

// vendorKey is a vendor's OpenPGP key, pinned by its fingerprint.
type vendorKey struct {
	Name  string
	Title string
	// URL is where the vendor publishes the key, armored.
	URL string
	// Fingerprint is the primary key's, in hex without spaces.
	Fingerprint string
	// Until is a day the copy of the key at URL is still valid on, for a
	// key its vendor lets expire: before it does, the vendor publishes a
	// copy that is valid for longer, and signs releases that only verify
	// with that one.
	Until time.Time
}

// vendorKeys are the keys Racksail checks vendors' software with, by name.
var vendorKeys = map[string]vendorKey{
	"pgdg": {
		Name: "pgdg", Title: "PostgreSQL Debian repository",
		URL:         "https://www.postgresql.org/media/keys/ACCC4CF8.asc",
		Fingerprint: "B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8",
	},
	"mysql": {
		Name: "mysql", Title: "MySQL Release Engineering",
		URL:         "https://repo.mysql.com/RPM-GPG-KEY-mysql-2025",
		Fingerprint: "BCA43417C3B485DD128EC6D4B7B3B788A8D3785C",
		Until:       time.Date(2027, time.October, 23, 0, 0, 0, 0, time.UTC),
	},
}

// SigningKey returns where a vendor publishes the key Racksail checks its
// software with, and the key's fingerprint, for pinning new releases.
func SigningKey(name string) (url, fingerprint string) {
	k := vendorKeys[name]
	return k.URL, k.Fingerprint
}

// pgdg is the PostgreSQL project's repository for Debian 13, pinned so it
// can only provide PostgreSQL and its client library.
var pgdg = struct {
	URI, Suite, Component string
	Packages              []string
}{
	URI: "https://apt.postgresql.org/pub/repos/apt", Suite: "trixie-pgdg", Component: "main",
	Packages: []string{"postgresql-*", "libpq5"},
}

// release is a vendor archive of one version of an engine.
type release struct {
	Engine string
	// Upstream is the software's id in the manifest, which names the
	// directory its releases are unpacked under.
	Upstream string
	// Series is the version servers name, such as 8.4, and Version the
	// release unpacked for it, such as 8.4.13.
	Series  string
	Version string
	// Verify says how the archive is checked; Key names the vendor key of
	// a signature.
	Verify string
	Key    string
	Format string
	// Strip is how many leading directories of the archive's paths go.
	Strip int
	// Files are the archive for each architecture.
	Files map[string]releaseFile
}

// releaseFile is an archive for one architecture.
type releaseFile struct {
	URL string
	// Moved is where the vendor moves the archive, with its signature, once
	// the next release is out, for one that does.
	Moved string
	// Size is the archive's, in bytes: the vendor serves no more than that.
	Size int64
	// Signature is the detached signature's URL, and SHA256 the archive's
	// checksum, in hex.
	Signature string
	SHA256    string
}

// signatureAt is where the signature is when the archive is at url: beside
// it, as at the first address.
func (f releaseFile) signatureAt(url string) string {
	if url == "" || f.Signature == "" {
		return ""
	}
	return url + strings.TrimPrefix(f.Signature, f.URL)
}

// releases are the vendor archives servers of MySQL, Percona Server and
// MariaDB's other versions run from. A new release replaces the entry of
// its series: the updates workflow for vendors' releases writes it here once
// a server runs with it, as catalog/updates describes.
var releases = []release{
	mysqlRelease("8.4", "8.4.13.1", mysqlBuild{"x86_64-minimal", 79749324}, mysqlBuild{"aarch64", 823816924}),
	// The last release of 8.0.
	mysqlRelease("8.0", "8.0.46", mysqlBuild{"x86_64", 892567132}, mysqlBuild{"aarch64", 880055484}),
	perconaRelease("8.4", "8.4.13-13", 168294873, "ba74c5c49c7775484ed513ba64968c058176557d1ba78424f7e92df08eefc63d"),
	perconaRelease("8.0", "8.0.46-37", 152334402, "9a76c3e9c71e3eb354bc066289086bd347cf24a3ac7c4fc2bc74788ec3ce0fa6"),
	mariadbRelease("11.4", "11.4.14", 359741460, "6fa13ea11d07a53ae4795c8c3736dc5aa99c2ef22ece754cff07363dc1faba0d"),
	mariadbRelease("10.11", "10.11.20", 358432482, "3e28539f79de3ca9df72f4a4b93f9092eb4f05a9648391ddf37c44fb4ed84727"),
}

// mysqlBuild is one of Oracle's builds of a MySQL release: how the name of
// its archive ends, and the archive's size. The minimal ones, which Oracle
// doesn't make for every architecture and release, leave out the debugging
// symbols and the tests, and are a tenth of the size.
type mysqlBuild struct {
	name string
	size int64
}

// mysqlRelease is a version of MySQL from Oracle's download site, which has
// the newest release of a series among its downloads and moves it to its
// archives when the next one comes.
func mysqlRelease(series, version string, amd64, arm64 mysqlBuild) release {
	file := func(b mysqlBuild) releaseFile {
		name := "/mysql-" + version + "-linux-glibc2.28-" + b.name + ".tar.xz"
		url := "https://cdn.mysql.com/Downloads/MySQL-" + series + name
		return releaseFile{URL: url, Moved: "https://cdn.mysql.com/archives/mysql-" + series + name, Size: b.size, Signature: url + ".asc"}
	}
	return release{
		Engine: engineMySQL, Upstream: "mysql", Series: series, Version: version, Verify: verifySignature, Key: "mysql",
		Format: "tar.xz", Strip: 1, Files: map[string]releaseFile{"amd64": file(amd64), "arm64": file(arm64)},
	}
}

// perconaRelease is a version of Percona Server from Percona's archives,
// the minimal ones without debugging symbols and tests. Percona builds its
// binary archives for amd64 alone, so Percona Server runs on amd64 machines.
func perconaRelease(series, version string, size int64, sha256 string) release {
	url := "https://downloads.percona.com/downloads/Percona-Server-" + series + "/Percona-Server-" + version +
		"/binary/tarball/Percona-Server-" + version + "-Linux.x86_64.glibc2.35-minimal.tar.gz"
	return release{
		Engine: enginePercona, Upstream: "percona-server", Series: series, Version: version, Verify: verifyChecksum,
		Format: "tar.gz", Strip: 1, Files: map[string]releaseFile{"amd64": {URL: url, Size: size, SHA256: sha256}},
	}
}

// mariadbRelease is a version of MariaDB from MariaDB's own archives, for
// versions Debian doesn't ship. MariaDB builds its systemd-aware archives
// for amd64 alone; servers of these versions run on amd64 machines.
func mariadbRelease(series, version string, size int64, sha256 string) release {
	url := "https://archive.mariadb.org/mariadb-" + version + "/bintar-linux-systemd-x86_64/mariadb-" + version + "-linux-systemd-x86_64.tar.gz"
	return release{
		Engine: engineMariaDB, Upstream: "mariadb-archive", Series: series, Version: version, Verify: verifyChecksum,
		Format: "tar.gz", Strip: 1, Files: map[string]releaseFile{"amd64": {URL: url, Size: size, SHA256: sha256}},
	}
}

// libraryDir is where vendors' builds of an upstream find the libraries
// Debian names differently from the distributions they were built on.
func libraryDir(upstream string) string { return modules.RuntimeDir(upstream, "lib") }

// compatLibraries are those libraries, by the name the builds ask for:
// Debian 13 renamed libaio for its move to 64-bit time, which changes
// nothing on amd64 and arm64, and the vendors' builds still ask for the
// old name.
var compatLibraries = map[string]string{"libaio.so.1": "libaio.so.1t64"}

// systemLibraryDirs are where Debian keeps each architecture's libraries.
var systemLibraryDirs = map[string]string{"amd64": "/usr/lib/x86_64-linux-gnu", "arm64": "/usr/lib/aarch64-linux-gnu"}

// engineLibraries are the Debian packages of the libraries vendors' builds
// link against, which a server of one installs first: asynchronous I/O,
// whichever of libaio and io_uring a build uses, NUMA, and ncurses for the
// clients.
var engineLibraries = []string{"libaio1t64", "liburing2", "libnuma1", "libncurses6"}

// Downloads are the vendor archives servers of the databases run from, with
// their signatures, and the keys vendors sign with.
func Downloads() []modules.Download {
	var out []modules.Download
	for _, k := range vendorKeys {
		out = append(out, modules.Download{URL: k.URL})
	}
	for _, r := range releases {
		for _, f := range r.Files {
			out = append(out, modules.Download{URL: f.URL, Moved: f.Moved, SHA256: f.SHA256, Size: f.Size})
			if f.Signature != "" {
				out = append(out, modules.Download{URL: f.Signature, Moved: f.signatureAt(f.Moved)})
			}
		}
	}
	return out
}

// releaseOf returns the archive of an engine version.
func releaseOf(engineID, series string) *release {
	for i := range releases {
		if releases[i].Engine == engineID && releases[i].Series == series {
			return &releases[i]
		}
	}
	return nil
}

var (
	fingerprintPattern = lazyregexp.New(`^[0-9A-F]{40}$`)
	sha256Pattern      = lazyregexp.New(`^[0-9a-f]{64}$`)
	// MySQL's critical fixes between two releases have a fourth number, as
	// 8.4.13.1 does, and Percona's builds a number of their own.
	releaseVersionPattern = lazyregexp.New(`^[0-9]+\.[0-9]+\.[0-9]+(\.[0-9]+)?(-[0-9]+)?$`)
)

// check reports a release that can't be installed as written.
func (r release) check() error {
	switch {
	case !releaseVersionPattern.MatchString(r.Version):
		return fmt.Errorf("release %s of %s has the version %q", r.Series, r.Engine, r.Version)
	case r.Upstream == "":
		return fmt.Errorf("release %s of %s names no software of the manifest", r.Version, r.Engine)
	case len(r.Files) == 0:
		return fmt.Errorf("release %s of %s has no archive", r.Version, r.Engine)
	case r.Verify == verifySignature && vendorKeys[r.Key].Fingerprint == "":
		return fmt.Errorf("release %s of %s names the key %q, which isn't pinned", r.Version, r.Engine, r.Key)
	case r.Verify != verifySignature && r.Verify != verifyChecksum:
		return fmt.Errorf("release %s of %s is checked by %q", r.Version, r.Engine, r.Verify)
	}
	for arch, f := range r.Files {
		if f.Size <= 0 {
			return fmt.Errorf("release %s of %s for %s doesn't say how large it is", r.Version, r.Engine, arch)
		}
		if f.URL == "" || (r.Verify == verifySignature) != (f.Signature != "") || (r.Verify == verifyChecksum) != sha256Pattern.MatchString(f.SHA256) {
			return fmt.Errorf("release %s of %s for %s doesn't say where it and what checks it are", r.Version, r.Engine, arch)
		}
	}
	return nil
}
