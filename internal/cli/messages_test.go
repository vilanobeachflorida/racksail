package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/vilanobeachflorida/racksail/internal/i18n"
)

// TestMain has the command speak English in the tests, which compare what
// it prints, whatever the language of the terminal they run in; speak has
// a test speak another.
func TestMain(m *testing.M) {
	words = func() i18n.Words { return i18n.Words{Catalog: Messages(), Locale: i18n.English} }
	os.Exit(m.Run())
}

// TestTheCatalogHasEveryMessageSaidAndNoOther checks the catalog against
// the code that says its messages: every key the client commands and the
// racksail command's own say is in messages/en.json, and each message
// there is said somewhere, so translators never get words nobody sees.
func TestTheCatalogHasEveryMessageSaidAndNoOther(t *testing.T) {
	if err := MessagesErr(); err != nil {
		t.Fatal(err)
	}
	english := englishMessages(t)
	key := regexp.MustCompile(`"(cli\.[a-z0-9_]+(?:\.[a-z0-9_]+)+)"`)
	used := map[string]string{}
	for _, dir := range []string{".", "../../cmd/racksail"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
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
		if _, ok := english[k]; !ok {
			t.Errorf("%s says %s, which messages/en.json lacks", file, k)
		}
	}
	for k := range english {
		if used[k] == "" {
			t.Errorf("messages/en.json has %s, which nothing says", k)
		}
	}
}

func englishMessages(t *testing.T) map[string]string {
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

// german translates some of the command's words, as a translator would,
// leaving the rest to English.
var german = map[string]string{
	"cli.change_set.heading": "{title} ({risk, select, low {geringes Risiko} high {hohes Risiko} other {Risiko {risk}}})",
	"cli.change_set.preview": "Das ist eine Vorschau: Nichts wurde geändert.",
	"cli.table.empty":        "Nichts zu zeigen.",
	"cli.table.items":        "{count, plural, one {# Eintrag} other {# Einträge}}",
	"cli.flags.scope":        "--{flag} ist server, account:ID, reseller:ID oder die ID eines Kontos, nicht {value}",
	"cli.error.reading":      "{file} lässt sich nicht lesen: {error}",
	"cli.job.done_in":        "Fertig nach {duration}.",
}

// speak has the command speak the language a terminal's environment
// names, with a catalog that has the German above, until the test ends.
func speak(t *testing.T, env map[string]string) {
	t.Helper()
	en, err := os.ReadFile("messages/en.json")
	if err != nil {
		t.Fatal(err)
	}
	de, _ := json.Marshal(german)
	c, err := i18n.LoadCatalog(fstest.MapFS{"messages/en.json": {Data: en}, "messages/de.json": {Data: de}}, "messages")
	if err != nil {
		t.Fatal(err)
	}
	before := words
	t.Cleanup(func() { words = before })
	w := wordsFor(c, func(k string) string { return env[k] }, nil)
	words = func() i18n.Words { return w }
}

// The command speaks the language of the terminal it runs in, and English
// where a translation leaves a message out.
func TestTheCommandSpeaksTheTerminalsLanguage(t *testing.T) {
	speak(t, map[string]string{"LANG": "de_AT.UTF-8"})
	var out bytes.Buffer
	if err := printChangeSet(&out, []byte(`{"id":"cs_1","title":"Website anlegen","risk":"low","state":"planned","dryRun":true,
		"changes":[],"estimate":{"diskBytes":2048}}`)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Website anlegen (geringes Risiko)\n", "It takes about 2 KiB of disk.\n", "Das ist eine Vorschau: Nichts wurde geändert.\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the change set lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	listTable(&out, nil, nil, nil)
	if out.String() != "Nichts zu zeigen.\n" {
		t.Errorf("an empty list = %q", out.String())
	}
	if one, three := itemCount(1), itemCount(3); one != "1 Eintrag" || three != "3 Einträge" {
		t.Errorf("counts = %q, %q", one, three)
	}
	if _, err := parseScope("owner", "nobody"); err == nil || err.Error() != `--owner ist server, account:ID, reseller:ID oder die ID eines Kontos, nicht "nobody"` {
		t.Errorf("a wrong owner = %v", err)
	}
	if got := Say("cli.table.more", "cursor", "c2"); got != "There's more: add --cursor c2 for the next page, or --all for every page." {
		t.Errorf("an untranslated message = %q", got)
	}

	// C and POSIX name no language, as on the server's console, so the
	// command speaks English there unless the server's locale says more.
	speak(t, map[string]string{"LANG": "C.UTF-8"})
	if got := Say("cli.table.empty"); got != "Nothing to show." {
		t.Errorf("under C.UTF-8 = %q", got)
	}
}

// A message said as an error keeps what caused it, for the code that
// looks for it.
func TestMessagesAsErrorsKeepTheirCause(t *testing.T) {
	speak(t, map[string]string{"LANG": "de_DE.UTF-8"})
	err := Wrap(context.DeadlineExceeded, "cli.error.reading", "file", "site.yaml")
	if err.Error() != "site.yaml lässt sich nicht lesen: context deadline exceeded" || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("wrapped = %v", err)
	}
	p := &Problem{Status: 422, Detail: "invalid"}
	if !errors.As(Wrap(p, "cli.error.unexpected_answer", "server", "https://panel"), &p) {
		t.Error("a wrapped problem can't be told from others")
	}
	if err := Error("cli.job.stream_ended"); errors.Unwrap(err) != nil || err.Error() != "the stream ended early" {
		t.Errorf("a message alone = %v", err)
	}
}

// Every message reads as ICU: each fills its placeholders, and none shows
// its key or a brace left over, in English.
func TestEveryMessageFormats(t *testing.T) {
	for key, text := range englishMessages(t) {
		var params []any
		for _, m := range regexp.MustCompile(`\{(\w+)`).FindAllStringSubmatch(text, -1) {
			var v any = fmt.Sprintf("<%s>", m[1])
			if m[1] == "count" {
				v = 2
			}
			params = append(params, m[1], v)
		}
		got := Say(key, params...)
		if got == key || strings.ContainsAny(got, "{}") {
			t.Errorf("%s = %q", key, got)
		}
		if strings.Contains(text, "{") && !strings.Contains(got, "<") && !strings.Contains(got, "2") {
			t.Errorf("%s fills none of its placeholders: %q", key, got)
		}
	}
}
