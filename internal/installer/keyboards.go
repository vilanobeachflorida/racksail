package installer

// Keyboard is a keyboard layout the installer offers.
type Keyboard struct {
	// Layout is the layout as console-setup names it, which the answers'
	// keyboard takes.
	Layout string
	// Name is the language it is for, as the installer lists it.
	Name string
}

// Keyboards are the layouts the installer offers, on the console and in
// the browser alike, in the order they are listed.
var Keyboards = []Keyboard{
	{"us", "English (US)"}, {"gb", "English (UK)"}, {"de", "German"}, {"fr", "French"}, {"es", "Spanish"},
	{"it", "Italian"}, {"pt", "Portuguese"}, {"br", "Portuguese (Brazil)"},
	{"nl", "Dutch"}, {"be", "Belgian"}, {"ch", "Swiss"}, {"at", "Austrian"}, {"se", "Swedish"}, {"no", "Norwegian"},
	{"dk", "Danish"}, {"fi", "Finnish"}, {"pl", "Polish"}, {"cz", "Czech"}, {"hu", "Hungarian"}, {"ru", "Russian"},
	{"ua", "Ukrainian"}, {"tr", "Turkish"}, {"jp", "Japanese"}, {"kr", "Korean"},
}
