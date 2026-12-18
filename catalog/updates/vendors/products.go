package vendors

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"go.yaml.in/yaml/v3"

	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/modules/backups"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// products are what the modules install whose releases they pin.
var products = []product{
	{
		id: "mysql", name: "MySQL", modules: []string{"databases"},
		pins: []pins{database{function: "mysqlRelease", upstream: "mysql"}},
		list: mysqlReleases, files: mysqlFiles,
	},
	{
		id: "percona-server", name: "Percona Server", modules: []string{"databases"},
		pins: []pins{database{function: "perconaRelease", upstream: "percona-server", size: 2}},
		list: perconaReleases, files: perconaFiles,
	},
	{
		id: "mariadb", name: "MariaDB", modules: []string{"databases"},
		pins: []pins{database{function: "mariadbRelease", upstream: "mariadb-archive", size: 2}},
		list: mariadbReleases, files: mariadbFiles,
	},
	{
		id: "php", name: "PHP", modules: []string{"builder"},
		pins: []pins{phpBuilds},
		list: phpReleases, files: phpFiles,
	},
	{
		id: "pecl", name: "PHP's extensions", modules: []string{"builder"},
		pins: []pins{extensions{}},
		list: peclReleases, files: peclFiles,
	},
	{
		id: "node", name: "Node.js", modules: []string{"builder", "web"},
		pins: []pins{
			builds{file: builderMoreTable, variable: "nodeReleases", function: "nodeRelease", ended: 1, files: []int{2, 4, 6}, major: true},
			runtime{lists: "nodeLines"},
		},
		list: nodeReleases, files: nodeFiles,
	},
	{
		id: "python", name: "Python", modules: []string{"builder"},
		pins: []pins{builds{file: builderMoreTable, variable: "pythonReleases", function: "pythonRelease", ended: 2, files: []int{3}}},
		list: pythonReleases, files: pythonFiles,
	},
	{
		id: "ruby", name: "Ruby", modules: []string{"builder"},
		pins: []pins{builds{file: builderMoreTable, variable: "rubyReleases", function: "rubyRelease", ended: 2, files: []int{3}}},
		list: rubyReleases, files: rubyFiles,
	},
	{
		id: "bun", name: "Bun", modules: []string{"web"},
		pins: []pins{runtime{lists: "bunLines", files: "pinnedArchives", name: "RuntimeBun", archs: bothArchitectures}},
		list: onGitHub("oven-sh/bun", "bun-v"), files: bunFiles,
	},
	{
		id: "deno", name: "Deno", modules: []string{"web"},
		pins: []pins{runtime{lists: "denoLines", files: "pinnedArchives", name: "RuntimeDeno", archs: bothArchitectures}},
		list: onGitHub("denoland/deno", "v"),
		// Deno's checksums are beside its builds, and it signs neither.
		files: attached("denoland/deno", "v", "deno-x86_64-unknown-linux-gnu.zip", "deno-aarch64-unknown-linux-gnu.zip"),
	},
	{
		id: "uv", name: "uv", modules: []string{"web"},
		pins:  []pins{runtime{lists: "uvLines", files: "pinnedArchives", name: "RuntimeUV", archs: bothArchitectures}},
		list:  onGitHub("astral-sh/uv", ""),
		files: attested("astral-sh/uv", uvBuilder, "uv-x86_64-unknown-linux-gnu.tar.gz", "uv-aarch64-unknown-linux-gnu.tar.gz"),
	},
	{
		id: "composer", name: "Composer", modules: []string{"web"},
		pins: []pins{runtime{lists: "composerLines", files: "pinnedFiles", name: "RuntimeComposer"}},
		list: onGitHub("composer/composer", ""), files: composerFiles,
	},
	{
		id: "wp-cli", name: "WP-CLI", modules: []string{"web"},
		pins: []pins{runtime{lists: "wpcliLines", files: "pinnedFiles", name: "RuntimeWPCLI"}},
		list: onGitHub("wp-cli/wp-cli", "v"), files: wpcliFiles,
	},
	{
		id: "restic", name: "restic", modules: []string{"backups"},
		pins: []pins{program{file: "modules/backups/software.go", variable: "resticRelease", upstream: "restic", archs: bothArchitectures}},
		list: onGitHub("restic/restic", "v"), files: resticFiles,
	},
	{
		// Its next minor version is a person's to bring in: the comment at
		// headscaleRelease says why.
		id: "headscale", name: "Headscale", modules: []string{"home"},
		pins: []pins{program{file: "modules/home/headscale.go", variable: "headscaleRelease", upstream: "headscale", archs: bothArchitectures, numbers: 2}},
		list: onGitHub("juanfont/headscale", "v"),
		// Its checksums are beside the builds, and it signs neither.
		files: attached("juanfont/headscale", "v", "headscale_%s_linux_amd64", "headscale_%s_linux_arm64"),
	},
	{
		id: "litestream", name: "Litestream", modules: []string{"cluster"},
		pins: []pins{program{file: "modules/cluster/panelstandby.go", variable: "litestreamRelease", upstream: "litestream", archs: bothArchitectures}},
		list: onGitHub("benbjohnson/litestream", "v"),
		// It signs nothing.
		files: attached("benbjohnson/litestream", "v", "litestream-%s-linux-x86_64.tar.gz", "litestream-%s-linux-arm64.tar.gz"),
	},
	{
		id: "oha", name: "oha", modules: []string{"performance"},
		pins: []pins{program{file: "modules/performance/ops_load.go", variable: "ohaRelease", upstream: "oha", archs: bothArchitectures}},
		list: onGitHub("hatoo/oha", "v"),
		// It has neither checksums nor signatures.
		files: attached("hatoo/oha", "v", "oha-linux-amd64", "oha-linux-arm64"),
	},
	{
		id: "llama-cpp", name: "llama.cpp", modules: []string{"ai"},
		pins:  []pins{program{file: "modules/ai/software.go", variable: "llamaRelease", upstream: "llama-cpp", archs: bothArchitectures}},
		list:  llamaReleases,
		files: attested(llamaProject, llamaBuilder, "llama-%s-bin-ubuntu-x64.tar.gz", "llama-%s-bin-ubuntu-arm64.tar.gz"),
	},
	{
		id: "wsdd", name: "wsdd", modules: []string{"shares"},
		pins: []pins{program{file: "modules/shares/discovery.go", variable: "wsddRelease", upstream: "wsdd", archs: anyArch}},
		list: wsddReleases, files: wsddFiles,
	},
}

// bothArchitectures are the machines Racksail runs on, in the order of the
// files of a release that has one for each.
var bothArchitectures = []string{"amd64", "arm64"}

// date reads when a vendor says a release came out.
func date(layout, s string) time.Time {
	t, _ := time.Parse(layout, strings.TrimSpace(s))
	return t
}

// Oracle's key, which servers check MySQL's archives with too.
var mysqlSigner = func() signer {
	url, fingerprint := databases.SigningKey("mysql")
	return signer{url: url, fingerprints: []string{fingerprint}}
}()

// mysqlNotes are the headings of MySQL's release notes: the version, and
// the day it came out, which a release still to come hasn't got.
var mysqlNotes = regexp.MustCompile(`Changes in MySQL[\s\x{a0}]+([0-9.]+)[\s\x{a0}]+\(([0-9]{4}-[0-9]{2}-[0-9]{2})`)

func mysqlReleases(ctx context.Context, c *Client, l Line) ([]Published, error) {
	page, err := c.get(ctx, "https://dev.mysql.com/doc/relnotes/mysql/"+l.Series+"/en/", maxList)
	if err != nil {
		return nil, err
	}
	var out []Published
	for _, m := range mysqlNotes.FindAllStringSubmatch(html.UnescapeString(string(page)), -1) {
		p := Published{Version: m[1], Date: date(time.DateOnly, m[2])}
		if !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

// mysqlFiles are the builds without debugging symbols and tests where
// Oracle makes them, a tenth of the size of the others.
func mysqlFiles(ctx context.Context, c *Client, l Line, version string) ([]File, error) {
	var files []File
	for _, arch := range []string{"x86_64", "aarch64"} {
		f, err := File{}, errGone
		for _, build := range []string{arch + "-minimal", arch} {
			// The newest release of a series is among the downloads, and
			// moves to the archives when the next one comes.
			for _, dir := range []string{"Downloads/MySQL-", "archives/mysql-"} {
				url := "https://cdn.mysql.com/" + dir + l.Series + "/mysql-" + version + "-linux-glibc2.28-" + build + ".tar.xz"
				if errors.Is(err, errGone) {
					f, err = c.fetchSigned(ctx, url, url+".asc", mysqlSigner)
				}
			}
		}
		if err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

// Percona's release notes: their addresses in the site's map, the heading
// with the day a release came out, and what those of releases say whose
// builds only customers get, as after the end of life of a series.
var (
	perconaNotes   = regexp.MustCompile(`/release-notes/([0-9]+\.[0-9]+\.[0-9]+-[0-9]+)\.html`)
	perconaHeading = regexp.MustCompile(`<h1[^>]*>[^<]*\(([0-9]{4}-[0-9]{2}-[0-9]{2})\)`)
	perconaPrivate = regexp.MustCompile(`(?i)paying\s+customers`)
)

func perconaReleases(ctx context.Context, c *Client, l Line) ([]Published, error) {
	site := "https://docs.percona.com/percona-server/" + l.Series
	index, err := c.get(ctx, site+"/sitemap.xml", maxList)
	if err != nil {
		return nil, err
	}
	var out []Published
	for _, m := range perconaNotes.FindAllStringSubmatch(string(index), -1) {
		p := Published{Version: m[1]}
		if l.has(p.Version) && Compare(p.Version, l.Pinned) > 0 {
			notes, err := c.get(ctx, site+m[0], maxList)
			if err != nil {
				return nil, err
			}
			if perconaPrivate.Match(notes) {
				continue
			}
			if day := perconaHeading.FindSubmatch(notes); day != nil {
				p.Date = date(time.DateOnly, string(day[1]))
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// perconaFiles checks the archive against the checksum beside it: Percona
// signs its packages and not its archives, and publishes the checksums
// nowhere else.
func perconaFiles(ctx context.Context, c *Client, l Line, version string) ([]File, error) {
	name := "Percona-Server-" + version + "-Linux.x86_64.glibc2.35-minimal.tar.gz"
	url := "https://downloads.percona.com/downloads/Percona-Server-" + l.Series + "/Percona-Server-" + version + "/binary/tarball/" + name
	list, err := c.get(ctx, url+".sha256sum", system.MaxChecksumsBytes)
	if err != nil {
		return nil, err
	}
	sum, err := system.ChecksumFor(list, name)
	if err != nil {
		return nil, err
	}
	f, err := c.fetch(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	return []File{f}, f.is(sum, url+".sha256sum")
}

var mariadbSigner = signer{
	url:          "https://mariadb.org/mariadb_release_signing_key.pgp",
	fingerprints: []string{"177F4010FE56CA3336300305F1656F24C74CD1D8"},
}

// mariadbList is what MariaDB's downloads have of a series.
type mariadbList struct {
	Releases map[string]struct {
		Date  string `json:"date_of_release"`
		Files []struct {
			Name     string `json:"file_name"`
			Checksum struct {
				SHA256 string `json:"sha256sum"`
			} `json:"checksum"`
			Signature string `json:"signature"`
		} `json:"files"`
	} `json:"releases"`
}

func (c *Client) mariadb(ctx context.Context, l Line) (mariadbList, error) {
	var list mariadbList
	return list, c.list(ctx, "https://downloads.mariadb.org/rest-api/mariadb/"+l.Series+"/", &list)
}

func mariadbReleases(ctx context.Context, c *Client, l Line) ([]Published, error) {
	list, err := c.mariadb(ctx, l)
	if err != nil {
		return nil, err
	}
	var out []Published
	for version, r := range list.Releases {
		out = append(out, Published{Version: version, Date: date(time.DateOnly, r.Date)})
	}
	return out, nil
}

func mariadbFiles(ctx context.Context, c *Client, l Line, version string) ([]File, error) {
	list, err := c.mariadb(ctx, l)
	if err != nil {
		return nil, err
	}
	name := "mariadb-" + version + "-linux-systemd-x86_64.tar.gz"
	for _, f := range list.Releases[version].Files {
		if f.Name != name {
			continue
		}
		keys, err := c.keys(ctx, mariadbSigner)
		if err != nil {
			return nil, err
		}
		got, err := c.fetch(ctx, "https://archive.mariadb.org/mariadb-"+version+"/bintar-linux-systemd-x86_64/"+name, signed(keys, []byte(f.Signature)))
		if err != nil {
			return nil, err
		}
		return []File{got}, got.is(f.Checksum.SHA256, "MariaDB's list of downloads")
	}
	return nil, fmt.Errorf("MariaDB's downloads have no %s: %w", name, errGone)
}

// phpSigners are the keys of the people who make the releases of each line
// of PHP, as https://www.php.net/gpg-keys.php lists them.
var phpSigners = map[string]signer{
	"8.2": phpSigner("1198C0117593497A5EC5C199286AF1F9897469DC", "39B641343D8C104B2B146DC3F9C39DC0B9698544", "E60913E4DF209907D8E30D96659A97C9CF2A795A"),
	"8.3": phpSigner("1198C0117593497A5EC5C199286AF1F9897469DC", "AFD8691FDAEDF03BDF6E460563F15A9B715376CA", "C28D937575603EB4ABB725861C0779DC5C0A9DE4"),
	"8.4": phpSigner("AFD8691FDAEDF03BDF6E460563F15A9B715376CA", "9D7F99A0CB8F05C8A6958D6256A97AF7600A39A6", "0616E93D95AF471243E26761770426E17EBBB3DD"),
	"8.5": phpSigner("1198C0117593497A5EC5C199286AF1F9897469DC", "49D9AF6BC72A80D6691719C8AA23F5BE9C7097D4", "D95C03BC702BE9515344AE3374E44BC9067701A5"),
}

func phpSigner(fingerprints ...string) signer {
	return signer{url: "https://www.php.net/distributions/php-keyring.gpg", fingerprints: fingerprints}
}

// phpList is php.net's list of a line's releases.
type phpList map[string]struct {
	Date   string `json:"date"`
	Source []struct {
		Name   string `json:"filename"`
		SHA256 string `json:"sha256"`
	} `json:"source"`
}

func (c *Client) php(ctx context.Context, l Line) (phpList, error) {
	var list phpList
	return list, c.list(ctx, "https://www.php.net/releases/index.php?json&version="+l.Series+"&max=100", &list)
}

func phpReleases(ctx context.Context, c *Client, l Line) ([]Published, error) {
	list, err := c.php(ctx, l)
	if err != nil {
		return nil, err
	}
	var out []Published
	for version, r := range list {
		out = append(out, Published{Version: version, Date: date("2 Jan 2006", r.Date)})
	}
	return out, nil
}

func phpFiles(ctx context.Context, c *Client, l Line, version string) ([]File, error) {
	signer, ok := phpSigners[l.Series]
	if !ok {
		return nil, fmt.Errorf("no key is pinned for %s", l.Name)
	}
	name := "php-" + version + ".tar.xz"
	url := "https://www.php.net/distributions/" + name
	f, err := c.fetchSigned(ctx, url, url+".asc", signer)
	if err != nil {
		return nil, err
	}
	list, err := c.php(ctx, l)
	if err != nil {
		return nil, err
	}
	for _, s := range list[version].Source {
		if s.Name == name {
			return []File{f}, f.is(s.SHA256, "php.net's list of releases")
		}
	}
	return nil, fmt.Errorf("php.net's list of releases has no %s", name)
}

// nodeKeys are the keys of the people who make Node.js's releases, which
// servers check them with too.
var nodeKeys = web.NodeKeys()

func nodeReleases(ctx context.Context, c *Client, _ Line) ([]Published, error) {
	var list []struct{ Version, Date string }
	if err := c.list(ctx, "https://nodejs.org/dist/index.json", &list); err != nil {
		return nil, err
	}
	var out []Published
	for _, r := range list {
		out = append(out, Published{Version: strings.TrimPrefix(r.Version, "v"), Date: date(time.DateOnly, r.Date)})
	}
	return out, nil
}

// nodeFiles are the sources and the builds for both architectures, all in
// one signed list of checksums.
func nodeFiles(ctx context.Context, c *Client, _ Line, version string) ([]File, error) {
	base := "https://nodejs.org/dist/v" + version + "/"
	list, err := c.signedList(ctx, base+"SHASUMS256.txt", ".sig", nodeKeys)
	if err != nil {
		return nil, err
	}
	name := "node-v" + version
	return c.fetchListed(ctx, base, list, name+".tar.xz", name+"-linux-x64.tar.xz", name+"-linux-arm64.tar.xz")
}

// signedList reads a list of checksums that has its signature beside it, by
// one of the keys.
func (c *Client) signedList(ctx context.Context, url, signature string, keys []byte) ([]byte, error) {
	list, err := c.get(ctx, url, system.MaxChecksumsBytes)
	if err != nil {
		return nil, err
	}
	sig, err := c.get(ctx, url+signature, system.MaxSignatureBytes)
	if err != nil {
		return nil, err
	}
	if err := system.VerifySignature(keys, bytes.NewReader(list), sig); err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	return list, nil
}

// fetchListed downloads files from below an address and checks them against
// a list of checksums, which is signed.
func (c *Client) fetchListed(ctx context.Context, base string, list []byte, names ...string) ([]File, error) {
	var files []File
	for _, name := range names {
		sum, err := system.ChecksumFor(list, name)
		if err != nil {
			return nil, err
		}
		f, err := c.fetch(ctx, base+name, nil)
		if err != nil {
			return nil, err
		}
		if err := f.is(sum, "the signed list of checksums"); err != nil {
			return nil, err
		}
		files = append(files, f)
	}
	return files, nil
}

// pythonSigners are who make the releases of each line of Python, and who
// vouches for them, as https://www.python.org/downloads/metadata/sigstore/
// lists them.
var pythonSigners = map[string]sigstore.Identity{
	"3.10": {Subject: "pablogsal@python.org", Issuer: "https://accounts.google.com"},
	"3.11": {Subject: "pablogsal@python.org", Issuer: "https://accounts.google.com"},
	"3.12": {Subject: "thomas@python.org", Issuer: "https://accounts.google.com"},
	"3.13": {Subject: "thomas@python.org", Issuer: "https://accounts.google.com"},
	"3.14": {Subject: "hugo@python.org", Issuer: "https://github.com/login/oauth"},
	"3.15": {Subject: "hugo@python.org", Issuer: "https://github.com/login/oauth"},
}

const pythonDownloads = "https://www.python.org/api/v2/downloads/"

// pythonRelease is a release in python.org's list.
type pythonRelease struct {
	Name string    `json:"name"`
	Date time.Time `json:"release_date"`
	URI  string    `json:"resource_uri"`
}

func (c *Client) python(ctx context.Context) ([]pythonRelease, error) {
	var list []pythonRelease
	return list, c.list(ctx, pythonDownloads+"release/?version=3&is_published=true&pre_release=false", &list)
}

func pythonReleases(ctx context.Context, c *Client, _ Line) ([]Published, error) {
	list, err := c.python(ctx)
	if err != nil {
		return nil, err
	}
	var out []Published
	for _, r := range list {
		out = append(out, Published{Version: strings.TrimPrefix(r.Name, "Python "), Date: r.Date})
	}
	return out, nil
}

func pythonFiles(ctx context.Context, c *Client, l Line, version string) ([]File, error) {
	identity, ok := pythonSigners[l.Series]
	if !ok {
		return nil, fmt.Errorf("nobody is pinned who signs %s", l.Name)
	}
	list, err := c.python(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(r pythonRelease) bool { return r.Name == "Python "+version })
	if i < 0 {
		return nil, fmt.Errorf("python.org's list has no Python %s: %w", version, errGone)
	}
	parts := strings.Split(strings.Trim(list[i].URI, "/"), "/")
	id, err := strconv.Atoi(parts[len(parts)-1])
	if err != nil {
		return nil, fmt.Errorf("python.org's list has no number for Python %s", version)
	}
	var files []struct {
		URL    string `json:"url"`
		SHA256 string `json:"sha256_sum"`
		Bundle string `json:"sigstore_bundle_file"`
	}
	if err := c.list(ctx, pythonDownloads+"release_file/?release="+strconv.Itoa(id), &files); err != nil {
		return nil, err
	}
	url := "https://www.python.org/ftp/python/" + version + "/Python-" + version + ".tar.xz"
	for _, file := range files {
		if file.URL != url {
			continue
		}
		if file.Bundle == "" {
			return nil, fmt.Errorf("python.org has no signature of %s", url)
		}
		bundle, err := c.get(ctx, file.Bundle, system.MaxChecksumsBytes)
		if err != nil {
			return nil, err
		}
		root, err := c.trusted(ctx)
		if err != nil {
			return nil, err
		}
		f, err := c.fetch(ctx, url, nil)
		if err != nil {
			return nil, err
		}
		digest, _ := hex.DecodeString(f.SHA256)
		if _, err := sigstore.Verify(root, bundle, digest, identity); err != nil {
			return nil, fmt.Errorf("%s: the signature isn't good: %w", url, err)
		}
		return []File{f}, f.is(file.SHA256, "python.org's list")
	}
	return nil, fmt.Errorf("python.org's list has no %s: %w", url, errGone)
}

// rubyRelease is a release in the data of Ruby's website, which is kept on
// GitHub, apart from where the releases are downloaded.
type rubyRelease struct {
	Version string            `yaml:"version"`
	Date    string            `yaml:"date"`
	SHA256  map[string]string `yaml:"sha256"`
}

func (c *Client) ruby(ctx context.Context) ([]rubyRelease, error) {
	const url = "https://raw.githubusercontent.com/ruby/www.ruby-lang.org/master/_data/releases.yml"
	data, err := c.get(ctx, url, maxList)
	if err != nil {
		return nil, err
	}
	var list []rubyRelease
	if err := yaml.Unmarshal(data, &list); err != nil {
		return nil, fmt.Errorf("%s: %w", url, err)
	}
	return list, nil
}

func rubyReleases(ctx context.Context, c *Client, _ Line) ([]Published, error) {
	list, err := c.ruby(ctx)
	if err != nil {
		return nil, err
	}
	var out []Published
	for _, r := range list {
		out = append(out, Published{Version: r.Version, Date: date(time.DateOnly, r.Date)})
	}
	return out, nil
}

// rubyFiles checks the sources against the checksum on Ruby's website and
// the one where they are downloaded: Ruby signs neither.
func rubyFiles(ctx context.Context, c *Client, l Line, version string) ([]File, error) {
	list, err := c.ruby(ctx)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(r rubyRelease) bool { return r.Version == version })
	if i < 0 || list[i].SHA256["gz"] == "" {
		return nil, fmt.Errorf("the website of Ruby has no checksum of Ruby %s", version)
	}
	url := "https://cache.ruby-lang.org/pub/ruby/" + l.Series + "/ruby-" + version + ".tar.gz"
	f, err := c.fetch(ctx, url, nil)
	if err != nil {
		return nil, err
	}
	if err := f.is(list[i].SHA256["gz"], "Ruby's website"); err != nil {
		return nil, err
	}
	index, err := c.get(ctx, "https://cache.ruby-lang.org/pub/ruby/index.txt", maxList)
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(index)) {
		if fields := strings.Split(strings.TrimSpace(line), "\t"); len(fields) > 3 && fields[1] == url {
			return []File{f}, f.is(fields[3], "the index of Ruby's downloads")
		}
	}
	return nil, fmt.Errorf("the index of Ruby's downloads has no %s", url)
}

var bunSigner = signer{
	url:          "https://keys.openpgp.org/vks/v1/by-fingerprint/F3DCC08A8572C0749B3E18888EAB4D40A7B22B59",
	fingerprints: []string{"F3DCC08A8572C0749B3E18888EAB4D40A7B22B59"},
}

// bunFiles checks the builds against Bun's list of checksums, which holds
// its signature itself.
func bunFiles(ctx context.Context, c *Client, _ Line, version string) ([]File, error) {
	base := "https://github.com/oven-sh/bun/releases/download/bun-v" + version + "/"
	keys, err := c.keys(ctx, bunSigner)
	if err != nil {
		return nil, err
	}
	data, err := c.get(ctx, base+"SHASUMS256.txt.asc", system.MaxChecksumsBytes)
	if err != nil {
		return nil, err
	}
	list, err := clearsigned(keys, data)
	if err != nil {
		return nil, fmt.Errorf("%sSHASUMS256.txt.asc: %w", base, err)
	}
	return c.fetchListed(ctx, base, list, "bun-linux-x64.zip", "bun-linux-aarch64.zip")
}

// clearsigned returns what is signed of a text that holds its signature.
func clearsigned(keys openpgp.EntityList, data []byte) ([]byte, error) {
	block, _ := clearsign.Decode(data)
	if block == nil {
		return nil, errors.New("it isn't signed")
	}
	sig, err := io.ReadAll(block.ArmoredSignature.Body)
	if err != nil {
		return nil, err
	}
	// Plaintext is the same text with other line ends than those that were
	// signed, and holds nothing from outside the signature.
	return block.Plaintext, signed(keys, sig)(strings.NewReader(string(block.Bytes)))
}

// attached returns what finds the files a project attaches to its releases
// on GitHub, whose tags are a prefix and the version, as %s is in a file's
// name. It checks them against what GitHub made of them when they came in,
// which is all there is to check the files of a project with that signs
// none.
func attached(project, prefix string, names ...string) func(context.Context, *Client, Line, string) ([]File, error) {
	return func(ctx context.Context, c *Client, _ Line, version string) ([]File, error) {
		var files []File
		for _, name := range names {
			url, sum, err := c.fromGitHub(ctx, project, prefix+version, strings.ReplaceAll(name, "%s", version))
			if err != nil {
				return nil, err
			}
			f, err := c.fetch(ctx, url, nil)
			if err != nil {
				return nil, err
			}
			if err := f.is(sum, "GitHub"); err != nil {
				return nil, err
			}
			files = append(files, f)
		}
		return files, nil
	}
}

// The workflows that build the releases of some projects, which GitHub
// attests.
var (
	uvBuilder = sigstore.Identity{
		Subject: "https://github.com/astral-sh/uv/.github/workflows/release.yml@refs/heads/main",
		Issuer:  "https://token.actions.githubusercontent.com",
	}
	llamaBuilder = sigstore.Identity{
		Subject: "https://github.com/ggml-org/llama.cpp/.github/workflows/release-publish.yml@refs/heads/master",
		Issuer:  "https://token.actions.githubusercontent.com",
	}
)

// attested returns what finds the files of releases that a project's own
// workflow builds, whose tags are the versions, as %s is in a file's name.
func attested(project string, builder sigstore.Identity, names ...string) func(context.Context, *Client, Line, string) ([]File, error) {
	return func(ctx context.Context, c *Client, _ Line, version string) ([]File, error) {
		var files []File
		for _, name := range names {
			name = strings.ReplaceAll(name, "%s", version)
			f, err := c.fetch(ctx, "https://github.com/"+project+"/releases/download/"+version+"/"+name, nil)
			if err != nil {
				return nil, err
			}
			if err := c.built(ctx, f, project, name, builder); err != nil {
				return nil, err
			}
			files = append(files, f)
		}
		return files, nil
	}
}

// built makes sure a workflow of a project on GitHub built a file, by the
// attestations GitHub has of it.
func (c *Client) built(ctx context.Context, f File, project, name string, builder sigstore.Identity) error {
	root, err := c.trusted(ctx)
	if err != nil {
		return err
	}
	var list struct {
		Attestations []struct {
			Bundle json.RawMessage `json:"bundle"`
		} `json:"attestations"`
	}
	if err := c.list(ctx, "https://api.github.com/repos/"+project+"/attestations/sha256:"+f.SHA256, &list); err != nil {
		return fmt.Errorf("finding what says who built %s: %w", f.URL, err)
	}
	digest, _ := hex.DecodeString(f.SHA256)
	err = errors.New("there is no attestation")
	for _, a := range list.Attestations {
		_, bad := sigstore.VerifyAttestation(root, a.Bundle, sigstore.Provenance, name, digest, builder)
		if bad == nil {
			return nil
		}
		err = errors.Join(err, bad)
	}
	return fmt.Errorf("nothing says that the project's own workflow built %s: %w", f.URL, err)
}

var composerSigner = signer{
	url:          "https://keys.openpgp.org/vks/v1/by-fingerprint/161DFBE342889F01DDAC4E61CBB3D576F2A0946F",
	fingerprints: []string{"161DFBE342889F01DDAC4E61CBB3D576F2A0946F"},
}

func composerFiles(ctx context.Context, c *Client, _ Line, version string) ([]File, error) {
	url := "https://getcomposer.org/download/" + version + "/composer.phar"
	f, err := c.fetchSigned(ctx, url, url+".asc", composerSigner)
	if err != nil {
		return nil, err
	}
	_, sum, err := c.fromGitHub(ctx, "composer/composer", version, "composer.phar")
	if err != nil {
		return nil, err
	}
	return []File{f}, f.is(sum, "GitHub")
}

var wpcliSigner = signer{
	url:          "https://raw.githubusercontent.com/wp-cli/builds/gh-pages/wp-cli.pgp",
	fingerprints: []string{"63AF7AA15067C05616FDDD88A3A2E8F226F0BC06"},
}

func wpcliFiles(ctx context.Context, c *Client, _ Line, version string) ([]File, error) {
	url := "https://github.com/wp-cli/wp-cli/releases/download/v" + version + "/wp-cli-" + version + ".phar"
	f, err := c.fetchSigned(ctx, url, url+".asc", wpcliSigner)
	if err != nil {
		return nil, err
	}
	return []File{f}, nil
}

// resticKey is the key restic's releases are signed with, which servers
// check them with too.
var resticKey = backups.ResticKey()

func resticFiles(ctx context.Context, c *Client, _ Line, version string) ([]File, error) {
	base := "https://github.com/restic/restic/releases/download/v" + version + "/"
	list, err := c.signedList(ctx, base+"SHA256SUMS", ".asc", resticKey)
	if err != nil {
		return nil, err
	}
	name := "restic_" + version + "_linux_"
	return c.fetchListed(ctx, base, list, name+"amd64.bz2", name+"arm64.bz2")
}

const llamaProject = "ggml-org/llama.cpp"

// llamaReleases lists the builds llama.cpp's project picked for its
// releases. It makes several builds a day, each with a release on GitHub
// that counts as a preview, and every other week or so it makes a release
// with a version of its own, which holds nothing but the name of a build.
func llamaReleases(ctx context.Context, c *Client, l Line) ([]Published, error) {
	tags, err := c.tags(ctx, llamaProject, "v")
	if err != nil {
		return nil, err
	}
	var out []Published
	for _, version := range slices.SortedFunc(maps.Keys(tags), func(a, b string) int { return Compare(b, a) }) {
		var r githubRelease
		err := c.list(ctx, "https://api.github.com/repos/"+llamaProject+"/releases/tags/v"+version, &r)
		if errors.Is(err, errGone) {
			// It's a tag alone.
			continue
		}
		if err != nil {
			return nil, err
		}
		if r.Draft || r.Prerelease {
			continue
		}
		build := ""
		for _, a := range r.Assets {
			if a.Name == "nightly-tag.txt" {
				name, err := c.get(ctx, a.URL, 1<<10)
				if err != nil {
					return nil, err
				}
				build = strings.TrimSpace(string(name))
			}
		}
		if !released.MatchString(build) {
			return nil, fmt.Errorf("release %s of llama.cpp doesn't say which build it is, but %q", version, build)
		}
		out = append(out, Published{Version: build, Date: r.Date})
		if Compare(build, l.Pinned) <= 0 {
			break
		}
	}
	return out, nil
}

// githubTag is a tag of a project on GitHub, at a commit or, with a
// message, at an object of its own.
type githubTag struct {
	Ref    string `json:"ref"`
	Object struct {
		Type string `json:"type"`
		SHA  string `json:"sha"`
	} `json:"object"`
}

// tags lists a project's tags that are a prefix and a version, by the
// versions.
func (c *Client) tags(ctx context.Context, project, prefix string) (map[string]githubTag, error) {
	var all []githubTag
	if err := c.list(ctx, "https://api.github.com/repos/"+project+"/git/matching-refs/tags/"+prefix, &all); err != nil {
		return nil, err
	}
	out := map[string]githubTag{}
	for _, t := range all {
		if version, ok := strings.CutPrefix(t.Ref, "refs/tags/"+prefix); ok && released.MatchString(version) {
			out[version] = t
		}
	}
	return out, nil
}

// wsdd's project releases its one file by a tag, which its author signs,
// and attaches nothing to it.
const wsddProject = "christgau/wsdd"

// The author's key on GitHub is as it was in 2022, and its signing key
// expired there in May 2024. The author extended it in June 2024 and put
// that on keys.openpgp.org, which tags since then need to be good with.
var wsddSigner = signer{
	url:          "https://keys.openpgp.org/vks/v1/by-fingerprint/55147D9E2AD7D45CC252F1C530462C9368BAB499",
	fingerprints: []string{"55147D9E2AD7D45CC252F1C530462C9368BAB499"},
}

func wsddReleases(ctx context.Context, c *Client, l Line) ([]Published, error) {
	tags, err := c.tags(ctx, wsddProject, "v")
	if err != nil {
		return nil, err
	}
	var out []Published
	for version := range tags {
		p := Published{Version: version}
		if Compare(version, l.Pinned) > 0 {
			if _, p.Date, err = c.signedTag(ctx, wsddProject, "v", version, wsddSigner); err != nil {
				return nil, err
			}
		}
		out = append(out, p)
	}
	return out, nil
}

func wsddFiles(ctx context.Context, c *Client, _ Line, version string) ([]File, error) {
	commit, _, err := c.signedTag(ctx, wsddProject, "v", version, wsddSigner)
	if err != nil {
		return nil, err
	}
	all, err := c.tree(ctx, wsddProject, commit)
	if err != nil {
		return nil, err
	}
	const name = "src/wsdd.py"
	f, err := c.fetch(ctx, "https://raw.githubusercontent.com/"+wsddProject+"/"+commit+"/"+name, func(file io.Reader) error {
		data, err := io.ReadAll(io.LimitReader(file, maxList))
		if err == nil && blob(data) != all.files[name] {
			err = fmt.Errorf("it isn't what the project has at %s", commit)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return []File{f}, nil
}

// tagText is how the text of a signed tag starts: the commit it is at, its
// name, and who made it and when.
var tagText = regexp.MustCompile(`^object ([0-9a-f]{40})\ntype commit\ntag (\S+)\ntagger [^\n]* ([0-9]+) [+-][0-9]{4}\n`)

// signedTag returns the commit a signed tag is at, and when it was made. All
// of that is in the text that is signed.
func (c *Client) signedTag(ctx context.Context, project, prefix, version string, s signer) (commit string, made time.Time, err error) {
	tags, err := c.tags(ctx, project, prefix)
	if err != nil {
		return "", time.Time{}, err
	}
	name := prefix + version
	at, ok := tags[version]
	if !ok {
		return "", time.Time{}, fmt.Errorf("github.com/%s has no tag %s: %w", project, name, errGone)
	}
	if at.Object.Type != "tag" {
		return "", time.Time{}, fmt.Errorf("the tag %s of github.com/%s isn't signed", name, project)
	}
	var tag struct {
		Verification struct {
			Payload   string `json:"payload"`
			Signature string `json:"signature"`
		} `json:"verification"`
	}
	if err := c.list(ctx, "https://api.github.com/repos/"+project+"/git/tags/"+at.Object.SHA, &tag); err != nil {
		return "", time.Time{}, err
	}
	keys, err := c.keys(ctx, s)
	if err != nil {
		return "", time.Time{}, err
	}
	if err := signed(keys, []byte(tag.Verification.Signature))(strings.NewReader(tag.Verification.Payload)); err != nil {
		return "", time.Time{}, fmt.Errorf("the tag %s of github.com/%s: %w", name, project, err)
	}
	text := tagText.FindStringSubmatch(tag.Verification.Payload)
	if text == nil || text[2] != name {
		return "", time.Time{}, fmt.Errorf("what is signed as the tag %s of github.com/%s is another one", name, project)
	}
	seconds, err := strconv.ParseInt(text[3], 10, 64)
	return text[1], time.Unix(seconds, 0), err
}
