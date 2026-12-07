package i18n

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
)

func TestWordsSay(t *testing.T) {
	c := NewCatalog()
	c.Add(English, map[string]string{"cli.removed": "Removed {count, plural, one {# profile} other {# profiles}}.", "cli.hello": "Hello, {name}."})
	c.Add("de", map[string]string{"cli.hello": "Hallo, {name}."})
	de := Words{Catalog: c, Locale: "de-AT"}
	if got := de.Say("cli.hello", "name", "Ana"); got != "Hallo, Ana." {
		t.Errorf("a translated message, through its base language: %q", got)
	}
	if got := de.Say("cli.removed", "count", 2); got != "Removed 2 profiles." {
		t.Errorf("English for what nobody translated: %q", got)
	}
	if got := (Words{}).Say("cli.hello"); got != "cli.hello" {
		t.Errorf("without a catalog, the key: %q", got)
	}
}

func TestLoadCatalog(t *testing.T) {
	files := fstest.MapFS{
		"messages/en.json":      {Data: []byte(`{"x.title": "Title", "x.body": "Body of {name}"}`)},
		"messages/pt-BR.json":   {Data: []byte(`{"x.title": "Título"}`)},
		"messages/de.json":      {Data: []byte(`{"x.title": "Titel", "x.stray": "Weg"}`)},
		"messages/english.json": {Data: []byte(`{}`)},
	}
	c, err := LoadCatalog(files, "messages")
	if err == nil || !strings.Contains(err.Error(), "messages/de.json has x.stray, which English doesn't") || !strings.Contains(err.Error(), "messages/english.json isn't named after a locale") {
		t.Errorf("a stray key and a file not named after a locale: %v", err)
	}
	if got := c.Message("pt-BR", "x.title", nil); got != "Título" {
		t.Errorf("the good translation is kept: %q", got)
	}
	if got := c.Message("de", "x.title", nil); got != "Title" {
		t.Errorf("the bad translation is left out: %q", got)
	}
	if got := c.Message("pt-BR", "x.body", map[string]any{"name": "Ana"}); got != "Body of Ana" {
		t.Errorf("English for what isn't translated: %q", got)
	}
	if _, err := LoadCatalog(fstest.MapFS{"messages/de.json": {Data: []byte(`{}`)}}, "messages"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a catalog without English: %v", err)
	}
	if _, err := LoadCatalog(fstest.MapFS{"messages/en.json": {Data: []byte(`{"x":`)}}, "messages"); err == nil {
		t.Error("English that isn't JSON is refused")
	}
}

func TestTerminalLocale(t *testing.T) {
	available := []Locale{"de", "en", "fr", "pt-BR"}
	env := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }
	system := func(content string) func(string) ([]byte, error) {
		return func(name string) ([]byte, error) {
			if name != SystemLocaleFile {
				t.Errorf("read %s, want %s", name, SystemLocaleFile)
			}
			if content == "" {
				return nil, fs.ErrNotExist
			}
			return []byte(content), nil
		}
	}
	for _, c := range []struct {
		name   string
		env    map[string]string
		system string
		want   Locale
	}{
		{"LANG", map[string]string{"LANG": "de_DE.UTF-8"}, "", "de"},
		{"LC_ALL wins", map[string]string{"LC_ALL": "fr_FR.UTF-8", "LC_MESSAGES": "de_DE.UTF-8", "LANG": "de_DE.UTF-8"}, "", "fr"},
		{"LC_MESSAGES before LANG", map[string]string{"LC_MESSAGES": "fr_CA", "LANG": "de_DE.UTF-8"}, "", "fr"},
		{"an exact match", map[string]string{"LANG": "pt_BR.UTF-8"}, "", "pt-BR"},
		{"the same language", map[string]string{"LANG": "pt_PT.UTF-8"}, "", "pt-BR"},
		{"a modifier", map[string]string{"LANG": "de_DE.UTF-8@euro"}, "", "de"},
		{"LANGUAGE first", map[string]string{"LANGUAGE": "sv:fr", "LANG": "de_DE.UTF-8"}, "", "fr"},
		{"no translation", map[string]string{"LANG": "sv_SE.UTF-8"}, "LANG=de_DE.UTF-8", "en"},
		{"C is the server's language", map[string]string{"LANG": "C.UTF-8"}, "LANG=de_DE.UTF-8\n", "de"},
		{"POSIX too", map[string]string{"LC_ALL": "POSIX"}, "LANG=\"fr_FR.UTF-8\"\n", "fr"},
		{"LANGUAGE needs a language", map[string]string{"LANGUAGE": "fr", "LANG": "C"}, "", "en"},
		{"an empty environment", nil, "# written by the installer\nLANG=pt_BR.UTF-8\n", "pt-BR"},
		{"nothing at all", nil, "", "en"},
		{"what isn't a locale", map[string]string{"LANG": "../../etc"}, "", "en"},
	} {
		if got := TerminalLocale(env(c.env), system(c.system), available); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
	if got := TerminalLocale(env(nil), nil, available); got != English {
		t.Errorf("without a file to read: %s", got)
	}
}
