//go:build linux

package main

import (
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// openTerminal opens a pseudo-terminal: the side a console's keyboard
// types into, and the side the installer reads.
func openTerminal(t *testing.T) (keyboard, console *os.File) {
	t.Helper()
	if _, err := os.Stat("/dev/ptmx"); err != nil {
		t.Skip("no pseudo-terminals here")
	}
	fd, err := unix.Open("/dev/ptmx", unix.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	keyboard = os.NewFile(uintptr(fd), "/dev/ptmx")
	t.Cleanup(func() { keyboard.Close() })
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatal(err)
	}
	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatal(err)
	}
	console, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { console.Close() })
	return keyboard, console
}

// typed returns how many bytes typed on the console wait to be read.
func typed(t *testing.T, console *os.File) int {
	t.Helper()
	n, err := unix.IoctlGetInt(int(console.Fd()), unix.TIOCINQ)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// Enter pressed on a console before the installer asks for it, as on a
// console that followed another one's install and showed its prompts,
// doesn't answer it; Enter pressed after does.
func TestEnterPressedBeforeThePromptDoesntAnswerIt(t *testing.T) {
	keyboard, console := openTerminal(t)
	if _, err := keyboard.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	until := func(what string, ok func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !ok() {
			if time.Now().After(deadline) {
				t.Fatalf("waiting for %s", what)
			}
			time.Sleep(time.Millisecond)
		}
	}
	until("the key to reach the console", func() bool { return typed(t, console) > 0 })

	cmd := newInstallCommand()
	cmd.SetIn(console)
	answered := make(chan bool, 1)
	go func() { answered <- waitForEnter(cmd, io.Discard, "Press Enter to restart the server.") }()
	until("the key to be dropped or read", func() bool { return typed(t, console) == 0 })
	select {
	case <-answered:
		t.Fatal("Enter pressed before the prompt answered it")
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := keyboard.Write([]byte("\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case ok := <-answered:
		if !ok {
			t.Error("Enter pressed after the prompt didn't count")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Enter pressed after the prompt didn't answer it")
	}
}
