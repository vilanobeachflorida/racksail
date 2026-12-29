package system

import (
	"bytes"
	"compress/bzip2"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/netip"
	"net/url"
	"path"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Packages installs software: Debian packages from pinned apt sources and
// vendor archives verified against signatures or checksums.
type Packages interface {
	// Installed returns the installed packages among names. Packages that
	// aren't installed are left out.
	Installed(ctx context.Context, names ...string) ([]Package, error)
	// Candidates returns what Install would install for names, with versions
	// and sizes, including dependencies that aren't installed yet.
	Candidates(ctx context.Context, names ...string) ([]Package, error)
	UpdateIndex(ctx context.Context) error
	Install(ctx context.Context, pkgs ...PackageRequest) error
	Remove(ctx context.Context, purge bool, names ...string) error
	// Upgradable lists the upgrades an upgrade would install: with full,
	// those of a full upgrade, which may add or remove packages, such as a
	// new kernel; otherwise only those a plain upgrade takes.
	Upgradable(ctx context.Context, full bool) ([]Package, error)
	// Upgrade installs every available update that isn't held; full also
	// takes updates that add or remove packages, such as a new kernel.
	Upgrade(ctx context.Context, full bool) error
	// Held lists the packages someone held at their installed versions,
	// as apt-mark hold does, which upgrades leave alone.
	Held(ctx context.Context) ([]string, error)
	// AddSource writes an apt source with its signing key and pin. Call
	// UpdateIndex afterwards.
	AddSource(ctx context.Context, src AptSource) error
	RemoveSource(ctx context.Context, name string) error
	// Sources lists the names of the apt sources Racksail added.
	Sources(ctx context.Context) ([]string, error)
	// InstallArchive downloads a vendor archive, verifies its signature or
	// checksum and unpacks it into a new versioned directory. An existing
	// directory is left alone, since versioned directories never change.
	InstallArchive(ctx context.Context, a Archive) error
	// Fetch downloads a file for an operation that checks what it gets
	// itself, such as a Racksail release against its signature. The URL
	// passes CheckFetchURL. The caller closes what it returns.
	Fetch(ctx context.Context, url string) (io.ReadCloser, error)
}

// FetchSizer is implemented by package adapters that can say how large a
// download is before fetching it, as a HEAD request answers, so previews
// give the size of what they download.
type FetchSizer interface {
	// FetchSize returns the size of what Fetch would download from url;
	// ErrNotFound when the server doesn't say.
	FetchSize(ctx context.Context, url string) (int64, error)
}

// PackageWatcher is implemented by package adapters that can say whether
// packages are being changed now, by whoever does it: Racksail, Debian's own
// unattended upgrades or someone in a terminal. What would end that halfway,
// such as a restart of the server, asks first.
type PackageWatcher interface {
	// Changing reports whether apt or dpkg holds the lock it takes to
	// install, upgrade or remove packages.
	Changing(ctx context.Context) (bool, error)
	// Hold takes that lock, so that whoever wants to change packages waits
	// until release is called or the program that called Hold ends. It fails
	// with ErrChanging while someone changes them.
	Hold(ctx context.Context) (release func(), err error)
}

// ErrChanging is what PackageWatcher.Hold fails with while packages are being
// changed.
var ErrChanging = errors.New("packages are being changed")

// PublicFetcher is implemented by package adapters that can download from
// addresses anyone on the internet reaches and from nowhere else, for URLs
// that aren't the server's admins' own, such as an ISO image an account
// adds: a name that resolves to the server itself, the network behind it or
// a cloud's metadata service is refused when it is connected to, redirects
// included, and no proxy stands in between.
type PublicFetcher interface {
	// FetchPublic is Fetch, from public addresses only. The URL passes
	// CheckPublicURL.
	FetchPublic(ctx context.Context, url string) (io.ReadCloser, error)
	// FetchPublicSize is FetchSize, from public addresses only.
	FetchPublicSize(ctx context.Context, url string) (int64, error)
}

// reservedNetworks aren't private but aren't the public internet either:
// shared, documentation, benchmarking and reserved space, and the IPv6
// ranges that carry IPv4 addresses inside them.
var reservedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("2002::/16"),
}

// PublicAddress reports whether anyone on the internet could reach an
// address: it isn't loopback, private, link-local, multicast or set aside
// for special uses.
func PublicAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsGlobalUnicast() || addr.IsPrivate() {
		return false
	}
	for _, p := range reservedNetworks {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// CheckPublicURL accepts what FetchPublic downloads from: https URLs whose
// host isn't written as an address that isn't public, or as a name that
// always means this machine. Other names are checked once they resolve.
func CheckPublicURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "https" || u.User != nil {
		return fmt.Errorf("%q isn't an https URL: %w", raw, ErrInvalid)
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return fmt.Errorf("%s is this server, not a public address: %w", u.Hostname(), ErrInvalid)
	}
	if addr, err := netip.ParseAddr(host); err == nil && !PublicAddress(addr) {
		return fmt.Errorf("%s isn't a public address: %w", addr, ErrInvalid)
	}
	return nil
}

// CheckFetchURL accepts what Fetch downloads from: https URLs, and plain
// http ones on the server itself, as a mirror there serves.
func CheckFetchURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%q isn't a URL: %w", raw, ErrInvalid)
	}
	if u.Scheme == "https" {
		return nil
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && (u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())) {
		return nil
	}
	return fmt.Errorf("%s isn't an https URL: %w", raw, ErrInvalid)
}

// Package is a Debian package version.
type Package struct {
	Name           string `json:"name"`
	Version        string `json:"version"`
	Arch           string `json:"arch,omitempty"`
	DownloadBytes  int64  `json:"downloadBytes,omitempty"`
	InstalledBytes int64  `json:"installedBytes,omitempty"`
	// Origin is the repository the version comes from.
	Origin string `json:"origin,omitempty"`
}

// PackageRequest asks for a package, optionally at an exact version.
type PackageRequest struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// InstalledNote is the file that says Racksail installed a package which
// people install on their servers by themselves as well: one without it was
// there before, and stays when Racksail no longer needs it.
func InstalledNote(name string) string { return AgentStateDir + "/installed-" + name }

// AptSource is a vendor repository, pinned so it can only provide the
// packages it is added for.
type AptSource struct {
	// Name identifies the source; files are named racksail-<name>.
	Name          string   `json:"name"`
	URIs          []string `json:"uris"`
	Suites        []string `json:"suites"`
	Components    []string `json:"components,omitempty"`
	Architectures []string `json:"architectures,omitempty"`
	// Key is the OpenPGP public key the repository is signed with, armored.
	Key []byte `json:"key"`
	// Packages limits the source to these package names (globs allowed).
	// Everything else from it gets a negative pin priority.
	Packages []string `json:"packages"`
}

// Archive is a vendor archive to unpack into a versioned directory. It is
// verified by its checksum, its vendor's signature, or both; one of them is
// required.
type Archive struct {
	URL string `json:"url"`
	// SHA256 is the expected checksum in hex.
	SHA256 string `json:"sha256,omitempty"`
	// Signature verifies the archive with the vendor's signing key.
	Signature *ArchiveSignature `json:"signature,omitempty"`
	// Size is the expected size in bytes; larger downloads are refused.
	Size int64 `json:"size"`
	// Format is tar.gz, tar.xz, tar.zst or zip, or file for a download
	// that is one file, such as a PHP archive, kept as it is in Dest, or
	// file.bz2 for one file compressed with bzip2, such as restic's
	// builds, which is decompressed into Dest.
	Format string `json:"format"`
	// File names a file download in Dest; the last element of the URL by
	// default, without .bz2 for file.bz2.
	File string `json:"file,omitempty"`
	// Executable installs a file download as a program everyone may run,
	// rather than as data.
	Executable bool `json:"executable,omitempty"`
	// Dest is the directory to create, such as
	// /opt/racksail/runtimes/node/22.11.0.
	Dest            string `json:"dest"`
	StripComponents int    `json:"stripComponents,omitempty"`
}

var (
	sourceNamePattern  = lazyregexp.New(`^[a-z0-9][a-z0-9.-]{0,62}$`)
	aptWordPattern     = lazyregexp.New(`^[A-Za-z0-9._/+-]+$`)
	packageGlobPattern = lazyregexp.New(`^[a-z0-9.+*-]+$`)
	sha256Pattern      = lazyregexp.New(`^[0-9a-f]{64}$`)
)

// Validate checks a source before anything is written.
func (s AptSource) Validate() error {
	if !sourceNamePattern.MatchString(s.Name) {
		return fmt.Errorf("apt source name %q: %w", s.Name, ErrInvalid)
	}
	if len(s.URIs) == 0 || len(s.Suites) == 0 || len(s.Packages) == 0 {
		return fmt.Errorf("apt source %s needs URIs, suites and the packages it provides: %w", s.Name, ErrInvalid)
	}
	for _, u := range s.URIs {
		parsed, err := url.Parse(u)
		if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
			return fmt.Errorf("apt source %s: URI %q must be https: %w", s.Name, u, ErrInvalid)
		}
	}
	for _, w := range append(append(append([]string{}, s.Suites...), s.Components...), s.Architectures...) {
		if !aptWordPattern.MatchString(w) {
			return fmt.Errorf("apt source %s: %q: %w", s.Name, w, ErrInvalid)
		}
	}
	for _, p := range s.Packages {
		if !packageGlobPattern.MatchString(p) {
			return fmt.Errorf("apt source %s: package %q: %w", s.Name, p, ErrInvalid)
		}
	}
	if !bytes.Contains(s.Key, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) {
		return fmt.Errorf("apt source %s needs an armored signing key: %w", s.Name, ErrInvalid)
	}
	return nil
}

// AptFiles are the files that make up an apt source.
type AptFiles struct {
	SourcesPath string
	Sources     []byte
	KeyPath     string
	Key         []byte
	PrefsPath   string
	Prefs       []byte
}

// KeyPath is where the key a source of this name is signed with is kept,
// for apt to check the repository against.
func (s AptSource) KeyPath() string { return path.Join(AptKeyDir, "racksail-"+s.Name+".asc") }

// sourcesPath is the file a source of this name is in.
func (s AptSource) sourcesPath() string {
	return path.Join(AptSourceDir, "racksail-"+s.Name+".sources")
}

// Render returns the deb822 sources file, the keyring and the pin
// preferences for the source.
func (s AptSource) Render() (AptFiles, error) {
	if err := s.Validate(); err != nil {
		return AptFiles{}, err
	}
	stem := "racksail-" + s.Name
	f := AptFiles{
		SourcesPath: s.sourcesPath(),
		KeyPath:     s.KeyPath(),
		Key:         s.Key,
		PrefsPath:   path.Join(AptPrefsDir, stem+".pref"),
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "%s\nTypes: deb\nURIs: %s\nSuites: %s\n", GeneratedHeader, strings.Join(s.URIs, " "), strings.Join(s.Suites, " "))
	if len(s.Components) > 0 {
		fmt.Fprintf(&b, "Components: %s\n", strings.Join(s.Components, " "))
	}
	if len(s.Architectures) > 0 {
		fmt.Fprintf(&b, "Architectures: %s\n", strings.Join(s.Architectures, " "))
	}
	fmt.Fprintf(&b, "Signed-By: %s\n", f.KeyPath)
	f.Sources = b.Bytes()

	host := ""
	if u, err := url.Parse(s.URIs[0]); err == nil {
		host = u.Hostname()
	}
	var p bytes.Buffer
	fmt.Fprintf(&p, "%s\n", GeneratedHeader)
	fmt.Fprintf(&p, "Package: *\nPin: origin %s\nPin-Priority: -1\n\n", host)
	fmt.Fprintf(&p, "Package: %s\nPin: origin %s\nPin-Priority: 600\n", strings.Join(s.Packages, " "), host)
	f.Prefs = p.Bytes()
	return f, nil
}

var signingKeyNamePattern = lazyregexp.New(`^[a-z0-9][a-z0-9.-]{0,62}$`)

func httpsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

// Validate checks an archive request.
func (a Archive) Validate() error {
	if !httpsURL(a.URL) {
		return fmt.Errorf("archive URL %q must be https: %w", a.URL, ErrInvalid)
	}
	if a.SHA256 == "" && a.Signature == nil {
		return fmt.Errorf("archive %s needs a SHA-256 or a signature: %w", a.URL, ErrInvalid)
	}
	if a.SHA256 != "" && !sha256Pattern.MatchString(a.SHA256) {
		return fmt.Errorf("archive %s needs a lowercase hex SHA-256: %w", a.URL, ErrInvalid)
	}
	if s := a.Signature; s != nil {
		if !signingKeyNamePattern.MatchString(s.Key) {
			return fmt.Errorf("archive %s: signing key name %q: %w", a.URL, s.Key, ErrInvalid)
		}
		if !httpsURL(s.URL) || (s.Checksums != "" && !httpsURL(s.Checksums)) {
			return fmt.Errorf("archive %s: signature and checksums must come over https: %w", a.URL, ErrInvalid)
		}
		if strings.ContainsAny(s.Name, "\x00\n") || len(s.Name) > 255 {
			return fmt.Errorf("archive %s: name in the checksums list: %w", a.URL, ErrInvalid)
		}
	}
	if a.Size <= 0 {
		return fmt.Errorf("archive %s needs its expected size: %w", a.URL, ErrInvalid)
	}
	switch a.Format {
	case "tar.gz", "tar.xz", "tar.zst", "zip":
		if a.File != "" || a.Executable {
			return fmt.Errorf("archive %s: only a file download has a file name or is a program: %w", a.URL, ErrInvalid)
		}
	case FormatFile, FormatFileBzip2:
		if !fileNamePattern.MatchString(a.FileName()) {
			return fmt.Errorf("archive %s: file name %q: %w", a.URL, a.FileName(), ErrInvalid)
		}
	default:
		return fmt.Errorf("archive format %q: %w", a.Format, ErrInvalid)
	}
	if !path.IsAbs(a.Dest) || path.Clean(a.Dest) != a.Dest {
		return fmt.Errorf("archive destination %q: %w", a.Dest, ErrInvalid)
	}
	if a.StripComponents < 0 || a.StripComponents > 8 {
		return fmt.Errorf("archive strip components %d: %w", a.StripComponents, ErrInvalid)
	}
	return nil
}

// FormatFile is the format of a download that is one file.
const FormatFile = "file"

// FormatFileBzip2 is the format of a download that is one file compressed
// with bzip2, such as restic's builds, which is decompressed into Dest.
const FormatFileBzip2 = "file.bz2"

// MaxUnpackedFile bounds what a compressed one-file download decompresses
// to, so a download that inflates without end can't fill the disk.
const MaxUnpackedFile = 1 << 30

// FileMode is the mode a file download is installed with: a program's,
// which everyone may run, or data's.
func (a Archive) FileMode() fs.FileMode {
	if a.Executable {
		return 0o755
	}
	return 0o644
}

// CopyFile writes what a one-file download holds to w: the download as it
// is, or decompressed for file.bz2, refusing more than MaxUnpackedFile
// bytes of it. It returns the bytes written.
func (a Archive) CopyFile(w io.Writer, download io.Reader) (int64, error) {
	r := download
	if a.Format == FormatFileBzip2 {
		r = bzip2.NewReader(download)
	}
	n, err := io.Copy(w, io.LimitReader(r, MaxUnpackedFile+1))
	if err != nil {
		return n, fmt.Errorf("unpacking %s: %v: %w", a.URL, err, ErrInvalid)
	}
	if n > MaxUnpackedFile {
		return n, fmt.Errorf("%s unpacks to more than %d bytes: %w", a.URL, MaxUnpackedFile, ErrTooLarge)
	}
	return n, nil
}

// fileNamePattern is what a file download may be called.
var fileNamePattern = lazyregexp.New(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,127}$`)

// FileName is what a file download is called in Dest.
func (a Archive) FileName() string {
	if a.File != "" {
		return a.File
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		return ""
	}
	name := path.Base(u.Path)
	if a.Format == FormatFileBzip2 {
		name = strings.TrimSuffix(name, ".bz2")
	}
	return name
}

// Name is the archive's name in a checksums list.
func (a Archive) Name() string {
	if a.Signature != nil && a.Signature.Name != "" {
		return a.Signature.Name
	}
	u, err := url.Parse(a.URL)
	if err != nil {
		return path.Base(a.URL)
	}
	return path.Base(u.Path)
}

// Verify checks a downloaded archive whose SHA-256 is sum against the
// expected checksum and the vendor's signature. open reads the downloaded
// archive again, for signatures that cover it directly; signature and
// checksums are what was downloaded from the signature's URLs.
func (a Archive) Verify(sum string, open func() (io.ReadCloser, error), signature, checksums []byte) error {
	if a.SHA256 != "" && sum != a.SHA256 {
		return fmt.Errorf("%s has checksum %s, expected %s: %w", a.URL, sum, a.SHA256, ErrInvalid)
	}
	s := a.Signature
	if s == nil {
		return nil
	}
	if len(s.PublicKey) == 0 {
		return fmt.Errorf("archive %s: signing key %s isn't known: %w", a.URL, s.Key, ErrInvalid)
	}
	if s.Checksums != "" {
		if err := VerifySignature(s.PublicKey, bytes.NewReader(checksums), signature); err != nil {
			return fmt.Errorf("checksums of %s: %w", a.URL, err)
		}
		expected, err := ChecksumFor(checksums, a.Name())
		if err != nil {
			return err
		}
		if expected != sum {
			return fmt.Errorf("%s has checksum %s, but the signed list says %s: %w", a.URL, sum, expected, ErrInvalid)
		}
		return nil
	}
	r, err := open()
	if err != nil {
		return err
	}
	defer r.Close()
	if err := VerifySignature(s.PublicKey, r, signature); err != nil {
		return fmt.Errorf("%s: %w", a.URL, err)
	}
	return nil
}
