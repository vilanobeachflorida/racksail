package themes

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"slices"
	"sort"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/changeset"
	"github.com/vilanobeachflorida/racksail/internal/hooks"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// ErrBadPackage refuses a theme package the panel can't use.
var ErrBadPackage = i18n.Define("themes.bad_package", http.StatusUnprocessableEntity, "The theme package can't be used: {reason}")

// Keep is how long a file no theme uses is kept, so undoing a change to a
// theme within that time still finds its files.
const Keep = 30 * 24 * time.Hour

// Options are what a Service works with.
type Options struct {
	Files Files
	// Store holds the themes, whose files are kept while they use them.
	Store store.Reader
	Log   *slog.Logger
	Now   func() time.Time
}

// Service keeps the themes' files: what uploading a package keeps, what
// the panel serves, and what goes once no theme uses it.
type Service struct {
	opts Options
}

// New returns a service.
func New(opts Options) *Service {
	if opts.Files == nil {
		opts.Files = NewMemoryFiles()
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Service{opts: opts}
}

// ThemeUpload is a theme package as uploaded: its theme, and the files it
// refers to, ready to be a core.theme resource's spec.
type ThemeUpload struct {
	Theme json.RawMessage   `json:"theme" doc:"The package's theme, as the JSON of its theme.yaml"`
	Files map[string]string `json:"files" doc:"The files the theme refers to, such as logos and fonts, by their paths in the package, as the SHA-256 of their contents"`
}

// Upload reads a theme package, a zip archive, checks it as the panel
// checks every theme and keeps its files, unless dry is set. What it
// answers is what a core.theme resource names.
func (s *Service) Upload(ctx context.Context, archive []byte, dry bool) (*ThemeUpload, error) {
	pkg, err := theme.ReadArchive(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return nil, ErrBadPackage.New("reason", err.Error())
	}
	doc, err := json.Marshal(pkg.Theme)
	if err != nil {
		return nil, err
	}
	out := &ThemeUpload{Theme: doc, Files: map[string]string{}}
	now := s.opts.Now()
	for _, p := range pkg.Theme.FilePaths() {
		data := pkg.Files[p]
		if dry {
			out.Files[p] = Hash(data)
			continue
		}
		if out.Files[p], err = s.opts.Files.Put(ctx, data, now); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// File returns one of a theme's files by its path in the package, with
// its media type.
func (s *Service) File(ctx context.Context, spec ThemeSpec, p string) ([]byte, string, error) {
	hash, ok := spec.Files[p]
	if !ok {
		return nil, "", store.ErrNotFound.New("what", "The theme's file "+p)
	}
	data, err := s.opts.Files.Get(ctx, hash)
	if err != nil {
		return nil, "", err
	}
	return data, mediaType(p), nil
}

// mediaType is what a theme's file is served as, by the extension the
// package's checks held it to.
func mediaType(p string) string {
	switch path.Ext(p) {
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".ico":
		return "image/vnd.microsoft.icon"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".html":
		return "text/html; charset=utf-8"
	}
	return "application/octet-stream"
}

// Hooks are the service's own hooks: a theme being set must have its
// files, and its package, theme and files together, must pass the checks
// an upload does, so no theme names a file that isn't what its name says.
func (s *Service) Hooks() []hooks.Registration {
	check := func(ctx context.Context, c *hooks.Context) error {
		if c.Change == nil {
			return nil
		}
		var spec ThemeSpec
		if err := json.Unmarshal(c.Change.After, &spec); err != nil {
			return nil
		}
		return s.check(ctx, spec)
	}
	var out []hooks.Registration
	for _, op := range []string{"create", "update"} {
		out = append(out, hooks.Registration{
			Point: hooks.KindPoint(Kind.Name(), op, changeset.StageValidate), Kind: hooks.Validate,
			Owner: hooks.OwnerCore + ":themes", Label: "The panel's themes", Security: true, Priority: -1000, OnValidate: check,
		})
	}
	return out
}

// check checks a theme with its files, as a package.
func (s *Service) check(ctx context.Context, spec ThemeSpec) error {
	paths := make([]string, 0, len(spec.Files))
	for p := range spec.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	files := map[string][]byte{theme.ThemeFile: spec.Theme}
	for _, p := range paths {
		data, err := s.opts.Files.Get(ctx, spec.Files[p])
		if store.ErrNotFound.Is(err) {
			return ErrFileMissing.New("path", p)
		}
		if err != nil {
			return err
		}
		files[p] = data
	}
	if _, err := theme.CheckPackage(files); err != nil {
		return i18n.Invalid(i18n.Field("spec.files", i18n.ErrBadValue, "reason", err.Error()))
	}
	return nil
}

// Of returns the theme of an owner, the server or a reseller, or nil when
// it has none.
func Of(ctx context.Context, rd store.Reader, owner store.Scope) (*store.Object[ThemeSpec, ThemeStatus], error) {
	list, _, err := Kind.List(ctx, rd, store.Query{Scopes: []store.Scope{owner}, Limit: 1})
	if err != nil {
		return nil, err
	}
	for _, obj := range list {
		if !obj.Deleted() && obj.Scope == owner {
			return obj, nil
		}
	}
	return nil, nil
}

// Package returns the theme an owner's people see, the server's or a
// reseller's, ready to render the email and visitor page templates: the
// owner's own theme, the server's for a reseller without one, or
// Racksail's, with the files its templates use, the templates themselves
// and its logo. brand is the name the theme stands for, empty when it
// names none.
func (s *Service) Package(ctx context.Context, rd store.Reader, owner store.Scope) (pkg *theme.Package, brand string, err error) {
	owners := []store.Scope{owner}
	if owner.Level != store.ScopeServer {
		owners = append(owners, store.ServerScope())
	}
	for _, o := range owners {
		obj, err := Of(ctx, rd, o)
		if err != nil {
			return nil, "", err
		}
		if obj == nil {
			continue
		}
		t, err := obj.Spec.Parse()
		if err != nil {
			return nil, "", err
		}
		pkg := &theme.Package{Theme: *t, Files: map[string][]byte{}}
		tpl, a := t.Templates, t.Assets
		for _, p := range []string{tpl.Email, tpl.Error, tpl.Maintenance, tpl.Suspended, a.LogoLight, a.Mark} {
			if p == "" || pkg.Files[p] != nil {
				continue
			}
			data, _, err := s.File(ctx, obj.Spec, p)
			if err != nil {
				return nil, "", err
			}
			pkg.Files[p] = data
		}
		return pkg, obj.Spec.BrandName, nil
	}
	return &theme.Package{Theme: theme.Default()}, "", nil
}

// ThemeOf returns what dresses notifications for an owner, named as the
// API writes scopes, such as reseller:<id>, in the themes rd reads: the
// theme Package returns.
func (s *Service) ThemeOf(rd store.Reader) func(ctx context.Context, owner string) (*theme.Package, error) {
	return func(ctx context.Context, owner string) (*theme.Package, error) {
		scope, err := store.ParseScope(owner)
		if err != nil {
			return nil, err
		}
		pkg, _, err := s.Package(ctx, rd, scope)
		return pkg, err
	}
}

// Run keeps the files the themes use and forgets the others once Keep has
// passed, daily and as it starts, until ctx ends.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		if err := s.Collect(ctx); err != nil && ctx.Err() == nil {
			s.opts.Log.Warn("forgetting the files no theme uses", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Collect marks the files the themes use as used now, and forgets the
// files no theme has used for Keep.
func (s *Service) Collect(ctx context.Context) error {
	if s.opts.Store == nil {
		return nil
	}
	var used []string
	cursor := ""
	for {
		page, next, err := Kind.List(ctx, s.opts.Store, store.Query{Cursor: cursor, Limit: store.MaxLimit})
		if err != nil {
			return err
		}
		for _, obj := range page {
			for _, h := range obj.Spec.Files {
				if !slices.Contains(used, h) {
					used = append(used, h)
				}
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	now := s.opts.Now()
	if err := s.opts.Files.Seen(ctx, used, now); err != nil {
		return err
	}
	n, err := s.opts.Files.Forget(ctx, now.Add(-Keep))
	if err != nil {
		return err
	}
	if n > 0 {
		s.opts.Log.Info("forgot the files no theme used", "files", n, "after", fmt.Sprint(Keep))
	}
	return nil
}
