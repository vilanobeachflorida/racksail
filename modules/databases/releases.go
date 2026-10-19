package databases

import (
	"fmt"
	"regexp"

	"github.com/vilanobeachflorida/racksail/internal/modules"
)

// Vendor archives are checked before they're unpacked: MySQL's against
// Oracle's detached signature, made with the MySQL release key, and Percona
// Server's and MariaDB's against the SHA-256 each publishes beside its
// archives. The keys repositories and archives are signed with are pinned
// here by their fingerprints and fetched from their vendors the first time
// they're needed, so the panel can name a key but never supply one.

// Ways an archive is checked.
const (
	// verifySignature checks the vendor's detached signature of the
	// archive with its pinned key.
	verifySignature = "signature"
	// verifyChecksum checks the archive against the SHA-256 its vendor
	// publishes beside it, over HTTPS from the vendor's own host.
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
		URL:         "https://repo.mysql.com/RPM-GPG-KEY-mysql-2023",
		Fingerprint: "BCA43417C3B485DD128EC6D4B7B3B788A8D3785C",
	},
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
	// release unpacked for it, such as 8.4.6.
	Series  string
	Version string
	// Verify says how the archive is checked; Key names the vendor key of
	// a signature.
	Verify string
	Key    string
	Format string
	// Strip is how many leading directories of the archive's paths go.
	Strip int
	// MaxBytes bounds the download.
	MaxBytes int64
	// Files are the archive for each architecture.
	Files map[string]releaseFile
}

// releaseFile is an archive for one architecture.
type releaseFile struct {
	URL string
	// Signature is the detached signature's URL, and Checksum the URL of
	// the published SHA-256.
	Signature string
	Checksum  string
}

// releases are the vendor archives servers of MySQL, Percona Server and
// MariaDB's other versions run from. A new release replaces the entry of
// its series.
var releases = []release{
	mysqlRelease("8.4", "8.4.6"),
	mysqlRelease("8.0", "8.0.43"),
	perconaRelease("8.4", "8.4.5-5"),
	perconaRelease("8.0", "8.0.42-33"),
	mariadbRelease("11.4", "11.4.8"),
	mariadbRelease("10.11", "10.11.14"),
}

func mysqlRelease(series, version string) release {
	file := func(arch string) releaseFile {
		url := "https://cdn.mysql.com/archives/mysql-" + series + "/mysql-" + version + "-linux-glibc2.28-" + arch + ".tar.xz"
		return releaseFile{URL: url, Signature: url + ".asc"}
	}
	return release{
		Engine: engineMySQL, Upstream: "mysql", Series: series, Version: version, Verify: verifySignature, Key: "mysql",
		Format: "tar.xz", Strip: 1, MaxBytes: 1 << 30,
		Files: map[string]releaseFile{"amd64": file("x86_64"), "arm64": file("aarch64")},
	}
}

// perconaRelease is a version of Percona Server from Percona's archives.
// Percona builds its binary archives for amd64 alone, so Percona Server
// runs on amd64 machines.
func perconaRelease(series, version string) release {
	url := "https://downloads.percona.com/downloads/Percona-Server-" + series + "/Percona-Server-" + version +
		"/binary/tarball/Percona-Server-" + version + "-Linux.x86_64.glibc2.35.tar.gz"
	return release{
		Engine: enginePercona, Upstream: "percona-server", Series: series, Version: version, Verify: verifyChecksum,
		Format: "tar.gz", Strip: 1, MaxBytes: 1 << 30,
		Files: map[string]releaseFile{"amd64": {URL: url, Checksum: url + ".sha256sum"}},
	}
}

// mariadbRelease is a version of MariaDB from MariaDB's own archives, for
// versions Debian doesn't ship. MariaDB builds its systemd-aware archives
// for amd64 alone; servers of these versions run on amd64 machines.
func mariadbRelease(series, version string) release {
	dir := "https://archive.mariadb.org/mariadb-" + version + "/bintar-linux-systemd-x86_64/"
	return release{
		Engine: engineMariaDB, Upstream: "mariadb-archive", Series: series, Version: version, Verify: verifyChecksum,
		Format: "tar.gz", Strip: 1, MaxBytes: 1 << 30,
		Files: map[string]releaseFile{"amd64": {URL: dir + "mariadb-" + version + "-linux-systemd-x86_64.tar.gz", Checksum: dir + "sha256sums.txt"}},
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
	fingerprintPattern    = regexp.MustCompile(`^[0-9A-F]{40}$`)
	releaseVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9]+)?$`)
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
	case r.MaxBytes <= 0:
		return fmt.Errorf("release %s of %s has no size limit", r.Version, r.Engine)
	}
	for arch, f := range r.Files {
		if f.URL == "" || (r.Verify == verifySignature) != (f.Signature != "") || (r.Verify == verifyChecksum) != (f.Checksum != "") {
			return fmt.Errorf("release %s of %s for %s doesn't say where it and what checks it are", r.Version, r.Engine, arch)
		}
	}
	return nil
}
