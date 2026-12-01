// Package themes keeps the themes the panel applies over Racksail's own:
// the server's, which an admin sets, and each reseller's, which their
// customers see over the server's. A theme is a core.theme resource, so
// setting one is a change like any other, with a preview, undo, history
// and the audit log; the files its package brings, such as logos and
// fonts, are kept apart by the SHA-256 of their contents, which the
// resource names.
package themes

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"unicode"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// ThemeSpec is a theme set for the server, or for a reseller's customers.
type ThemeSpec struct {
	Theme json.RawMessage `json:"theme" doc:"The theme, as the JSON of its package's theme.yaml: its tokens, and the files it refers to by their paths in the package"`
	// Files are the package's files the theme refers to, by path, as the
	// SHA-256 of their contents, hex-encoded.
	Files     map[string]string `json:"files,omitempty" doc:"The package's files the theme refers to, such as logos and fonts, by their paths in the package, as the SHA-256 of their contents; the panel keeps them once the package is uploaded"`
	BrandName string            `json:"brandName,omitempty" maxLength:"64" doc:"The name the theme's logos stand for, such as the company's, which the panel shows where it would say Racksail"`
	// CustomCSS is the server admin's own CSS, which only the server's
	// theme has.
	CustomCSS string `json:"customCSS,omitempty" maxLength:"65536" doc:"CSS a server admin wrote for their own server, which the panel adds after the theme; only the server's theme has it, and it's off while empty. It can't load anything from the network or restyle safety-critical parts of the panel"`
}

// ThemeStatus is how a theme is: kept, since there is nothing to carry
// out on the server for it.
type ThemeStatus struct {
	store.Status
}

// Errors of themes.
var (
	ErrFileMissing = i18n.Define("themes.file_missing", http.StatusConflict, "The theme's file {path} isn't kept any more. Upload the theme's package again.")
	ErrNoCustomCSS = i18n.Define("themes.custom_css_server_only", http.StatusUnprocessableEntity, "Only the server's theme can have custom CSS, which a server admin writes for their own server.")
)

// Kind is core.theme.
var Kind = store.Define[ThemeSpec, ThemeStatus](store.KindInfo{
	Name: "core.theme", Prefix: "theme", Scope: store.ScopeServer, Levels: []store.ScopeLevel{store.ScopeReseller}, Singleton: true,
	Title: "Theme", Plural: "themes",
	Description: "How the panel looks over Racksail's own theme: the server's theme, which an admin sets, or a reseller's, " +
		"which their customers see over the server's. A theme is a package of design tokens, fonts and images, with no code; " +
		"upload its package to POST /api/v1/themes/packages first, which answers with the theme and its files for this resource.",
	// Custom CSS restyles the whole panel for everyone, so changing a theme
	// is more than a small change.
	Risks: store.Risks{Create: store.RiskMedium, Update: store.RiskMedium, Delete: store.RiskLow},
	UI: store.UIHints{
		Icon: "paintbrush", TitleField: "brandName", Hidden: true,
		Fields: map[string]store.FieldHint{
			"theme": {Order: 0, Widget: "code"}, "brandName": {Order: 1}, "customCSS": {Order: 2, Widget: "code", Advanced: true},
			"files": {Advanced: true},
		},
	},
	// Its files are kept in the panel's database.
	Backup: store.Backup{SettingsOnly: true},
}).WithValidator(validate)

func init() {
	store.RegisterKind(Kind)
}

// Parse reads the theme of a spec, as checked when it was set.
func (s ThemeSpec) Parse() (*theme.Theme, error) {
	return theme.Parse(s.Theme)
}

// validate checks a theme as far as it can without its files: the theme
// itself, as a package's theme.yaml is checked, every file it refers to
// named by the hash of its contents and no other, the brand name, and
// custom CSS only on the server's theme, checked as the panel serves it.
// That the files are there and are what their names say is checked when
// the change is made (Service.Hooks).
func validate(ctx context.Context, obj, old *store.Object[ThemeSpec, ThemeStatus]) error {
	var fields []i18n.FieldError
	bad := func(path, reason string) {
		fields = append(fields, i18n.Field(path, i18n.ErrBadValue, "reason", reason))
	}
	t, err := obj.Spec.Parse()
	if err != nil {
		bad("spec.theme", err.Error())
	} else {
		used := t.FilePaths()
		for _, p := range used {
			hash, ok := obj.Spec.Files[p]
			switch {
			case !ok:
				bad("spec.files", fmt.Sprintf("the theme refers to %s, which isn't among its files", p))
			case !validHash(hash):
				bad("spec.files."+p, "use the SHA-256 of the file's contents, as 64 lowercase hexadecimal digits")
			}
		}
		var extra []string
		for p := range obj.Spec.Files {
			if !slices.Contains(used, p) {
				extra = append(extra, p)
			}
		}
		sort.Strings(extra)
		for _, p := range extra {
			bad("spec.files."+p, "the theme doesn't refer to this file")
		}
	}
	if name := obj.Spec.BrandName; name != strings.TrimSpace(name) || strings.ContainsFunc(name, unicode.IsControl) {
		bad("spec.brandName", "use the name alone, without spaces around it or control characters")
	}
	if css := obj.Spec.CustomCSS; css != "" {
		if obj.Scope.Level != store.ScopeServer {
			return ErrNoCustomCSS.New()
		}
		if err := theme.CheckCustomCSS(css); err != nil {
			bad("spec.customCSS", err.Error())
		}
	}
	if len(fields) > 0 {
		return i18n.Invalid(fields...)
	}
	return nil
}

func validHash(h string) bool {
	if len(h) != 64 || strings.ToLower(h) != h {
		return false
	}
	_, err := hex.DecodeString(h)
	return err == nil
}
