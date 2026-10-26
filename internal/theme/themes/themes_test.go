package themes

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

const logoSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#01214F"/></svg>`

var pngFile = []byte("\x89PNG\r\n\x1a\nrest")

// acme is a theme that brings a logo and a favicon.
func acme(t *testing.T) theme.Theme {
	t.Helper()
	th := theme.Default()
	th.ID, th.Name = "acme", "Acme"
	th.Assets = theme.Assets{LogoLight: "logo.svg", Favicon: "brand/icon.png"}
	return th
}

// archive zips a package, in a folder of its own as people zip one.
func archive(t *testing.T, th theme.Theme, files map[string][]byte) []byte {
	t.Helper()
	doc, err := th.YAML()
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	all := map[string][]byte{theme.ThemeFile: doc, "README.md": []byte("Acme's theme.")}
	for p, data := range files {
		all[p] = data
	}
	for p, data := range all {
		w, err := zw.Create("acme/" + p)
		if err != nil {
			t.Fatal(err)
		}
		w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func acmeFiles() map[string][]byte {
	return map[string][]byte{"logo.svg": []byte(logoSVG), "brand/icon.png": pngFile}
}

// Uploading a package checks it as every theme is checked and keeps the
// files its theme refers to, by their hashes, which is what a theme's
// resource names; a dry run keeps nothing, and a package the panel can't
// use says why.
func TestUpload(t *testing.T) {
	ctx := context.Background()
	files := NewMemoryFiles()
	s := New(Options{Files: files})
	data := archive(t, acme(t), acmeFiles())
	dry, err := s.Upload(ctx, data, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(dry.Files) != 2 || dry.Files["logo.svg"] != Hash([]byte(logoSVG)) || dry.Files["brand/icon.png"] != Hash(pngFile) {
		t.Errorf("the files = %v", dry.Files)
	}
	if kept, _ := files.Has(ctx, []string{dry.Files["logo.svg"]}); kept[dry.Files["logo.svg"]] {
		t.Error("a dry run kept the logo")
	}
	up, err := s.Upload(ctx, data, false)
	if err != nil {
		t.Fatal(err)
	}
	var th theme.Theme
	if err := json.Unmarshal(up.Theme, &th); err != nil || th.ID != "acme" || th.Assets.LogoLight != "logo.svg" {
		t.Errorf("the theme = %s, %v", up.Theme, err)
	}
	if got, err := files.Get(ctx, up.Files["logo.svg"]); err != nil || string(got) != logoSVG {
		t.Errorf("the kept logo = %q, %v", got, err)
	}
	if _, err := files.Get(ctx, Hash([]byte("Acme's theme."))); !store.ErrNotFound.Is(err) {
		t.Error("the README, which the theme doesn't refer to, was kept")
	}

	broken := acmeFiles()
	broken["logo.svg"] = []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
	for name, data := range map[string][]byte{
		"a logo with a script": archive(t, acme(t), broken),
		"something else":       []byte("not a zip"),
	} {
		if _, err := s.Upload(ctx, data, false); !ErrBadPackage.Is(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func spec(t *testing.T, th theme.Theme, files map[string]string) ThemeSpec {
	t.Helper()
	doc, err := json.Marshal(th)
	if err != nil {
		t.Fatal(err)
	}
	return ThemeSpec{Theme: doc, Files: files}
}

func object(s ThemeSpec, owner store.Scope) *store.Object[ThemeSpec, ThemeStatus] {
	return &store.Object[ThemeSpec, ThemeStatus]{Meta: store.Meta{Kind: Kind.Name(), Scope: owner}, Spec: s}
}

// A theme's resource is checked without its files as far as it can be:
// the theme itself, every file it refers to named by a hash and no other,
// the brand name, and custom CSS, which only the server's theme has.
func TestValidate(t *testing.T) {
	ctx := context.Background()
	hashes := map[string]string{"logo.svg": Hash([]byte(logoSVG)), "brand/icon.png": Hash(pngFile)}
	good := spec(t, acme(t), hashes)
	if err := validate(ctx, object(good, store.ServerScope()), nil); err != nil {
		t.Fatalf("a good theme: %v", err)
	}
	reseller := store.ResellerScope(store.NewID("rsl"))
	if err := validate(ctx, object(good, reseller), nil); err != nil {
		t.Errorf("a reseller's theme: %v", err)
	}
	unreadable := acme(t)
	unreadable.Tokens.Light.Text = unreadable.Tokens.Light.Surface
	for name, c := range map[string]struct {
		change func(*ThemeSpec)
		owner  store.Scope
		want   *i18n.Def
	}{
		"text the color of its surface": {func(s *ThemeSpec) { *s = spec(t, unreadable, hashes) }, store.ServerScope(), i18n.ErrInvalid},
		"no theme at all":               {func(s *ThemeSpec) { s.Theme = json.RawMessage(`{}`) }, store.ServerScope(), i18n.ErrInvalid},
		"a file missing":                {func(s *ThemeSpec) { delete(s.Files, "logo.svg") }, store.ServerScope(), i18n.ErrInvalid},
		"a file it doesn't use":         {func(s *ThemeSpec) { s.Files["extra.png"] = Hash(pngFile) }, store.ServerScope(), i18n.ErrInvalid},
		"a hash that isn't one":         {func(s *ThemeSpec) { s.Files["logo.svg"] = "logo" }, store.ServerScope(), i18n.ErrInvalid},
		"a brand name with spaces":      {func(s *ThemeSpec) { s.BrandName = " Acme" }, store.ServerScope(), i18n.ErrInvalid},
		"custom CSS that loads a font":  {func(s *ThemeSpec) { s.CustomCSS = `@import url("https://evil.example/x.css");` }, store.ServerScope(), i18n.ErrInvalid},
		"a reseller's custom CSS":       {func(s *ThemeSpec) { s.CustomCSS = "h1 { letter-spacing: 1px; }" }, reseller, ErrNoCustomCSS},
	} {
		s := good
		s.Files = map[string]string{}
		for p, h := range good.Files {
			s.Files[p] = h
		}
		c.change(&s)
		if err := validate(ctx, object(s, c.owner), nil); !c.want.Is(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
	css := good
	css.CustomCSS, css.BrandName = "h1 { letter-spacing: 1px; }", "Acme Hosting"
	if err := validate(ctx, object(css, store.ServerScope()), nil); err != nil {
		t.Errorf("the server's custom CSS and brand name: %v", err)
	}
}

// Setting a theme is refused when the panel doesn't have a file it names,
// as after the files no theme used were forgotten, or a file isn't what
// its name says, however its hash got there.
func TestHooksCheckTheFiles(t *testing.T) {
	ctx := context.Background()
	files := NewMemoryFiles()
	s := New(Options{Files: files})
	up, err := s.Upload(ctx, archive(t, acme(t), acmeFiles()), false)
	if err != nil {
		t.Fatal(err)
	}
	regs := s.Hooks()
	if len(regs) != 2 {
		t.Fatalf("hooks = %d", len(regs))
	}
	call := func(sp ThemeSpec) error {
		raw, _ := json.Marshal(sp)
		c := &hooks.Context{Actor: auth.System("tests"), Change: &changeset.ResourceChange{Op: changeset.OpCreate, Kind: Kind.Name(), After: raw}}
		return regs[0].OnValidate(ctx, c)
	}
	good := ThemeSpec{Theme: up.Theme, Files: up.Files}
	if err := call(good); err != nil {
		t.Fatalf("the uploaded theme: %v", err)
	}
	// A hash of a file uploaded for something else: the logo in the
	// favicon's place.
	swapped := ThemeSpec{Theme: up.Theme, Files: map[string]string{"logo.svg": up.Files["logo.svg"], "brand/icon.png": up.Files["logo.svg"]}}
	if err := call(swapped); !errors.Is(err, i18n.ErrInvalid) {
		t.Errorf("a file that isn't what its name says: %v", err)
	}
	if _, err := files.Forget(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := call(good); !ErrFileMissing.Is(err) || !strings.Contains(i18n.From(err).Message, "brand/icon.png") {
		t.Errorf("a theme whose files are gone: %v", err)
	}
}

// The files the themes use stay; those no theme has used for a while go,
// whether they were uploaded and never used, or a theme stopped using
// them.
func TestCollect(t *testing.T) {
	ctx := context.Background()
	kinds := store.NewKindRegistry()
	if err := kinds.Register(Kind); err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory(kinds)
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	files := NewMemoryFiles()
	s := New(Options{Files: files, Store: st, Now: func() time.Time { return now }})
	used, _ := files.Put(ctx, []byte(logoSVG), now)
	unused, _ := files.Put(ctx, pngFile, now)
	th := acme(t)
	th.Assets = theme.Assets{LogoLight: "logo.svg"}
	raw, _ := json.Marshal(spec(t, th, map[string]string{"logo.svg": used}))
	if err := st.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID("theme"), Kind: Kind.Name(), Scope: store.ServerScope()}, Spec: raw})
	}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(Keep + time.Hour)
	if err := s.Collect(ctx); err != nil {
		t.Fatal(err)
	}
	kept, _ := files.Has(ctx, []string{used, unused})
	if !kept[used] || kept[unused] {
		t.Errorf("kept = %v", kept)
	}
}

// The panel database keeps files as memory does.
func TestSQLFiles(t *testing.T) {
	ctx := context.Background()
	db, err := store.OpenDB(ctx, filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	for name, files := range map[string]func() (Files, error){
		"memory":   func() (Files, error) { return NewMemoryFiles(), nil },
		"database": func() (Files, error) { return NewSQLFiles(ctx, db) },
	} {
		f, err := files()
		if err != nil {
			t.Fatal(err)
		}
		old, err := f.Put(ctx, pngFile, now)
		if err != nil || old != Hash(pngFile) {
			t.Fatalf("%s: put = %s, %v", name, old, err)
		}
		recent, _ := f.Put(ctx, []byte(logoSVG), now.Add(2*time.Hour))
		// Keeping a file again makes it recent.
		if again, err := f.Put(ctx, pngFile, now.Add(time.Hour)); err != nil || again != old {
			t.Errorf("%s: put again = %s, %v", name, again, err)
		}
		if got, err := f.Get(ctx, old); err != nil || !bytes.Equal(got, pngFile) {
			t.Errorf("%s: get = %q, %v", name, got, err)
		}
		if _, err := f.Get(ctx, Hash([]byte("nothing"))); !store.ErrNotFound.Is(err) {
			t.Errorf("%s: a file it doesn't have: %v", name, err)
		}
		if err := f.Seen(ctx, []string{recent}, now.Add(3*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if n, err := f.Forget(ctx, now.Add(90*time.Minute)); err != nil || n != 1 {
			t.Errorf("%s: forgot %d, %v", name, n, err)
		}
		has, err := f.Has(ctx, []string{old, recent})
		if err != nil || has[old] || !has[recent] {
			t.Errorf("%s: has = %v, %v", name, has, err)
		}
	}
}

// An owner's people see its own theme, the server's for a reseller without
// one, or Racksail's, with the templates and logo its templates use, ready
// to render emails and visitor pages.
func TestPackage(t *testing.T) {
	ctx := context.Background()
	kinds := store.NewKindRegistry()
	if err := kinds.Register(Kind); err != nil {
		t.Fatal(err)
	}
	st := store.NewMemory(kinds)
	files := NewMemoryFiles()
	s := New(Options{Files: files, Store: st})
	reseller, other := store.ResellerScope(store.NewID("rsl")), store.ResellerScope(store.NewID("rsl"))

	pkg, brand, err := s.Package(ctx, st, reseller)
	if err != nil || pkg.Theme.ID != theme.Default().ID || brand != "" {
		t.Errorf("without themes = %s, %q, %v", pkg.Theme.ID, brand, err)
	}

	page := `<!doctype html><html lang="{{lang}}"><head><title>{{title}}</title><style>{{style}}</style></head><body><h1>{{brandName}}: {{title}}</h1><p>{{message}}</p><p>{{contact}}</p></body></html>`
	th := acme(t)
	th.Templates = theme.Templates{Suspended: "pages/suspended.html"}
	up, err := s.Upload(ctx, archive(t, th, map[string][]byte{"logo.svg": []byte(logoSVG), "brand/icon.png": pngFile, "pages/suspended.html": []byte(page)}), false)
	if err != nil {
		t.Fatal(err)
	}
	put := func(owner store.Scope, spec ThemeSpec) {
		t.Helper()
		raw, _ := json.Marshal(spec)
		if err := st.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
			return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID("theme"), Kind: Kind.Name(), Scope: owner}, Spec: raw})
		}); err != nil {
			t.Fatal(err)
		}
	}
	put(store.ServerScope(), ThemeSpec{Theme: up.Theme, Files: up.Files, BrandName: "Acme Hosting"})

	pkg, brand, err = s.Package(ctx, st, reseller)
	if err != nil || pkg.Theme.ID != "acme" || brand != "Acme Hosting" {
		t.Fatalf("a reseller without a theme = %s, %q, %v", pkg.Theme.ID, brand, err)
	}
	// The favicon is for the panel, not for templates.
	if len(pkg.Files) != 2 || pkg.Logo() == nil || pkg.Files["brand/icon.png"] != nil {
		t.Errorf("the package's files = %v", len(pkg.Files))
	}
	html, err := pkg.Render(theme.TemplateSuspended, map[string]string{"lang": "en", "title": "Suspended", "brandName": "Acme Hosting", "message": "Pay", "contact": "help"})
	if err != nil || !strings.Contains(html, "<h1>Acme Hosting: Suspended</h1>") {
		t.Errorf("the suspension page = %s, %v", html, err)
	}

	own := acme(t)
	own.ID, own.Name = "bright", "Bright"
	own.Assets = theme.Assets{}
	ownSpec := spec(t, own, nil)
	ownSpec.BrandName = "Brightweb"
	put(reseller, ownSpec)
	pkg, brand, err = s.Package(ctx, st, reseller)
	if err != nil || pkg.Theme.ID != "bright" || brand != "Brightweb" || pkg.Logo() != nil {
		t.Errorf("a reseller's own theme = %s, %q, %v", pkg.Theme.ID, brand, err)
	}
	if pkg, _, _ := s.Package(ctx, st, other); pkg.Theme.ID != "acme" {
		t.Errorf("another reseller = %s", pkg.Theme.ID)
	}
	byName := s.ThemeOf(st)
	if pkg, err := byName(ctx, reseller.String()); err != nil || pkg.Theme.ID != "bright" {
		t.Errorf("by name = %v, %v", pkg, err)
	}
	if _, err := byName(ctx, "nonsense:x"); err == nil {
		t.Error("an owner that isn't one")
	}
}
