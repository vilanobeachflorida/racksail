package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/auth/identity"
	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

const themeLogo = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#01214F"/></svg>`

// themePackage zips a theme with a logo, an icon and an error page.
func themePackage(t *testing.T, id, name string) []byte {
	t.Helper()
	return themePackageWithLogo(t, id, name, themeLogo)
}

func themePackageWithLogo(t *testing.T, id, name, logo string) []byte {
	t.Helper()
	th := theme.Default()
	th.ID, th.Name = id, name
	th.Assets = theme.Assets{LogoLight: "logo.svg", Favicon: "icon.png"}
	th.Templates = theme.Templates{Error: "error.html"}
	doc, err := th.YAML()
	if err != nil {
		t.Fatal(err)
	}
	page, _ := theme.DefaultTemplate(theme.TemplateError)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for p, data := range map[string][]byte{
		theme.ThemeFile: doc, "logo.svg": []byte(logo), "icon.png": []byte("\x89PNG\r\n\x1a\nrest"), "error.html": []byte(page),
	} {
		w, _ := zw.Create(p)
		w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// raw sends a request with a body of its own media type, and headers.
func (s *stack) raw(actor, method, path, media string, body []byte, header ...string) *http.Response {
	s.t.Helper()
	req, err := http.NewRequest(method, s.http.URL+path, bytes.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	if actor != "" {
		req.Header.Set("X-Test-Actor", actor)
	}
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp
}

// The server's theme and a reseller's are set as a change like any other,
// once their packages are uploaded; the session then says what the person
// sees, the panel serves the themes' images and fonts to everyone signed
// in, and the server admin's custom CSS, kept to where it may restyle.
func TestThemesOverTheAPI(t *testing.T) {
	ctx := context.Background()
	s := newStack(t, RateLimit{})
	upload := func(actor, owner string, data []byte, query string) (*http.Response, themes.ThemeUpload) {
		t.Helper()
		path := "/api/v1/themes/packages"
		if owner != "" {
			query += "&owner=" + owner
		}
		if query != "" {
			path += "?" + strings.TrimPrefix(query, "&")
		}
		resp := s.raw(actor, "POST", path, "application/zip", data)
		var up themes.ThemeUpload
		if resp.StatusCode == http.StatusOK {
			if err := json.Unmarshal([]byte(bodyOf(resp)), &up); err != nil {
				t.Fatal(err)
			}
		}
		return resp, up
	}
	pkg := themePackage(t, "acme", "Acme")
	if resp, _ := upload("nobody", "", pkg, ""); resp.StatusCode != http.StatusForbidden {
		t.Errorf("uploading without a grant = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if resp, _ := upload("admin", "", []byte("not a zip"), ""); resp.StatusCode != http.StatusUnprocessableEntity || s.problem(resp) != themes.ErrBadPackage.Code {
		t.Errorf("uploading what isn't a package = %d %s", resp.StatusCode, bodyOf(resp))
	}
	resp, dry := upload("admin", "", pkg, "dryRun=true")
	if resp.StatusCode != http.StatusOK || len(dry.Files) != 3 {
		t.Fatalf("a dry run of the upload = %d %s", resp.StatusCode, bodyOf(resp))
	}
	create := func(actor string, scope store.Scope, spec themes.ThemeSpec) *http.Response {
		t.Helper()
		var cs changeset.ChangeSet
		resp := s.call(actor, "POST", "/api/v1/core/themes", map[string]any{"scope": scope, "spec": spec}, &cs)
		if resp.StatusCode == http.StatusAccepted {
			s.finish(actor, &cs)
		}
		return resp
	}
	// The dry run kept no file, so the theme can't be set with what it said.
	if resp := create("admin", store.ServerScope(), themes.ThemeSpec{Theme: dry.Theme, Files: dry.Files}); resp.StatusCode != http.StatusForbidden ||
		!strings.Contains(bodyOf(resp), "isn't kept any more") {
		t.Errorf("a theme whose files weren't kept = %d %s", resp.StatusCode, bodyOf(resp))
	}
	resp, up := upload("admin", "", pkg, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("upload = %d %s", resp.StatusCode, bodyOf(resp))
	}
	server := themes.ThemeSpec{Theme: up.Theme, Files: up.Files, BrandName: "Acme Hosting", CustomCSS: "h1 { letter-spacing: 1px; }"}
	if resp := create("admin", store.ServerScope(), server); resp.StatusCode != http.StatusAccepted {
		t.Fatalf("setting the server's theme = %d %s", resp.StatusCode, bodyOf(resp))
	}

	// A reseller uploads their customers' theme, and never the server's.
	if resp, _ := upload("reseller", "server", pkg, ""); resp.StatusCode != http.StatusForbidden {
		t.Errorf("a reseller uploading the server's theme = %d %s", resp.StatusCode, bodyOf(resp))
	}
	resp, rup := upload("reseller", "reseller:"+string(s.reseller), themePackage(t, "shop", "Shop"), "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("the reseller's upload = %d %s", resp.StatusCode, bodyOf(resp))
	}
	// Until a module keeps resellers, nothing belongs to one through the
	// pipeline, so their theme goes straight in the store here.
	raw, _ := json.Marshal(themes.ThemeSpec{Theme: rup.Theme, Files: rup.Files, BrandName: "Shop Co"})
	if err := s.store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID("theme"), Kind: themes.Kind.Name(), Scope: store.ResellerScope(s.reseller)}, Spec: raw})
	}); err != nil {
		t.Fatal(err)
	}

	// The reseller's customers see their theme over the server's, and their
	// brand; everyone else, the server's alone.
	customer, err := s.server.sessionTheme(ctx, store.AccountScope(s.account))
	if err != nil {
		t.Fatal(err)
	}
	if customer == nil || customer.Server == nil || customer.Reseller == nil || customer.BrandName != "Shop Co" ||
		!strings.HasPrefix(customer.Files.Reseller, "/api/v1/themes/theme_") || !strings.HasPrefix(customer.CustomCSS, "/api/v1/themes/custom.css?v=") {
		t.Fatalf("a customer's theme = %+v", customer)
	}
	other, err := s.server.sessionTheme(ctx, store.AccountScope(store.NewID("acct")))
	if err != nil || other == nil || other.Reseller != nil || other.BrandName != "Acme Hosting" {
		t.Errorf("someone else's theme = %+v, %v", other, err)
	}
	b := s.setUp()
	var session Session
	b.do("GET", "/api/v1/session", nil, &session)
	if session.Theme == nil || session.Theme.Files == nil || session.Theme.Files.Server == "" {
		t.Fatalf("the admin's session = %+v", session.Theme)
	}
	var shown theme.Theme
	if err := json.Unmarshal(session.Theme.Server, &shown); err != nil || shown.ID != "acme" {
		t.Errorf("the session's theme = %s, %v", session.Theme.Server, err)
	}

	// Its images are served to anyone signed in, and asked about again
	// cheaply; its templates aren't served at all.
	logo := session.Theme.Files.Server + "logo.svg"
	resp = s.raw("owner", "GET", logo, "", nil)
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "image/svg+xml" || bodyOf(resp) != themeLogo {
		t.Fatalf("the logo = %d %s %s", resp.StatusCode, resp.Header.Get("Content-Type"), bodyOf(resp))
	}
	if resp := s.raw("owner", "GET", logo, "", nil, "If-None-Match", resp.Header.Get("ETag")); resp.StatusCode != http.StatusNotModified {
		t.Errorf("the logo again = %d", resp.StatusCode)
	}
	for _, path := range []string{session.Theme.Files.Server + "error.html", session.Theme.Files.Server + "missing.svg", "/api/v1/themes/theme_01jq0000000000000000000000/files/logo.svg"} {
		if resp := s.raw("owner", "GET", path, "", nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s = %d %s", path, resp.StatusCode, bodyOf(resp))
		}
	}
	// The sign-in screen wears the server's theme too.
	if resp := s.raw("", "GET", logo, "", nil); resp.StatusCode != http.StatusOK || bodyOf(resp) != themeLogo {
		t.Errorf("the logo without signing in = %d", resp.StatusCode)
	}
	resp = s.raw("owner", "GET", session.Theme.CustomCSS, "", nil)
	if css := bodyOf(resp); resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/css") ||
		!strings.Contains(css, "@layer") || !strings.Contains(css, "letter-spacing: 1px") {
		t.Errorf("the custom CSS = %d %s", resp.StatusCode, css)
	}

	// Before anyone signs in, the panel wears the server's theme, and under
	// a reseller's own host name the reseller's over it, in the reseller's
	// name, whose files are served there alone.
	s.server.opts.PanelHosts = hostNames{
		"panel.shop.example":  {Owner: store.ResellerScope(s.reseller), Brand: "Shop"},
		"panel.other.example": {Owner: store.ResellerScope(store.NewID("rsl")), Brand: "Other Hosting"},
	}
	signIn := func(host string) SessionTheme {
		t.Helper()
		var out SignInOptions
		resp := s.atHost(host, "GET", "/api/v1/auth/options")
		if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(bodyOf(resp)), &out) != nil || out.Theme == nil {
			t.Fatalf("the sign-in options at %s = %d %s", host, resp.StatusCode, bodyOf(resp))
		}
		return *out.Theme
	}
	if th := signIn(""); th.Server == nil || th.Reseller != nil || th.BrandName != "Acme Hosting" {
		t.Errorf("the sign-in screen's theme = %+v", th)
	}
	shop := signIn("panel.shop.example")
	if shop.Server == nil || shop.Reseller == nil || shop.BrandName != "Shop Co" || shop.Files == nil || shop.Files.Reseller == "" {
		t.Fatalf("the sign-in screen under the reseller's host name = %+v", shop)
	}
	if th := signIn("panel.other.example"); th.Reseller != nil || th.BrandName != "Other Hosting" {
		t.Errorf("a reseller without a theme of its own = %+v", th)
	}
	theirs := shop.Files.Reseller + "logo.svg"
	if resp := s.raw("", "GET", theirs, "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the reseller's logo signed out elsewhere = %d", resp.StatusCode)
	}
	if resp := s.atHost("panel.shop.example", "GET", theirs); resp.StatusCode != http.StatusOK {
		t.Errorf("the reseller's logo signed out under its host name = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if resp := s.atHost("panel.other.example", "GET", theirs); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("the reseller's logo under another reseller's host name = %d", resp.StatusCode)
	}
}

// hostNames stands in for the module that keeps resellers' own names for
// the panel.
type hostNames map[string]auth.PanelHost

func (h hostNames) PanelHost(ctx context.Context, host string) (auth.PanelHost, bool, error) {
	p, ok := h[host]
	return p, ok, nil
}

// atHost sends a request signed out, as a browser that opened the panel
// at host does; the test server's own address when host is empty.
func (s *stack) atHost(host, method, path string) *http.Response {
	s.t.Helper()
	req, err := http.NewRequest(method, s.http.URL+path, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	resp.Body = io.NopCloser(bytes.NewReader(data))
	return resp
}

// Anyone signed in lays out a theme as a catalog item. The files it refers
// to are those named by hash, or else those of the themes in effect for
// the person, the reseller's over the server's: their images and fonts,
// and their templates only for who may read the theme.
func TestThemeCatalogItemOverTheAPI(t *testing.T) {
	ctx := context.Background()
	s := newStack(t, RateLimit{})
	server, err := s.themes.Upload(ctx, themePackage(t, "acme", "Acme"), false)
	if err != nil {
		t.Fatal(err)
	}
	resellerLogo := strings.Replace(themeLogo, "#01214F", "#7A1F1F", 1)
	reseller, err := s.themes.Upload(ctx, themePackageWithLogo(t, "shop", "Shop", resellerLogo), false)
	if err != nil {
		t.Fatal(err)
	}
	cara := store.NewID(identity.PrefixUser)
	user, _ := json.Marshal(identity.UserSpec{Username: "cara", Name: "Cara"})
	if err := s.store.Write(ctx, store.WriteMeta{Actor: "system:tests"}, func(tx store.Tx) error {
		for scope, up := range map[store.Scope]*themes.ThemeUpload{store.ServerScope(): server, store.ResellerScope(s.reseller): reseller} {
			raw, _ := json.Marshal(themes.ThemeSpec{Theme: up.Theme, Files: up.Files})
			if err := tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: store.NewID("theme"), Kind: themes.Kind.Name(), Scope: scope}, Spec: raw}); err != nil {
				return err
			}
		}
		// A customer of the reseller's, who sees the reseller's theme.
		return tx.Create(ctx, &store.Resource{Meta: store.Meta{ID: cara, Kind: identity.KindUser, Scope: store.AccountScope(s.account)}, Spec: user})
	}); err != nil {
		t.Fatal(err)
	}
	s.actors["customer"] = &auth.Actor{Type: auth.ActorUser, ID: cara, Name: "cara", Source: auth.SourceUI}

	request := func(files map[string]string) map[string]any {
		return map[string]any{
			"theme": server.Theme, "files": files, "summary": "Acme's colors", "categories": []string{"blue"}, "licenseClass": "open-source",
			"maintainers": []map[string]string{{"name": "Ada", "github": "ada"}},
		}
	}
	makeItem := func(actor string, body map[string]any) *http.Response {
		t.Helper()
		data, _ := json.Marshal(body)
		return s.raw(actor, "POST", "/api/v1/themes/catalog-items", "application/json", data)
	}
	unpack := func(resp *http.Response) map[string]string {
		t.Helper()
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" ||
			resp.Header.Get("Content-Disposition") != `attachment; filename="acme-1.0.0.zip"` {
			t.Fatalf("the item = %d %s %s %s", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Header.Get("Content-Disposition"), bodyOf(resp))
		}
		data := []byte(bodyOf(resp))
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				t.Fatal(err)
			}
			content, _ := io.ReadAll(rc)
			rc.Close()
			out[strings.TrimPrefix(f.Name, "themes/acme/")] = string(content)
		}
		return out
	}

	// Whoever may read the server's theme gets all of its files.
	item := unpack(makeItem("admin", request(nil)))
	var names []string
	for p := range item {
		names = append(names, p)
	}
	slices.Sort(names)
	if want := []string{"error.html", "icon.png", "icon.svg", "logo.svg", "recipe.yaml", "theme.yaml"}; !slices.Equal(names, want) {
		t.Fatalf("the item holds %v, want %v", names, want)
	}
	if item["logo.svg"] != themeLogo || !strings.Contains(item["recipe.yaml"], "kind: theme") || !strings.Contains(item["recipe.yaml"], "summary: Acme's colors") {
		t.Errorf("the item's logo is %q and its recipe\n%s", item["logo.svg"], item["recipe.yaml"])
	}

	// Everyone else gets the images and fonts the panel shows them, and
	// names the template by its hash.
	if resp := makeItem("nobody", request(nil)); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(bodyOf(resp), `"body.theme"`) ||
		!strings.Contains(bodyOf(resp), "error.html") {
		t.Errorf("a template they may not read = %d %s", resp.StatusCode, bodyOf(resp))
	}
	if item := unpack(makeItem("nobody", request(map[string]string{"error.html": server.Files["error.html"]}))); item["logo.svg"] != themeLogo {
		t.Errorf("the logo of the server's theme = %q", item["logo.svg"])
	}
	// The reseller's customers get the reseller's files over the server's.
	if item := unpack(makeItem("customer", request(map[string]string{"error.html": server.Files["error.html"]}))); item["logo.svg"] != resellerLogo {
		t.Errorf("a customer's logo = %q, want the reseller's", item["logo.svg"])
	}

	for name, c := range map[string]struct {
		body   map[string]any
		status int
		want   []string
	}{
		"a file the theme doesn't refer to": {
			body: request(map[string]string{"other.svg": server.Files["logo.svg"]}), status: http.StatusUnprocessableEntity, want: []string{`"body.files"`, "other.svg"},
		},
		"a file the panel doesn't keep": {
			body: request(map[string]string{"error.html": strings.Repeat("0", 64)}), status: http.StatusConflict, want: []string{string(themes.ErrFileMissing.Code)},
		},
		"what isn't a theme": {
			body: func() map[string]any { b := request(nil); b["theme"] = map[string]any{"format": 1}; return b }(), status: http.StatusUnprocessableEntity,
			want: []string{`"body.theme"`},
		},
		"an item a catalog refuses": {
			body: func() map[string]any {
				b := request(nil)
				b["summary"], b["maintainers"] = " ", []map[string]string{{"name": "Ada"}}
				return b
			}(),
			status: http.StatusUnprocessableEntity, want: []string{`"body.summary"`, `"body.maintainers"`, "GitHub"},
		},
	} {
		resp := makeItem("admin", c.body)
		if resp.StatusCode != c.status {
			t.Errorf("%s = %d %s", name, resp.StatusCode, bodyOf(resp))
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(bodyOf(resp), w) {
				t.Errorf("%s: the answer doesn't say %s: %s", name, w, bodyOf(resp))
			}
		}
	}

	// What a catalog's item can't hold is refused before a file is read.
	many := theme.Default()
	many.ID, many.Assets.Illustrations = "many", map[string]string{}
	for i := range recipes.MaxThemeItemFiles + 1 {
		many.Assets.Illustrations[fmt.Sprintf("art%d", i)] = fmt.Sprintf("art/%d.svg", i)
	}
	doc, _ := many.JSON()
	body := request(nil)
	body["theme"] = json.RawMessage(doc)
	if resp := makeItem("admin", body); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(bodyOf(resp), "the theme refers to 62 files") {
		t.Errorf("a theme with too many files = %d %s", resp.StatusCode, bodyOf(resp))
	}
	fonts := theme.Default()
	fonts.ID, fonts.Tokens.Typography.Sans = "fonts", theme.Font{Family: "Big Sans"}
	files := map[string][]byte{}
	for i := range 4 {
		p := fmt.Sprintf("fonts/%d.woff2", i)
		fonts.Tokens.Typography.Sans.Files = append(fonts.Tokens.Typography.Sans.Files, p)
		files[p] = append([]byte("wOF2"), make([]byte, theme.MaxFileBytes-4)...)
	}
	doc, _ = fonts.YAML()
	files[theme.ThemeFile] = doc
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for p, data := range files {
		w, _ := zw.Create(p)
		w.Write(data)
	}
	zw.Close()
	big, err := s.themes.Upload(ctx, buf.Bytes(), false)
	if err != nil {
		t.Fatal(err)
	}
	body = request(big.Files)
	body["theme"] = big.Theme
	if resp := makeItem("admin", body); resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(bodyOf(resp), "the theme's files hold more than") {
		t.Errorf("a theme whose files are too large = %d %s", resp.StatusCode, bodyOf(resp))
	}
}
