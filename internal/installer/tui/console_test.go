package tui

import (
	"context"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// fakeConsole is a server's console that records what its menu did.
type fakeConsole struct {
	mu       sync.Mutex
	applied  []installer.Network
	reverted int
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

func (f *fakeConsole) ApplyUplink(_ context.Context, by string, n installer.Network) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.applied = append(f.applied, n)
	return map[string]string{"90-racksail-installer-uplink.network": "[Network]\nDHCP=yes\n"}, nil
}

func (f *fakeConsole) RevertUplink(_ context.Context, by string, previous map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if previous["90-racksail-installer-uplink.network"] != "" {
		f.reverted++
	}
	return nil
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
	waitFor(t, tm, "The network is back as it was.")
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
	if len(env.applied) != 1 || env.applied[0].Address != "203.0.113.20/24" || env.applied[0].Interface != "" || env.reverted != 1 {
		t.Errorf("network: applied %+v, reverted %d", env.applied, env.reverted)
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
	if len(env.applied) != 1 || env.reverted != 0 {
		t.Errorf("applied %+v, reverted %d", env.applied, env.reverted)
	}
}

func TestConsoleStatusFitsTheScreen(t *testing.T) {
	m := NewConsole(context.Background(), &fakeConsole{}, ConsoleOptions{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.Color16})
	m.width, m.height = 80, 25
	s, code := (&fakeConsole{}).Status(context.Background())
	m.Update(consoleStatusMsg{s, code})
	for _, sc := range []screen{&statusScreen{}, newSignInScreen(), newPanelResetScreen()} {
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
}
