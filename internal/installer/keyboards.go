package installer

import "slices"

// Keyboard is a keyboard layout the installer offers, with the name it is
// listed by.
type Keyboard struct {
	// Layout is the layout as console-setup names it, which the answers'
	// keyboard takes.
	Layout string
	// Name is the language it is for, in the language of the words that
	// list it.
	Name string
}

// Keyboards are the layouts the installer offers, on the console and in
// the browser alike, in the order they are listed, as console-setup names
// them. Their names are the catalog's installer.keyboard.<layout>.
var Keyboards = []string{
	"us", "gb", "de", "fr", "es", "it", "pt", "br", "nl", "be", "ch", "at",
	"se", "no", "dk", "fi", "pl", "cz", "hu", "ru", "ua", "tr", "jp", "kr",
}

// Keyboards are the layouts the installer offers with their names in the
// words' language, as the console and the browser list them.
func (w Words) Keyboards() []Keyboard {
	out := make([]Keyboard, len(Keyboards))
	for i, layout := range Keyboards {
		out[i] = Keyboard{Layout: layout, Name: w.KeyboardName(layout)}
	}
	return out
}

// KeyboardName is a layout's name in the words' language, or the layout
// itself when the installer doesn't offer it.
func (w Words) KeyboardName(layout string) string {
	if slices.Contains(Keyboards, layout) {
		return w.T("installer.keyboard." + layout)
	}
	return layout
}
