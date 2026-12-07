package installer

import "github.com/vilanobeachflorida/racksail/internal/i18n"

// Keyboard is a keyboard layout the installer offers.
type Keyboard struct {
	// Layout is the layout as console-setup names it, which the answers'
	// keyboard takes.
	Layout string
	// Message names the language it is for, as the installer lists it.
	Message string
}

// Name is the language the layout is for, in the language of w.
func (k Keyboard) Name(w i18n.Words) string { return w.Say(k.Message) }

// Keyboards are the layouts the installer offers, on the console and in
// the browser alike, in the order they are listed.
var Keyboards = []Keyboard{
	{"us", "installer.keyboard.us"}, {"gb", "installer.keyboard.gb"}, {"de", "installer.keyboard.de"}, {"fr", "installer.keyboard.fr"}, {"es", "installer.keyboard.es"},
	{"it", "installer.keyboard.it"}, {"pt", "installer.keyboard.pt"}, {"br", "installer.keyboard.br"},
	{"nl", "installer.keyboard.nl"}, {"be", "installer.keyboard.be"}, {"ch", "installer.keyboard.ch"}, {"at", "installer.keyboard.at"}, {"se", "installer.keyboard.se"}, {"no", "installer.keyboard.no"},
	{"dk", "installer.keyboard.dk"}, {"fi", "installer.keyboard.fi"}, {"pl", "installer.keyboard.pl"}, {"cz", "installer.keyboard.cz"}, {"hu", "installer.keyboard.hu"}, {"ru", "installer.keyboard.ru"},
	{"ua", "installer.keyboard.ua"}, {"tr", "installer.keyboard.tr"}, {"jp", "installer.keyboard.jp"}, {"kr", "installer.keyboard.kr"},
}
