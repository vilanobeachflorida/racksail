package edge

import (
	"crypto/rand"
	"embed"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"net"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// The pages the edge answers with itself, such as a site's missing page or
// its firewall's refusal, are in the language the visitor's browser asks
// for. Their words are ICU messages like the UI's: messages/en.json holds
// them in English, and a translation is messages/<locale>.json with the
// same keys.
//
//go:embed messages/*.json
var messageFiles embed.FS

var (
	pageWordsOnce sync.Once
	pageWords     *i18n.Catalog
	pageWordsErr  error
)

var localeFile = lazyregexp.New(`^([a-z]{2,3}(-[A-Za-z0-9]{2,8})*)\.json$`)

// Messages returns the catalog of the edge's pages' words, in every
// language there is a translation for, and what is wrong with the
// translations.
func Messages() (*i18n.Catalog, error) {
	pageWordsOnce.Do(func() { pageWords, pageWordsErr = loadMessages(messageFiles) })
	return pageWords, pageWordsErr
}

// loadMessages reads the catalogs. A translation may only hold keys the
// English catalog has; one that holds others is left out.
func loadMessages(files fs.FS) (*i18n.Catalog, error) {
	c := i18n.NewCatalog()
	read := func(name string) (map[string]string, error) {
		data, err := fs.ReadFile(files, path.Join("messages", name))
		if err != nil {
			return nil, err
		}
		var m map[string]string
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("edge: messages/%s: %w", name, err)
		}
		return m, nil
	}
	english, err := read("en.json")
	if err != nil {
		return c, err
	}
	c.Add(i18n.English, english)
	entries, err := fs.ReadDir(files, "messages")
	if err != nil {
		return c, err
	}
	var errs []string
	for _, e := range entries {
		m := localeFile.FindStringSubmatch(e.Name())
		switch {
		case m == nil:
			errs = append(errs, "messages/"+e.Name()+" isn't named after a locale")
			continue
		case m[1] == string(i18n.English):
			continue
		}
		translated, err := read(e.Name())
		if err != nil {
			errs = append(errs, err.Error())
			continue
		}
		var extra []string
		for key := range translated {
			if _, ok := english[key]; !ok {
				extra = append(extra, key)
			}
		}
		if len(extra) > 0 {
			slices.Sort(extra)
			errs = append(errs, fmt.Sprintf("messages/%s has %s, which English doesn't", e.Name(), strings.Join(extra, ", ")))
			continue
		}
		c.Add(i18n.Locale(m[1]), translated)
	}
	if len(errs) > 0 {
		return c, fmt.Errorf("edge: %s", strings.Join(errs, "; "))
	}
	return c, nil
}

// MaxPage is the largest page a rule carries, its error template too.
const MaxPage = maxRuleBody

// pageMessages is the catalog pages take their words from.
var pageMessages = Messages

// The marks a page the panel renders holds in place of what the edge only
// knows when it answers: the visitor's language and its direction, the
// status, the page's words in that language, the name asked for and the
// request's ID. Templates escape variables for where they stand, and none
// of these characters needs escaping anywhere, so a mark comes out of a
// template as it went in.
const (
	MarkLang      = "@@racksail.lang@@"
	MarkDir       = theme.DirMark
	MarkStatus    = "@@racksail.status@@"
	MarkTitle     = "@@racksail.title@@"
	MarkMessage   = "@@racksail.message@@"
	MarkSite      = "@@racksail.site@@"
	MarkRequestID = "@@racksail.request@@"
)

// Pages the edge answers with, by the words they say.
const (
	PageNoSite        = "no_site"
	PageNoPreview     = "no_preview"
	PageMisconfigured = "misconfigured"
	PageNotFound      = "not_found"
	PageForbidden     = "forbidden"
	PageUnavailable   = "unavailable"
	PageError         = "error"
	PageBadRequest    = "bad_request"
	PagePassword      = "password"
	PageMethod        = "method"
	PageTooLarge      = "too_large"
	PageBots          = "bots"
	PageRateLimited   = "rate_limited"
	PageFirewall      = "firewall"
	PageAddress       = "address"
	PageHotlink       = "hotlink"
	PageMaintenance   = "maintenance"
	PageSuspended     = "suspended"
)

// ErrorTemplate renders a theme's error template, with its colors, logo
// and brand, with the marks in place of the variables the edge fills in,
// as a route's Rules.ErrorTemplate: one page for every error, whatever
// the site and language.
func ErrorTemplate(pkg *theme.Package, brand string) (string, error) {
	return pkg.Render(theme.TemplateError, errorVars(brand))
}

// MaxErrorTemplate is how large an error template the panel renders may
// be with the theme's logo: every route of a site carries its template,
// so a larger logo is left out of it.
const MaxErrorTemplate = 32 << 10

// FitErrorTemplate renders a theme's error template as ErrorTemplate
// does, no larger than MaxErrorTemplate, leaving out a logo that doesn't
// fit, as theme.Package.RenderWithin does.
func FitErrorTemplate(pkg *theme.Package, brand string) (string, bool) {
	return pkg.RenderWithin(theme.TemplateError, errorVars(brand), MaxErrorTemplate)
}

func errorVars(brand string) map[string]string {
	return map[string]string{
		"lang": MarkLang, "dir": MarkDir, "brandName": brand, "siteName": MarkSite,
		"status": MarkStatus, "title": MarkTitle, "message": MarkMessage, "requestId": MarkRequestID,
	}
}

// defaultLook is the page of routes without an error template of their
// own: Racksail's theme and error template.
var defaultLook = sync.OnceValue(func() string {
	page, err := ErrorTemplate(&theme.Package{Theme: theme.Default()}, "Racksail")
	if err != nil {
		return "<!doctype html><html lang=\"" + MarkLang + "\" dir=\"" + MarkDir + "\"><meta charset=\"utf-8\"><title>" + MarkTitle +
			"</title><h1>" + MarkTitle + "</h1><p>" + MarkMessage + "</p></html>"
	}
	return page
})

// rtlLanguages are written right to left.
var rtlLanguages = []string{"ar", "fa", "he", "ur"}

// varPage holds the ID of the page the edge answered a request with, for
// the access log. The router sets it empty for requests the access log
// keeps, so only pages someone can find again get an ID, and only those
// that show it.
const varPage = "racksail.page"

var pageIDs = base32.StdEncoding.WithPadding(base32.NoPadding)

// newPageID names a page the edge answers with, which the page shows and
// the route's access log keeps, so whoever saw it can say which it was.
func newPageID() string {
	var b [6]byte
	rand.Read(b[:])
	return strings.ToLower(pageIDs.EncodeToString(b[:]))
}

// fillPage writes in a page's marks for a request: the words of page in
// the language the request asks for, the status, the name asked for when
// a route serves it, and the page's ID. Words may tell whether the page
// shows an ID with {id, select, shown {…} other {…}}, so they only ask a
// visitor to quote one that is there.
func fillPage(src string, r *http.Request, status int, page, id string) (body string, locale i18n.Locale) {
	words, _ := pageMessages()
	locale = i18n.English
	if words != nil {
		locale = i18n.Negotiate(r.Header.Get("Accept-Language"), words.Locales())
	}
	shown := map[string]any{"id": "none"}
	if id != "" {
		shown["id"] = "shown"
	}
	say := func(key string) string {
		if words == nil {
			return key
		}
		return words.Message(locale, "edge.page."+page+"."+key, shown)
	}
	dir := "ltr"
	if slices.Contains(rtlLanguages, string(locale.Base())) {
		dir = "rtl"
	}
	// A name no route serves isn't repeated back to whoever asked.
	host := ""
	if page != PageNoSite {
		host = r.Host
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h
		}
	}
	rep := strings.NewReplacer(
		MarkLang, html.EscapeString(string(locale)), MarkDir, dir, MarkStatus, strconv.Itoa(status),
		MarkTitle, html.EscapeString(say("title")), MarkMessage, html.EscapeString(say("message")),
		MarkSite, html.EscapeString(host), MarkRequestID, html.EscapeString(id),
	)
	return rep.Replace(src), locale
}

// writePage answers a request with a page in a look, the edge's own when
// look is empty.
func writePage(w http.ResponseWriter, r *http.Request, look string, status int, page string) {
	if look == "" {
		look = defaultLook()
	}
	id := ""
	if _, logged := caddyhttp.GetVar(r.Context(), varPage).(string); logged && strings.Contains(look, MarkRequestID) {
		id = newPageID()
		caddyhttp.SetVar(r.Context(), varPage, id)
	}
	body, locale := fillPage(look, r, status, page, id)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Language", string(locale))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Add("Vary", "Accept-Language")
	w.WriteHeader(status)
	w.Write([]byte(body))
}

// pageHandler answers with a page in the visitor's language: a rule's own
// page whose marks it fills in, such as a site's maintenance page, or the
// route's error template with the words of a page.
type pageHandler struct {
	Status int `json:"status"`
	// Page names the words the marks take.
	Page string `json:"page"`
	// Body is the page with its marks; the edge's own look when empty.
	Body       string `json:"body,omitempty"`
	RetryAfter int    `json:"retryAfter,omitempty"`
}

// CaddyModule implements caddy.Module.
func (*pageHandler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{ID: "http.handlers.racksail_page", New: func() caddy.Module { return new(pageHandler) }}
}

// ServeHTTP implements caddyhttp.MiddlewareHandler.
func (h *pageHandler) ServeHTTP(w http.ResponseWriter, r *http.Request, _ caddyhttp.Handler) error {
	if h.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(h.RetryAfter))
	}
	writePage(w, r, h.Body, h.Status, h.Page)
	return nil
}

// pageModule is the handler that answers with a page.
func pageModule(status int, page, body string, retryAfter int) json.RawMessage {
	return module("racksail_page", obj{"status": status, "page": page, "body": body, "retryAfter": retryAfter})
}

var _ caddyhttp.MiddlewareHandler = (*pageHandler)(nil)
