package installer

import (
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// DefaultLocale is the locale of a server installed in English.
const DefaultLocale = "en-US"

// serverLocale is a locale the installer can give a server: a language and
// the country of the glibc locale it writes for it, de_DE.UTF-8 for de-DE.
var serverLocale = lazyregexp.New(`^[a-z]{2,3}-[A-Z]{2}$`)

// LanguageName is the name of the language of w in that language, as the
// installer lists it among the others, such as Deutsch; its tag where its
// translation doesn't name it, rather than English's name.
func LanguageName(w i18n.Words) string {
	name := w.Say("installer.language.name")
	english := i18n.Words{Catalog: w.Catalog, Locale: i18n.English}
	if w.Locale.Base() != i18n.English && name == english.Say("installer.language.name") {
		return string(w.Locale)
	}
	return name
}

// ServerLocale is the locale a server installed in the language of w gets,
// so that its console, its SSH logins and the racksail command speak that
// language too: the one the language's translation names, such as de-DE,
// or else en-US.
func ServerLocale(w i18n.Words) string {
	l := w.Say("installer.language.locale")
	if !serverLocale.MatchString(l) {
		return DefaultLocale
	}
	if lang, _, _ := strings.Cut(l, "-"); i18n.Locale(lang) != w.Locale.Base() {
		return DefaultLocale
	}
	return l
}
