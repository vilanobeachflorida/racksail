package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/vilanobeachflorida/racksail/internal/installer"
	"github.com/vilanobeachflorida/racksail/internal/system"
	"github.com/vilanobeachflorida/racksail/internal/system/sim"
	"github.com/vilanobeachflorida/racksail/internal/theme"
)

func TestInstallOnTheSimulatedImage(t *testing.T) {
	dir := t.TempDir()
	answers := filepath.Join(dir, "install.yaml")
	data := "format: 1\nmode: install\nhostname: web1.example.test\nnetwork: {mode: dhcp}\n" +
		"disks: {layout: mirror, devices: [/dev/vda, /dev/vdb], confirmWipe: true}\n" +
		"account: {username: admin, sshKeys: [\"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAILOVCx0Utmhvafzmm0HYOckUK9zP6j0GTY3znySw9HGV admin@example.test\"]}\n" +
		"reboot: true\n"
	if err := os.WriteFile(answers, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, "install", "--sim", "--answers", answers)
	if err != nil || !strings.Contains(out, "[8/8] Unmount the new system") || !strings.Contains(out, "The server would reboot now.") {
		t.Fatalf("simulated install = %s, %v", out, err)
	}
	out, err = run(t, "install", "--sim", "--dry-run", "--answers", answers)
	if err != nil || !strings.Contains(out, "Installing would:") || !strings.Contains(out, "storage wipe /dev/vda") || strings.Contains(out, "[1/8]") {
		t.Errorf("dry run = %s, %v", out, err)
	}
	// The simulated image was started on the screen and a serial console,
	// as the real one is, and the server keeps both.
	if !strings.Contains(out, "file write /target/etc/default/grub.d/racksail-consoles.cfg\n") {
		t.Errorf("the dry run doesn't keep the image's consoles:\n%s", out)
	}
	// Without a terminal there is nobody to answer the terminal installer.
	if _, err := run(t, "install", "--sim"); !errors.Is(err, errNoAnswers) {
		t.Errorf("no answers on the image: %v", err)
	}
	for in, want := range map[string]bool{"\n": true, "": false} {
		cmd := newInstallCommand()
		cmd.SetIn(strings.NewReader(in))
		cmd.SetOut(io.Discard)
		if got := waitForEnter(cmd, io.Discard, installer.RetryPrompt); got != want {
			t.Errorf("waitForEnter(%q) = %v", in, got)
		}
	}

	missing := filepath.Join(dir, "missing.yaml")
	if err := os.WriteFile(missing, []byte(strings.Replace(data, "/dev/vdb", "/dev/vdz", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := run(t, "install", "--sim", "--answers", missing); err == nil || !strings.Contains(err.Error(), "isn't on this server") {
		t.Errorf("a missing disk: %v", err)
	}
	restore := filepath.Join(dir, "restore.yaml")
	source := "mode: restore\nrestore:\n  destination: {type: rest, rest: {url: \"https://backups.example.test/web1\"}}\n" +
		"  secrets: {rest.password: secret}\n  key: \"ABCD-EFGH-IJKL-MNOP-QRST-UVWX\"\n"
	if err := os.WriteFile(restore, []byte(strings.Replace(data, "mode: install\n", source, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(t, "install", "--sim", "--answers", restore); err != nil || !strings.Contains(out, "[8/8] Unmount the new system") || !strings.Contains(out, "restores") {
		t.Errorf("restore = %s, %v", out, err)
	}
}

// Without answers the image says so on a line of its own before the
// terminal installer takes the console, so that the log of a serial console
// says why nothing installs.
func TestTheTerminalInstallerSaysWhyItAsks(t *testing.T) {
	m, err := installer.SimulatedImage()
	if err != nil {
		t.Fatal(err)
	}
	// The installer stops as soon as it starts.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cmd := newInstallCommand()
	cmd.SetContext(ctx)
	cmd.SetIn(strings.NewReader(""))
	var out strings.Builder
	cmd.SetOut(&out)
	err = terminalInstall(cmd, m.Backend(), installer.ImageSource, true)
	if first, _, _ := strings.Cut(out.String(), "\n"); first != installer.NoAnswersNotice {
		t.Errorf("the console began with %q (%v)", first, err)
	}
}

func TestTheSimulatedConsoleOnlySaysItWouldRestart(t *testing.T) {
	m, err := installer.SimulatedImage()
	if err != nil {
		t.Fatal(err)
	}
	s, err := installer.NewSession(context.Background(), m.Backend(), installer.ImageSource)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	env := &consoleEnv{Session: s, simulated: true, out: &out}
	if err := env.Power(context.Background(), "poweroff"); err != nil || out.String() != "The server would shut down now.\n" {
		t.Errorf("power = %q, %v", out.String(), err)
	}
	for _, c := range m.Calls() {
		if c.Area == "exec" {
			t.Errorf("the simulated console ran %s", c)
		}
	}
}

// screen is what a console shows, written by one goroutine and read by
// another.
type screen struct {
	mu  sync.Mutex
	out strings.Builder
}

func (s *screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.Write(p)
}

func (s *screen) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.String()
}

// waitFor waits until the screen shows want.
func (s *screen) waitFor(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(s.String(), want) {
		if time.Now().After(deadline) {
			t.Fatalf("waited for %q; the console shows %q", want, s.String())
		}
		time.Sleep(time.Millisecond)
	}
}

// The Linux console takes the theme's colors while the installer runs, so
// its screens are navy behind, and gets its own back after; other
// terminals keep theirs.
func TestTheLinuxConsoleTakesThePalette(t *testing.T) {
	pal := theme.Default().Console
	term := func(name string) func(string) string {
		return func(k string) string {
			if k == "TERM" {
				return name
			}
			return ""
		}
	}
	load, reset := consolePalette(term("linux"), pal, theme.Color16)
	if load != pal.LinuxPalette() || !strings.HasPrefix(load, "\x1b]P001214F") || reset != theme.LinuxPaletteReset {
		t.Errorf("the Linux console gets %q, then %q", load, reset)
	}
	for _, c := range []struct {
		term  string
		depth theme.ColorDepth
	}{{"vt220", theme.Color16}, {"linux", theme.NoColor}, {"xterm-256color", theme.Color256}, {"", theme.NoColor}} {
		if load, reset := consolePalette(term(c.term), pal, c.depth); load != "" || reset != "" {
			t.Errorf("%q at depth %d gets %q, then %q", c.term, c.depth, load, reset)
		}
	}
}

// What the installing console says reaches the consoles that wait for it:
// all of it, from the start.
func TestWaitingConsolesFollowTheInstall(t *testing.T) {
	file := filepath.Join(t.TempDir(), "installer.out")
	var screen strings.Builder
	w, done, err := mirrorOutput(&screen, file, "tty1", installer.Words{})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(w, "Installing Racksail on /dev/vda as web1.")
	fmt.Fprintln(w, "[1/8] Partition the disks")

	var serial strings.Builder
	stop, followed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(followed)
		followOutput(file, &serial, time.Millisecond, stop)
	}()
	fmt.Fprintln(w, "What failed: Install Debian 13: none of the Debian mirrors answered")
	done()
	time.Sleep(20 * time.Millisecond)
	close(stop)
	<-followed
	if serial.String() != screen.String() || !strings.Contains(serial.String(), "none of the Debian mirrors answered\n") {
		t.Errorf("the serial console showed %q, the screen %q", serial.String(), screen.String())
	}

	// A missing copy shows nothing.
	var none strings.Builder
	stop = make(chan struct{})
	close(stop)
	followOutput(filepath.Join(t.TempDir(), "missing"), &none, time.Millisecond, stop)
	if none.String() != "" {
		t.Errorf("a missing copy showed %q", none.String())
	}
	if _, _, err := mirrorOutput(io.Discard, filepath.Join(file, "not-a-directory", "out"), "tty1", installer.Words{}); err == nil {
		t.Error("a copy that can't be written is an error")
	}
}

// A console that follows the install keeps following when the install
// starts again, and shows the new one from its start: a copy made anew, as
// each install makes it, even one already longer than what it showed, and
// a copy cut short where it is.
func TestAFollowerShowsAnInstallStartedAgain(t *testing.T) {
	file := filepath.Join(t.TempDir(), "installer.out")
	install := func(says string) {
		t.Helper()
		w, done, err := mirrorOutput(io.Discard, file, "tty1", installer.Words{})
		if err != nil {
			t.Fatal(err)
		}
		defer done()
		fmt.Fprint(w, says)
	}
	first := "Installing Racksail on /dev/vda as web1.\nWhat failed: Install Debian 13\n"
	again := "Installing Racksail on /dev/vda as web1.\n[1/8] Partition the disks\n[2/8] Create the filesystems\n"

	// Between looks, so the follower doesn't see the copy shrink.
	install(first)
	var serial screen
	stop, followed := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(followed)
		followOutput(file, &serial, time.Hour, stop)
	}()
	serial.waitFor(t, first)
	install(again)
	close(stop)
	<-followed
	if serial.String() != first+again {
		t.Errorf("after an install made anew the console shows %q", serial.String())
	}

	// While it looks often.
	var serial2 screen
	stop, followed = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(followed)
		followOutput(file, &serial2, time.Millisecond, stop)
	}()
	serial2.waitFor(t, again)
	shorter := "Installing Racksail on /dev/vda as web1.\n"
	if err := os.WriteFile(file, []byte(shorter), 0o600); err != nil {
		t.Fatal(err)
	}
	serial2.waitFor(t, again+shorter)
	close(stop)
	<-followed
	if serial2.String() != again+shorter {
		t.Errorf("after a copy cut short the console shows %q", serial2.String())
	}
}

// A console waiting for another one's install says which console has the
// installer, which alone takes the keys it asks for, and so does each prompt
// it shows from there; that console's own screen only shows the prompt. The
// terminal installer, which doesn't wait, says which console is busy.
func TestFollowersSayWhichConsoleTakesTheKeys(t *testing.T) {
	dir := t.TempDir()
	l := consoleLock{lock: filepath.Join(dir, "installer.lock"), output: filepath.Join(dir, "installer.out"), every: time.Millisecond}
	unlock, err := l.take(io.Discard, true, "tty1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.take(io.Discard, false, "tty2"); err == nil || !strings.Contains(err.Error(), "busy on tty1") {
		t.Errorf("the terminal installer on another console: %v", err)
	}
	var serial screen
	took := make(chan func(), 1)
	go func() {
		unlock, err := l.take(&serial, true, "ttyS0")
		if err != nil {
			t.Error(err)
			unlock = func() {}
		}
		took <- unlock
	}()
	serial.waitFor(t, "The installer is running on tty1, which takes the keys it asks for. This console follows it.\n")

	var tty1 strings.Builder
	w, done, err := mirrorOutput(&tty1, l.output, "tty1", installer.Words{})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprintln(w, "What failed: Install Debian 13: none of the Debian mirrors answered")
	cmd := newInstallCommand()
	cmd.SetIn(strings.NewReader("\n"))
	if !waitForEnter(cmd, w, "Press Enter to try again.") {
		t.Error("Enter on the installing console didn't answer it")
	}
	serial.waitFor(t, "Press Enter to try again.\nPress it on tty1, where the installer runs: this console only follows it.\n")
	if strings.Contains(tty1.String(), "Press it on") {
		t.Errorf("the installing console was told to press keys elsewhere: %q", tty1.String())
	}
	done()
	unlock()
	unlock = <-took
	defer unlock()
	if _, err := l.take(io.Discard, false, "tty1"); err == nil || !strings.Contains(err.Error(), "busy on ttyS0") {
		t.Errorf("once the follower has the lock: %v", err)
	}

	// A copy from an installer that doesn't know its console still says
	// where to press the key.
	var copied screen
	m := &mirrored{console: io.Discard, copy: &copied}
	cmd.SetIn(strings.NewReader("\n"))
	waitForEnter(cmd, m, "Press Enter to restart the server.")
	if want := "Press Enter to restart the server.\nPress it on the console the installer runs on: this one only follows it.\n"; copied.String() != want {
		t.Errorf("the copy says %q", copied.String())
	}
}

// Answers the image can't read or fetch stop the install with the reason
// held on the screen until someone presses Enter, as answers that don't
// pass the checks do, instead of the image starting the installer again
// every second; a dry run only says why.
func TestTheImageHoldsWhyItCantGetTheAnswers(t *testing.T) {
	wasInteractive, image := interactive, simulatedImage
	t.Cleanup(func() { interactive, simulatedImage = wasInteractive, image })
	interactive = func(*cobra.Command) bool { return true }
	simulatedImage = func() (*sim.Machine, error) {
		m, err := installer.SimulatedImage()
		if err != nil {
			return nil, err
		}
		stick := system.Disk{
			Name: "sdu", Path: "/dev/sdu", Model: "SIM USB", Serial: "SIMUSB9", SizeBytes: 8 * 1000 * 1000 * 1000, Transport: "usb", Removable: true,
			FSType: "vfat", Label: "RACKSAIL", UUID: "7777-ABCD",
		}
		return m, m.AddDisk(stick)
	}
	root := newRootCommand()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetIn(strings.NewReader("\n"))
	root.SetArgs([]string{"install", "--sim"})
	if err := root.Execute(); err != nil {
		t.Errorf("the installer ends once Enter is pressed: %v", err)
	}
	want := "racksail: /dev/sdu is labelled RACKSAIL but has no answers.yaml at its root\nFix the answers or what they need, then press Enter to look for them again.\n"
	if !strings.Contains(out.String(), want) {
		t.Errorf("the image shows %q", out.String())
	}
	if _, err := run(t, "install", "--sim", "--dry-run"); err == nil || !strings.Contains(err.Error(), "has no answers.yaml") {
		t.Errorf("a dry run: %v", err)
	}
}
