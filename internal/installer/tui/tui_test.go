package tui

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

const testPassword = "correct horse battery staple"

// image is a simulated installer image whose restarts and shutdowns are
// recorded rather than carried out.
type image struct {
	m       *sim.Machine
	session *installer.Session
	mu      sync.Mutex
	powered []string
}

func newImage(t *testing.T) *image {
	t.Helper()
	m, err := installer.SimulatedImage()
	if err != nil {
		t.Fatal(err)
	}
	img := &image{m: m}
	m.SetProgram("/usr/bin/systemctl", func(_ context.Context, _ *sim.Machine, cmd system.Command) (system.Output, error) {
		img.mu.Lock()
		defer img.mu.Unlock()
		img.powered = append(img.powered, cmd.Args...)
		return system.Output{}, nil
	})
	if img.session, err = installer.NewSession(context.Background(), m.Backend(), installer.ImageSource); err != nil {
		t.Fatal(err)
	}
	return img
}

func (img *image) power() []string {
	img.mu.Lock()
	defer img.mu.Unlock()
	return slices.Clone(img.powered)
}

func start(t *testing.T, env Env, opts Options) *teatest.TestModel {
	t.Helper()
	opts.Version, opts.Palette, opts.Depth = "1.2.3", theme.Default().Console, theme.NoColor
	return teatest.NewTestModel(t, New(context.Background(), env, opts), teatest.WithInitialTermSize(80, 25))
}

func waitFor(t *testing.T, tm *teatest.TestModel, text string) {
	t.Helper()
	teatest.WaitFor(t, tm.Output(), func(b []byte) bool { return bytes.Contains(b, []byte(text)) },
		teatest.WithDuration(20*time.Second), teatest.WithCheckInterval(5*time.Millisecond))
}

func press(tm *teatest.TestModel, keys ...tea.KeyType) {
	for _, k := range keys {
		tm.Send(tea.KeyMsg{Type: k})
	}
}

func typeRunes(tm *teatest.TestModel, s string) {
	tm.Send(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
}

func finish(t *testing.T, tm *teatest.TestModel) *Model {
	t.Helper()
	return tm.FinalModel(t, teatest.WithFinalTimeout(20*time.Second)).(*Model)
}

// chooseDisk makes the disks screen choose the disk at p alone.
func chooseDisk(t *testing.T, tm *teatest.TestModel, img *image, p string) {
	t.Helper()
	machine, err := img.session.Survey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	disks := machine.Candidates()
	i := slices.IndexFunc(disks, func(d system.Disk) bool { return d.Path == p })
	if i < 0 {
		t.Fatalf("%s isn't a candidate", p)
	}
	if i == 0 {
		return
	}
	// The first disk is chosen to begin with.
	typeRunes(tm, " ")
	for range i {
		press(tm, tea.KeyDown)
	}
	typeRunes(tm, " ")
}

// answerAccount fills in the account screen with a password and a name.
func answerAccount(t *testing.T, tm *teatest.TestModel) {
	t.Helper()
	waitFor(t, tm, "Admin's login")
	press(tm, tea.KeyEnter)
	typeRunes(tm, testPassword)
	waitFor(t, tm, "strong")
	press(tm, tea.KeyEnter)
	typeRunes(tm, testPassword)
	press(tm, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter)
	typeRunes(tm, "web1")
	press(tm, tea.KeyEnter)
}

func TestInstallsFromTheWelcomeScreenToTheRestart(t *testing.T) {
	img := newImage(t)
	tm := start(t, img.session, Options{})
	waitFor(t, tm, "Welcome to Racksail.")
	press(tm, tea.KeyEnter)

	waitFor(t, tm, "How this server reaches the network")
	// Port, IPv4, DNS servers, VLAN and IPv6: DHCP throughout.
	press(tm, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter)

	waitFor(t, tm, "Choose the disks")
	press(tm, tea.KeyEnter)
	answerAccount(t, tm)

	waitFor(t, tm, "web1")
	waitFor(t, tm, "hold nothing the installer recognizes")
	press(tm, tea.KeyEnter)

	waitFor(t, tm, "Racksail is installed.")
	press(tm, tea.KeyEnter)
	m := finish(t, tm)
	if m.Outcome() != Installed {
		t.Errorf("outcome = %v, want Installed", m.Outcome())
	}
	if got := img.power(); !slices.Equal(got, []string{"reboot"}) {
		t.Errorf("power = %v, want a reboot", got)
	}
	ctx := context.Background()
	if !installer.Installed(ctx, img.m.Backend().Files) {
		t.Error("the image doesn't know the install finished")
	}
	a := m.Answers()
	machine, err := img.session.Survey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a.Hostname != "web1" || a.Account.Username != "admin" || !a.Disks.ConfirmWipe || a.Disks.Layout != "single" ||
		!slices.Equal(a.Disks.Devices, []string{machine.Candidates()[0].Path}) {
		t.Errorf("answers = %+v", a)
	}
	if ok, _, err := auth.VerifyPassword(ctx, a.Account.PasswordHash, testPassword); !ok || err != nil {
		t.Errorf("the password hash %q doesn't verify: %v", a.Account.PasswordHash, err)
	}
	if hostname, err := img.m.Backend().Files.ReadFile(ctx, system.InstallTarget+"/etc/hostname", 0); err != nil || strings.TrimSpace(string(hostname)) != "web1" {
		t.Errorf("hostname = %q, %v", hostname, err)
	}
}

// flaky fails the first install the way an unreachable mirror does, and
// counts the logs it exports.
type flaky struct {
	*installer.Session
	mu       sync.Mutex
	fails    int
	exported int
}

func (f *flaky) Install(ctx context.Context, a *installer.Answers, progress func(i, total int, title string)) error {
	f.mu.Lock()
	fail := f.fails > 0
	f.fails--
	f.mu.Unlock()
	if fail {
		progress(0, 9, "Download Debian")
		return &installer.StepError{Title: "Download Debian", Err: errors.New("none of the Debian mirrors answered")}
	}
	return f.Session.Install(ctx, a, progress)
}

func (f *flaky) ExportLog(ctx context.Context) (string, error) {
	f.mu.Lock()
	f.exported++
	f.mu.Unlock()
	return "/dev/sdc1", nil
}

func TestAFailedInstallWaitsExportsTheLogOnceAndTriesAgain(t *testing.T) {
	img := newImage(t)
	env := &flaky{Session: img.session, fails: 1}
	tm := start(t, env, Options{})
	waitFor(t, tm, "Welcome to Racksail.")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "How this server reaches the network")
	press(tm, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter)
	waitFor(t, tm, "Choose the disks")
	press(tm, tea.KeyEnter)
	answerAccount(t, tm)
	waitFor(t, tm, "Enter install · Esc back")
	press(tm, tea.KeyEnter)

	waitFor(t, tm, "Debian's mirrors couldn't be reached")
	typeRunes(tm, "e")
	waitFor(t, tm, "The log is on /dev/sdc1")
	typeRunes(tm, "e")
	typeRunes(tm, "r")
	waitFor(t, tm, "Racksail is installed.")
	typeRunes(tm, "s")
	m := finish(t, tm)
	if m.Outcome() != Installed {
		t.Errorf("outcome = %v", m.Outcome())
	}
	if env.exported != 1 {
		t.Errorf("the log was exported %d times, want once", env.exported)
	}
	if got := img.power(); !slices.Equal(got, []string{"poweroff"}) {
		t.Errorf("power = %v, want a shutdown", got)
	}
}

func TestReviewAsksTwiceBeforeErasingData(t *testing.T) {
	img := newImage(t)
	ctx := context.Background()
	// A Racksail server is already on the disks.
	a := &installer.Answers{Format: 1, Mode: installer.ModeInstall, Hostname: "old",
		Network: installer.Network{Mode: "dhcp"}, Disks: installer.Disks{Layout: "single", Devices: []string{"/dev/vda"}, ConfirmWipe: true},
		Account: installer.Account{Username: "admin", SSHKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGb0Y2V4YW1wbGVrZXlmb3J0ZXN0aW5nb25seQ test"}}}
	if err := img.session.Install(ctx, a, nil); err != nil {
		t.Fatal(err)
	}
	tm := start(t, img.session, Options{})
	waitFor(t, tm, "Rescue an installed server")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "How this server reaches the network")
	press(tm, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter)
	waitFor(t, tm, "holds a Racksail system")
	chooseDisk(t, tm, img, "/dev/vda")
	press(tm, tea.KeyEnter)
	answerAccount(t, tm)
	waitFor(t, tm, "Installing erases:")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Press Enter again to erase /dev/vda")
	press(tm, tea.KeyEsc)
	waitFor(t, tm, "Enter install · Esc back")
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	if m := finish(t, tm); m.Outcome() != Quit {
		t.Errorf("outcome = %v", m.Outcome())
	}
}

func TestRescueGivesAnAdminANewPassword(t *testing.T) {
	img := newImage(t)
	ctx := context.Background()
	a := &installer.Answers{Format: 1, Mode: installer.ModeInstall,
		Network: installer.Network{Mode: "dhcp"}, Disks: installer.Disks{Layout: "single", Devices: []string{"/dev/vda"}, ConfirmWipe: true},
		Account: installer.Account{Username: "sam", SSHKeys: []string{"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGb0Y2V4YW1wbGVrZXlmb3J0ZXN0aW5nb25seQ test"}}}
	if err := img.session.Install(ctx, a, nil); err != nil {
		t.Fatal(err)
	}
	tm := start(t, img.session, Options{})
	waitFor(t, tm, "Rescue an installed server")
	press(tm, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "a Racksail system on /dev/vda")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "Give an admin a new password")
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "sam")
	typeRunes(tm, testPassword)
	press(tm, tea.KeyEnter)
	typeRunes(tm, testPassword)
	press(tm, tea.KeyEnter)
	waitFor(t, tm, "sam has a new password")

	shadow, err := img.m.Backend().Files.ReadFile(ctx, system.InstallTarget+"/etc/shadow", 0)
	if err != nil {
		t.Fatal(err)
	}
	var hash string
	for line := range strings.SplitSeq(string(shadow), "\n") {
		if fields := strings.Split(line, ":"); fields[0] == "sam" && len(fields) > 1 {
			hash = fields[1]
		}
	}
	if ok, _, err := auth.VerifyPassword(ctx, hash, testPassword); !ok || err != nil {
		t.Errorf("sam's new hash %q doesn't verify: %v", hash, err)
	}

	// Repair the network with a static address.
	press(tm, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "Repair the network")
	press(tm, tea.KeyDown, tea.KeyRight, tea.KeyDown)
	typeRunes(tm, "203.0.113.10/24")
	press(tm, tea.KeyDown)
	typeRunes(tm, "203.0.113.1")
	press(tm, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter, tea.KeyEnter)
	waitFor(t, tm, "network is repaired")
	uplink, err := img.m.Backend().Files.ReadFile(ctx, system.InstallTarget+system.NetworkdDir+"/90-racksail-installer-uplink.network", 0)
	if err != nil || !strings.Contains(string(uplink), "Address=203.0.113.10/24") || !strings.Contains(string(uplink), "Gateway=203.0.113.1") {
		t.Errorf("uplink = %s, %v", uplink, err)
	}

	// Unmount it and go back.
	press(tm, tea.KeyDown, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "Welcome to Racksail.")
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	finish(t, tm)
}

func TestRestoreAsksForTheDestinationBeforeTheInstall(t *testing.T) {
	img := newImage(t)
	tm := start(t, img.session, Options{})
	waitFor(t, tm, "Welcome to Racksail.")
	press(tm, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "S3-compatible storage")
	press(tm, tea.KeyDown)
	typeRunes(tm, "s3.example.com")
	press(tm, tea.KeyDown)
	typeRunes(tm, "acme-backups")
	press(tm, tea.KeyDown, tea.KeyDown, tea.KeyDown)
	typeRunes(tm, "AKIAEXAMPLE")
	press(tm, tea.KeyDown)
	typeRunes(tm, "secret-key-value")
	press(tm, tea.KeyDown)
	typeRunes(tm, "short")
	press(tm, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "restore.key is the backup key")
	press(tm, tea.KeyUp)
	typeRunes(tm, "-and-now-long-enough")
	press(tm, tea.KeyDown, tea.KeyEnter)
	waitFor(t, tm, "How this server reaches the network")
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	m := finish(t, tm)
	a := m.Answers()
	if a.Mode != installer.ModeRestore || a.Restore == nil {
		t.Fatalf("answers = %+v", a)
	}
	s3, _ := a.Restore.Destination["s3"].(map[string]any)
	if a.Restore.Destination["type"] != "s3" || s3["bucket"] != "acme-backups" || s3["accessKeyId"] != "AKIAEXAMPLE" ||
		a.Restore.Secrets["s3.secretAccessKey"] != "secret-key-value" || a.Restore.Key != "short-and-now-long-enough" {
		t.Errorf("restore = %+v", a.Restore)
	}
	if _, ok := s3["secretAccessKey"]; ok {
		t.Error("the secret is in the destination, not apart from it")
	}
}

func TestPrivateKeyGetsItsLinesBack(t *testing.T) {
	pasted := "-----BEGIN OPENSSH PRIVATE KEY----- " + strings.Repeat("A", 100) + " " + strings.Repeat("B", 20) + " -----END OPENSSH PRIVATE KEY-----"
	got := privateKey(pasted)
	want := "-----BEGIN OPENSSH PRIVATE KEY-----\n" + strings.Repeat("A", 70) + "\n" + strings.Repeat("A", 30) + strings.Repeat("B", 20) + "\n-----END OPENSSH PRIVATE KEY-----\n"
	if got != want {
		t.Errorf("privateKey = %q, want %q", got, want)
	}
}

func TestScreensFitTheConsole(t *testing.T) {
	img := newImage(t)
	machine, err := img.session.Survey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m := New(context.Background(), img.session, Options{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.Color16})
	m.machine = machine
	m.width, m.height = 80, 25
	m.answers.Disks = installer.Disks{Layout: "single", Devices: []string{"/dev/vda"}}
	for _, s := range []screen{newWelcome(m), newLanguageScreen(m), newKeyboardScreen(m), newNetworkScreen(m, false), newDisksScreen(m), newAccountScreen(m), newReviewScreen(m), newRestoreScreen(m), &doneScreen{}} {
		m.cur = s
		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) > 25 {
			t.Errorf("%s has %d lines:\n%s", s.title(m), len(lines), view)
		}
		for _, l := range lines {
			if w := visibleWidth(l); w > 80 {
				t.Errorf("%s has a line %d wide: %q", s.title(m), w, l)
			}
		}
	}
}

// visibleWidth counts the characters of a line without its escape codes.
func visibleWidth(s string) int {
	n, esc := 0, false
	for _, r := range s {
		switch {
		case esc:
			esc = r != 'm'
		case r == '\x1b':
			esc = true
		default:
			n++
		}
	}
	return n
}
