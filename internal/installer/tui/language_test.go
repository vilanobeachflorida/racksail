package tui

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// german is a translation of some of the installer's and the console's
// words, for the tests.
var german = map[string]string{
	"installer.header.installer":        "Racksail-Installationsprogramm",
	"installer.welcome.tagline":         "Ihr Server, Ihre Regeln.",
	"installer.welcome.install":         "Racksail installieren",
	"installer.welcome.language":        "Sprache",
	"installer.welcome.keyboard":        "Tastaturbelegung",
	"installer.keyboard.us":             "Englisch (US)",
	"installer.status.running":          "läuft",
	"installer.console.status_help":     "Enter Menü für Admins · Alt+F2 Anmeldung · aktualisiert sich selbst",
	"installer.console.login":           "Anmeldename",
	"installer.console.sign_in_refused": "Diese Anmeldung öffnet das Menü nicht; dafür braucht es einen Admin dieses Servers.",
	"installer.console.locked_out":      "Zu viele falsche Passwörter; versuchen Sie es in {wait} wieder.",
	"installer.console.seconds":         "{count, plural, one {einer Sekunde} other {# Sekunden}}",
}

func TestTheTranslationIsOfEnglishWords(t *testing.T) {
	for k := range german {
		if installer.WordsFor("").T(k) == k {
			t.Errorf("the test's translation has %s, which English doesn't", k)
		}
	}
}

// The language chosen on the welcome screen is the installer's from then
// on, and the installed system's.
func TestTheInstallerSpeaksTheChosenLanguage(t *testing.T) {
	installer.Messages().Add("de", german)
	img := newImage(t)
	tm := start(t, img.session, Options{})
	waitFor(t, tm, "Your server, your rules.")
	// The language is fourth from the menu's end, which the cursor wraps
	// around to.
	press(tm, tea.KeyUp, tea.KeyUp, tea.KeyUp, tea.KeyUp, tea.KeyEnter)
	waitFor(t, tm, "Choose the installer's language.")
	// English (US), English (UK), then Deutsch.
	press(tm, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "Ihr Server, Ihre Regeln.")
	press(tm, tea.KeyCtrlC)
	m := finish(t, tm)
	if m.answers.Locale != "de-DE" {
		t.Errorf("the installed system's locale = %q", m.answers.Locale)
	}
	view := m.View()
	for _, want := range []string{"Racksail-Installationsprogramm", "Racksail installieren", "Sprache  Deutsch", "Tastaturbelegung  Englisch (US)"} {
		if !strings.Contains(view, want) {
			t.Errorf("the welcome screen lacks %q:\n%s", want, view)
		}
	}
	// What has no translation yet is in English.
	if !strings.Contains(view, "Restore a server from its backup") {
		t.Errorf("the welcome screen:\n%s", view)
	}
}

// lockedConsole makes its menu wait after wrong passwords.
type lockedConsole struct{ fakeConsole }

func (*lockedConsole) SignIn(_ context.Context, login, password string) error {
	if password == testPassword {
		return &installer.LockedOutError{Wait: 15 * time.Second}
	}
	return installer.ErrSignIn
}

// The console speaks the installed system's language, the menu's refusals
// included.
func TestTheConsoleSpeaksTheServersLanguage(t *testing.T) {
	installer.Messages().Add("de", german)
	tm := startConsole(t, &lockedConsole{}, ConsoleOptions{Locale: "de-DE"})
	// The status and its help can come in one frame.
	teatest.WaitFor(t, tm.Output(), func(b []byte) bool {
		return bytes.Contains(b, []byte("Enter Menü für Admins")) && bytes.Contains(b, []byte("Agent  läuft"))
	}, teatest.WithDuration(20*time.Second), teatest.WithCheckInterval(5*time.Millisecond))
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Anmeldename")
	typeRunes(tm, "sam")
	press(tm, tea.KeyEnter)
	typeRunes(tm, "not it")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Diese Anmeldung öffnet das Menü nicht")
	typeRunes(tm, testPassword)
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Zu viele falsche Passwörter; versuchen Sie es in 15 Sekunden wieder.")
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
}

// In English, the menu's refusals read as they did before they had words
// of their own.
func TestConsoleErrorsInEnglish(t *testing.T) {
	m := NewConsole(context.Background(), &fakeConsole{}, ConsoleOptions{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.NoColor})
	for err, want := range map[error]string{
		installer.ErrSignIn:                          "That login and password don't open the menu; it takes an admin of this server, a member of its sudo group.",
		&installer.LockedOutError{Wait: time.Minute}: "Too many wrong passwords; try again in a minute.",
		installer.ErrUplinkUnchanged:                 "The server's uplink has this configuration already.",
		installer.ErrPanelSilent:                     "The panel didn't answer; check that it runs on the status screen.",
	} {
		if got := consoleError(m, err); got != want {
			t.Errorf("consoleError(%v) = %q, want %q", err, got, want)
		}
	}
}
