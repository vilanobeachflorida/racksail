package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/recipes"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The themes the panel applies over Racksail's own: the server's, set by
// an admin, and a reseller's, which their customers see. Each is a
// core.theme resource, changed through the pipeline like any other; its
// package is uploaded first, which keeps its files, and the panel serves
// those files and the server admin's custom CSS to everyone signed in, as
// what the panel shows, and to everyone at a host name whose sign-in
// screen wears them: the server's everywhere, and a reseller's under the
// reseller's own host name.

// SessionTheme is how the panel looks for the person, beyond Racksail's
// own theme.
type SessionTheme struct {
	Server    json.RawMessage    `json:"server,omitempty" doc:"The server's theme, which an admin set over Racksail's own, as the JSON of its theme.yaml"`
	Reseller  json.RawMessage    `json:"reseller,omitempty" doc:"The theme of the reseller whose customer the person is, or who the person works for, over the server's"`
	Files     *SessionThemeFiles `json:"files,omitempty" doc:"Where each theme's package files are served from"`
	BrandName string             `json:"brandName,omitempty" doc:"The name the logos stand for: the reseller's, or else the server's"`
	CustomCSS string             `json:"customCSS,omitempty" doc:"Where the server admin's custom CSS is served, when there is some"`
}

// SessionThemeFiles says where each theme's package files are served from.
type SessionThemeFiles struct {
	Server   string `json:"server,omitempty" doc:"Where the server's theme's files are served from, ending in a slash"`
	Reseller string `json:"reseller,omitempty" doc:"Where the reseller's theme's files are served from, ending in a slash"`
}

type themeUploadInput struct {
	KeyedParams
	Owner   string `query:"owner" doc:"Whose theme the package is for: server, the default, or reseller:<id>"`
	RawBody []byte `contentType:"application/zip"`
}

type themeUploadOutput struct {
	Body *themes.ThemeUpload
}

// ThemeCatalogItemRequest is a theme to lay out as an item of a catalog's
// themes, with what the item says besides the theme.
type ThemeCatalogItemRequest struct {
	Theme        json.RawMessage      `json:"theme" doc:"The theme, as the JSON of its theme.yaml"`
	Files        map[string]string    `json:"files,omitempty" doc:"Files the theme refers to, by their paths, each named by the hash the panel keeps it by, as uploading a theme package answers. Any other file the theme refers to is taken from the themes in effect for you, your reseller's and then the server's: their images and fonts, and their templates when you may read that theme."`
	Summary      string               `json:"summary" maxLength:"160" doc:"The one line the catalog lists the theme with"`
	Description  string               `json:"description,omitempty" doc:"What the catalog says about the theme besides its summary"`
	Categories   []string             `json:"categories,omitempty" maxItems:"5" doc:"Up to 5 categories the catalog files the theme under, in lowercase letters, digits and hyphens, such as dark or high-contrast"`
	Maintainers  []recipes.Maintainer `json:"maintainers" minItems:"1" doc:"Who looks after the item; at least one of them has a GitHub account, so problems reach someone"`
	LicenseClass recipes.LicenseClass `json:"licenseClass" enum:"open-source,free-to-use,proprietary" doc:"What the theme's license allows, as every item of a catalog says: open-source for a license the Open Source Initiative approved, free-to-use or proprietary"`
	Homepage     string               `json:"homepage,omitempty" doc:"The theme's web page, an http or https address"`
	Source       string               `json:"source,omitempty" doc:"Where the theme's sources are, an http or https address"`
}

type themeCatalogItemInput struct {
	Body ThemeCatalogItemRequest
}

// customCSSPath is where the server admin's custom CSS is served.
const customCSSPath = Prefix + "/themes/custom.css"

// themeFilesPath is where a theme's package files are served.
const themeFilesPath = Prefix + "/themes/{id}/files/{path...}"

// registerThemes adds uploading a theme's package, and serving the files
// of themes and the server's custom CSS, when the panel has themes.
func (s *Server) registerThemes() {
	if !s.hasThemes() {
		return
	}
	op := huma.Operation{
		OperationID: "uploadThemePackage", Method: http.MethodPost, Path: Prefix + "/themes/packages", Tags: []string{"Themes"}, Security: Protected,
		Summary: "Upload a theme package",
		Description: "Checks a theme package, a zip archive of a theme.yaml and the files it refers to, as the panel checks every theme: its schema, " +
			"contrast in both palettes, fonts, images and templates. It keeps the files and answers with the theme and the hashes of its files, " +
			"which are what the core.theme resource of the server, or of a reseller with owner, takes. With dryRun=true it only checks the package.",
		MaxBodyBytes: 2*theme.MaxPackageBytes + 1<<10,
	}
	Describe(&op, Info{Permission: string(auth.KindPermission(themes.Kind.Name(), "update")), Risk: store.RiskLow})
	huma.Register(s.api, op, func(ctx context.Context, in *themeUploadInput) (*themeUploadOutput, error) {
		svc, err := s.themes()
		if err != nil {
			return nil, err
		}
		owner := store.ServerScope()
		if in.Owner != "" {
			if owner, err = store.ParseScope(in.Owner); err != nil || (owner.Level != store.ScopeServer && owner.Level != store.ScopeReseller) {
				return nil, badParam("owner", "use server or reseller:<id>")
			}
		}
		// Whoever may change the owner's theme may upload its package.
		if err := Authorize(ctx, s.authorizer(), auth.KindPermission(themes.Kind.Name(), "update"), auth.Target{Scope: owner}); err != nil {
			return nil, err
		}
		return keyedAnswer(ctx, s, "uploadThemePackage", ChangeParams(in.KeyedParams), func() (*themeUploadOutput, error) {
			up, err := svc.Upload(ctx, in.RawBody, in.DryRun)
			if err != nil {
				return nil, err
			}
			return &themeUploadOutput{Body: up}, nil
		})
	})

	op = huma.Operation{
		OperationID: "makeThemeCatalogItem", Method: http.MethodPost, Path: Prefix + "/themes/catalog-items", Tags: []string{"Themes"}, Security: Protected,
		Summary: "Make a theme's catalog item",
		Description: "Lays out a theme as an item of a catalog's themes, ready to publish in a catalog: a zip archive of themes/<id>/ with the theme.yaml, " +
			"the files it refers to, the item's recipe.yaml and an icon drawn in the theme's colors. Unpacked at the root of a catalog's directory, " +
			"such as a copy of Racksail's own catalog, the item is in place for the catalog tool to check, index and sign. The theme is checked as " +
			"the panel checks every theme and the item as the catalog tool checks every item, and the answer names every problem at once. " +
			"Nothing changes on the panel.",
		Responses: map[string]*huma.Response{"200": {Description: "The item, as a zip archive", Content: map[string]*huma.MediaType{
			"application/zip": {Schema: &huma.Schema{Type: "string", Format: "binary"}},
		}}},
	}
	Describe(&op, Info{Risk: store.RiskRead})
	huma.Register(s.api, op, func(ctx context.Context, in *themeCatalogItemInput) (*huma.StreamResponse, error) {
		pkg, t, err := s.themeItemPackage(ctx, in.Body)
		if err != nil {
			return nil, err
		}
		files, _, err := recipes.ThemeItemFiles(pkg, recipes.ThemeItem{
			Summary: in.Body.Summary, Description: in.Body.Description, Homepage: in.Body.Homepage, Source: in.Body.Source,
			Categories: in.Body.Categories, Maintainers: in.Body.Maintainers, LicenseClass: in.Body.LicenseClass,
		})
		var probs recipes.ItemProblems
		if errors.As(err, &probs) {
			fields := make([]i18n.FieldError, len(probs))
			for i, p := range probs {
				fields[i] = i18n.Field("body."+p.Field, i18n.ErrBadValue, "reason", p.Reason)
			}
			return nil, i18n.Invalid(fields...)
		}
		if err != nil {
			return nil, err
		}
		archive, err := recipes.ThemeItemArchive(t.ID, files, time.Now())
		if err != nil {
			return nil, err
		}
		// The theme's schema holds its ID and version to characters a file
		// name keeps as they are.
		name := t.ID + "-" + t.Version + ".zip"
		return &huma.StreamResponse{Body: func(hc huma.Context) {
			hc.SetHeader("Content-Type", "application/zip")
			hc.SetHeader("Content-Disposition", `attachment; filename="`+name+`"`)
			hc.SetHeader("Content-Length", strconv.Itoa(len(archive)))
			hc.BodyWriter().Write(archive)
		}}, nil
	})

	s.mux.HandleFunc("GET "+themeFilesPath, s.serveThemeFile)
	s.mux.HandleFunc("GET "+customCSSPath, s.serveCustomCSS)
	s.rawRoutes = append(s.rawRoutes, [2]string{"GET " + themeFilesPath, "the files of themes"}, [2]string{"GET " + customCSSPath, "the custom CSS"})
}

// themeItemPackage gathers the package of a theme to lay out as a catalog
// item: its theme.yaml and the files it refers to, each one named by its
// hash or else found in the themes in effect for the person. A file found
// nowhere is left out, for the package's checks to say what refers to it.
func (s *Server) themeItemPackage(ctx context.Context, in ThemeCatalogItemRequest) (map[string][]byte, *theme.Theme, error) {
	svc, err := s.themes()
	if err != nil {
		return nil, nil, err
	}
	t, err := theme.Parse(in.Theme)
	if err != nil {
		return nil, nil, i18n.Invalid(i18n.Field("body.theme", i18n.ErrBadValue, "reason", err.Error()))
	}
	doc, err := t.YAML()
	if err != nil {
		return nil, nil, err
	}
	// What a catalog's item can't hold isn't read at all, so a theme that
	// names many large files costs nothing.
	paths := t.FilePaths()
	if len(paths) > recipes.MaxThemeItemFiles {
		return nil, nil, i18n.Invalid(i18n.Field("body.theme", i18n.ErrBadValue, "reason",
			fmt.Sprintf("the theme refers to %d files, and a catalog's theme refers to at most %d", len(paths), recipes.MaxThemeItemFiles)))
	}
	for p := range in.Files {
		if !slices.Contains(paths, p) {
			return nil, nil, i18n.Invalid(i18n.Field("body.files", i18n.ErrBadValue, "reason", p+" isn't a file the theme refers to"))
		}
	}
	pkg := map[string][]byte{theme.ThemeFile: doc}
	total := len(doc)
	keep := func(p string, data []byte) error {
		total += len(data)
		if total > recipes.MaxItemBytes {
			return i18n.Invalid(i18n.Field("body.theme", i18n.ErrBadValue, "reason",
				fmt.Sprintf("the theme's files hold more than %d bytes, the most a catalog's item holds", recipes.MaxItemBytes)))
		}
		pkg[p] = data
		return nil
	}
	var inEffect []themeInEffect
	looked := false
	for _, p := range paths {
		if hash, ok := in.Files[p]; ok {
			data, _, err := svc.File(ctx, themes.ThemeSpec{Files: map[string]string{p: hash}}, p)
			if store.ErrNotFound.Is(err) {
				return nil, nil, themes.ErrFileMissing.New("path", p)
			}
			if err == nil {
				err = keep(p, data)
			}
			if err != nil {
				return nil, nil, err
			}
			continue
		}
		if !looked {
			if inEffect, err = s.themesInEffect(ctx); err != nil {
				return nil, nil, err
			}
			looked = true
		}
		for _, e := range inEffect {
			if _, ok := e.obj.Spec.Files[p]; !ok || (!e.readable && !slices.Contains(themeFileTypes, path.Ext(p))) {
				continue
			}
			data, _, err := svc.File(ctx, e.obj.Spec, p)
			if err == nil {
				err = keep(p, data)
			}
			if err != nil {
				return nil, nil, err
			}
			break
		}
	}
	return pkg, t, nil
}

// themeInEffect is a theme the person sees, and whether they may read its
// resource, which names its templates too.
type themeInEffect struct {
	obj      *store.Object[themes.ThemeSpec, themes.ThemeStatus]
	readable bool
}

// themesInEffect are the themes the signed-in person sees over Racksail's,
// the top one first: their reseller's and the server's. Their images and
// fonts are what the panel shows the person; their templates, for what the
// panel renders itself, are the person's to take only if they may read the
// theme.
func (s *Server) themesInEffect(ctx context.Context) ([]themeInEffect, error) {
	actor, err := Actor(ctx)
	if err != nil {
		return nil, err
	}
	home := store.ServerScope()
	if id := s.opts.Identity; id != nil {
		u, err := id.User(ctx, actor.Person())
		switch {
		case err == nil:
			home = u.Home
		case !store.ErrNotFound.Is(err):
			return nil, err
		}
	}
	scopes := []store.Scope{store.ServerScope()}
	reseller, err := s.resellerOf(ctx, home)
	if err != nil {
		return nil, err
	}
	if reseller != "" {
		scopes = append([]store.Scope{store.ResellerScope(reseller)}, scopes...)
	}
	var out []themeInEffect
	for _, scope := range scopes {
		obj, err := themes.Of(ctx, s.store(), scope)
		if err != nil {
			return nil, err
		}
		if obj == nil {
			continue
		}
		readable := allowed(ctx, s.authorizer(), ReadPermission(themes.Kind.Name()), auth.Target{Scope: obj.Scope, Object: obj.ID}) == nil
		out = append(out, themeInEffect{obj: obj, readable: readable})
	}
	return out, nil
}

// hasThemes reports whether the panel keeps themes, as it does unless it
// was built without their kind.
func (s *Server) hasThemes() bool {
	_, ok := s.kinds.Get(themes.Kind.Name())
	return ok
}

func (s *Server) themes() (*themes.Service, error) {
	if s.opts.Themes == nil || s.store() == nil {
		return nil, i18n.ErrUnavailable.New("what", "Themes")
	}
	return s.opts.Themes, nil
}

// themeFileTypes are the files of a theme the panel serves: its images
// and fonts, which the browser shows. Templates are for emails and pages
// the panel renders itself.
var themeFileTypes = []string{".svg", ".png", ".jpg", ".jpeg", ".webp", ".ico", ".woff2", ".woff"}

// serveThemeFile serves one of a theme's files to anyone signed in, since
// it is what the panel shows them, and to anyone at a host name whose
// sign-in screen wears the theme.
func (s *Server) serveThemeFile(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_, signedOut := Actor(ctx)
	svc, err := s.themes()
	if err != nil {
		writeProblem(w, err)
		return
	}
	id, err := store.ParseID(r.PathValue("id"))
	p := r.PathValue("path")
	if err != nil || !slices.Contains(themeFileTypes, path.Ext(p)) {
		writeProblem(w, store.ErrNotFound.New("what", "The theme file "+p))
		return
	}
	obj, err := themes.Kind.Get(ctx, s.store(), id)
	if err != nil || obj.Deleted() {
		writeProblem(w, store.ErrNotFound.New("what", "The theme file "+p))
		return
	}
	if signedOut != nil {
		shown, err := s.shownAt(ctx, hostOf(r.Host), obj.Scope)
		if err != nil {
			writeProblem(w, err)
			return
		}
		if !shown {
			writeProblem(w, signedOut)
			return
		}
	}
	data, media, err := svc.File(ctx, obj.Spec, p)
	if err != nil {
		writeProblem(w, err)
		return
	}
	serveCached(w, r, media, `"`+obj.Spec.Files[p]+`"`, data)
}

// serveCustomCSS serves the server admin's custom CSS, in the cascade
// layer and scope that keep it below personal preferences and away from
// safety-critical parts of the panel. It goes with the server's theme,
// which every sign-in screen wears, so it is served to everyone.
func (s *Server) serveCustomCSS(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	st := s.store()
	if st == nil {
		writeProblem(w, i18n.ErrUnavailable.New("what", "Themes"))
		return
	}
	obj, err := themes.Of(ctx, st, store.ServerScope())
	if err != nil {
		writeProblem(w, err)
		return
	}
	if obj == nil || obj.Spec.CustomCSS == "" {
		writeProblem(w, store.ErrNotFound.New("what", "The custom CSS"))
		return
	}
	css, err := theme.WrapCustomCSS(obj.Spec.CustomCSS)
	if err != nil {
		writeProblem(w, err)
		return
	}
	sum := sha256.Sum256([]byte(css))
	serveCached(w, r, "text/css; charset=utf-8", `"`+hex.EncodeToString(sum[:])+`"`, []byte(css))
}

// serveCached serves a file the browser keeps and asks about again each
// time, which costs a short answer while it hasn't changed.
func serveCached(w http.ResponseWriter, r *http.Request, media, etag string, data []byte) {
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("ETag", etag)
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", media)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

// sessionTheme is how the panel looks for someone who belongs at home:
// the server's theme, and their reseller's over it, the reseller being
// the one they work for or whose customer their account is.
func (s *Server) sessionTheme(ctx context.Context, home store.Scope) (*SessionTheme, error) {
	st := s.store()
	if st == nil || !s.hasThemes() {
		return nil, nil
	}
	out := &SessionTheme{Files: &SessionThemeFiles{}}
	server, err := themes.Of(ctx, st, store.ServerScope())
	if err != nil {
		return nil, err
	}
	if server != nil {
		out.Server, out.Files.Server, out.BrandName = server.Spec.Theme, themeFiles(server.ID), server.Spec.BrandName
		if server.Spec.CustomCSS != "" {
			out.CustomCSS = customCSSPath + "?v=" + strconv.FormatInt(server.Revision, 10)
		}
	}
	reseller, err := s.resellerOf(ctx, home)
	if err != nil {
		return nil, err
	}
	if reseller != "" {
		obj, err := themes.Of(ctx, st, store.ResellerScope(reseller))
		if err != nil {
			return nil, err
		}
		if obj != nil {
			out.Reseller, out.Files.Reseller = obj.Spec.Theme, themeFiles(obj.ID)
			if obj.Spec.BrandName != "" {
				out.BrandName = obj.Spec.BrandName
			}
		}
	}
	if out.Server == nil && out.Reseller == nil {
		return nil, nil
	}
	return out, nil
}

// themeFiles is where a theme's package files are served from.
func themeFiles(id store.ID) string {
	return Prefix + "/themes/" + string(id) + "/files/"
}

// resellerOf is the reseller someone who belongs at home works for, or
// whose customer their account is; none for the server's own.
func (s *Server) resellerOf(ctx context.Context, home store.Scope) (store.ID, error) {
	switch home.Level {
	case store.ScopeReseller:
		return home.ID, nil
	case store.ScopeAccount:
		if s.opts.Accounts != nil {
			return s.opts.Accounts.ResellerOf(ctx, home.ID)
		}
	}
	return "", nil
}

// hostOf is the host name of a Host header or an origin, as panel host
// names are kept.
func hostOf(hostOrOrigin string) string {
	if u, err := url.Parse(hostOrOrigin); err == nil && u.Host != "" {
		hostOrOrigin = u.Host
	}
	return auth.HostName(hostOrOrigin)
}

// panelHost finds another name the panel is served under, when the panel
// knows of any.
func (s *Server) panelHost(ctx context.Context, host string) (auth.PanelHost, bool, error) {
	if s.opts.PanelHosts == nil || host == "" {
		return auth.PanelHost{}, false, nil
	}
	return s.opts.PanelHosts.PanelHost(ctx, host)
}

// hostTheme is how the panel looks at a host name before anyone signs in:
// the server's theme, and under a reseller's own host name the reseller's
// over it, in the reseller's name rather than the server's.
func (s *Server) hostTheme(ctx context.Context, host string) (*SessionTheme, error) {
	other, ok, err := s.panelHost(ctx, host)
	if err != nil {
		return nil, err
	}
	if !ok {
		return s.sessionTheme(ctx, store.ServerScope())
	}
	out, err := s.sessionTheme(ctx, other.Owner)
	if err != nil {
		return nil, err
	}
	return s.ownBrand(ctx, out, other)
}

// ownBrand keeps a theme under another name of the panel to its owner's
// brand: the brand name of the owner's theme, or else the name the host
// goes by, never the server's.
func (s *Server) ownBrand(ctx context.Context, t *SessionTheme, other auth.PanelHost) (*SessionTheme, error) {
	brand := other.Brand
	if st := s.store(); st != nil && s.hasThemes() {
		own, err := themes.Of(ctx, st, other.Owner)
		if err != nil {
			return nil, err
		}
		if own != nil && own.Spec.BrandName != "" {
			brand = own.Spec.BrandName
		}
	}
	if brand == "" {
		return t, nil
	}
	if t == nil {
		t = &SessionTheme{}
	}
	t.BrandName = brand
	return t, nil
}

// shownAt reports whether the sign-in screen at a host name wears the
// theme of owner: the server's everywhere, and a reseller's under its own
// host name.
func (s *Server) shownAt(ctx context.Context, host string, owner store.Scope) (bool, error) {
	if owner.Level == store.ScopeServer {
		return true, nil
	}
	other, ok, err := s.panelHost(ctx, host)
	if err != nil {
		return false, err
	}
	return ok && other.Owner == owner, nil
}
