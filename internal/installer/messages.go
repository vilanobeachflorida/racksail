package installer

import (
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/system"
)

// The words of the installer's screens, its browser mode's page, what an
// unattended install and racksail install write, and the console's status
// screen and menu are ICU messages like the panel's: messages/en.json holds
// them in English, and a translation is messages/<locale>.json with the
// same keys. The installer speaks the language its answers give the
// installed system, the browser mode's page the browser's, the console the
// installed system's, and racksail install, until it has answers, the
// terminal's.
//
//go:embed messages/*.json
var messageFiles embed.FS

var (
	messagesOnce sync.Once
	messages     *i18n.Catalog
	messagesErr  error
)

// Messages returns the installer's catalog, in every language there is a
// translation for.
func Messages() *i18n.Catalog {
	messagesOnce.Do(func() { messages, messagesErr = loadMessages(messageFiles) })
	return messages
}

// MessagesErr reports what is wrong with the catalog's files, which tests
// hold to nothing.
func MessagesErr() error {
	Messages()
	return messagesErr
}

// loadMessages reads the message catalogs. A translation may only hold
// keys the English catalog has.
func loadMessages(files fs.FS) (*i18n.Catalog, error) {
	c, err := i18n.LoadCatalog(files, "messages")
	if err != nil {
		return c, fmt.Errorf("installer: %w", err)
	}
	return c, nil
}

// Words are the installer's messages in one language. The zero value is
// English.
type Words struct {
	Locale i18n.Locale
}

// WordsFor returns the words of a locale as answers files write it, such
// as en-US or de-DE, English for words it has no translation of.
func WordsFor(locale string) Words { return Words{Locale: i18n.Locale(locale)} }

// TerminalWords are the words of the language the terminal this process
// runs in names, or else the server's own, as i18n.TerminalLocale picks it:
// what racksail install says on a running server, and on the installer
// image before it has answers.
func TerminalWords() Words {
	return Words{Locale: i18n.TerminalLocale(os.Getenv, os.ReadFile, Messages().Locales())}
}

// T returns the message key with its placeholders filled in from pairs of
// names and values, such as T("installer.account.fetching", "login", "octocat").
func (w Words) T(key string, pairs ...any) string {
	var params map[string]any
	if len(pairs) > 0 {
		params = make(map[string]any, len(pairs)/2)
		for i := 0; i+1 < len(pairs); i += 2 {
			if name, ok := pairs[i].(string); ok {
				params[name] = pairs[i+1]
			}
		}
	}
	return Messages().Message(w.Locale, key, params)
}

// Language is a language the installer offers for the installed system and
// for its own screens.
type Language struct {
	// Tag is the locale as answers files write it, such as de-DE.
	Tag string
	// Name is the language in its own words, which read the same whatever
	// language the screen is in.
	Name string
}

// Languages are the languages the installer offers. They are written in
// the Latin, Greek and Cyrillic scripts, the ones the Linux console's font
// has letters for.
var Languages = []Language{
	{"en-US", "English (US)"}, {"en-GB", "English (UK)"}, {"de-DE", "Deutsch"}, {"fr-FR", "Français"},
	{"es-ES", "Español"}, {"it-IT", "Italiano"}, {"pt-PT", "Português"}, {"pt-BR", "Português (Brasil)"},
	{"nl-NL", "Nederlands"}, {"sv-SE", "Svenska"}, {"nb-NO", "Norsk bokmål"}, {"da-DK", "Dansk"},
	{"fi-FI", "Suomi"}, {"pl-PL", "Polski"}, {"cs-CZ", "Čeština"}, {"hu-HU", "Magyar"},
	{"el-GR", "Ελληνικά"}, {"ru-RU", "Русский"}, {"uk-UA", "Українська"}, {"tr-TR", "Türkçe"},
}

// LanguageName is a locale's language in its own words, or the locale
// itself when the installer doesn't offer it.
func LanguageName(tag string) string {
	for _, l := range Languages {
		if strings.EqualFold(l.Tag, tag) {
			return l.Name
		}
	}
	return tag
}

// Tag is the words' locale as a page's lang attribute names it.
func (w Words) Tag() string {
	if w.Locale == "" {
		return string(i18n.English)
	}
	return string(w.Locale)
}

// rtlLanguages are written right to left.
var rtlLanguages = []i18n.Locale{"ar", "fa", "he", "ur"}

// Direction is how text in the words' language runs: rtl or ltr.
func (w Words) Direction() string {
	if slices.Contains(rtlLanguages, w.Locale.Base()) {
		return "rtl"
	}
	return "ltr"
}

var (
	englishOnce sync.Once
	english     map[string]string
)

// MessagesIn returns the catalog's messages whose keys start with prefix,
// in the words' language with their placeholders as they are, for a
// page's script to fill in.
func MessagesIn(w Words, prefix string) map[string]string {
	englishOnce.Do(func() {
		if data, err := messageFiles.ReadFile("messages/en.json"); err == nil {
			_ = json.Unmarshal(data, &english)
		}
	})
	out := map[string]string{}
	for key := range english {
		if strings.HasPrefix(key, prefix) {
			out[key] = w.T(key)
		}
	}
	return out
}

// LocaleTag turns a POSIX locale, such as de_DE.UTF-8 or sr_RS@latin, into
// a tag such as de-DE. The C and POSIX locales, and no locale at all, are
// English, which is "".
func LocaleTag(posix string) string {
	posix, _, _ = strings.Cut(strings.TrimSpace(posix), "@")
	posix, _, _ = strings.Cut(posix, ".")
	if posix == "" || posix == "C" || posix == "POSIX" {
		return ""
	}
	return strings.ReplaceAll(posix, "_", "-")
}

// defaultLocaleFile is where Debian keeps the system's locale, which the
// install writes.
const defaultLocaleFile = i18n.SystemLocaleFile

// SystemLocale is the installed system's locale, from the LANG of
// /etc/default/locale, as a tag such as de-DE; it is "" for English or
// when the file can't be read.
func SystemLocale(ctx context.Context, b *system.Backend) string {
	data, err := b.Files.ReadFile(ctx, defaultLocaleFile, 4096)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "LANG="); ok {
			return LocaleTag(strings.Trim(v, `"'`))
		}
	}
	return ""
}

// List joins items as a sentence does in the words' language, such as
// "a, b and c".
func (w Words) List(items []string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	}
	return w.T("installer.list.and", "first", strings.Join(items[:len(items)-1], w.T("installer.list.separator")), "last", items[len(items)-1])
}
