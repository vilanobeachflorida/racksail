package installer

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// english reads the installer's messages as messages/en.json has them.
func english(t *testing.T) map[string]string {
	t.Helper()
	data, err := os.ReadFile("messages/en.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// TestTheCatalogHasEveryMessageSaidAndNoOther checks the catalog against
// the code that says its messages: every key the installer, its screens,
// its browser page and the racksail command say is in messages/en.json,
// and each message there is said somewhere, so translators never get
// words nobody sees.
func TestTheCatalogHasEveryMessageSaidAndNoOther(t *testing.T) {
	if err := MessagesErr(); err != nil {
		t.Fatal(err)
	}
	messages := english(t)
	key := regexp.MustCompile(`"(installer(?:\.[a-z0-9_]+)+)"`)
	used := map[string]string{}
	for _, dir := range []string{".", "tui", "browser", "../../cmd/racksail"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasSuffix(name, "_test.go") || (!strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, ".html")) {
				continue
			}
			src, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range key.FindAllStringSubmatch(string(src), -1) {
				used[m[1]] = filepath.Join(dir, name)
			}
		}
	}
	for k, file := range used {
		if _, ok := messages[k]; !ok {
			t.Errorf("%s says %s, which messages/en.json lacks", file, k)
		}
	}
	for k := range messages {
		if used[k] == "" {
			t.Errorf("messages/en.json has %s, which nothing says", k)
		}
	}
}

// TestStepTitlesAreAllTranslatable checks that the title of every step
// the installer can take has a message, so no step shows in English
// whatever the language.
func TestStepTitlesAreAllTranslatable(t *testing.T) {
	keyed := WordsIn("xx")
	keyed.Catalog = i18n.NewCatalog()
	titles := map[string]bool{}
	for _, s := range DefaultSteps() {
		titles[s.Title] = true
	}
	a, err := ParseAnswers([]byte("format: 1\nmode: convert\nhostname: web1\naccount: {username: admin, sshKeys: [\"" + testKey + "\"]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	steps, err := ConvertSteps(a, "/usr/bin/racksail")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		titles[s.Title] = true
	}
	install, err := ParseAnswers([]byte("format: 1\nmode: install\nhostname: web1\nnetwork: {mode: dhcp}\n" +
		"disks: {layout: single, devices: [/dev/vda], confirmWipe: true}\naccount: {username: admin, sshKeys: [\"" + testKey + "\"]}\n"))
	if err != nil {
		t.Fatal(err)
	}
	steps, err = InstallSteps(install, inventory(t, installerMachine(t)), Options{Arch: "amd64", UEFI: true, Source: "/usr/local/bin/racksail"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		titles[s.Title] = true
	}
	// The plans take every step there is, and only those have messages.
	if len(titles) != len(stepTitles) {
		t.Errorf("the plans take %d steps, and %d have messages: %v", len(titles), len(stepTitles), titles)
	}
	for title := range titles {
		if StepTitle(keyed, title) == title {
			t.Errorf("the step %q has no message", title)
		}
		if StepTitle(English(), title) != title {
			t.Errorf("the step %q reads %q in English", title, StepTitle(English(), title))
		}
	}
	// A title from elsewhere is shown as it is.
	if StepTitle(keyed, "Mount the old system") != "Mount the old system" {
		t.Error("an unknown title changed")
	}
}

// TestStrengthSaysEveryReasonInTheGivenLanguage checks that each reason
// the panel's password rules give is said from the catalog, so a weak
// password is explained in the installer's language.
func TestStrengthSaysEveryReasonInTheGivenLanguage(t *testing.T) {
	keyed := i18n.Words{Catalog: i18n.NewCatalog(), Locale: "xx"}
	for _, tc := range []struct{ password, username, key, english string }{
		{"short", "admin", "installer.strength.too_short", "use at least 10 characters"},
		{strings.Repeat("a", auth.MaxPasswordLength+1), "admin", "installer.strength.too_long", "use at most 256 bytes"},
		{"\xff\xfe\xfd\xfc\xfb\xfa\xf9\xf8\xf7\xf6\xf5", "admin", "installer.strength.not_text", "it isn't valid text"},
		{"abababababab", "admin", "installer.strength.repetitive", "use more than a few different characters"},
		{"sam-the-admin-sam", "sam-the-admin", "installer.strength.username", "leave your username out of it"},
		{"password1234", "admin", "installer.strength.common", "it is too close to a password everyone tries"},
	} {
		score, problem := StrengthIn(keyed, tc.password, tc.username)
		if score != 0 || problem != tc.key {
			t.Errorf("%q: score %d, problem %q, want %s", tc.password, score, problem, tc.key)
		}
		if _, problem := StrengthIn(English(), tc.password, tc.username); problem != tc.english {
			t.Errorf("%q in English: %q, want %q", tc.password, problem, tc.english)
		}
	}
	if score, problem := StrengthIn(keyed, "correct horse battery staple", "admin"); score == 0 || problem != "" {
		t.Errorf("a strong password: %d %q", score, problem)
	}
}

// TestExplainAndTheStatusSpeakTheGivenLanguage checks the words the
// installer and the console build from parts.
func TestExplainAndTheStatusSpeakTheGivenLanguage(t *testing.T) {
	c := i18n.NewCatalog()
	c.Add(i18n.English, english(t))
	c.Add("de", map[string]string{
		"installer.explain.step":            "{step} hat nicht geklappt. Versuche es noch einmal.",
		"installer.step.bootloader":         "Den Bootloader installieren",
		"installer.status.this_server_runs": "Dieser Server läuft mit Racksail {version}.",
		"installer.status.services":         "Dienste:",
		"installer.status.running":          "läuft",
		"installer.service.name":            "{service, select, agent {Agent} panel {Panel} edge {Edge} other {{service}}}",
		"installer.status.not_running":      "{service, select, agent {Der Agent} panel {Das Panel} edge {Der Edge} other {{service}}} läuft nicht ({state}). journalctl -u {unit} sagt warum.",
		"installer.found.on":                "{what} auf {devices}",
		"installer.found.zfs":               "ein ZFS-Pool",
	})
	german := i18n.Words{Catalog: c, Locale: "de"}
	err := &StepError{Title: "Install the bootloader again", Err: errors.New("exit status 1")}
	if got := ExplainIn(german, err); got != "Install the bootloader again hat nicht geklappt. Versuche es noch einmal." {
		t.Errorf("explain = %q", got)
	}
	err = &StepError{Title: "Install the bootloader", Err: errors.New("exit status 1")}
	if got := ExplainIn(german, err); got != "Den Bootloader installieren hat nicht geklappt. Versuche es noch einmal." {
		t.Errorf("explain = %q", got)
	}
	f := Found{FSType: "zfs_member", Devices: []string{"/dev/vda1", "/dev/vdb1"}, Disks: []string{"/dev/vda", "/dev/vdb"}}
	if got := f.DescribeIn(german); got != "ein ZFS-Pool auf /dev/vda1, /dev/vdb1" {
		t.Errorf("found = %q", got)
	}
	s := ConsoleStatus{Version: "1.2.3", Services: []ServiceStatus{{Name: "agent", Unit: "racksail-agent.service", State: "active"}, {Name: "panel", Unit: "racksail-panel.service", State: "failed"}}}
	out := s.RenderIn(german)
	for _, want := range []string{"Dieser Server läuft mit Racksail 1.2.3.", "Dienste:", "läuft", "Das Panel läuft nicht (failed). journalctl -u racksail-panel.service sagt warum."} {
		if !strings.Contains(out, want) {
			t.Errorf("the status lacks %q:\n%s", want, out)
		}
	}
	if out := s.Render(); !strings.Contains(out, "The panel isn't running (failed).") {
		t.Errorf("the English status:\n%s", out)
	}
}

// TestTheConsoleWaitsAreTheCatalogsEnglish checks that the image says the
// lines it waits after, from its catalog, word for word as ConsoleWaits has
// them: its consoles speak English, and the end-to-end harness watches a
// serial console for these lines to know the install stopped.
func TestTheConsoleWaitsAreTheCatalogsEnglish(t *testing.T) {
	said := map[string]string{
		NoAnswersNotice:    "installer.image.asking",
		AnswersAgainPrompt: "installer.image.fix_answers",
		RetryPrompt:        "installer.image.press_retry",
		RestartPrompt:      "installer.image.press_restart",
	}
	for _, line := range ConsoleWaits {
		key, ok := said[line]
		if !ok {
			t.Errorf("which message says %q?", line)
			continue
		}
		if got := English().Say(key); got != line {
			t.Errorf("%s = %q, but the harness watches for %q", key, got, line)
		}
	}
	if len(said) != len(ConsoleWaits) {
		t.Errorf("ConsoleWaits has %d lines, the test %d", len(ConsoleWaits), len(said))
	}
}

// TestEachLanguageNamesItselfAndTheServersLocale checks how a translation
// names its language among the installer's others, and the locale the
// server it installs gets.
func TestEachLanguageNamesItselfAndTheServersLocale(t *testing.T) {
	if name, locale := LanguageName(English()), ServerLocale(English()); name != "English" || locale != DefaultLocale {
		t.Errorf("English = %q, %q", name, locale)
	}
	c := i18n.NewCatalog()
	c.Add(i18n.English, english(t))
	c.Add("de", map[string]string{"installer.language.name": "Deutsch", "installer.language.locale": "de-DE"})
	c.Add("pt-BR", map[string]string{"installer.language.name": "Português (Brasil)", "installer.language.locale": "pt-BR"})
	c.Add("fr", map[string]string{"installer.welcome.title": "Bienvenue"})
	c.Add("es", map[string]string{"installer.language.name": "Español", "installer.language.locale": "Español"})
	c.Add("it", map[string]string{"installer.language.name": "Italiano", "installer.language.locale": "de-DE"})
	for _, tc := range []struct{ locale, name, server string }{
		{"de", "Deutsch", "de-DE"},
		{"pt-BR", "Português (Brasil)", "pt-BR"},
		// A translation that names neither is listed by its tag, rather
		// than as a second English, and installs an English server.
		{"fr", "fr", DefaultLocale},
		// A locale that isn't one, or is another language's, is a
		// mistake the server isn't left with.
		{"es", "Español", DefaultLocale},
		{"it", "Italiano", DefaultLocale},
	} {
		w := i18n.Words{Catalog: c, Locale: i18n.Locale(tc.locale)}
		if name, server := LanguageName(w), ServerLocale(w); name != tc.name || server != tc.server {
			t.Errorf("%s = %q, %q; want %q, %q", tc.locale, name, server, tc.name, tc.server)
		}
	}

	// Each translation the installer has gives a locale of its own
	// language, when it gives one.
	files, err := filepath.Glob("messages/*.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]string
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatal(err)
		}
		tag := i18n.Locale(strings.TrimSuffix(filepath.Base(file), ".json"))
		if l, ok := m["installer.language.locale"]; ok && ServerLocale(WordsIn(tag)) != l {
			t.Errorf("%s gives the server %q, which isn't a locale of its language such as %s-XX", file, l, tag.Base())
		}
	}
}
