package installer

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// german is a translation of some of the installer's words, for the tests.
// The panel's service name is longer than its English one, so the status
// lines up around it.
var german = map[string]string{
	"installer.status.runs":         "{name} läuft mit Racksail {version}.",
	"installer.status.panel_urls":   "Das Panel:",
	"installer.status.services":     "Dienste:",
	"installer.status.panel":        "Panel-Dienst",
	"installer.status.running":      "läuft",
	"installer.status.stopped":      "läuft nicht ({state})",
	"installer.status.attention":    "Braucht Aufmerksamkeit:",
	"installer.status.panel_down":   "Das Panel läuft nicht ({state}). journalctl -u {unit} sagt, warum.",
	"installer.step.partition":      "Die Festplatten partitionieren",
	"installer.explain.mirrors":     "Die Spiegelserver von Debian waren nicht erreichbar.",
	"installer.explain.step":        "{step} hat nicht geklappt.",
	"installer.password.short":      "verwenden Sie mindestens {min} Zeichen",
	"installer.password.long":       "verwenden Sie höchstens {max} Bytes",
	"installer.password.invalid":    "das ist kein gültiger Text",
	"installer.password.repetitive": "verwenden Sie mehr als ein paar verschiedene Zeichen",
	"installer.password.username":   "lassen Sie Ihren Benutzernamen weg",
	"installer.password.common":     "das ähnelt zu sehr einem Passwort, das jeder probiert",
	"installer.list.and":            "{first} und {last}",
	"installer.keyboard.de":         "Deutsch",
	"installer.found.racksail":      "ein Racksail-System",
	"installer.found.on":            "{what} auf {devices}",
	"installer.step.tune":           "Den Kernel und das Netzwerk abstimmen",
	"installer.duration.minutes":    "{count, plural, one {eine Minute} other {# Minuten}}",
}

// messageKey is a key of the installer's catalog as the code writes it.
var messageKey = regexp.MustCompile(`"(installer\.[a-z0-9_.]+)"`)

// The words of the installer, its browser page, the console and what an
// unattended install writes are in the English catalog, and the catalog
// holds none that nothing uses.
func TestMessageCatalog(t *testing.T) {
	if err := MessagesErr(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join("messages", "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var english map[string]string
	if err := json.Unmarshal(raw, &english); err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	scan := func(file string) {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range messageKey.FindAllStringSubmatch(string(src), -1) {
			used[m[1]] = true
		}
	}
	err = filepath.WalkDir(".", func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == "testdata" || d.Name() == "messages"):
			return filepath.SkipDir
		case strings.HasSuffix(p, ".html"), strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go"):
			scan(p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The commands that run the installer and the console.
	commands, _ := filepath.Glob(filepath.Join("..", "..", "cmd", "racksail", "*.go"))
	for _, f := range commands {
		if !strings.HasSuffix(f, "_test.go") {
			scan(f)
		}
	}
	if !used["installer.console.open_url"] {
		t.Fatal("the commands weren't read")
	}

	// Layouts' names are looked up by the layout, and the browser page is
	// sent its words by their prefix, which its script then uses by name.
	if !used["installer.keyboard."] || !used["installer.page."] {
		t.Fatal("the layouts' names or the page's words aren't looked up")
	}
	for _, k := range Keyboards {
		used["installer.keyboard."+k] = true
	}
	delete(used, "installer.keyboard.")
	delete(used, "installer.page.")
	for k := range used {
		if strings.HasSuffix(k, ".") {
			t.Errorf("the code looks up words by the prefix %s, which this test doesn't know", k)
			continue
		}
		if _, ok := english[k]; !ok {
			t.Errorf("the code uses %s, which messages/en.json doesn't have", k)
		}
	}
	for k := range english {
		if !used[k] {
			t.Errorf("messages/en.json has %s, which nothing uses", k)
		}
	}
	for k := range german {
		if _, ok := english[k]; !ok {
			t.Errorf("the test's translation has %s, which English doesn't", k)
		}
	}

	// The page's script has only the words the page is sent.
	page, err := os.ReadFile(filepath.Join("browser", "page.html"))
	if err != nil {
		t.Fatal(err)
	}
	_, script, ok := strings.Cut(string(page), "<script>")
	if !ok {
		t.Fatal("the page has no script")
	}
	for _, m := range messageKey.FindAllStringSubmatch(script, -1) {
		if !strings.HasPrefix(m[1], "installer.page.") {
			t.Errorf("the page's script uses %s, which it isn't sent", m[1])
		}
	}
	// The script fills in plain placeholders, so its words have no
	// plurals, choices, dates or numbers.
	formatted := regexp.MustCompile(`\{\s*\w+\s*,`)
	for k, msg := range english {
		if strings.HasPrefix(k, "installer.page.") && formatted.MatchString(msg) {
			t.Errorf("%s is formatted, which the page's script can't do: %s", k, msg)
		}
	}

	// A translation follows the English catalog's keys, and its file is
	// named after its locale.
	_, err = loadMessages(fstest.MapFS{
		"messages/en.json":      {Data: raw},
		"messages/de.json":      {Data: []byte(`{"installer.welcome.title":"Willkommen","installer.nothing":"x"}`)},
		"messages/english.json": {Data: []byte(`{}`)},
	})
	if err == nil || !strings.Contains(err.Error(), "installer.nothing") || !strings.Contains(err.Error(), "english.json isn't named after a locale") {
		t.Errorf("a stray key and a file not named after a locale: %v", err)
	}
	c, err := loadMessages(fstest.MapFS{"messages/en.json": {Data: raw}, "messages/pt-BR.json": {Data: []byte(`{"installer.welcome.title":"Boas-vindas"}`)}})
	if err != nil || c.Message("pt-BR", "installer.welcome.title", nil) != "Boas-vindas" || c.Message("pt-BR", "installer.welcome.restart", nil) != "Restart" {
		t.Errorf("a translation, and English for what it leaves out: %v", err)
	}
}

// The status, what went wrong with an install, a password's problem and
// the install's steps are in the language they are asked for, and English
// where the language has no translation.
func TestWordsInTheirLanguage(t *testing.T) {
	Messages().Add("de", german)
	de := WordsFor("de-DE")

	s := ConsoleStatus{
		Hostname: "web1", Version: "1.4.0",
		PanelURLs: []string{"https://203.0.113.10:8443"},
		Services:  []ServiceStatus{{Name: "Agent", Unit: AgentUnit, State: "active"}, {Name: "Panel", Unit: PanelUnit, State: "failed"}},
	}
	want := "web1 läuft mit Racksail 1.4.0.\n\nDas Panel:\n  https://203.0.113.10:8443\n\nDienste:\n" +
		"  Agent        läuft\n  Panel-Dienst läuft nicht (failed)\n\nBraucht Aufmerksamkeit:\n" +
		"  - Das Panel läuft nicht (failed). journalctl -u " + PanelUnit + " sagt, warum.\n"
	if got := s.Render(de); got != want {
		t.Errorf("the status in German:\n%s\nwant:\n%s", got, want)
	}
	// The SSH login message says it beside the mark, in the same language.
	motd := s.Motd(de, theme.Default().Console, theme.NoColor)
	for _, line := range strings.Split(strings.TrimSuffix(want, "\n"), "\n") {
		if line != "" && !strings.Contains(motd, line) {
			t.Errorf("the login message in German lacks %q:\n%s", line, motd)
		}
	}
	if got := s.Render(WordsFor("fr-FR")); !strings.Contains(got, "  Panel  not running (failed)\n") {
		t.Errorf("without a translation, the status is in English:\n%s", got)
	}

	mirrors := &StepError{Title: "Install Debian 13", Err: errors.New("none of the Debian mirrors answered: x")}
	if got := Explain(de, mirrors); got != "Die Spiegelserver von Debian waren nicht erreichbar." {
		t.Errorf("explain = %q", got)
	}
	if got := Explain(de, &StepError{Title: "Die Festplatten partitionieren", Err: errors.New("busy")}); got != "Die Festplatten partitionieren hat nicht geklappt." {
		t.Errorf("explain = %q", got)
	}

	// Every rule of the panel's has its words, in English as the panel
	// says it and in German.
	for _, tc := range []struct{ password, username, english, german string }{
		{"short", "", "use at least 10 characters", "verwenden Sie mindestens 10 Zeichen"},
		{strings.Repeat("abcd", 100), "", "use at most 256 bytes", "verwenden Sie höchstens 256 Bytes"},
		{"correct horse\xff", "", "it isn't valid text", "das ist kein gültiger Text"},
		{"aaaaaaaaaaaa", "", "use more than a few different characters", "verwenden Sie mehr als ein paar verschiedene Zeichen"},
		{"sam-loves-long-passwords", "sam", "leave your username out of it", "lassen Sie Ihren Benutzernamen weg"},
		{"password123", "", "it is too close to a password everyone tries", "das ähnelt zu sehr einem Passwort, das jeder probiert"},
	} {
		if auth.CheckPasswordStrength(tc.password, tc.username) == nil {
			t.Fatalf("the panel takes %q", tc.password)
		}
		if _, problem := Strength(Words{}, tc.password, tc.username); problem != tc.english {
			t.Errorf("%q: the English problem = %q, want %q", tc.password, problem, tc.english)
		}
		if _, problem := Strength(de, tc.password, tc.username); problem != tc.german {
			t.Errorf("%q: the German problem = %q, want %q", tc.password, problem, tc.german)
		}
	}

	a, err := ParseAnswers([]byte(restoreAnswers))
	if err != nil {
		t.Fatal(err)
	}
	a.Locale = "de-DE"
	steps, err := InstallSteps(a, inventory(t, installerMachine(t)), Options{Arch: "amd64", Source: ImageSource})
	if err != nil {
		t.Fatal(err)
	}
	if steps[0].Title != "Die Festplatten partitionieren" || steps[1].Title != "Create the filesystems" {
		t.Errorf("the steps are %q, %q", steps[0].Title, steps[1].Title)
	}

	if got := de.List([]string{"/dev/vda", "/dev/vdb", "/dev/vdc"}); got != "/dev/vda, /dev/vdb und /dev/vdc" {
		t.Errorf("a German list = %q", got)
	}
	if got := de.KeyboardName("de"); got != "Deutsch" {
		t.Errorf("the German layout in German = %q", got)
	}
	if got := (Found{Racksail: true, Devices: []string{"/dev/vda"}}).Describe(de); got != "ein Racksail-System auf /dev/vda" {
		t.Errorf("a Racksail system in German = %q", got)
	}
}

// The steps planned on a running server keep their English titles, which
// their plans and errors write, and each has its words, so racksail
// install shows every one of them in the terminal's language.
func TestStepTitlesOnARunningServer(t *testing.T) {
	a, err := ParseAnswers([]byte("format: 1\nmode: convert\nhostname: web1\naccount: {username: admin, sshKeys: [\"" + testKey + "\"]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	steps, err := ConvertSteps(a, "/usr/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]bool{}
	for _, s := range append(steps, DefaultSteps()...) {
		titles[s.Title] = true
	}
	if len(titles) != len(stepTitles) {
		t.Errorf("the plans take %d steps, and %d have words: %v", len(titles), len(stepTitles), titles)
	}
	for title := range titles {
		if _, ok := stepTitles[title]; !ok {
			t.Errorf("the step %q has no words", title)
		}
		if got := StepTitle(Words{}, title); got != title {
			t.Errorf("the step %q reads %q in English", title, got)
		}
	}
	Messages().Add("de", german)
	de := WordsFor("de-DE")
	if got := StepTitle(de, "Tune the kernel and the network"); got != "Den Kernel und das Netzwerk abstimmen" {
		t.Errorf("a step in German = %q", got)
	}
	// An install's steps are titled as they are planned, in the installed
	// system's language, and stay as they are.
	if got := StepTitle(de, "Die Festplatten partitionieren"); got != "Die Festplatten partitionieren" {
		t.Errorf("an install's step = %q", got)
	}
	// How long the image tries the answers' URL again is said in the
	// language too.
	if got := HumanDuration(de, 3*time.Minute); got != "3 Minuten" {
		t.Errorf("a wait in German = %q", got)
	}
}

func TestWords(t *testing.T) {
	var en Words
	for items, want := range map[string]string{"": "", "a": "a", "a|b": "a and b", "a|b|c": "a, b and c"} {
		var list []string
		if items != "" {
			list = strings.Split(items, "|")
		}
		if got := en.List(list); got != want {
			t.Errorf("List(%q) = %q, want %q", list, got, want)
		}
	}
	if en.Tag() != "en" || WordsFor("de-DE").Tag() != "de-DE" {
		t.Errorf("tags %q, %q", en.Tag(), WordsFor("de-DE").Tag())
	}
	if en.Direction() != "ltr" || WordsFor("ar").Direction() != "rtl" || WordsFor("he-IL").Direction() != "rtl" {
		t.Error("Arabic and Hebrew run right to left, English left to right")
	}
	if en.KeyboardName("us") != "English (US)" || en.KeyboardName("de-nodeadkeys") != "de-nodeadkeys" {
		t.Errorf("layouts %q, %q", en.KeyboardName("us"), en.KeyboardName("de-nodeadkeys"))
	}
	if LanguageName("de-DE") != "Deutsch" || LanguageName("pt-br") != "Português (Brasil)" || LanguageName("xx-YY") != "xx-YY" {
		t.Errorf("languages %q, %q, %q", LanguageName("de-DE"), LanguageName("pt-br"), LanguageName("xx-YY"))
	}
	if got := en.T("installer.account.fetching", "login", "octocat"); !strings.Contains(got, "octocat") {
		t.Errorf("a placeholder = %q", got)
	}
	if got := en.T("installer.no.such.key"); got != "installer.no.such.key" {
		t.Errorf("a key the catalog lacks = %q", got)
	}
	seen := map[string]bool{}
	for _, l := range Languages {
		if seen[l.Tag] || l.Name == "" {
			t.Errorf("the language %+v is there twice or has no name", l)
		}
		seen[l.Tag] = true
	}
	page := MessagesIn(WordsFor("de-DE"), "installer.page.")
	if len(page) == 0 {
		t.Fatal("the page has no words")
	}
	for k := range page {
		if !strings.HasPrefix(k, "installer.page.") {
			t.Errorf("the page is sent %s", k)
		}
	}
}

// The console speaks the installed system's language, which the install
// writes in /etc/default/locale.
func TestSystemLocale(t *testing.T) {
	for posix, want := range map[string]string{
		"de_DE.UTF-8": "de-DE", "sr_RS@latin": "sr-RS", " en_GB.utf8 ": "en-GB", "pt_BR": "pt-BR",
		"C": "", "C.UTF-8": "", "POSIX": "", "": "",
	} {
		if got := LocaleTag(posix); got != want {
			t.Errorf("LocaleTag(%q) = %q, want %q", posix, got, want)
		}
	}
	ctx := context.Background()
	b := sim.New(sim.Options{}).Backend()
	if got := SystemLocale(ctx, b); got != "" {
		t.Errorf("without the file = %q", got)
	}
	if err := b.Files.Mkdir(ctx, "/etc/default", 0o755, system.Owner{}); err != nil && !errors.Is(err, system.ErrExists) {
		t.Fatal(err)
	}
	for content, want := range map[string]string{
		"LANG=de_DE.UTF-8\n": "de-DE",
		"# written by the installer\nLANGUAGE=fr\nLANG=\"pt_BR.UTF-8\"\n": "pt-BR",
		"LANG=C.UTF-8\n":       "",
		"LC_ALL=de_DE.UTF-8\n": "",
	} {
		if err := b.Files.WriteFile(ctx, defaultLocaleFile, []byte(content), 0o644, system.Owner{}); err != nil {
			t.Fatal(err)
		}
		if got := SystemLocale(ctx, b); got != want {
			t.Errorf("SystemLocale(%q) = %q, want %q", content, got, want)
		}
	}

	// What the install writes reads back as the locale it was given.
	a, err := ParseAnswers([]byte(restoreAnswers))
	if err != nil {
		t.Fatal(err)
	}
	a.Locale = "de-DE"
	steps, err := InstallSteps(a, inventory(t, installerMachine(t)), Options{Arch: "amd64", Source: ImageSource})
	if err != nil {
		t.Fatal(err)
	}
	var written []byte
	for _, s := range steps {
		for _, op := range s.Ops {
			if in, ok := op.Input.(agent.TargetFilesInput); ok {
				for _, f := range in.Files {
					if f.Path == defaultLocaleFile {
						written = f.Content
					}
				}
			}
		}
	}
	if err := b.Files.WriteFile(ctx, defaultLocaleFile, written, 0o644, system.Owner{}); err != nil {
		t.Fatal(err)
	}
	if got := SystemLocale(ctx, b); got != "de-DE" {
		t.Errorf("the install wrote %q, which reads back as %q", written, got)
	}
}
