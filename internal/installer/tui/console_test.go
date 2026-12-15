package tui

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/vilanobeachflorida/racksail/internal/agent"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
	"github.com/vilanobeachflorida/racksail/internal/usb"
)

// fakeConsole is a server's console that records what its menu did. Like
// the agent, it puts the old network back when a change's time runs out.
type fakeConsole struct {
	mu       sync.Mutex
	applied  []installer.Network
	kept     int
	reverted int
	expired  int
	pending  *agent.UplinkChange
	last     *agent.UplinkOutcome
	resets   []string
	safe     bool
	power    []string
}

func (f *fakeConsole) Status(context.Context) (installer.ConsoleStatus, string) {
	return installer.ConsoleStatus{
		Hostname: "web1", Version: "1.2.3", Addresses: []string{"203.0.113.10"},
		PanelURLs: []string{"https://203.0.113.10:8443"},
		Services: []installer.ServiceStatus{
			{Name: "Agent", State: "active"}, {Name: "Panel", State: "listening"}, {Name: "Edge", State: "failed", Unit: "racksail-edge.service"},
		},
	}, "ABCD-EFGH"
}

func (f *fakeConsole) Ports(context.Context) ([]system.Interface, error) {
	return []system.Interface{{Name: "eno1", Type: "ether", MAC: "52:54:00:12:34:56", Carrier: true, SpeedMbps: 1000,
		Addresses: []system.Address{{CIDR: "203.0.113.10/24"}}}}, nil
}

func (f *fakeConsole) SignIn(_ context.Context, login, password string) error {
	if login == "sam" && password == testPassword {
		return nil
	}
	return installer.ErrSignIn
}

func (f *fakeConsole) ApplyUplink(_ context.Context, by string, n installer.Network, confirm time.Duration) (agent.UplinkChange, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, n)
	c := agent.UplinkChange{Token: fmt.Sprintf("%032x", len(f.applied)), Deadline: time.Now().Add(confirm), By: by, Summary: n.Address}
	f.pending = &c
	time.AfterFunc(confirm, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.pending != nil && f.pending.Token == c.Token {
			f.expired++
			f.end("rolled_back")
		}
	})
	return c, nil
}

// end records how the change waiting ended. The caller holds f.mu.
func (f *fakeConsole) end(outcome string) {
	f.last = &agent.UplinkOutcome{Token: f.pending.Token, Outcome: outcome, By: f.pending.By, Time: time.Now()}
	f.pending = nil
}

func (f *fakeConsole) KeepUplink(_ context.Context, by, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending == nil || f.pending.Token != token {
		return errors.New("no change waits")
	}
	f.kept++
	f.end("confirmed")
	return nil
}

func (f *fakeConsole) RevertUplink(_ context.Context, by, token string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending == nil || f.pending.Token != token {
		return errors.New("no change waits")
	}
	f.reverted++
	f.end("rolled_back")
	return nil
}

func (f *fakeConsole) PendingUplink(context.Context) (agent.UplinkStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := agent.UplinkStatus{Last: f.last}
	if f.pending != nil {
		p := *f.pending
		st.Pending = &p
	}
	return st, nil
}

func (f *fakeConsole) ResetPanelPassword(_ context.Context, by, username string, removeTwoFactor bool) (installer.ConsoleResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resets = append(f.resets, by+">"+username)
	return installer.ConsoleResponse{Link: "https://203.0.113.10:8443/sign-in/reset#k3y", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (f *fakeConsole) SafeModeOn() bool { return f.safe }

func (f *fakeConsole) SafeMode(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.safe = true
	return nil
}

func (f *fakeConsole) Power(_ context.Context, by, action string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.power = append(f.power, by+">"+action)
	return nil
}

func (f *fakeConsole) Shell(context.Context, string) *exec.Cmd { return exec.Command("true") }

func startConsole(t *testing.T, env ConsoleEnv, opts ConsoleOptions) *teatest.TestModel {
	t.Helper()
	opts.Version, opts.Palette, opts.Depth = "1.2.3", theme.Default().Console, theme.NoColor
	return teatest.NewTestModel(t, NewConsole(context.Background(), env, opts), teatest.WithInitialTermSize(80, 25))
}

// signIn opens the menu from the status screen, which has shown.
func signIn(t *testing.T, tm *teatest.TestModel) {
	t.Helper()
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Login")
	typeRunes(tm, "sam")
	press(tm, tea.KeyEnter)
	typeRunes(tm, "not it")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "don't open the menu")
	typeRunes(tm, testPassword)
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Signed in as sam")
}

func TestConsoleShowsTheStatusAndItsMenuToAdmins(t *testing.T) {
	env := &fakeConsole{}
	tm := startConsole(t, env, ConsoleOptions{Confirm: 2 * time.Second})
	waitFor(t, tm, "ABCD-EFGH")
	signIn(t, tm)

	// A network change nobody keeps comes back.
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "The server's uplink gets this configuration")
	press(tm, tea.KeyDown, tea.KeyRight, tea.KeyDown)
	typeRunes(tm, "203.0.113.20/24")
	press(tm, tea.KeyDown)
	typeRunes(tm, "203.0.113.1")
	press(tm, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter)
	waitFor(t, tm, "the old network comes back in")
	waitFor(t, tm, "Nobody kept the change in time")
	press(tm, tea.KeyEnter)

	// A panel user gets a sign-in link.
	waitFor(t, tm, "Signed in as sam")
	press(tm, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "Panel user")
	press(tm, tea.KeyEnter, tea.KeyEnter)
	waitFor(t, tm, "/sign-in/reset#k3y")
	press(tm, tea.KeyEsc)

	// Safe mode, after asking; the menu still points at the reset.
	waitFor(t, tm, "Signed in as sam")
	press(tm, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "Enter turn safe mode on")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Safe mode is on.")
	press(tm, tea.KeyEsc)

	// Signing out shows the status again.
	waitFor(t, tm, "Signed in as sam")
	press(tm, tea.KeyEsc)
	waitFor(t, tm, "Enter menu for admins")
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))

	env.mu.Lock()
	defer env.mu.Unlock()
	if len(env.applied) != 1 || env.applied[0].Address != "203.0.113.20/24" || env.applied[0].Interface != "" || env.expired != 1 || env.reverted != 0 {
		t.Errorf("network: applied %+v, expired %d, reverted %d", env.applied, env.expired, env.reverted)
	}
	if strings.Join(env.resets, ",") != "sam>admin" || !env.safe {
		t.Errorf("resets %v, safe mode %v", env.resets, env.safe)
	}
}

func TestConsoleKeepsANetworkChangeAndClosesAnIdleMenu(t *testing.T) {
	env := &fakeConsole{}
	tm := startConsole(t, env, ConsoleOptions{Every: 50 * time.Millisecond, Idle: 2 * time.Second})
	waitFor(t, tm, "Enter menu for admins")
	signIn(t, tm)
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "The server's uplink gets this configuration")
	press(tm, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter)
	waitFor(t, tm, "the old network comes back in")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "The new network stays.")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Signed in as sam")
	// Nobody presses anything, so the menu closes.
	waitFor(t, tm, "Enter menu for admins")
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	tm.WaitFinished(t, teatest.WithFinalTimeout(5*time.Second))
	env.mu.Lock()
	defer env.mu.Unlock()
	if len(env.applied) != 1 || env.kept != 1 || env.reverted != 0 || env.expired != 0 {
		t.Errorf("applied %+v, kept %d, reverted %d, expired %d", env.applied, env.kept, env.reverted, env.expired)
	}
}

// escapes are the codes that color text.
var escapes = regexp.MustCompile("\x1b\\[[0-9;]*m")

func TestConsoleStatusFitsTheScreen(t *testing.T) {
	m := NewConsole(context.Background(), &fakeConsole{}, ConsoleOptions{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.Color16})
	m.width, m.height = 80, 25
	s, code := (&fakeConsole{}).Status(context.Background())
	m.Update(consoleStatusMsg{status: s, code: code})
	for _, sc := range []screen{&statusScreen{}, newSignInScreen(m), newPanelResetScreen(m)} {
		m.cur = sc
		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) > 25 {
			t.Errorf("%T has %d lines:\n%s", sc, len(lines), view)
		}
		for _, l := range lines {
			if w := visibleWidth(l); w > 80 {
				t.Errorf("%T has a line %d wide: %q", sc, w, l)
			}
		}
	}
	m.cur = &statusScreen{}
	if view := m.View(); !strings.Contains(view, "web1") || !strings.Contains(view, "not running (failed)") {
		t.Errorf("status:\n%s", view)
	}
	// A server that waits for its data says so, with room to spare for the
	// names of several disks.
	waits := s
	waits.Waiting = &installer.WaitingStatus{Pool: "tank"}
	for range 8 {
		waits.Waiting.Missing = append(waits.Waiting.Missing, usb.PoolDisk{Serial: "WD-WX12D5000000", Model: "WDC WD80EFAX-68KNBN0"})
	}
	m.Update(consoleStatusMsg{status: waits, code: code})
	view := m.View()
	// The text beside the code to scan, without its line breaks.
	var beside []string
	for _, l := range strings.Split(escapes.ReplaceAllString(view, ""), "\n") {
		if l := []rune(l); len(l) > 36 && strings.ContainsRune("█▀", l[0]) {
			beside = append(beside, string(l[36:]))
		}
	}
	text := strings.Join(strings.Fields(strings.Join(beside, " ")), " ")
	for _, want := range []string{"the pool tank isn't there. Missing: WDC", "; 6 more disks. ", "Open this page to see what is missing: https://", "starts it without its pool: " + code} {
		if !strings.Contains(text, want) {
			t.Errorf("the status lacks %q:\n%s", want, view)
		}
	}
	if lines := strings.Split(view, "\n"); len(lines) > 25 {
		t.Errorf("the status has %d lines:\n%s", len(lines), view)
	}
	// Without an address there is no code to scan, and the small mark
	// stands in its place with the text beside it in one column, the
	// warning wrapped to the width beside it, as in any language.
	s.PanelURLs = nil
	m.Update(consoleStatusMsg{status: s})
	view = m.View()
	column := theme.MarkWidth(theme.MarkSmall) + 3
	texts := append(strings.Split(wrap(installer.Words{}.T("installer.console.no_address"), 80-column), "\n"), "Agent")
	if len(texts) < 3 {
		t.Fatalf("the warning fits on one line beside the mark, so its lines can't be seen to line up: %q", texts)
	}
	for _, text := range texts {
		found := false
		for _, l := range strings.Split(view, "\n") {
			// What needs attention follows below, at the screen's edge.
			if strings.Contains(l, "! ") {
				continue
			}
			if i := strings.Index(l, text); i >= 0 {
				found = true
				if col := visibleWidth(l[:i]); col != column {
					t.Errorf("%q starts in column %d beside the mark: %q", text, col, l)
				}
			}
		}
		if !found {
			t.Errorf("the status lacks %q:\n%s", text, view)
		}
	}
}
