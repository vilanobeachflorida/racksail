package vendors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/clearsign"
	"github.com/ProtonMail/go-crypto/openpgp/packet"

	"github.com/vilanobeachflorida/racksail/internal/modules"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore"
	"github.com/vilanobeachflorida/racksail/internal/updates/sigstore/sigstoretest"
	"github.com/vilanobeachflorida/racksail/modules/builder"
	"github.com/vilanobeachflorida/racksail/modules/databases"
	"github.com/vilanobeachflorida/racksail/modules/web"
)

// root is the repository, whose tables the tests read.
const root = "../../.."

// internet is what the vendors have at each address, and nothing else.
type internet struct {
	files map[string][]byte
	// asked are the addresses, in order.
	asked []string
	// answer, if it isn't nil, answers before the files do.
	answer func(*http.Request) *http.Response
}

func (n *internet) RoundTrip(req *http.Request) (*http.Response, error) {
	url := req.URL.String()
	n.asked = append(n.asked, url)
	if n.answer != nil {
		if resp := n.answer(req); resp != nil {
			resp.Request = req
			return resp, nil
		}
	}
	data, ok := n.files[url]
	if !ok {
		return answer(req, http.StatusNotFound, nil), nil
	}
	return answer(req, http.StatusOK, data), nil
}

func answer(req *http.Request, code int, body []byte) *http.Response {
	return &http.Response{
		StatusCode: code, Status: fmt.Sprintf("%d %s", code, http.StatusText(code)), Header: http.Header{},
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: req,
	}
}

func (n *internet) client() *Client {
	c := NewClient("")
	c.http.Transport = n
	c.pause = func(context.Context, time.Duration) error { return nil }
	return c
}

// vendor signs the way all of them do, each with keys of its own.
type vendor struct {
	key      *openpgp.Entity
	sigstore *sigstoretest.Sigstore
}

func newVendor(t *testing.T) *vendor {
	t.Helper()
	key, err := openpgp.NewEntity("Vendor", "", "releases@example.com", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	return &vendor{key: key, sigstore: sigstoretest.New()}
}

// public is the vendor's key as it is published.
func (v *vendor) public(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	w, err := armor.Encode(&b, openpgp.PublicKeyType, nil)
	if err == nil {
		err = errors.Join(v.key.Serialize(w), w.Close())
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (v *vendor) fingerprint() string { return fmt.Sprintf("%X", v.key.PrimaryKey.Fingerprint) }

// sign signs a file apart from it.
func (v *vendor) sign(t *testing.T, file []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&b, v.key, bytes.NewReader(file), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// trust pins the vendor's keys in place of the real ones.
func trust(t *testing.T, c *Client, v *vendor) {
	t.Helper()
	old := []any{mysqlSigner, mariadbSigner, phpSigners, nodeKeys, bunSigner, composerSigner, wpcliSigner}
	t.Cleanup(func() {
		mysqlSigner, mariadbSigner, phpSigners = old[0].(signer), old[1].(signer), old[2].(map[string]signer)
		nodeKeys, bunSigner, composerSigner, wpcliSigner = old[3].([]byte), old[4].(signer), old[5].(signer), old[6].(signer)
	})
	for _, s := range []*signer{&mysqlSigner, &mariadbSigner, &bunSigner, &composerSigner, &wpcliSigner} {
		s.fingerprints = []string{v.fingerprint()}
	}
	phpSigners = map[string]signer{}
	for series := range old[2].(map[string]signer) {
		phpSigners[series] = phpSigner("0000000000000000000000000000000000000000", v.fingerprint())
	}
	nodeKeys = v.public(t)
	root, err := sigstore.ParseTrustedRoot(v.sigstore.TrustedRoot())
	if err != nil {
		t.Fatal(err)
	}
	c.root = root
}

func sum(data []byte) string {
	s := sha256.Sum256(data)
	return hex.EncodeToString(s[:])
}

func toJSON(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return data
}

// archive is what a file holds here: nothing but its address.
func archive(url string) []byte { return []byte("the file at " + url) }

type object = map[string]any

// publish puts a release of a line on the internet, with all its vendor has
// about it.
func (v *vendor) publish(t *testing.T, n *internet, l Line, version string) {
	t.Helper()
	// file adds a file, and signed one that has its signature beside it.
	file := func(url string) []byte {
		n.files[url] = archive(url)
		return n.files[url]
	}
	signed := func(url string) []byte {
		data := file(url)
		n.files[url+".asc"] = v.sign(t, data)
		return data
	}
	onGitHub := func(project, tag string, assets ...object) {
		n.files["https://api.github.com/repos/"+project+"/releases/tags/"+tag] = toJSON(object{"tag_name": tag, "assets": assets})
	}
	for _, s := range []signer{mysqlSigner, mariadbSigner, bunSigner, composerSigner, wpcliSigner, phpSigner()} {
		n.files[s.url] = v.public(t)
	}
	switch l.product.id {
	case "mysql":
		// Oracle doesn't make the minimal builds for every release, so it's
		// those servers download now.
		for _, d := range databases.Downloads() {
			if d.SHA256 == "" && d.Size > 0 && strings.Contains(d.URL, "/mysql-"+version+"-linux-") {
				signed(d.URL)
			}
		}
	case "percona-server":
		name := "Percona-Server-" + version + "-Linux.x86_64.glibc2.35-minimal.tar.gz"
		url := "https://downloads.percona.com/downloads/Percona-Server-" + l.Series + "/Percona-Server-" + version + "/binary/tarball/" + name
		n.files[url+".sha256sum"] = []byte(sum(file(url)) + "  " + name + "\n")
	case "mariadb":
		name := "mariadb-" + version + "-linux-systemd-x86_64.tar.gz"
		data := file("https://archive.mariadb.org/mariadb-" + version + "/bintar-linux-systemd-x86_64/" + name)
		n.files["https://downloads.mariadb.org/rest-api/mariadb/"+l.Series+"/"] = toJSON(object{"releases": object{version: object{"files": []object{
			{"file_name": "mariadb-" + version + ".tar.gz", "checksum": object{"sha256sum": sum([]byte("sources"))}},
			{"file_name": name, "checksum": object{"sha256sum": sum(data)}, "signature": string(v.sign(t, data))},
		}}}})
	case "php":
		name := "php-" + version + ".tar.xz"
		data := signed("https://www.php.net/distributions/" + name)
		n.files["https://www.php.net/releases/index.php?json&version="+l.Series+"&max=100"] = toJSON(object{version: object{"source": []object{
			{"filename": "php-" + version + ".tar.gz", "sha256": sum([]byte("another"))}, {"filename": name, "sha256": sum(data)},
		}}})
	case "node":
		base := "https://nodejs.org/dist/v" + version + "/"
		var list strings.Builder
		for _, name := range []string{"-linux-arm64.tar.xz", "-linux-x64.tar.xz", ".tar.xz"} {
			name = "node-v" + version + name
			fmt.Fprintf(&list, "%s  %s\n", sum(file(base+name)), name)
		}
		n.files[base+"SHASUMS256.txt"] = []byte(list.String())
		n.files[base+"SHASUMS256.txt.sig"] = v.sign(t, []byte(list.String()))
	case "python":
		url := "https://www.python.org/ftp/python/" + version + "/Python-" + version + ".tar.xz"
		data := file(url)
		n.files[pythonDownloads+"release/?version=3&is_published=true&pre_release=false"] = toJSON([]object{
			{"name": "Python 3.9.9", "release_date": "2021-11-15T21:41:58Z", "resource_uri": pythonDownloads + "release/669/"},
			{"name": "Python " + version, "release_date": "2026-12-08T15:41:00Z", "resource_uri": pythonDownloads + "release/1234/"},
		})
		n.files[pythonDownloads+"release_file/?release=1234"] = toJSON([]object{
			{"url": strings.TrimSuffix(url, ".tar.xz") + ".tgz", "sha256_sum": sum([]byte("another"))},
			{"url": url, "sha256_sum": sum(data), "sigstore_bundle_file": url + ".sigstore"},
		})
		who := pythonSigners[l.Series]
		n.files[url+".sigstore"] = v.sigstore.Sign(data, who.Subject, who.Issuer, sigstoretest.Options{})
	case "ruby":
		url := "https://cache.ruby-lang.org/pub/ruby/" + l.Series + "/ruby-" + version + ".tar.gz"
		data := file(url)
		n.files["https://cache.ruby-lang.org/pub/ruby/index.txt"] = []byte("name\turl\tsha1\tsha256\tsha512\nruby-" + version + "\t" + url + "\tshort\t" + sum(data) + "\tlong\n")
		n.files["https://raw.githubusercontent.com/ruby/www.ruby-lang.org/master/_data/releases.yml"] = []byte(
			"# The releases.\n\n- version: " + version + "\n  date: 2026-11-18\n  sha256:\n    gz:  " + sum(data) + "\n    xz:  " + sum([]byte("another")) + "\n")
	case "bun":
		base := "https://github.com/oven-sh/bun/releases/download/bun-v" + version + "/"
		list := ""
		for _, name := range []string{"bun-linux-aarch64.zip", "bun-linux-x64.zip", "bun-linux-x64-baseline.zip"} {
			list += sum(file(base+name)) + "  " + name + "\n"
		}
		var b bytes.Buffer
		w, err := clearsign.Encode(&b, v.key.PrivateKey, nil)
		if err == nil {
			_, err = io.WriteString(w, list)
		}
		if err = errors.Join(err, w.Close()); err != nil {
			t.Fatal(err)
		}
		n.files[base+"SHASUMS256.txt.asc"] = b.Bytes()
	case "deno":
		var assets []object
		for _, arch := range []string{"x86_64", "aarch64"} {
			name := "deno-" + arch + "-unknown-linux-gnu.zip"
			url := "https://github.com/denoland/deno/releases/download/v" + version + "/" + name
			assets = append(assets, object{"name": name, "browser_download_url": url, "digest": "sha256:" + sum(file(url))})
		}
		onGitHub("denoland/deno", "v"+version, assets...)
	case "uv":
		for _, arch := range []string{"x86_64", "aarch64"} {
			name := "uv-" + arch + "-unknown-linux-gnu.tar.gz"
			data := file("https://github.com/astral-sh/uv/releases/download/" + version + "/" + name)
			bundle := v.sigstore.Attest(sigstoretest.Provenance(name, data), uvBuilder.Subject, uvBuilder.Issuer, sigstoretest.Options{})
			// GitHub says something of its own about every release, first.
			n.files["https://api.github.com/repos/astral-sh/uv/attestations/sha256:"+sum(data)] = toJSON(object{"attestations": []object{
				{"bundle": object{"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json"}}, {"bundle": json.RawMessage(bundle)},
			}})
		}
	case "composer":
		data := signed("https://getcomposer.org/download/" + version + "/composer.phar")
		onGitHub("composer/composer", version, object{"name": "composer.phar", "browser_download_url": "https://github.com/", "digest": "sha256:" + sum(data)})
	case "wp-cli":
		signed("https://github.com/wp-cli/wp-cli/releases/download/v" + version + "/wp-cli-" + version + ".phar")
	default:
		t.Fatalf("nobody publishes %s here", l.product.id)
	}
}

// current returns the first line of each product that still gets releases,
// as the tables have it.
func current(t *testing.T) []Line {
	t.Helper()
	lines, err := Lines(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []Line
	for i := range products {
		j := slices.IndexFunc(lines, func(l Line) bool { return l.product == &products[i] && !l.Ended })
		if j < 0 {
			t.Fatalf("the tables have no line of %s", products[i].name)
		}
		out = append(out, lines[j])
	}
	return out
}

// TestTheTablesHaveLines reads the modules' tables as they are.
func TestTheTablesHaveLines(t *testing.T) {
	lines, err := Lines(root)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]Line{}
	for _, l := range lines {
		if _, ok := ids[l.ID]; ok {
			t.Errorf("two lines are called %s", l.ID)
		}
		ids[l.ID] = l
		if !released.MatchString(l.Pinned) || !l.has(l.Pinned) {
			t.Errorf("%s has the release %q", l.ID, l.Pinned)
		}
	}
	for id, name := range map[string]string{
		"mysql-8.4": "MySQL 8.4", "percona-server-8.0": "Percona Server 8.0", "mariadb-10.11": "MariaDB 10.11", "php-8.4": "PHP 8.4",
		"node-24": "Node.js 24", "python-3.14": "Python 3.14", "ruby-4.0": "Ruby 4.0", "bun-1": "Bun", "deno-2": "Deno",
		"composer-2.2": "Composer 2.2", "wp-cli-2": "WP-CLI",
	} {
		if ids[id].Name != name {
			t.Errorf("%s is %q, not %q", id, ids[id].Name, name)
		}
	}
	for id, ended := range map[string]bool{"php-8.1": true, "node-18": true, "python-3.9": true, "ruby-3.2": true, "php-8.5": false, "node-26": false} {
		if l, ok := ids[id]; !ok || l.Ended != ended {
			t.Errorf("%s: there %t, ended %t", id, ok, l.Ended)
		}
	}
}

// TestSignersArePinned makes sure that no line is left without someone to
// sign it when one is added to the tables.
func TestSignersArePinned(t *testing.T) {
	lines, err := Lines(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if l.Ended {
			continue
		}
		switch l.product.id {
		case "php":
			if len(phpSigners[l.Series].fingerprints) == 0 {
				t.Errorf("phpSigners has nobody who signs %s", l.Name)
			}
		case "python":
			if pythonSigners[l.Series].Subject == "" {
				t.Errorf("pythonSigners has nobody who signs %s", l.Name)
			}
		}
	}
	for _, s := range []signer{mysqlSigner, mariadbSigner, bunSigner, composerSigner, wpcliSigner} {
		if !strings.HasPrefix(s.url, "https://") || len(s.fingerprints) != 1 || len(s.fingerprints[0]) != 40 {
			t.Errorf("a key is pinned as %+v", s)
		}
	}
}

// TestCheckTakesWhatModulesDownload checks the release of every product that
// is pinned now, so that the files checked are those servers download.
func TestCheckTakesWhatModulesDownload(t *testing.T) {
	downloads := map[string]bool{}
	for _, list := range [][]modules.Download{builder.Downloads(), databases.Downloads(), web.Downloads()} {
		for _, d := range list {
			downloads[d.URL] = true
		}
	}
	v := newVendor(t)
	for _, l := range current(t) {
		t.Run(l.product.id, func(t *testing.T) {
			n := &internet{files: map[string][]byte{}}
			c := n.client()
			trust(t, c, v)
			v.publish(t, n, l, l.Pinned)
			r, err := c.Check(context.Background(), l, l.Pinned)
			if err != nil {
				t.Fatal(err)
			}
			if r.Line != l.ID || r.Version != l.Pinned || len(r.Files) == 0 {
				t.Errorf("the release is %+v", r)
			}
			for _, f := range r.Files {
				if !downloads[f.URL] {
					t.Errorf("no module downloads %s", f.URL)
				}
				if data := archive(f.URL); f.SHA256 != sum(data) || f.Size != int64(len(data)) {
					t.Errorf("%s has the checksum %s and %d bytes", f.URL, f.SHA256, f.Size)
				}
			}
		})
	}
}

// TestCheckRefuses has the vendors' sites serve what their vendors didn't
// release.
func TestCheckRefuses(t *testing.T) {
	v, other := newVendor(t), newVendor(t)
	// refused publishes a release, has change do something to what is there,
	// and expects it to be noticed.
	refused := func(t *testing.T, l Line, what string, change func(n *internet, files []File)) {
		t.Helper()
		n := &internet{files: map[string][]byte{}}
		c := n.client()
		trust(t, c, v)
		v.publish(t, n, l, l.Pinned)
		good, err := c.Check(context.Background(), l, l.Pinned)
		if err != nil {
			t.Fatal(err)
		}
		change(n, good.Files)
		again := n.client()
		again.root = c.root
		if r, err := again.Check(context.Background(), l, l.Pinned); err == nil {
			t.Errorf("%s: %s is taken: %+v", l.product.id, what, r)
		}
	}
	// Those that sign nothing their releases could be checked with.
	unsigned := []string{"percona-server", "ruby", "deno"}
	for _, l := range current(t) {
		t.Run(l.product.id, func(t *testing.T) {
			refused(t, l, "another file", func(n *internet, files []File) {
				f := files[len(files)-1]
				n.files[f.URL] = append(n.files[f.URL], "!"...)
			})
			refused(t, l, "a release without its file", func(n *internet, files []File) { delete(n.files, files[0].URL) })
			if !slices.Contains(unsigned, l.product.id) {
				refused(t, l, "a release someone else signed", func(n *internet, files []File) {
					clear(n.files)
					other.publish(t, n, l, l.Pinned)
				})
			}
		})
	}

	// Who changes a file where it is downloaded can change the checksum
	// beside it, but not the one elsewhere.
	for _, l := range current(t) {
		switch l.product.id {
		case "ruby":
			refused(t, l, "a file changed with the index beside it", func(n *internet, files []File) {
				old := sum(n.files[files[0].URL])
				n.files[files[0].URL] = []byte("something else")
				index := "https://cache.ruby-lang.org/pub/ruby/index.txt"
				n.files[index] = bytes.ReplaceAll(n.files[index], []byte(old), []byte(sum([]byte("something else"))))
			})
		case "python":
			refused(t, l, "a signature by someone else the same log vouches for", func(n *internet, files []File) {
				url := files[0].URL
				n.files[url+".sigstore"] = v.sigstore.Sign(n.files[url], "someone@example.com", pythonSigners[l.Series].Issuer, sigstoretest.Options{})
			})
		case "uv":
			refused(t, l, "a build of another project", func(n *internet, files []File) {
				f := files[0]
				name := f.URL[strings.LastIndex(f.URL, "/")+1:]
				bundle := v.sigstore.Attest(sigstoretest.Provenance(name, n.files[f.URL]), strings.Replace(uvBuilder.Subject, "astral-sh", "someone", 1), uvBuilder.Issuer, sigstoretest.Options{})
				n.files["https://api.github.com/repos/astral-sh/uv/attestations/sha256:"+f.SHA256] = toJSON(object{"attestations": []object{{"bundle": json.RawMessage(bundle)}}})
			})
		case "bun":
			refused(t, l, "a list with more after what is signed", func(n *internet, files []File) {
				list := strings.TrimSuffix(files[0].URL, "bun-linux-x64.zip") + "SHASUMS256.txt.asc"
				changed := []byte("something else")
				n.files[files[0].URL] = changed
				n.files[list] = append([]byte(sum(changed)+"  bun-linux-x64.zip\n"), n.files[list]...)
			})
		}
	}
}

// TestMySQLsArchives finds a release Oracle moved, and one with builds
// without debugging symbols for both architectures.
func TestMySQLsArchives(t *testing.T) {
	v := newVendor(t)
	l := Line{ID: "mysql-8.4", Name: "MySQL 8.4", Series: "8.4", Pinned: "8.4.13", product: &products[0]}
	n := &internet{files: map[string][]byte{mysqlSigner.url: v.public(t)}}
	c := n.client()
	trust(t, c, v)
	for _, name := range []string{"x86_64", "aarch64", "aarch64-minimal"} {
		url := "https://cdn.mysql.com/archives/mysql-8.4/mysql-8.4.14-linux-glibc2.28-" + name + ".tar.xz"
		n.files[url] = archive(url)
		n.files[url+".asc"] = v.sign(t, n.files[url])
	}
	r, err := c.Check(context.Background(), l, "8.4.14")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range r.Files {
		got = append(got, f.URL[strings.LastIndex(f.URL, "/")+1:])
	}
	if want := []string{"mysql-8.4.14-linux-glibc2.28-x86_64.tar.xz", "mysql-8.4.14-linux-glibc2.28-aarch64-minimal.tar.xz"}; !slices.Equal(got, want) {
		t.Errorf("the files are %q", got)
	}
	if _, err := c.Check(context.Background(), l, "8.4.15"); !errors.Is(err, errGone) {
		t.Errorf("a release without files: %v", err)
	}
}

// TestNewer reads the vendors' lists in their own forms.
func TestNewer(t *testing.T) {
	const gh = "https://api.github.com/repos/"
	release := func(tag, date string, more object) object {
		out := object{"tag_name": tag, "published_at": date}
		for k, v := range more {
			out[k] = v
		}
		return out
	}
	tests := []struct {
		product, series, pinned string
		files                   map[string]string
		want                    []string
	}{
		{"mysql", "8.4", "8.4.12", map[string]string{"https://dev.mysql.com/doc/relnotes/mysql/8.4/en/": `
<a href="news-8-4-14.html">Changes in MySQL 8.4.14 (Not yet released, LTS Release)</a>
<a href="news-8-4-13-1.html">Changes in MySQL 8.4.13.1 (2026-11-24, LTS Release)</a> <a href="news-8-4-13-1.html">Changes in MySQL 8.4.13.1 (2026-11-24, LTS Release)</a>
<a href="news-8-4-13.html">Changes in MySQL&nbsp;8.4.13
 (2026-10-21, LTS Release)</a>
<a href="news-8-4-12.html">Changes in MySQL 8.4.12 (2026-07-22, LTS Release)</a>
<a href="news-8-3-0.html">Changes in MySQL 8.3.0 (2024-01-16, Innovation Release)</a>`,
		}, []string{"8.4.13.1 2026-11-24", "8.4.13 2026-10-21"}},
		{"percona-server", "8.0", "8.0.45-36", map[string]string{
			"https://docs.percona.com/percona-server/8.0/sitemap.xml": `<urlset>
<url><loc>https://docs.percona.com/percona-server/8.0/release-notes/8.0.45-36.html</loc></url>
<url><loc>https://docs.percona.com/percona-server/8.0/release-notes/8.0.46-37.html</loc></url>
<url><loc>https://docs.percona.com/percona-server/8.0/release-notes/8.0.46-38.html</loc></url>
<url><loc>https://docs.percona.com/percona-server/8.0/release-notes/release-notes_index.html</loc></url></urlset>`,
			"https://docs.percona.com/percona-server/8.0/release-notes/8.0.46-37.html": `<h1 id="p">Percona Server for MySQL 8.0.46-37 (2026-06-10)<a href="#p">¶</a></h1>`,
			"https://docs.percona.com/percona-server/8.0/release-notes/8.0.46-38.html": `<h1 id="p">Percona Server for MySQL 8.0.46-38 (2026-07-21)</h1><p>Paying
customers can access the full release through the private repository.`,
		}, []string{"8.0.46-37 2026-06-10"}},
		{"mariadb", "11.4", "11.4.13", map[string]string{"https://downloads.mariadb.org/rest-api/mariadb/11.4/": `{"releases": {
"11.4.14": {"release_id": "11.4.14", "date_of_release": "2026-11-16"}, "11.4.13": {"date_of_release": "2026-08-06"}}}`,
		}, []string{"11.4.14 2026-11-16"}},
		{"php", "8.4", "8.4.26", map[string]string{"https://www.php.net/releases/index.php?json&version=8.4&max=100": `{
"8.4.28": {"announcement": true, "date": "19 Nov 2026", "source": []}, "8.4.27": {"date": "21 Oct 2026"}, "8.4.26": {"date": "24 Sep 2026"}, "8.4.3": {"date": "16 Jan 2025"}}`,
		}, []string{"8.4.28 2026-11-19", "8.4.27 2026-10-21"}},
		{"node", "22", "22.23.3", map[string]string{"https://nodejs.org/dist/index.json": `[
{"version": "v27.0.0-alpha.0.3.0", "date": "2026-12-09"}, {"version": "v24.24.0", "date": "2026-12-07"},
{"version": "v22.24.0", "date": "2026-12-07"}, {"version": "v22.23.3", "date": "2026-09-30"}, {"version": "v2.2.0", "date": "2015-06-01"}]`,
		}, []string{"22.24.0 2026-12-07"}},
		{"python", "3.14", "3.14.9", map[string]string{pythonDownloads + "release/?version=3&is_published=true&pre_release=false": `[
{"name": "Python 3.14.9", "release_date": "2026-10-21T13:08:00Z"}, {"name": "Python 3.14.11", "release_date": "2026-12-08T15:41:00Z"},
{"name": "Python 3.14.10", "release_date": "2026-10-25T04:15:00Z"}, {"name": "Python 3.1.4", "release_date": "2011-06-11T00:00:00Z"}]`,
		}, []string{"3.14.11 2026-12-08", "3.14.10 2026-10-25"}},
		{"ruby", "3.4", "3.4.11", map[string]string{"https://raw.githubusercontent.com/ruby/www.ruby-lang.org/master/_data/releases.yml": `# 4.1 series
- version: 4.1.0-preview2
  date: 2026-12-08
- version: 3.4.13
  date: 2026-11-18
  size: {gz: 22523151}
  sha256: {gz: "0123"}
- version: 3.4.11
  date: 2026-09-01
- version: 3.4.0-rc1
  date: 2024-12-12
- version: 1.8.5-p12
  date: 2006-12-25
`}, []string{"3.4.13 2026-11-18"}},
		{"bun", "1", "1.4.3", map[string]string{gh + "oven-sh/bun/releases?per_page=100": string(toJSON([]object{
			release("bun-v2.0.0", "2026-12-12T00:00:00Z", nil), release("canary", "2026-12-12T00:00:00Z", object{"prerelease": true}),
			release("bun-v1.4.6", "2026-12-10T00:00:00Z", object{"draft": true}), release("bun-v1.4.5", "2026-11-19T08:47:00Z", nil), release("bun-v1.4.3", "2026-10-02T00:00:00Z", nil),
		}))}, []string{"1.4.5 2026-11-19"}},
		{"composer", "2.2", "2.2.30", map[string]string{gh + "composer/composer/releases?per_page=100": string(toJSON([]object{
			release("2.11.4", "2026-12-09T16:17:00Z", nil), release("2.2.34", "2026-12-09T16:16:00Z", nil), release("2.2.30", "2026-09-01T00:00:00Z", nil),
			release("2.11.0-RC1", "2026-10-20T00:00:00Z", nil), release("2.20.1", "2027-01-01T00:00:00Z", nil),
		}))}, []string{"2.2.34 2026-12-09"}},
		{"uv", "0.13", "0.13.17", map[string]string{gh + "astral-sh/uv/releases?per_page=100": string(toJSON([]object{release("0.13.17", "2026-12-16T21:39:00Z", nil)}))}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.product, func(t *testing.T) {
			n := &internet{files: map[string][]byte{}}
			for url, text := range tt.files {
				n.files[url] = []byte(text)
			}
			i := slices.IndexFunc(products, func(p product) bool { return p.id == tt.product })
			l := Line{ID: tt.product, Name: products[i].name, Series: tt.series, Pinned: tt.pinned, product: &products[i]}
			newer, err := n.client().Newer(context.Background(), l)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range newer {
				got = append(got, p.Version+" "+p.Date.Format(time.DateOnly))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("newer are %q, not %q", got, tt.want)
			}

			// A list nothing is found in mustn't pass for one with nothing new.
			for url := range n.files {
				n.files[url] = []byte("[]")
			}
			if list, err := n.client().Newer(context.Background(), l); err == nil {
				t.Errorf("a list of nothing is read as %v", list)
			}
		})
	}

	n := &internet{files: map[string][]byte{"https://downloads.mariadb.org/rest-api/mariadb/11.4/": []byte(`{"releases": {"11.4.15": {"date_of_release": "soon"}}}`)}}
	l := Line{Name: "MariaDB 11.4", Series: "11.4", Pinned: "11.4.14", product: &products[2]}
	if _, err := n.client().Newer(context.Background(), l); err == nil || !strings.Contains(err.Error(), "when MariaDB 11.4 11.4.15 came out") {
		t.Errorf("a release without a date: %v", err)
	}
}

func TestCompare(t *testing.T) {
	order := []string{"3.9.25", "3.10.2", "3.10.12", "8.0.46-9", "8.0.46-37", "8.4.9", "8.4.13", "8.4.13.1", "8.4.14"}
	for i := range order {
		for j := range order {
			if got, want := Compare(order[i], order[j]), min(1, max(-1, i-j)); got != want {
				t.Errorf("%s to %s is %d", order[i], order[j], got)
			}
		}
	}
}

// broken is a download that ends before it's done.
type broken struct{ io.Reader }

func (b broken) Read(p []byte) (int, error) {
	n, err := b.Reader.Read(p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return n, err
}

func TestClientAsksAgain(t *testing.T) {
	const url = "https://example.com/a"
	n := &internet{files: map[string][]byte{url: []byte("a file")}}
	trouble := []*http.Response{answer(nil, http.StatusServiceUnavailable, nil), answer(nil, http.StatusOK, nil)}
	trouble[1].Body = io.NopCloser(broken{strings.NewReader("a fi")})
	n.answer = func(*http.Request) *http.Response {
		if len(trouble) == 0 {
			return nil
		}
		next := trouble[0]
		trouble = trouble[1:]
		return next
	}
	f, err := n.client().fetch(context.Background(), url, nil)
	if err != nil || f.Size != 6 || f.SHA256 != sum([]byte("a file")) || len(n.asked) != 3 {
		t.Errorf("after trouble: %+v, %v, asked %d times", f, err, len(n.asked))
	}

	// What isn't there or isn't good doesn't get better.
	n = &internet{files: map[string][]byte{url: []byte("a file")}}
	if _, err := n.client().fetch(context.Background(), url, func(io.Reader) error { return errors.New("it isn't signed") }); err == nil || len(n.asked) != 1 {
		t.Errorf("a bad file: %v, asked %d times", err, len(n.asked))
	}
	if _, err := n.client().fetch(context.Background(), url+"b", nil); !errors.Is(err, errGone) || len(n.asked) != 2 {
		t.Errorf("a missing file: %v, asked %d times", err, len(n.asked))
	}
	n.answer = func(*http.Request) *http.Response { return answer(nil, http.StatusBadGateway, nil) }
	if _, err := n.client().get(context.Background(), url, 10); err == nil || !strings.Contains(err.Error(), url+": the server answered 502") || len(n.asked) != 2+tries {
		t.Errorf("a server in trouble: %v, asked %d times", err, len(n.asked))
	}
}

func TestClientKeepsToHTTPS(t *testing.T) {
	n := &internet{files: map[string][]byte{"http://example.com/a": []byte("a")}}
	n.answer = func(req *http.Request) *http.Response {
		if req.URL.Path != "/moved" {
			return nil
		}
		resp := answer(nil, http.StatusFound, nil)
		resp.Header.Set("Location", "http://example.com/a")
		return resp
	}
	for _, url := range []string{"http://example.com/a", "https://example.com/moved"} {
		if f, err := n.client().fetch(context.Background(), url, nil); err == nil {
			t.Errorf("%s is %+v", url, f)
		}
	}
	if slices.Contains(n.asked, "http://example.com/a") {
		t.Error("it asked without encryption")
	}
}

func TestClientShowsItsTokenToGitHubAlone(t *testing.T) {
	n := &internet{}
	got := map[string]string{}
	n.answer = func(req *http.Request) *http.Response {
		got[req.URL.Host] = req.Header.Get("Authorization")
		return answer(nil, http.StatusOK, []byte("{}"))
	}
	c := n.client()
	c.token = "secret"
	for _, host := range []string{"api.github.com", "github.com", "api.github.com.example.com"} {
		if _, err := c.get(context.Background(), "https://"+host+"/", 10); err != nil {
			t.Fatal(err)
		}
	}
	if got["api.github.com"] != "Bearer secret" || got["github.com"] != "" || got["api.github.com.example.com"] != "" {
		t.Errorf("the token went out as %q", got)
	}
	if _, err := c.get(context.Background(), "https://github.com/more", 1); err == nil {
		t.Error("a list larger than allowed is read")
	}
}

func TestKeysNeedTheirFingerprint(t *testing.T) {
	v, other := newVendor(t), newVendor(t)
	var ring bytes.Buffer
	for _, k := range []*vendor{other, v} {
		if err := k.key.Serialize(&ring); err != nil {
			t.Fatal(err)
		}
	}
	n := &internet{files: map[string][]byte{"https://example.com/ring": ring.Bytes(), "https://example.com/key": other.public(t)}}
	keys, err := n.client().keys(context.Background(), signer{url: "https://example.com/ring", fingerprints: []string{v.fingerprint()}})
	if err != nil || len(keys) != 1 || !bytes.Equal(keys[0].PrimaryKey.Fingerprint, v.key.PrimaryKey.Fingerprint) {
		t.Errorf("of a ring of two it takes %d, %v", len(keys), err)
	}
	if _, err := n.client().keys(context.Background(), signer{url: "https://example.com/key", fingerprints: []string{v.fingerprint()}}); err == nil || !strings.Contains(err.Error(), v.fingerprint()) {
		t.Errorf("another key: %v", err)
	}
}
