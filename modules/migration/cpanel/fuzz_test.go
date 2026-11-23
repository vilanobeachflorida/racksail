package cpanel

import (
	"net/url"
	"path"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/modules/migration/remote"
	"github.com/vilanobeachflorida/racksail/modules/migration/source"
)

// FuzzFindPacks reads archive listings, one entry a line, "d " before a
// directory's name, as an archive's listing gives them: cleaned, with
// nothing that leads outside it.
func FuzzFindPacks(f *testing.F) {
	f.Add("cpmove-acme/cp/acme\ncpmove-acme/homedir.tar\ncpmove-acme/mysql/acme_wp.sql\ncpmove-acme/userdata/main")
	f.Add("cp/acme\nd homedir\nhomedir/public_html/index.php\nhomedir.tar")
	f.Add("backup-11.17.2026_01-00-00_acme/cp/acme\nd backup-11.17.2026_01-00-00_acme/homedir.tar\nold/cp/Bad\nx/cp/jo\nx/homedir.tar\nd x/homedir.tar")
	f.Fuzz(func(t *testing.T, list string) {
		var entries []remote.ArchiveEntry
		for _, line := range strings.Split(list, "\n") {
			e := remote.ArchiveEntry{Name: line, Type: remote.EntryFile}
			if dir, ok := strings.CutPrefix(line, "d "); ok {
				e = remote.ArchiveEntry{Name: dir, Type: remote.EntryDir}
			}
			if e.Name == "" || path.Clean(e.Name) != e.Name || strings.HasPrefix(e.Name, "/") || e.Name == ".." || strings.HasPrefix(e.Name, "../") {
				continue
			}
			entries = append(entries, e)
		}
		var tops []string
		for _, p := range findPacks(entries) {
			if !validUser(p.user) || strings.Contains(p.top, "/") {
				t.Fatalf("a pack %q of %q", p.top, p.user)
			}
			if _, ok := p.file("cp/" + p.user); !ok {
				t.Fatalf("the pack %q has no cp/%s", p.top, p.user)
			}
			if _, ok := p.file("homedir.tar"); ok != p.homeTar {
				t.Fatalf("the pack %q keeps its home in homedir.tar: %v, %+v", p.top, p.homeTar, p.entries["homedir.tar"])
			}
			for rel, e := range p.entries {
				if p.member(rel) != e.Name {
					t.Fatalf("the pack %q has %q as %q", p.top, e.Name, rel)
				}
			}
			tops = append(tops, p.top)
		}
		if !slices.IsSorted(tops) || len(slices.Compact(slices.Clone(tops))) != len(tops) {
			t.Fatalf("packs %q", tops)
		}
	})
}

// oneLineWarning reports whether a warning is what an inventory takes: one
// line of up to 1000 characters.
func oneLineWarning(s string) bool {
	return strings.TrimSpace(s) != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 1000 && !strings.ContainsFunc(s, unicode.IsControl)
}

// FuzzDecodeWHM reads WHM's answers as the accounts, the packages and
// pkgacct's log: a package's plan has no limit that isn't positive, nor
// one of disk space that wrapped around, and a refusal comes to a
// warning of one line.
func FuzzDecodeWHM(f *testing.F) {
	f.Add([]byte(`{"metadata":{"result":1,"version":1,"reason":"OK"},"data":{"acct":[{"user":"acme"},{"user":"Bad"}]}}`))
	f.Add([]byte(`{"metadata":{"result":0,"reason":"Access denied\nfor root\u0085"}}`))
	f.Add([]byte(`{"metadata":{"result":1},"data":{"pkg":[{"name":"Business","QUOTA":"10240","MAXPOP":50,"MAXSQL":"unlimited","MAXSUB":1e300,"MAXADDON":"-5"}]}}`))
	f.Add([]byte(`{"metadata":{"result":1},"data":{"pkg":[{"name":"Huge","QUOTA":"17592186044417","MAXADDON":"9223372036854775807","MAXSUB":"9223372036854775807"}]}}`))
	f.Add([]byte(`{"metadata":{"result":1},"data":{"log":"{\"contents\":\"Copying homedir...\",\"partial\":1}\n{\"contents\":\"pkgacct completed\\n\",\"partial\":0}\n"}}`))
	f.Add([]byte(`{"metadata":{"result":1},"data":[]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		var accts struct {
			Acct []whmAccount `json:"acct"`
		}
		if err := decodeWHM("listaccts", raw, &accts); err != nil {
			var w warnings
			w.add("", "acme doesn't come over: %v; scan again once that is seen to", err)
			if !oneLineWarning(w.list[0].Message) {
				t.Fatalf("the warning %q", w.list[0].Message)
			}
		}
		var pkgs struct {
			Pkg []whmPackage `json:"pkg"`
		}
		if decodeWHM("listpkgs", raw, &pkgs) == nil {
			for _, p := range pkgs.Pkg {
				plan, ok := planOf(p)
				if !ok {
					continue
				}
				for meter, v := range plan.limits {
					if v <= 0 {
						t.Fatalf("%q has %s %d", p.Name, meter, v)
					}
				}
				if d, ok := plan.limits["web.disk"]; ok && (d%(1<<20) != 0 || d>>20 != limit(p.Quota)) {
					t.Fatalf("%q has %d bytes of disk for a quota of %v", p.Name, d, p.Quota)
				}
			}
		}
		var res struct {
			Log string `json:"log"`
		}
		if decodeWHM("fetch_pkgacct_master_log", raw, &res) == nil {
			if st := ParsePkgacctLog(res.Log); utf8.RuneCountInString(st.Last) > 300 {
				t.Fatalf("the last line %q", st.Last)
			}
		}
	})
}

// FuzzWHMSettings checks that WHM's settings, once made, stay as they
// are, with the URL naming no json-api/ for WHM's functions to be below
// again.
func FuzzWHMSettings(f *testing.F) {
	f.Add("https://cpanel.example.net:2087/json-api/", "", "")
	f.Add("https://cpanel.example.net:2087/cpsess123/json-api/json-api", "authorization", "Bearer ")
	f.Add("https://cpanel.example.net/whm/", "X-Token", "")
	f.Fuzz(func(t *testing.T, u, header, prefix string) {
		once := whmSettings(source.APISettings{URL: u, Header: header, Prefix: prefix})
		if twice := whmSettings(once); twice != once {
			t.Fatalf("%+v became %+v", once, twice)
		}
		if p, err := url.Parse(once.URL); err == nil {
			if t2 := strings.TrimRight(p.Path, "/"); t2 == "/json-api" || strings.HasSuffix(t2, "/json-api") {
				t.Fatalf("%q still names json-api", once.URL)
			}
		}
	})
}
