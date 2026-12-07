package cli

import (
	"embed"
	"os"
	"sync"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// What the racksail command says to whoever runs it is ICU messages like
// the panel's: messages/en.json holds them in English, and a translation is
// messages/<locale>.json with the same keys. The command speaks the
// language of the terminal it runs in. Its help is English, as the API
// reference it's built from is.
//
//go:embed messages/*.json
var messageFiles embed.FS

var (
	messagesOnce sync.Once
	messages     *i18n.Catalog
	messagesErr  error
)

// Messages returns the catalog of the racksail command's words, in every
// language there is a translation for.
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

// words are the command's words in the language of the terminal it runs
// in. Tests set them to speak another.
var words = sync.OnceValue(func() i18n.Words { return wordsFor(Messages(), os.Getenv, os.ReadFile) })

// wordsFor are a catalog's words in the language a terminal's environment
// names, or else the server's, as i18n.TerminalLocale picks it.
func wordsFor(c *i18n.Catalog, getenv func(string) string, readFile func(string) ([]byte, error)) i18n.Words {
	return i18n.Words{Catalog: c, Locale: i18n.TerminalLocale(getenv, readFile, c.Locales())}
}

// Say returns one of the racksail command's messages in the language of
// the terminal it runs in, with its placeholders filled from params given
// as name, value pairs.
func Say(key string, params ...any) string { return words().Say(key, params...) }

// Error is one of the command's messages as an error.
func Error(key string, params ...any) error { return &saidError{msg: Say(key, params...)} }

// Wrap is one of the command's messages as an error that wraps err, which
// the message says as its {error} placeholder.
func Wrap(err error, key string, params ...any) error {
	return &saidError{msg: Say(key, append(params, "error", err.Error())...), err: err}
}

// saidError is a message said as an error, with what caused it.
type saidError struct {
	msg string
	err error
}

func (e *saidError) Error() string { return e.msg }
func (e *saidError) Unwrap() error { return e.err }
