package tui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/exp/teatest"

	"github.com/vilanobeachflorida/racksail/internal/auth"
	"github.com/vilanobeachflorida/racksail/internal/i18n"
	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

const testPassword = "correct horse battery staple"

// tagline is what the welcome screen says under Racksail's name.
var tagline = installer.English().Say("installer.welcome.tagline")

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
	waitFor(t, tm, tagline)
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
	waitFor(t, tm, tagline)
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
	waitFor(t, tm, tagline)
	if err := tm.Quit(); err != nil {
		t.Fatal(err)
	}
	finish(t, tm)
}

func TestRestoreAsksForTheDestinationBeforeTheInstall(t *testing.T) {
	img := newImage(t)
	tm := start(t, img.session, Options{})
	waitFor(t, tm, tagline)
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

// A mistake too long for one line keeps under the field's value on every
// line it wraps onto, as a note does.
func TestFormMistakesWrapUnderTheirField(t *testing.T) {
	f := &form{fields: []*field{text("host", "Hostname", "", 64), text("gw", "Gateway", "", 64)}}
	f.fields[1].note = func() string { return "the router's address\nin the same network" }
	f.fail("host", "A hostname is letters, digits and hyphens, at most 63 to a label and 253 in all, with a dot between its labels, such as web1.example.com.")
	indent := strings.Repeat(" ", len("Hostname")+4)
	lines := strings.Split(strings.TrimRight(f.view(styles{pal: theme.Default().Console, depth: theme.Color16}), "\n"), "\n")
	gateway := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "Gateway") })
	if gateway < 3 {
		t.Fatalf("the mistake doesn't wrap onto lines of its own:\n%s", strings.Join(lines, "\n"))
	}
	// The mistake's lines are those between the two fields, the note's
	// those after the second.
	mistake, note := lines[1:gateway], lines[gateway+1:]
	for _, l := range append(mistake, note...) {
		if !strings.HasPrefix(l, indent) || strings.HasPrefix(l, indent+" ") {
			t.Errorf("%q isn't under the value", l)
		}
		if w := visibleWidth(l); w > 76 {
			t.Errorf("%q is %d wide", l, w)
		}
	}
	if len(note) != 2 {
		t.Errorf("the note's lines = %q", note)
	}
}

// markLines are a mark's lines as the installer draws them without color.
func markLines(size theme.MarkSize) []string {
	return strings.Split(strings.TrimRight(theme.Default().Console.Mark(size, theme.NoColor), "\n"), "\n")
}

// welcomeModel is the installer on its welcome screen.
func welcomeModel(t *testing.T, depth theme.ColorDepth) *Model {
	t.Helper()
	img := newImage(t)
	machine, err := img.session.Survey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	m := New(context.Background(), img.session, Options{Version: "1.2.3", Palette: theme.Default().Console, Depth: depth})
	m.machine = machine
	m.cur = newWelcome(m)
	return m
}

func TestWelcomeShowsTheLargeMarkWhereItFits(t *testing.T) {
	m := welcomeModel(t, theme.NoColor)
	large, small := markLines(theme.MarkLarge), markLines(theme.MarkSmall)
	// A framebuffer console has room for the large mark above the name and
	// the tagline, and for what installing does and the menu below them.
	m.width, m.height = 128, 48
	view := m.View()
	at := 0
	for _, line := range large {
		i := strings.Index(view[at:], "\n  "+line+"\n")
		if i < 0 {
			t.Fatalf("the large mark lacks %q after its line before:\n%s", line, view)
		}
		at += i + 1
	}
	rest := view[at:]
	name := strings.Index(rest, "\n\n  Racksail\n  "+tagline+"\n\n  This installs Debian 13 and Racksail on this server's disks")
	menu := strings.Index(rest, "› Install Racksail")
	if name < 0 || menu < name {
		t.Errorf("the name, the tagline, what installing does and the menu aren't below the mark in turn:\n%s", view)
	}
	if lines := strings.Count(view, "\n") + 1; lines != 48 {
		t.Errorf("the welcome takes %d lines of 48", lines)
	}
	// A VGA console's 25 lines take the small mark beside them instead.
	m.width, m.height = 80, 25
	view = m.View()
	pad := func(s string) string { return s + strings.Repeat(" ", 16-utf8.RuneCountInString(s)) }
	for i, right := range []string{"Racksail", tagline, "", "This installs Debian 13 and Racksail on this server's"} {
		if want := strings.TrimRight("  "+pad(small[i])+"   "+right, " ") + "\n"; !strings.Contains(view, want) {
			t.Errorf("the small mark's line %d isn't beside %q:\n%s", i, right, view)
		}
	}
	if strings.Contains(view, large[len(large)-2]) {
		t.Errorf("the large mark is on a screen too short for it:\n%s", view)
	}
	// So does a screen of a size not known yet.
	m.width, m.height = 0, 0
	if view := m.View(); !strings.Contains(view, small[0]) || strings.Contains(view, large[len(large)-2]) {
		t.Errorf("before its size is known:\n%s", view)
	}
}

func TestInstallerScreensAreOnThePalettesBackground(t *testing.T) {
	m := welcomeModel(t, theme.TrueColor)
	m.width, m.height = 100, 30
	on := "\x1b[48;2;1;33;79m\x1b[38;2;230;237;245m"
	lines := strings.Split(m.View(), "\n")
	if len(lines) != 30 {
		t.Errorf("%d lines fill a screen of 30", len(lines))
	}
	for i, l := range lines {
		if !strings.HasPrefix(l, on) || !strings.HasSuffix(l, "\x1b[0m") {
			t.Errorf("line %d doesn't start on the background and end with a reset: %q", i, l)
		}
		if w := visibleWidth(l); w != 100 {
			t.Errorf("line %d is %d wide, not the screen's 100: %q", i, w, l)
		}
		// Whatever resets the colors inside a line puts the background
		// back at once.
		if n := strings.Count(l, "\x1b[0m") - 1; strings.Count(l, "\x1b[0m"+on) != n {
			t.Errorf("line %d leaves the background after a reset: %q", i, l)
		}
	}
	// Sixteen colors have no navy: the screen stays on the terminal's own
	// background, which is the palette's on the Linux console.
	m.st.depth = theme.Color16
	for i, l := range strings.Split(m.View(), "\n") {
		if strings.Contains(l, "\x1b[48") || strings.HasSuffix(l, " ") {
			t.Errorf("line %d is painted on 16 colors: %q", i, l)
		}
	}
	// The server's console keeps the terminal's background.
	c := NewConsole(context.Background(), &fakeConsole{}, ConsoleOptions{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.TrueColor})
	c.width, c.height = 100, 30
	if strings.Contains(c.View(), "\x1b[48;2;1;33;79m") {
		t.Error("the console's status screen is painted")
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

// With a translation, the welcome screen offers the installer's languages,
// each in its own words, and the one chosen is what the screens say and
// the installed server speaks.
func TestTheChosenLanguageIsTheInstallersAndTheServers(t *testing.T) {
	english, err := os.ReadFile("../messages/en.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := i18n.LoadCatalog(fstest.MapFS{
		"messages/en.json": {Data: english},
		"messages/de.json": {Data: []byte(`{
			"installer.language.name": "Deutsch",
			"installer.language.locale": "de-DE",
			"installer.welcome.title": "Willkommen",
			"installer.welcome.install": "Racksail installieren",
			"installer.welcome.language": "Sprache",
			"installer.review.language": "Sprache"
		}`)},
	}, "messages")
	if err != nil {
		t.Fatal(err)
	}
	img := newImage(t)
	machine, err := img.session.Survey(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var console i18n.Locale
	browse := func(_ context.Context, w i18n.Words) (BrowserMode, error) {
		console = w.Locale
		return BrowserMode{}, errors.New("no network")
	}
	m := New(context.Background(), img.session, Options{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.NoColor,
		Words: i18n.Words{Catalog: c, Locale: i18n.English}, Browser: browse})
	m.machine, m.width, m.height = machine, 80, 25
	m.home()
	if m.answers.Locale != "en-US" {
		t.Errorf("the server's locale before a choice = %q", m.answers.Locale)
	}
	items := m.cur.(*welcomeScreen).menu.items
	i := slices.IndexFunc(items, func(it menuItem) bool { return it.key == "language" })
	if i < 0 || items[i].label != "Language" || items[i].note != "English" || items[i+1].key != "keyboard" {
		t.Fatalf("the welcome menu = %+v", items)
	}
	m.cur.(*welcomeScreen).menu.cursor = i
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	view := m.View()
	if _, ok := m.cur.(*languageScreen); !ok || !strings.Contains(view, "Deutsch") || !strings.Contains(view, "› English") {
		t.Fatalf("the language screen:\n%s", view)
	}
	// Esc leaves the language as it was.
	m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	if _, ok := m.cur.(*welcomeScreen); !ok || m.w.Locale != i18n.English {
		t.Fatalf("after Esc, %T in %s", m.cur, m.w.Locale)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	m.Update(tea.KeyMsg{Type: tea.KeyUp})
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	view = m.View()
	if _, ok := m.cur.(*welcomeScreen); !ok || !strings.Contains(view, "Willkommen") || !strings.Contains(view, "Racksail installieren") ||
		!strings.Contains(view, "Sprache") || !strings.Contains(view, "Deutsch") {
		t.Fatalf("the welcome screen in German:\n%s", view)
	}
	// What the translation leaves out is still English.
	if !strings.Contains(view, "Keyboard layout") {
		t.Errorf("the untranslated keyboard layout:\n%s", view)
	}
	if m.answers.Locale != "de-DE" {
		t.Errorf("the server's locale = %q", m.answers.Locale)
	}
	// The browser mode tells the console what happens in German too.
	items = m.cur.(*welcomeScreen).menu.items
	m.cur.(*welcomeScreen).menu.cursor = slices.IndexFunc(items, func(it menuItem) bool { return it.key == "browser" })
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd == nil {
		t.Fatal("the browser mode doesn't start")
	} else if cmd(); console != "de" {
		t.Errorf("the browser mode's console speaks %q", console)
	}
	m.answers.Disks = installer.Disks{Layout: "single", Devices: []string{"/dev/vda"}}
	m.cur = newReviewScreen(m)
	if view := m.View(); !strings.Contains(view, "Sprache") || !strings.Contains(view, "Deutsch (de-DE)") {
		t.Errorf("the review:\n%s", view)
	}

	// Without a translation there is no language to choose.
	only, err := i18n.LoadCatalog(fstest.MapFS{"messages/en.json": {Data: english}}, "messages")
	if err != nil {
		t.Fatal(err)
	}
	m = New(context.Background(), img.session, Options{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.NoColor, Words: i18n.Words{Catalog: only, Locale: i18n.English}})
	m.machine, m.width, m.height = machine, 80, 25
	m.home()
	if slices.ContainsFunc(m.cur.(*welcomeScreen).menu.items, func(it menuItem) bool { return it.key == "language" }) {
		t.Errorf("an English-only installer offers a language: %+v", m.cur.(*welcomeScreen).menu.items)
	}
	m.answers.Disks = installer.Disks{Layout: "single", Devices: []string{"/dev/vda"}}
	m.cur = newReviewScreen(m)
	if view := m.View(); strings.Contains(view, "Language") {
		t.Errorf("an English-only review names the language:\n%s", view)
	}
}
