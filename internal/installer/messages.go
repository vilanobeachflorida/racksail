package installer

import (
	"embed"
	"os"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// What the installer, the server's console and its SSH login message say
// are ICU messages like the panel's: messages/en.json holds them in
// English, and a translation is messages/<locale>.json with the same keys.
// The terminal installer, the console and the login message speak the
// language of the system they run in, and the browser mode the one the
// browser asks for.
//
//go:embed messages/*.json
var messageFiles embed.FS

var (
	messagesOnce sync.Once
	messages     *i18n.Catalog
	messagesErr  error
)

// Messages returns the catalog of the installer's and the console's words,
// in every language there is a translation for.
func Messages() *i18n.Catalog {
	messagesOnce.Do(func() { messages, messagesErr = i18n.LoadCatalog(messageFiles, "messages") })
	return messages
}

// MessagesErr says what is wrong with the translations, if anything; the
// catalog leaves out those it can't use.
func MessagesErr() error {
	Messages()
	return messagesErr
}

// WordsIn are the installer's words in a locale.
func WordsIn(l i18n.Locale) i18n.Words {
	return i18n.Words{Catalog: Messages(), Locale: l}
}

// English are the installer's words in English, which logs and answers
// files keep to.
func English() i18n.Words { return WordsIn(i18n.English) }

// AndList writes items as a list ending in "and", as the language of w
// does.
func AndList(w i18n.Words, items []string) string {
	if len(items) == 0 {
		return ""
	}
	out := items[0]
	for _, item := range items[1:] {
		out = w.Say("installer.list.and", "first", out, "last", item)
	}
	return out
}

// TerminalWords are the installer's words in the language of the system
// this process runs in, as i18n.TerminalLocale picks it.
func TerminalWords() i18n.Words {
	return WordsIn(i18n.TerminalLocale(os.Getenv, os.ReadFile, Messages().Locales()))
}
