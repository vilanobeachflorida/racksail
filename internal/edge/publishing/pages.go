package publishing

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/auth/account"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
	"github.com/vilanobeachflorida/racksail/internal/store"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/theme/themes"
)

// The pages people see while signing in to a publication, on its host or
// the panel's, are in the language their browser asks for and the theme of
// whoever hosts what the publication belongs to. Their words are ICU
// messages like the UI's: messages/en.json holds them in English, and a
// translation is messages/<locale>.json with the same keys.
//
//go:embed messages/*.json
var messageFiles embed.FS

var (
	messagesOnce sync.Once
	messages     *i18n.Catalog
	messagesErr  error
)

var localeFile = lazyregexp.New(`^([a-z]{2,3}(-[A-Za-z0-9]{2,8})*)\.json$`)

// Messages returns the catalog of the sign-in pages' words, in every
// language there is a translation for, and what is wrong with the
// translations.
func Messages() (*i18n.Catalog, error) {
	messagesOnce.Do(func() { messages, messagesErr = loadMessages(messageFiles) })
	return messages, messagesErr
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
			return nil, fmt.Errorf("publishing: messages/%s: %w", name, err)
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
		return c, fmt.Errorf("publishing: %s", strings.Join(errs, "; "))
	}
	return c, nil
}

// rtlLanguages are written right to left.
var rtlLanguages = []string{"ar", "fa", "he", "ur"}

// words are a page's words in the language a request asks for.
type words struct {
	catalog *i18n.Catalog
	locale  i18n.Locale
}

func (s *Service) wordsFor(r *http.Request) words {
	return words{catalog: s.catalog, locale: i18n.Negotiate(r.Header.Get("Accept-Language"), s.catalog.Locales())}
}

func (w words) say(key string, params map[string]any) string {
	return w.catalog.Message(w.locale, key, params)
}

func (w words) dir() string {
	if slices.Contains(rtlLanguages, string(w.locale.Base())) {
		return "rtl"
	}
	return "ltr"
}

// look is how a page looks: the theme of whoever hosts what a publication
// belongs to, and their name.
type look struct {
	theme *theme.Theme
	brand string
}

// lookOf finds the look of a scope's pages: the theme of its reseller, the
// account's reseller for an account's, else the server's, else Racksail's
// own. Packages' own template files stay with the panel, so pages take the
// theme's colors and name with the default templates, as the pages the edge
// shows a site's visitors do.
func (s *Service) lookOf(ctx context.Context, scope store.Scope) look {
	out := look{brand: "Racksail"}
	if s.opts.Store == nil {
		return out
	}
	scopes := []store.Scope{store.ServerScope()}
	switch scope.Level {
	case store.ScopeReseller:
		scopes = append([]store.Scope{scope}, scopes...)
	case store.ScopeAccount:
		if acct, err := account.Kind.Get(ctx, s.opts.Store, scope.ID); err == nil && acct.Spec.Reseller != "" {
			scopes = append([]store.Scope{store.ResellerScope(acct.Spec.Reseller)}, scopes...)
		}
	}
	for _, sc := range scopes {
		obj, err := themes.Of(ctx, s.opts.Store, sc)
		if err != nil || obj == nil {
			continue
		}
		t, err := theme.Parse(obj.Spec.Theme)
		if err != nil {
			continue
		}
		out.theme = t
		if obj.Spec.BrandName != "" {
			out.brand = obj.Spec.BrandName
		}
		return out
	}
	return out
}

// pageText is what a page says: its title and message, by their keys.
type pageText struct {
	title, message string
	params         map[string]any
}

// extra is markup a page adds to the template's: in its head, as a
// refresh does, and at the end of its main content, as a link does.
type extra struct{ head, body string }

// render writes a page in a look and the request's language. site names
// what the page is about, such as the publication's host.
func (s *Service) render(w http.ResponseWriter, r *http.Request, lk look, status int, text pageText, site string, more extra) {
	say := s.wordsFor(r)
	title, message := say.say(text.title, text.params), say.say(text.message, text.params)
	t := theme.Default()
	if lk.theme != nil {
		t = *lk.theme
	}
	body := ""
	if src, err := theme.DefaultTemplate(theme.TemplateError); err == nil {
		body, err = t.RenderTemplate(theme.TemplateError, src, map[string]string{
			"lang": string(say.locale), "dir": say.dir(), "brandName": lk.brand, "siteName": site,
			"status": strconv.Itoa(status), "title": title, "message": message,
		}, nil)
		if err != nil {
			body = ""
		}
	}
	if body == "" {
		body = `<!doctype html><html lang="` + html.EscapeString(string(say.locale)) + `"><head><meta charset="utf-8"><title>` + html.EscapeString(title) +
			`</title></head><body><h1>` + html.EscapeString(title) + `</h1><p>` + html.EscapeString(message) + `</p></body></html>`
	}
	body = insert(body, "<head>", more.head, true)
	body = insert(body, "</main>", more.body, false)
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Language", string(say.locale))
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	h.Add("Vary", "Accept-Language")
	w.WriteHeader(status)
	w.Write([]byte(body))
}

// insert puts markup after the first of a tag, or before it, in a page;
// a page without the tag gets it at the end of the body.
func insert(page, tag, markup string, after bool) string {
	if markup == "" {
		return page
	}
	i := strings.Index(page, tag)
	switch {
	case i < 0:
		i = strings.LastIndex(page, "</body>")
		if i < 0 {
			return page + markup
		}
	case after:
		i += len(tag)
	}
	return page[:i] + markup + page[i:]
}
