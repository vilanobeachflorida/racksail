package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vilanobeachflorida/racksail/internal/installer"
)

// installStopped are what the installer image says on its consoles when an
// unattended install can't go on without someone there: it couldn't read or
// fetch the answers, it found none and asks its questions instead, they
// didn't pass its checks, a step failed and the install's log went to the
// USB stick, or the answers leave the restart to someone. Every console that
// runs the install shows it, the serial console the harness reads included.
var installStopped = installer.ConsoleWaits

// watchSerial reports the first line of a console's log that holds one of
// markers, looking every interval until ctx ends.
func watchSerial(ctx context.Context, file string, markers []string, every time.Duration) <-chan string {
	found := make(chan string, 1)
	go func() {
		tick := time.NewTicker(every)
		defer tick.Stop()
		for {
			if line, ok := findMarker(file, markers); ok {
				found <- line
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return found
}

// findMarker returns the first line of file that holds one of markers.
func findMarker(file string, markers []string) (string, bool) {
	data, err := os.ReadFile(file)
	if err != nil {
		return "", false
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		for _, m := range markers {
			if strings.Contains(line, m) {
				return strings.TrimSpace(line), true
			}
		}
	}
	return "", false
}

// serialLogin is what a serial console shows once the installed server
// boots: the server's name and agetty's login prompt.
const serialLogin = " login: "

// checkSerialLogin waits for the installed server's serial console, whose
// log is file, to show a login prompt: the installer kept the consoles the
// image was started with, so a server installed over its serial console can
// still be reached there.
func checkSerialLogin(ctx context.Context, file string, within, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	select {
	case line := <-watchSerial(ctx, file, []string{serialLogin}, every):
		log.Printf("the serial console shows a login prompt: %s", line)
		return nil
	case <-ctx.Done():
		return fmt.Errorf("the installed server's serial console shows no login prompt within %s; its last lines:\n%s", within, tail(file, 20))
	}
}

// saveInstallLog copies the log a failed install left on the answers stick
// into the logs, when there is one.
func saveInstallLog(ctx context.Context, stick, logs string) {
	dst := filepath.Join(logs, installer.LogFile)
	if err := runTool(ctx, "mcopy", "-n", "-i", stick, "::"+installer.LogFile, dst); err != nil {
		log.Printf("the answers stick holds no install log")
		return
	}
	log.Printf("the install's log is in %s", dst)
}

// statusScreenText is what the console's status screen shows once the
// server has an address.
const statusScreenText = "Open the panel in a browser"

// Screen reads what the server's first console shows, through the kernel's
// copy of it: /dev/vcsa1 says its size, and /dev/vcsu1 holds a character for
// each of its cells, or /dev/vcs1 a byte, on kernels without it.
func (s SSH) Screen(ctx context.Context) (string, error) {
	header, err := s.Run(ctx, "sudo -n head -c 4 /dev/vcsa1")
	if err != nil {
		return "", fmt.Errorf("reading the console's size: %w: %s", err, header)
	}
	if cells, err := s.Run(ctx, "sudo -n cat /dev/vcsu1"); err == nil {
		return parseScreen(header, cells, 4)
	}
	cells, err := s.Run(ctx, "sudo -n cat /dev/vcs1")
	if err != nil {
		return "", fmt.Errorf("reading the console: %w: %s", err, cells)
	}
	return parseScreen(header, cells, 1)
}

// parseScreen lays out a console's cells as lines of text, without the
// spaces that end each line. header is the start of /dev/vcsa: the number of
// lines and columns. A cell is a UTF-32 character in the machine's byte
// order, little-endian on both architectures, or a byte of the console's
// font, of which only ASCII is kept.
func parseScreen(header, cells []byte, cell int) (string, error) {
	if len(header) < 2 {
		return "", errors.New("the console's size is missing")
	}
	rows, cols := int(header[0]), int(header[1])
	if rows == 0 || cols == 0 || len(cells) < rows*cols*cell {
		return "", fmt.Errorf("the console is %d by %d, but %d bytes came", cols, rows, len(cells))
	}
	var b strings.Builder
	for r := range rows {
		var line strings.Builder
		for c := range cols {
			i := (r*cols + c) * cell
			var ch rune
			if cell == 4 {
				ch = rune(binary.LittleEndian.Uint32(cells[i:]))
			} else {
				ch = rune(cells[i])
				if ch > unicode.MaxASCII {
					ch = ' '
				}
			}
			if !utf8.ValidRune(ch) || !unicode.IsPrint(ch) {
				ch = ' '
			}
			line.WriteRune(ch)
		}
		b.WriteString(strings.TrimRight(line.String(), " "))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n") + "\n", nil
}

// screenFont reads which characters the font of the first console draws.
func (s SSH) screenFont(ctx context.Context) (map[rune]bool, error) {
	out, err := s.Run(ctx, `sudo -n sh -c 'f=$(mktemp) && setfont -C /dev/tty1 -ou "$f" && cat "$f"; rm -f "$f"'`)
	if err != nil {
		return nil, fmt.Errorf("reading the console's font: %w: %s", err, out)
	}
	return parseFont(string(out)), nil
}

// parseFont reads the characters setfont lists, each with the place of its
// glyph: 0x41, a tab and U+0041.
func parseFont(list string) map[rune]bool {
	has := map[rune]bool{}
	for field := range strings.FieldsSeq(list) {
		if hex, ok := strings.CutPrefix(strings.ToLower(field), "u+"); ok {
			if c, err := strconv.ParseUint(hex, 16, 32); err == nil {
				has[rune(c)] = true
			}
		}
	}
	return has
}

// checkCode makes sure that a phone can scan the code on the status screen:
// it is the code of the address beside it, and the screen's font draws every
// character there. The kernel's copy of the screen has the right characters
// also when the font lacks them, and shows something else in their place.
func checkCode(screen string, font map[rune]bool) error {
	lines := strings.Split(screen, "\n")
	at := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, statusScreenText) })
	if at < 0 || at+1 >= len(lines) {
		return errors.New("the status screen has no address")
	}
	before, _, _ := strings.Cut(lines[at], statusScreenText)
	beside := []rune(lines[at+1])
	address := strings.TrimSpace(string(beside[min(utf8.RuneCountInString(before), len(beside)):]))
	code, err := installer.QRCode(address)
	if err != nil {
		return fmt.Errorf("the address %q: %w", address, err)
	}
	for i, want := range strings.Split(strings.TrimSuffix(code, "\n"), "\n") {
		var got string
		if at+i < len(lines) {
			got = lines[at+i]
		}
		if !strings.HasPrefix(got+strings.Repeat(" ", len(want)), want) {
			return fmt.Errorf("line %d of the code of %s is %q, want %q", i+1, address, got, want)
		}
	}
	for _, c := range screen {
		if c != '\n' && !font[c] {
			return fmt.Errorf("the screen's font has no %q (%U), so it shows something else there", c, c)
		}
	}
	return nil
}

// checkConsole waits for the server's first console to show Racksail's
// status screen, which an installed server shows in place of a login
// prompt, with a code that can be scanned, and saves what it shows in the
// logs.
// Reading a console takes root, so an admin who signs in with a password,
// whose sudo asks for it, isn't checked.
func checkConsole(ctx context.Context, s SSH, logs string, within, every time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	if out, err := s.Run(ctx, "sudo -n true"); err != nil && sudoAsksPassword(out) {
		log.Print("not checking the first console: the admin's sudo asks for a password")
		return nil
	}
	var screen string
	var last error
	for {
		got, err := s.Screen(ctx)
		if err == nil {
			screen, last = got, nil
			if strings.Contains(screen, statusScreenText) {
				var font map[rune]bool
				if font, err = s.screenFont(ctx); err == nil {
					err = checkCode(screen, font)
				}
				if err == nil {
					break
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			last = err
		}
		select {
		case <-ctx.Done():
			if screen != "" {
				os.WriteFile(filepath.Join(logs, "console-tty1.txt"), []byte(screen), 0o644)
			}
			if last != nil {
				return fmt.Errorf("the console's status screen: %w", last)
			}
			return fmt.Errorf("the first console doesn't show the status screen within %s; it shows:\n%s", within, screen)
		case <-time.After(every):
		}
	}
	if err := os.WriteFile(filepath.Join(logs, "console-tty1.txt"), []byte(screen), 0o644); err != nil {
		return err
	}
	log.Print("the first console shows the status screen, with a code to scan")
	return nil
}

// sudoAsksPassword reports whether sudo -n refused to run a command because
// it would have asked for a password, in the words of sudo or of sudo-rs.
func sudoAsksPassword(out []byte) bool {
	return strings.Contains(string(out), "a password is required") ||
		strings.Contains(string(out), "interactive authentication is required")
}
