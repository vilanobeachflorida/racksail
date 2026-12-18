//go:build linux

package tui

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"golang.org/x/sys/unix"

	"github.com/vilanobeachflorida/racksail/internal/theme"
)

// aConsole is a terminal whose descriptor reads the same once it's closed:
// the screen asks for the terminal's size on a goroutine nothing waits for.
type aConsole struct {
	*os.File
	fd uintptr
}

func (c aConsole) Fd() uintptr { return c.fd }

// What the kernel prints on the first console goes over the status screen,
// so all of it is written again with each update, also when nothing in it
// changed.
func TestTheStatusScreenComesBackAfterKernelMessages(t *testing.T) {
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("no pseudo-terminals here")
	}
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	screen := os.NewFile(uintptr(fd), "/dev/ptmx")
	defer screen.Close()
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: 25, Col: 80}); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer terminal.Close()
	console := aConsole{terminal, terminal.Fd()}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	opts := ConsoleOptions{Version: "1.2.3", Palette: theme.Default().Console, Depth: theme.Color16, Every: 20 * time.Millisecond}
	go func() { done <- RunConsole(ctx, &fakeConsole{}, opts, tea.WithInput(console), tea.WithOutput(console)) }()

	// The first and the last line of the status, and the help below it.
	want := []string{"Open the panel in a browser", "not running (failed)", "Enter menu for admins"}
	written := make(chan bool, 1)
	go func() {
		var all []byte
		buf := make([]byte, 4096)
		for {
			n, err := screen.Read(buf)
			if err != nil {
				return
			}
			all = append(all, buf[:n]...)
			again := true
			for _, w := range want {
				again = again && bytes.Count(all, []byte(w)) > 3
			}
			if again {
				// Whoever writes to the console waits until it's read, so
				// this goes on reading.
				select {
				case written <- true:
				default:
				}
				all = nil
			}
		}
	}()
	select {
	case <-written:
	case err := <-done:
		t.Fatalf("the console ended: %v", err)
	case <-time.After(10 * time.Second):
		t.Error("the status screen isn't written again while nothing changes")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Error("the console doesn't end")
	}
}
