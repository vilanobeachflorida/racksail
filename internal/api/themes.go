package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"

	"github.com/danielgtaylor/huma/v2"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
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

	s.mux.HandleFunc("GET "+themeFilesPath, s.serveThemeFile)
	s.mux.HandleFunc("GET "+customCSSPath, s.serveCustomCSS)
	s.rawRoutes = append(s.rawRoutes, [2]string{"GET " + themeFilesPath, "the files of themes"}, [2]string{"GET " + customCSSPath, "the custom CSS"})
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
