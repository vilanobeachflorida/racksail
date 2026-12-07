package i18n

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// Words are a catalog's messages in one locale, for code that writes
// sentences of its own, such as a terminal's screens or a command's output.
type Words struct {
	Catalog *Catalog
	Locale  Locale
}

// Say returns the message for key in the words' locale, with its
// placeholders filled from params given as name, value pairs. Without a
// catalog it is the key itself, which shows what wasn't looked up.
func (w Words) Say(key string, params ...any) string {
	if w.Catalog == nil {
		return key
	}
	return w.Catalog.Message(w.Locale, key, pairs(params))
}

// localeFile names a catalog after its locale's tag, such as de.json or
// pt-BR.json.
var localeFile = lazyregexp.New(`^([a-z]{2,3}(-[A-Za-z0-9]{2,8})*)\.json$`)

// LoadCatalog reads the message catalogs in dir: en.json, which every
// message is written in first, and a translation for each other locale,
// named after it, with the same keys. A translation that holds a key
// English doesn't is left out, and so is a file not named after a locale;
// the error says which, while the catalog keeps what could be read.
func LoadCatalog(files fs.FS, dir string) (*Catalog, error) {
	c := NewCatalog()
	read := func(name string) (map[string]string, error) {
		data, err := fs.ReadFile(files, path.Join(dir, name))
		if err != nil {
			return nil, err
		}
		var m map[string]string
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("%s/%s: %w", dir, name, err)
		}
		return m, nil
	}
	english, err := read("en.json")
	if err != nil {
		return c, err
	}
	c.Add(English, english)
	entries, err := fs.ReadDir(files, dir)
	if err != nil {
		return c, err
	}
	var errs []string
	for _, e := range entries {
		m := localeFile.FindStringSubmatch(e.Name())
		switch {
		case m == nil:
			errs = append(errs, dir+"/"+e.Name()+" isn't named after a locale")
			continue
		case m[1] == string(English):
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
			errs = append(errs, fmt.Sprintf("%s/%s has %s, which English doesn't", dir, e.Name(), strings.Join(extra, ", ")))
			continue
		}
		c.Add(Locale(m[1]), translated)
	}
	if len(errs) > 0 {
		return c, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return c, nil
}
