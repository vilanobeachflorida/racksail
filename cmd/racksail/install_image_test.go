package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/installer"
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
	// Without a terminal there is nobody to answer the terminal installer.
	if _, err := run(t, "install", "--sim"); !errors.Is(err, errNoAnswers) {
		t.Errorf("no answers on the image: %v", err)
	}
	for in, want := range map[string]bool{"\n": true, "": false} {
		cmd := newInstallCommand()
		cmd.SetIn(strings.NewReader(in))
		cmd.SetOut(io.Discard)
		if got := waitForEnter(cmd, io.Discard, "Press Enter to try again."); got != want {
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
// all of it, from the start, and an install started again from its start.
func TestWaitingConsolesFollowTheInstall(t *testing.T) {
	file := filepath.Join(t.TempDir(), "installer.out")
	var screen strings.Builder
	w, done, err := mirrorOutput(&screen, file)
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
	fmt.Fprintln(w, "Press Enter to try again.")
	done()
	time.Sleep(20 * time.Millisecond)
	close(stop)
	<-followed
	if serial.String() != screen.String() || !strings.Contains(serial.String(), "Press Enter to try again.\n") {
		t.Errorf("the serial console showed %q, the screen %q", serial.String(), screen.String())
	}

	// A new install starts the copy over, and a follower shows it from its
	// start; a missing copy shows nothing.
	_, done, err = mirrorOutput(io.Discard, file)
	if err != nil {
		t.Fatal(err)
	}
	done()
	var again strings.Builder
	stop = make(chan struct{})
	close(stop)
	followOutput(filepath.Join(t.TempDir(), "missing"), &again, time.Millisecond, stop)
	followOutput(file, &again, time.Millisecond, stop)
	if again.String() != "" {
		t.Errorf("an empty copy showed %q", again.String())
	}
	if _, _, err := mirrorOutput(io.Discard, filepath.Join(file, "not-a-directory", "out")); err == nil {
		t.Error("a copy that can't be written is an error")
	}
}
