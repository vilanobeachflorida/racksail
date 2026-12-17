package main

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// screenCells lays out lines on a console of cols columns, as /dev/vcsu or
// /dev/vcs holds them.
func screenCells(lines []string, cols, cell int) []byte {
	var out []byte
	for _, l := range lines {
		runes := []rune(l)
		for c := range cols {
			r := ' '
			if c < len(runes) {
				r = runes[c]
			}
			if cell == 4 {
				out = binary.LittleEndian.AppendUint32(out, uint32(r))
			} else {
				out = append(out, byte(r))
			}
		}
	}
	return out
}

func TestParseScreen(t *testing.T) {
	lines := []string{"▀▀ █▀  Open the panel in a browser:", "       https://10.0.2.15:8443", "", "Enter menu for admins · Alt+F2"}
	got, err := parseScreen([]byte{4, 40, 0, 0}, screenCells(lines, 40, 4), 4)
	want := strings.Join(lines[:2], "\n") + "\n\nEnter menu for admins · Alt+F2\n"
	if err != nil || got != want {
		t.Fatalf("parseScreen = %q, %v; want %q", got, err, want)
	}
	// A byte per cell keeps ASCII only.
	got, err = parseScreen([]byte{2, 12}, append(screenCells([]string{"Racksail"}, 12, 1), 0xdb, 'o', 'k', 0, 0, 0, 0, 0, 0, 0, 0, 0), 1)
	if err != nil || got != "Racksail\n ok\n" {
		t.Fatalf("parseScreen of bytes = %q, %v", got, err)
	}
	for name, c := range map[string]struct {
		header, cells []byte
	}{
		"no header":  {nil, nil},
		"no size":    {[]byte{0, 80}, nil},
		"cut short":  {[]byte{25, 80}, make([]byte, 100)},
		"half cells": {[]byte{1, 4}, make([]byte, 8)},
	} {
		if got, err := parseScreen(c.header, c.cells, 4); err == nil {
			t.Errorf("%s: parseScreen = %q", name, got)
		}
	}
}

// The status screen's code has to be the one of the address beside it, in
// characters the screen's font has.
func TestCheckCode(t *testing.T) {
	const address = "https://203.0.113.10:8443"
	code, err := installer.QRCode(address)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(code, "\n"), "\n")
	lines[0] += "   " + statusScreenText + ":"
	lines[1] += "   " + address
	screen := "Racksail 1.2.3\n\n" + strings.Join(lines, "\n") + "\n\nEnter menu for admins\n"
	font := parseFont("0x2c\tU+002c\n0xdb\tU+2588\n0x1a\tU+2580 U+2584\n")
	if !font[','] || !font['█'] || !font['▄'] || len(font) != 4 {
		t.Fatalf("the font has %v", font)
	}
	for c := ' '; c <= '~'; c++ {
		font[c] = true
	}
	if err := checkCode(screen, font); err != nil {
		t.Error(err)
	}
	delete(font, '▀')
	if err := checkCode(screen, font); err == nil || !strings.Contains(err.Error(), "U+2580") {
		t.Errorf("with a font that lacks half blocks: %v", err)
	}
	font['▀'] = true
	for name, other := range map[string]string{
		"another address":    strings.Replace(screen, address, "https://203.0.113.11:8443", 1),
		"a damaged code":     strings.Replace(screen, "▄", "█", 1),
		"no code":            "Racksail 1.2.3\n\n" + statusScreenText + ":\n" + address + "\n",
		"no status":          "web1 login: \n",
		"nothing below that": statusScreenText,
	} {
		if err := checkCode(other, font); err == nil {
			t.Errorf("%s passes", name)
		}
	}
}

// The harness stops at every line after which the installer image waits for
// someone at the console, as the installer says it.
func TestWatchSerialStopsAtEveryWait(t *testing.T) {
	file := filepath.Join(t.TempDir(), "install-serial.log")
	write := func(log string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(log), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Without answers the terminal installer draws its screens, which
	// would hold the run until the install's time is up: the line before
	// them stops it. GRUB's menu entry of the same name doesn't.
	boot := "\x1b[1;1H\x1b[7m*Install Racksail\x1b[0m\r\n[  3.1] Booting\r\n"
	write(boot)
	if line, ok := findMarker(file, installStopped); ok {
		t.Errorf("the boot menu is a stop: %q", line)
	}
	write(boot + installer.NoAnswersNotice + "\r\n\x1b[?1049h\x1b[2J\x1b[1;1H Install Racksail \x1b[2;1H Restore a server from its backup\r\n")
	if line, ok := findMarker(file, installStopped); !ok || line != installer.NoAnswersNotice {
		t.Errorf("no answers: %q, %v", line, ok)
	}

	// Answers that leave the restart to someone stop it too.
	progress := boot + "Using the answers from /dev/sda.\r\n[8/8] Finish the install\r\n"
	write(progress + "Racksail is installed. Remove the installer's USB stick or disc.\r\n" + installer.RestartPrompt + "\r\n")
	if line, ok := findMarker(file, installStopped); !ok || line != installer.RestartPrompt {
		t.Errorf("no restart: %q, %v", line, ok)
	}

	// And so does every other line the installer waits after.
	for _, wait := range installer.ConsoleWaits {
		write(progress + wait + "\r\n")
		if line, ok := findMarker(file, installStopped); !ok || line != wait {
			t.Errorf("waiting after %q: %q, %v", wait, line, ok)
		}
	}
}

// The harness notices an installer waiting for Enter on the serial console,
// whichever of its messages it shows.
func TestWatchSerial(t *testing.T) {
	file := filepath.Join(t.TempDir(), "install-serial.log")
	if line, ok := findMarker(file, installStopped); ok {
		t.Fatalf("a missing log holds %q", line)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	found := watchSerial(ctx, file, installStopped, time.Millisecond)
	progress := "[  3.1] Booting\r\nUsing the answers from /dev/sda.\r\n[4/8] Install Debian 13\r\n"
	if err := os.WriteFile(file, []byte(progress), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-found:
		t.Fatalf("progress isn't a stop: %q", line)
	case <-time.After(20 * time.Millisecond):
	}
	stop := progress + "What failed: Install Debian 13: none of the Debian mirrors answered\r\nThe log is on /dev/sda as racksail-install.log.\r\nPress Enter to try again.\r\n"
	if err := os.WriteFile(file, []byte(stop), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case line := <-found:
		if line != "Press Enter to try again." {
			t.Errorf("line = %q", line)
		}
	case <-ctx.Done():
		t.Fatal("the stop wasn't noticed")
	}
	bad := "racksail: the answers file: disks: an install erases disks, so it needs confirmWipe: true\nFix the answers or what they need, then press Enter to look for them again.\n"
	if err := os.WriteFile(file, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if line, ok := findMarker(file, installStopped); !ok || !strings.HasPrefix(line, "Fix the answers") {
		t.Errorf("answers that don't pass: %q, %v", line, ok)
	}
	unread := "racksail: /dev/sda is labelled RACKSAIL but has no answers.yaml at its root\r\nFix the answers or what they need, then press Enter to look for them again.\r\n"
	if err := os.WriteFile(file, []byte(unread), 0o644); err != nil {
		t.Fatal(err)
	}
	if line, ok := findMarker(file, installStopped); !ok || !strings.HasPrefix(line, "Fix the answers") {
		t.Errorf("answers that can't be read: %q, %v", line, ok)
	}
}

// The installed server's serial console passes once it shows agetty's
// login prompt, and fails with its last lines when it never does.
func TestCheckSerialLogin(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "boot-serial.log")
	booting := "[  OK  ] Started racksail-panel.service - Racksail panel.\r\n[  OK  ] Reached target multi-user.target - Multi-User System.\r\n"
	if err := os.WriteFile(file, []byte(booting), 0o644); err != nil {
		t.Fatal(err)
	}
	err := checkSerialLogin(ctx, file, 20*time.Millisecond, time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no login prompt") || !strings.Contains(err.Error(), "Multi-User System") {
		t.Errorf("a console without a login prompt: %v", err)
	}
	prompt := booting + "\r\nDebian GNU/Linux 13 web1 ttyS0\r\n\r\nweb1 login: "
	if err := os.WriteFile(file, []byte(prompt), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := checkSerialLogin(ctx, file, 10*time.Second, time.Millisecond); err != nil {
		t.Errorf("a console with a login prompt: %v", err)
	}
}

func TestSudoAsksPassword(t *testing.T) {
	for out, want := range map[string]bool{
		"sudo: a password is required\n":                    true,
		"sudo-rs: interactive authentication is required\n": true,
		"": false,
		"ssh: connect to host 127.0.0.1 port 2222: Connection refused\n": false,
		"sudo: head: command not found\n":                                false,
	} {
		if got := sudoAsksPassword([]byte(out)); got != want {
			t.Errorf("sudoAsksPassword(%q) = %v", out, got)
		}
	}
}
